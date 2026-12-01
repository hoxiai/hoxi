import '../models/code_git_review.dart';
import 'hoxi_diff_line_counts.dart';

export 'hoxi_diff_line_counts.dart'
    show HoxiTurnFileChange, countNetTextDiffLines, parseApplyPatchChanges;

/// 从会话消息轮次中提取编辑过的文件集合与单轮净变更统计（对齐 PC 端 `tool-card-state.ts` 与服务端 `session_diff.go`）
class HoxiSessionDiffScope {
  final Set<String> touchedFiles;
  final bool hasSubagentCalls;
  final bool turnsLoaded;
  final Set<String> subagentSessionIds;
  final List<HoxiTurnFileChange> fileChanges;
  final Set<String>? _fallbackTouchedFiles;

  const HoxiSessionDiffScope({
    required this.touchedFiles,
    this.hasSubagentCalls = false,
    this.turnsLoaded = true,
    this.subagentSessionIds = const {},
    this.fileChanges = const [],
    Set<String>? fallbackTouchedFiles,
  }) : _fallbackTouchedFiles = fallbackTouchedFiles;

  static final RegExp _applyPatchHeaderRe = RegExp(
    r'^\*\*\*\s+(?:(?:Update|Add|Delete)\s+File|Move to):\s*(.+)$',
    multiLine: true,
  );
  static final RegExp _taskOutputSessionIdRe =
      RegExp(r'session_id:\s*([a-zA-Z0-9_-]+)');
  static final RegExp _systemTempPathRe = RegExp(
    r'^(?:\/(?:private\/)?tmp(?:\/|$)|\/(?:private\/)?var\/folders\/[^\/]+\/[^\/]+\/T(?:\/|$)|[a-z]:[\\\/](?:users[\\\/][^\\\/]+[\\\/]appdata[\\\/]local[\\\/]temp|windows[\\\/]temp)(?:[\\\/]|$))',
    caseSensitive: false,
  );
  static const Set<String> _editingTools = <String>{
    'edit', 'write', 'patch', 'multiedit', 'apply_patch',
    'str_replace_based_edit_tool', 'create_file', 'write_to_file',
    'replace_file_content', 'multi_replace_file_content',
    'file_edit', 'notebookedit',
  };
  static const List<String> _inputPathKeys = <String>[
    'filePath', 'file_path', 'Path', 'AbsolutePath', 'path', 'file',
    'TargetFile', 'target_file', 'targetFile', 'filename', 'notebook_path',
  ];

  static bool isRunnerSessionId(String sessionId, {String runtime = ''}) {
    final id = sessionId.trim();
    if (id.startsWith('ses_nat_') || id.startsWith('ses_cdx_') ||
        id.startsWith('ses_hoxi_') || id.startsWith('ses_agy_') ||
        id.startsWith('ses_gem_') || id.startsWith('ses_cld_') ||
        id.startsWith('ses_cbd_') || id.startsWith('ses_qdr_')) {
      return true;
    }
    final rt = runtime.trim().toLowerCase();
    return rt == 'native' || rt == 'codex' || rt == 'antigravity' ||
        rt == 'gemini-cli' || rt == 'claude-code' ||
        rt == 'codebuddy' || rt == 'qoder';
  }

  static String resolveSandboxMode(Map<String, dynamic> map, String workDir) {
    final raw = (map['sandboxMode'] ?? '').toString().trim();
    if (raw.isNotEmpty) return raw;
    final norm = workDir.replaceAll(r'\', '/');
    return norm.contains('/.hoxi/worktrees/') || norm.contains('/.worktree')
        ? 'worktree'
        : 'local';
  }

  static bool isEditingToolName(String tool) {
    final t = tool.trim().toLowerCase();
    if (t.isEmpty || t == 'todowrite' || t == 'todoread' ||
        t == 'glob' || t == 'grep' || t == 'read' || t.endsWith('_read')) {
      return false;
    }
    return _editingTools.contains(t) || t.contains('edit') ||
        t.contains('write') || t.contains('patch') || t.contains('replace');
  }

  static bool isSubagentToolName(String tool) {
    final t = tool.trim().toLowerCase();
    return t == 'task' || t == 'agent' || t.contains('subagent');
  }

  static String extractSubagentSessionId(Map<dynamic, dynamic> state) {
    final meta = state['metadata'];
    if (meta is Map) {
      final direct =
          (meta['sessionId'] ?? meta['sessionID'] ?? '').toString().trim();
      if (direct.isNotEmpty) return direct;
    }
    final input = state['input'];
    if (input is Map) {
      final taskId = (input['task_id'] ?? '').toString().trim();
      if (taskId.isNotEmpty) return taskId;
    }
    final output = state['output'];
    if (output is String && output.isNotEmpty) {
      final m = _taskOutputSessionIdRe.firstMatch(output);
      if (m != null) return m.group(1)!.trim();
    }
    return '';
  }

  static bool _isUnderDir(String file, String dir) {
    var f = file.trim().replaceAll(r'\', '/');
    var base = dir.trim().replaceAll(r'\', '/').replaceAll(RegExp(r'/+$'), '');
    if (f.isEmpty || base.isEmpty) return false;
    if (RegExp(r'^[A-Za-z]:').hasMatch(f) &&
        RegExp(r'^[A-Za-z]:').hasMatch(base)) {
      f = f.toLowerCase();
      base = base.toLowerCase();
    }
    return f == base || f.startsWith('$base/');
  }

  static bool isScratchFile(
    String rawPath, {
    required String projectDir,
    required String worktreeDir,
  }) {
    final trimmed = rawPath.trim();
    if (trimmed.isEmpty || !_systemTempPathRe.hasMatch(trimmed)) return false;
    for (final root in <String>[worktreeDir, projectDir]) {
      if (root.trim().isNotEmpty && _isUnderDir(trimmed, root)) return false;
    }
    return true;
  }

  static String normalizeSessionRelPath(
    String raw, {
    required String projectDir,
    required String worktreeDir,
  }) {
    var trimmed = raw.trim().replaceAll(r'\', '/');
    if (trimmed.isEmpty) return '';
    for (final root in <String>[worktreeDir, projectDir]) {
      final r =
          root.trim().replaceAll(r'\', '/').replaceAll(RegExp(r'/+$'), '');
      if (r.isNotEmpty && (trimmed == r || trimmed.startsWith('$r/'))) {
        trimmed = trimmed.substring(r.length).replaceFirst(RegExp(r'^/+'), '');
        break;
      }
    }
    return trimmed
        .replaceFirst(RegExp(r'^\./+'), '')
        .replaceFirst(RegExp(r'^\.hoxi/worktrees/[^/]+/+'), '');
  }

  static bool pathsMatch(
    String candidate,
    String target, {
    required String projectDir,
    required String worktreeDir,
  }) {
    final normA = normalizeSessionRelPath(
      candidate, projectDir: projectDir, worktreeDir: worktreeDir,
    );
    final normB = normalizeSessionRelPath(
      target, projectDir: projectDir, worktreeDir: worktreeDir,
    );
    if (normA.isEmpty || normB.isEmpty) return false;
    return normA == normB ||
        normA.endsWith('/$normB') ||
        normB.endsWith('/$normA');
  }

  static bool _setMatchesPath(
    Set<String> set,
    String candidate, {
    required String projectDir,
    required String worktreeDir,
  }) {
    final norm = normalizeSessionRelPath(
      candidate, projectDir: projectDir, worktreeDir: worktreeDir,
    );
    if (norm.isEmpty) return false;
    if (set.contains(norm)) return true;
    for (final edited in set) {
      if (norm.endsWith('/$edited') || edited.endsWith('/$norm')) return true;
    }
    return false;
  }

  bool matchesFile(
    String candidate, {
    required String projectDir,
    required String worktreeDir,
  }) => _setMatchesPath(
    touchedFiles, candidate, projectDir: projectDir, worktreeDir: worktreeDir,
  );

  factory HoxiSessionDiffScope.fromTurns(
    List<dynamic> turns, {
    required String projectDir,
    required String worktreeDir,
    Map<String, List<dynamic>>? childTurnsById,
  }) {
    final touched = <String>{};
    final fallbackTouched = <String>{};
    final subagentIds = <String>{};
    final byFile = <String, HoxiTurnFileChange>{};
    final visitedChildren = <String>{};
    var hasSubagent = false;

    String normNonScratch(Object? raw) {
      if (raw is! String) return '';
      final trimmed = raw.trim();
      if (trimmed.isEmpty ||
          isScratchFile(trimmed, projectDir: projectDir, worktreeDir: worktreeDir)) {
        return '';
      }
      return normalizeSessionRelPath(
        trimmed, projectDir: projectDir, worktreeDir: worktreeDir,
      );
    }

    void addTo(Set<String> target, Object? raw) {
      final norm = normNonScratch(raw);
      if (norm.isNotEmpty) target.add(norm);
    }

    void addPatchPaths(Set<String> target, String patchText) {
      for (final m in _applyPatchHeaderRe.allMatches(patchText)) {
        addTo(target, m.group(1));
      }
      final lines = patchText.replaceAll('\r\n', '\n').split('\n');
      for (var i = 0; i < lines.length; i++) {
        if (lines[i].startsWith('--- ') &&
            i + 1 < lines.length &&
            lines[i + 1].startsWith('+++ ')) {
          final oldP = cleanUnifiedDiffPath(lines[i].substring(4));
          final newP = cleanUnifiedDiffPath(lines[i + 1].substring(4));
          if (oldP.isNotEmpty && oldP != '/dev/null') addTo(target, oldP);
          if (newP.isNotEmpty && newP != '/dev/null') addTo(target, newP);
          i++;
        }
      }
    }

    void recordChange(HoxiTurnFileChange raw) {
      final norm = normNonScratch(raw.path);
      if (norm.isEmpty || !raw.hasChange) return;
      touched.add(norm);
      final normMovedFrom = normNonScratch(raw.movedFrom);
      final movedFrom =
          normMovedFrom.isNotEmpty && normMovedFrom != norm ? normMovedFrom : null;
      final candidate = HoxiTurnFileChange(
        path: norm,
        worktreeStatus: raw.worktreeStatus,
        additions: raw.additions,
        deletions: raw.deletions,
        before: raw.before,
        after: raw.after,
        fullSnapshot: raw.fullSnapshot,
        movedFrom: movedFrom,
      );
      final prev = byFile[norm];
      if (prev == null) {
        byFile[norm] = candidate;
        return;
      }
      final mergedMovedFrom = candidate.movedFrom ?? prev.movedFrom;
      final status = prev.worktreeStatus == 'A' && candidate.worktreeStatus != 'D'
          ? 'A'
          : (prev.worktreeStatus == 'R' && candidate.worktreeStatus == 'M'
              ? 'R'
              : candidate.worktreeStatus);
      final contiguous = prev.fullSnapshot &&
          candidate.fullSnapshot &&
          prev.before != null &&
          prev.after != null &&
          candidate.before != null &&
          candidate.after != null &&
          prev.after == candidate.before;
      if (contiguous) {
        if (prev.before == candidate.after && mergedMovedFrom == null) {
          byFile.remove(norm);
          fallbackTouched.remove(norm);
          return;
        }
        final net = countNetTextDiffLines(prev.before!, candidate.after!);
        if (net != null) {
          byFile[norm] = HoxiTurnFileChange(
            path: norm,
            worktreeStatus: status,
            additions: net.additions,
            deletions: net.deletions,
            before: prev.before,
            after: candidate.after,
            fullSnapshot: true,
            movedFrom: mergedMovedFrom,
          );
          return;
        }
      }
      byFile[norm] = HoxiTurnFileChange(
        path: norm,
        worktreeStatus: status,
        additions: prev.additions + candidate.additions,
        deletions: prev.deletions + candidate.deletions,
        before: prev.before ?? candidate.before,
        after: candidate.after ?? prev.after,
        fullSnapshot: false,
        movedFrom: mergedMovedFrom,
      );
    }

    String? firstStr(Map<dynamic, dynamic>? m, List<String> keys) {
      if (m == null) return null;
      for (final k in keys) {
        final v = m[k];
        if (v is String) return v;
      }
      return null;
    }

    /// Returns true if the tool call carried its own diff payload (even when 0 lines changed).
    bool recordToolChanges(String toolName, Map<dynamic, dynamic> state) {
      final input = state['input'] is Map ? state['input'] as Map : null;
      final meta = state['metadata'] is Map ? state['metadata'] as Map : null;

      final filesMeta = meta?['files'];
      if (filesMeta is List && filesMeta.isNotEmpty) {
        var inspectedAny = false;
        for (final item in filesMeta) {
          if (item is! Map) continue;
          final rel = (item['relativePath'] ?? '').toString().trim();
          final abs = (item['filePath'] ?? '').toString().trim();
          final movePath = (item['movePath'] ?? '').toString().trim();
          final rawPath = (rel.isNotEmpty && !rel.startsWith('..'))
              ? rel
              : (movePath.isNotEmpty
                  ? movePath
                  : (abs.isNotEmpty
                      ? abs
                      : (item['file'] ?? item['path'] ?? '').toString().trim()));
          if (rawPath.isEmpty) continue;
          final before = item['before'] is String ? item['before'] as String : null;
          final after = item['after'] is String ? item['after'] as String : null;
          final diff = item['diff'] is String ? item['diff'] as String : null;
          final type = (item['type'] ?? '').toString().toLowerCase();
          final isMove = type == 'move' || movePath.isNotEmpty;
          final rawAdds = item['additions'];
          final rawDels = item['deletions'];
          final hasPayload = type.isNotEmpty || isMove || diff != null ||
              before != null || after != null || rawAdds is num || rawDels is num;
          if (!hasPayload) {
            addTo(fallbackTouched, rawPath);
            inspectedAny = true;
            continue;
          }
          inspectedAny = true;
          final counts = countToolDiffLines(patch: diff, before: before, after: after);
          recordChange(HoxiTurnFileChange(
            path: rawPath,
            worktreeStatus: type == 'add'
                ? 'A'
                : (type == 'delete' ? 'D' : (isMove ? 'R' : 'M')),
            additions: rawAdds is num ? rawAdds.toInt() : counts.additions,
            deletions: rawDels is num ? rawDels.toInt() : counts.deletions,
            before: before,
            after: after,
            fullSnapshot: before != null && after != null,
            movedFrom: isMove && abs.isNotEmpty ? abs : null,
          ));
        }
        if (inspectedAny) return true;
      }

      if (input != null) {
        final rawPatch = firstStr(input, const ['patchText', 'patch', 'diff']);
        if (rawPatch != null &&
            rawPatch.isNotEmpty &&
            (input['patchText'] is String ||
                toolName.toLowerCase() == 'apply_patch')) {
          final parsed = parseApplyPatchChanges(rawPatch);
          for (final c in parsed) {
            recordChange(c);
          }
          if (parsed.isNotEmpty) return true;
        }
      }

      final rawFilediff = meta?['filediff'];
      final filediff = rawFilediff is Map ? rawFilediff : null;
      var primary = firstStr(filediff, const ['file', 'path', 'filePath']) ?? '';
      if (primary.isEmpty && input != null) {
        primary = firstStr(input, _inputPathKeys) ?? '';
      }
      if (primary.isEmpty && meta != null) {
        primary = firstStr(meta, const ['filePath', 'filepath']) ?? '';
      }
      if (primary.trim().isEmpty) return false;

      final patch = firstStr(meta, const ['diff', 'patch']) ??
          firstStr(input, const ['patch', 'diff']);
      String? chunksBefore, chunksAfter;
      final rawRepChunks = input?['ReplacementChunks'];
      final rawEditChunks = input?['edits'];
      final rawChunks = rawRepChunks is List && rawRepChunks.isNotEmpty
          ? rawRepChunks
          : (rawEditChunks is List && rawEditChunks.isNotEmpty
              ? rawEditChunks
              : null);
      if (rawChunks != null) {
        final bParts = <String>[], aParts = <String>[];
        for (final ch in rawChunks.whereType<Map>()) {
          final tb = firstStr(ch, const ['TargetContent', 'targetContent', 'oldString', 'old_string']);
          final ta = firstStr(ch, const ['ReplacementContent', 'replacementContent', 'newString', 'new_string']);
          if (tb != null) bParts.add(tb);
          if (ta != null) aParts.add(ta);
        }
        if (bParts.isNotEmpty || aParts.isNotEmpty) {
          chunksBefore = bParts.join('\n');
          chunksAfter = aParts.join('\n');
        }
      }

      final rawMetaBefore = filediff?['before'];
      final rawMetaAfter = filediff?['after'];
      final metaBefore = rawMetaBefore is String ? rawMetaBefore : null;
      final metaAfter = rawMetaAfter is String ? rawMetaAfter : null;
      final before = metaBefore ??
          firstStr(input, const ['oldString', 'old_string', 'TargetContent', 'targetContent', 'Target']) ??
          chunksBefore;
      final after = metaAfter ??
          firstStr(input, const [
            'newString', 'new_string', 'ReplacementContent', 'replacementContent',
            'Replacement', 'Content', 'content', 'file_text', 'CodeContent', 'codeContent',
          ]) ??
          chunksAfter;
      final rawAdds = filediff?['additions'];
      final rawDels = filediff?['deletions'];
      final hasOwnPayload = patch != null || before != null || after != null ||
          rawAdds is num || rawDels is num;
      if (!hasOwnPayload) return false;

      final counts = countToolDiffLines(patch: patch, before: before, after: after);
      final isNew = toolName.toLowerCase().contains('write') &&
          (before == null || before.isEmpty) && after != null && after.isNotEmpty;
      recordChange(HoxiTurnFileChange(
        path: primary,
        worktreeStatus: isNew ? 'A' : 'M',
        additions: rawAdds is num ? rawAdds.toInt() : counts.additions,
        deletions: rawDels is num ? rawDels.toInt() : counts.deletions,
        before: before,
        after: after,
        fullSnapshot: metaBefore != null && metaAfter != null,
      ));
      return true;
    }

    void scanTurns(List<dynamic> list) {
      for (final rawTurn in list.whereType<Map>()) {
        final parts = rawTurn['parts'];
        if (parts is! List) continue;
        for (final rawPart in parts.whereType<Map>()) {
          final pType = (rawPart['type'] ?? '').toString().trim();
          if (pType != 'tool') continue;
          final toolName = (rawPart['tool'] ?? '').toString().trim();
          final state = rawPart['state'];
          if (isSubagentToolName(toolName)) {
            hasSubagent = true;
            if (state is Map) {
              final childId = extractSubagentSessionId(state);
              if (childId.isNotEmpty) {
                subagentIds.add(childId);
                final childTurns = childTurnsById?[childId];
                if (childTurns != null && visitedChildren.add(childId)) {
                  scanTurns(childTurns);
                }
              }
            }
            continue;
          }
          if (state is! Map) continue;
          final status =
              (state['status'] ?? 'completed').toString().trim().toLowerCase();
          if (status != 'completed' || !isEditingToolName(toolName)) continue;

          final partPaths = <String>{};
          final input = state['input'];
          if (input is Map) {
            for (final key in _inputPathKeys) {
              addTo(partPaths, input[key]);
            }
            for (final key in const ['patchText', 'patch', 'diff']) {
              final patchText = input[key];
              if (patchText is String && patchText.isNotEmpty) {
                addPatchPaths(partPaths, patchText);
              }
            }
          }
          final meta = state['metadata'];
          if (meta is Map) {
            addTo(partPaths, meta['filePath']);
            addTo(partPaths, meta['filepath']);
            final filediff = meta['filediff'];
            if (filediff is Map) {
              addTo(partPaths, filediff['file']);
              addTo(partPaths, filediff['path']);
              addTo(partPaths, filediff['filePath']);
            }
            final files = meta['files'];
            if (files is List) {
              for (final item in files) {
                if (item is String) {
                  addTo(partPaths, item);
                } else if (item is Map) {
                  final rel = (item['relativePath'] ?? '').toString().trim();
                  final abs = (item['filePath'] ?? '').toString().trim();
                  if (rel.isNotEmpty && !rel.startsWith('..')) {
                    addTo(partPaths, rel);
                  } else if (abs.isNotEmpty) {
                    addTo(partPaths, abs);
                  } else {
                    addTo(partPaths, item['file']);
                    addTo(partPaths, item['path']);
                  }
                  final movePath = (item['movePath'] ?? '').toString().trim();
                  if (movePath.isNotEmpty) {
                    addTo(partPaths, abs);
                    addTo(partPaths, movePath);
                  }
                }
              }
            }
          }
          if (partPaths.isEmpty) {
            final title = (state['title'] ?? '').toString().trim();
            if (title.isNotEmpty &&
                title.toLowerCase() != toolName.toLowerCase() &&
                !title.contains(' ')) {
              addTo(partPaths, title);
            }
          }
          touched.addAll(partPaths);
          final handledByPayload = recordToolChanges(toolName, state);
          if (!handledByPayload) {
            fallbackTouched.addAll(partPaths);
          }
        }
      }
    }

    scanTurns(turns);

    return HoxiSessionDiffScope(
      touchedFiles: touched,
      hasSubagentCalls: hasSubagent,
      turnsLoaded: true,
      subagentSessionIds: subagentIds,
      fileChanges: List<HoxiTurnFileChange>.unmodifiable(byFile.values),
      fallbackTouchedFiles: fallbackTouched,
    );
  }

  factory HoxiSessionDiffScope.fromLatestTurn(
    List<dynamic> turns, {
    required String projectDir,
    required String worktreeDir,
    Map<String, List<dynamic>>? childTurnsById,
  }) {
    var lastUserIdx = -1;
    for (var i = turns.length - 1; i >= 0; i--) {
      final raw = turns[i];
      if (raw is! Map) continue;
      final info = raw['info'] is Map ? raw['info'] as Map : raw;
      final role = (info['role'] ?? '').toString().trim().toLowerCase();
      if (role == 'user' && info['continueTask'] != true) {
        lastUserIdx = i;
        break;
      }
    }
    final cycleTurns =
        lastUserIdx >= 0 ? turns.sublist(lastUserIdx + 1) : turns;
    return HoxiSessionDiffScope.fromTurns(
      cycleTurns,
      projectDir: projectDir,
      worktreeDir: worktreeDir,
      childTurnsById: childTurnsById,
    );
  }

  List<CodeGitFile> filterTurnFiles(
    List<CodeGitFile> files, {
    required String projectDir,
    required String worktreeDir,
  }) {
    final fallbackSet = _fallbackTouchedFiles ?? touchedFiles;
    if (fileChanges.isEmpty && fallbackSet.isEmpty) return const [];

    final out = <CodeGitFile>[];
    final covered = <String>{};

    for (final change in fileChanges) {
      CodeGitFile? match;
      for (final f in files) {
        if (pathsMatch(
          f.path, change.path, projectDir: projectDir, worktreeDir: worktreeDir,
        )) {
          match = f;
          break;
        }
      }
      covered.add(change.path);
      if (match != null) {
        final normMatch = normalizeSessionRelPath(
          match.path, projectDir: projectDir, worktreeDir: worktreeDir,
        );
        if (normMatch.isNotEmpty) covered.add(normMatch);
        out.add(CodeGitFile(
          path: match.path,
          oldPath: match.oldPath.isNotEmpty ? match.oldPath : (change.movedFrom ?? ''),
          workspacePath: match.workspacePath,
          indexStatus: match.indexStatus,
          worktreeStatus: match.worktreeStatus,
          staged: match.staged,
          changed: match.changed,
          untracked: match.untracked,
          additions: change.additions,
          deletions: change.deletions,
        ));
      } else {
        out.add(CodeGitFile(
          path: change.path,
          oldPath: change.movedFrom ?? '',
          workspacePath: change.path,
          indexStatus: ' ',
          worktreeStatus: change.worktreeStatus,
          staged: false,
          changed: true,
          untracked: change.worktreeStatus == 'A',
          additions: change.additions,
          deletions: change.deletions,
        ));
      }
    }

    for (final f in files) {
      final norm = normalizeSessionRelPath(
        f.path, projectDir: projectDir, worktreeDir: worktreeDir,
      );
      if (norm.isEmpty || covered.contains(norm)) continue;
      if (_setMatchesPath(
        fallbackSet, f.path, projectDir: projectDir, worktreeDir: worktreeDir,
      )) {
        out.add(f);
      }
    }
    return out;
  }
}
