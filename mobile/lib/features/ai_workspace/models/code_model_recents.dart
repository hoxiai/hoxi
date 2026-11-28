import 'dart:convert';

import 'package:shared_preferences/shared_preferences.dart';

import 'ai_dev_session.dart';

class CodeRecentModelEntry {
  const CodeRecentModelEntry({
    required this.model,
    this.executorId = '',
  });

  final String model;
  final String executorId;

  Map<String, String> toJson() => {
    'model': model,
    if (executorId.isNotEmpty) 'executorId': executorId,
  };

  static CodeRecentModelEntry? fromDynamic(dynamic raw) {
    if (raw is! Map) return null;
    final model = (raw['model'] ?? '').toString().trim();
    if (model.isEmpty) return null;
    final executorId = (raw['executorId'] ?? '').toString().trim();
    return CodeRecentModelEntry(model: model, executorId: executorId);
  }
}

/// 持久化 AI 工作台最近使用过的模型（最多 6 条）与兼容旧版单条 `last_selected_*` 偏好。
class CodeModelRecents {
  const CodeModelRecents._();

  static const int maxRecentModels = 6;
  static const String lastModelPrefKey =
      'hoxi.ai_workspace.last_selected_model_v1';
  static const String lastExecutorPrefKey =
      'hoxi.ai_workspace.last_selected_executor_v1';
  static const String lastEffortPrefKey =
      'hoxi.ai_workspace.last_selected_effort_v1';
  static const String recentModelsPrefKey =
      'hoxi.ai_workspace.recent_models_v1';

  static SharedPreferences? _cachedPrefs;
  static String _lastSelectedModel = '';
  static String _lastSelectedExecutorId = '';
  static String _lastSelectedEffort = '';
  static List<CodeRecentModelEntry> _recentModels = const [];

  static String get lastSelectedModel => _lastSelectedModel;
  static String get lastSelectedExecutorId => _lastSelectedExecutorId;
  static String get lastSelectedEffort => _lastSelectedEffort;
  static List<CodeRecentModelEntry> get recentModels =>
      List.unmodifiable(_recentModels);

  static void _syncPrefsScope(SharedPreferences prefs) {
    if (!identical(_cachedPrefs, prefs)) {
      _cachedPrefs = prefs;
      _lastSelectedModel = (prefs.getString(lastModelPrefKey) ?? '').trim();
      _lastSelectedExecutorId = (prefs.getString(lastExecutorPrefKey) ?? '')
          .trim();
      _lastSelectedEffort = (prefs.getString(lastEffortPrefKey) ?? '').trim();
      _recentModels = _decodeRecentList(prefs.getString(recentModelsPrefKey));
      if (_recentModels.isEmpty && _lastSelectedModel.isNotEmpty) {
        _recentModels = [
          CodeRecentModelEntry(
            model: _lastSelectedModel,
            executorId: _lastSelectedExecutorId,
          ),
        ];
      }
    }
  }

  static List<CodeRecentModelEntry> _decodeRecentList(String? raw) {
    if (raw == null || raw.trim().isEmpty) return const [];
    try {
      final decoded = jsonDecode(raw);
      if (decoded is! List) return const [];
      final out = <CodeRecentModelEntry>[];
      final seen = <String>{};
      for (final item in decoded) {
        final entry = CodeRecentModelEntry.fromDynamic(item);
        if (entry == null) continue;
        final key = _dedupeKey(entry.model, entry.executorId);
        if (!seen.add(key)) continue;
        out.add(entry);
        if (out.length >= maxRecentModels) break;
      }
      return out;
    } catch (_) {
      return const [];
    }
  }

  static String _dedupeKey(String model, String executorId) =>
      '${executorId.trim().toLowerCase()}::${model.trim()}';

  static Future<void> load() async {
    try {
      final prefs = await SharedPreferences.getInstance();
      _syncPrefsScope(prefs);
      final savedModel = (prefs.getString(lastModelPrefKey) ?? '').trim();
      final savedExec = (prefs.getString(lastExecutorPrefKey) ?? '').trim();
      if (savedModel.isNotEmpty) {
        _lastSelectedModel = savedModel;
        _lastSelectedExecutorId = savedExec;
      }
      if (prefs.containsKey(lastEffortPrefKey)) {
        _lastSelectedEffort = (prefs.getString(lastEffortPrefKey) ?? '').trim();
      }
      final parsed = _decodeRecentList(prefs.getString(recentModelsPrefKey));
      if (parsed.isNotEmpty) {
        _recentModels = parsed;
      } else if (_lastSelectedModel.isNotEmpty && _recentModels.isEmpty) {
        _recentModels = [
          CodeRecentModelEntry(
            model: _lastSelectedModel,
            executorId: _lastSelectedExecutorId,
          ),
        ];
      }
    } catch (_) {}
  }

  static List<CodeRecentModelEntry> _prependRecent(
    List<CodeRecentModelEntry> base,
    CodeRecentModelEntry nextEntry,
  ) {
    final nextKey = _dedupeKey(nextEntry.model, nextEntry.executorId);
    return <CodeRecentModelEntry>[
      nextEntry,
      for (final item in base)
        if (_dedupeKey(item.model, item.executorId) != nextKey &&
            !(nextEntry.executorId.isEmpty && item.model == nextEntry.model))
          item,
    ].take(maxRecentModels).toList();
  }

  static Future<void> save({
    required String model,
    String? executorId,
    String? reasoningEffort,
  }) async {
    final trimmedModel = model.trim();
    if (trimmedModel.isEmpty) return;
    final trimmedExec = (executorId ?? '').trim();
    _lastSelectedModel = trimmedModel;
    if (trimmedExec.isNotEmpty) {
      _lastSelectedExecutorId = trimmedExec;
    }
    if (reasoningEffort != null) {
      _lastSelectedEffort = reasoningEffort.trim();
    }
    final nextEntry = CodeRecentModelEntry(
      model: trimmedModel,
      executorId: trimmedExec,
    );
    _recentModels = _prependRecent(_recentModels, nextEntry);
    try {
      final prefs = await SharedPreferences.getInstance();
      if (!identical(_cachedPrefs, prefs)) {
        final persisted = _decodeRecentList(
          prefs.getString(recentModelsPrefKey),
        );
        if (reasoningEffort == null) {
          _lastSelectedEffort =
              (prefs.getString(lastEffortPrefKey) ?? '').trim();
        }
        _cachedPrefs = prefs;
        var merged = persisted;
        for (final item in _recentModels.reversed) {
          merged = _prependRecent(merged, item);
        }
        _recentModels = merged;
      }
      await prefs.setString(lastModelPrefKey, trimmedModel);
      if (trimmedExec.isNotEmpty) {
        await prefs.setString(lastExecutorPrefKey, trimmedExec);
      }
      if (reasoningEffort != null) {
        final trimmedEffort = reasoningEffort.trim();
        if (trimmedEffort.isEmpty) {
          await prefs.remove(lastEffortPrefKey);
        } else {
          await prefs.setString(lastEffortPrefKey, trimmedEffort);
        }
      }
      await prefs.setString(
        recentModelsPrefKey,
        jsonEncode(_recentModels.map((e) => e.toJson()).toList()),
      );
    } catch (_) {}
  }

  static Future<void> saveEffort(String reasoningEffort) async {
    final trimmed = reasoningEffort.trim();
    _lastSelectedEffort = trimmed;
    try {
      final prefs = await SharedPreferences.getInstance();
      if (!identical(_cachedPrefs, prefs)) {
        _syncPrefsScope(prefs);
        _lastSelectedEffort = trimmed;
      }
      if (trimmed.isEmpty) {
        await prefs.remove(lastEffortPrefKey);
      } else {
        await prefs.setString(lastEffortPrefKey, trimmed);
      }
    } catch (_) {}
  }

  static Future<void> clear() async {
    _lastSelectedModel = '';
    _lastSelectedExecutorId = '';
    _lastSelectedEffort = '';
    _recentModels = const [];
    try {
      final prefs = await SharedPreferences.getInstance();
      _cachedPrefs = prefs;
      await prefs.remove(lastModelPrefKey);
      await prefs.remove(lastExecutorPrefKey);
      await prefs.remove(lastEffortPrefKey);
      await prefs.remove(recentModelsPrefKey);
    } catch (_) {}
  }
}

/// 持久化 AI 工作台最近选择过的项目，方便项目选择器把当前与最近项目排在最前面。
class CodeRecentProjectStore {
  const CodeRecentProjectStore._();

  static const int maxRecentProjects = 8;
  static const String recentProjectsPrefKey =
      'hoxi.ai_workspace.recent_projects_v1';

  static SharedPreferences? _cachedPrefs;
  static List<String> _recentKeys = const [];

  static List<String> get recentKeys => List.unmodifiable(_recentKeys);

  static String projectKey(CodeProject project) {
    final dir = project.workDir.trim();
    return dir.isNotEmpty ? dir : 'id:${project.id}';
  }

  static void _syncPrefsScope(SharedPreferences prefs) {
    if (!identical(_cachedPrefs, prefs)) {
      _cachedPrefs = prefs;
      _recentKeys = _decodeList(prefs.getString(recentProjectsPrefKey));
    }
  }

  static List<String> _decodeList(String? raw) {
    if (raw == null || raw.trim().isEmpty) return const [];
    try {
      final decoded = jsonDecode(raw);
      if (decoded is! List) return const [];
      final out = <String>[];
      final seen = <String>{};
      for (final item in decoded) {
        final key = item.toString().trim();
        if (key.isEmpty || !seen.add(key)) continue;
        out.add(key);
        if (out.length >= maxRecentProjects) break;
      }
      return out;
    } catch (_) {
      return const [];
    }
  }

  static Future<void> load() async {
    try {
      final prefs = await SharedPreferences.getInstance();
      _syncPrefsScope(prefs);
      _recentKeys = _decodeList(prefs.getString(recentProjectsPrefKey));
    } catch (_) {}
  }

  static List<String> _prependKey(List<String> base, String key) => <String>[
    key,
    for (final existing in base)
      if (existing != key) existing,
  ].take(maxRecentProjects).toList();

  static Future<void> record(CodeProject project) async {
    final key = projectKey(project);
    if (key.isEmpty) return;
    _recentKeys = _prependKey(_recentKeys, key);
    try {
      final prefs = await SharedPreferences.getInstance();
      if (!identical(_cachedPrefs, prefs)) {
        final persisted = _decodeList(prefs.getString(recentProjectsPrefKey));
        _cachedPrefs = prefs;
        var merged = persisted;
        for (final k in _recentKeys.reversed) {
          merged = _prependKey(merged, k);
        }
        _recentKeys = merged;
      }
      await prefs.setString(recentProjectsPrefKey, jsonEncode(_recentKeys));
    } catch (_) {}
  }

  static Future<void> clear() async {
    _recentKeys = const [];
    try {
      final prefs = await SharedPreferences.getInstance();
      _cachedPrefs = prefs;
      await prefs.remove(recentProjectsPrefKey);
    } catch (_) {}
  }

  static bool isRecent(CodeProject project) =>
      _recentKeys.contains(projectKey(project));

  /// 按「当前选中项目 → 最近使用项目 → 其余项目（保持原序）」排序。
  static List<CodeProject> orderProjects(
    List<CodeProject> projects, {
    int? selectedProjectId,
  }) {
    if (projects.length <= 1) return projects;
    final out = <CodeProject>[];
    final seenIds = <int>{};
    if (selectedProjectId != null) {
      for (final project in projects) {
        if (project.id == selectedProjectId && seenIds.add(project.id)) {
          out.add(project);
          break;
        }
      }
    }
    if (_recentKeys.isNotEmpty) {
      final byKey = <String, CodeProject>{
        for (final project in projects) projectKey(project): project,
      };
      for (final key in _recentKeys) {
        final match = byKey[key];
        if (match != null && seenIds.add(match.id)) {
          out.add(match);
        }
      }
    }
    for (final project in projects) {
      if (seenIds.add(project.id)) {
        out.add(project);
      }
    }
    return out;
  }
}
