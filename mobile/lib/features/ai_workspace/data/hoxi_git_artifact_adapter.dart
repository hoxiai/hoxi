import 'dart:convert';

import 'package:dio/dio.dart';

import '../../../core/network/api_client.dart';
import '../models/code_delivery_job.dart';
import '../models/code_execution_run_detail.dart';
import '../models/code_git_review.dart';
import '../models/code_memory_entry.dart';
import '../models/code_quality_check.dart';
import '../models/code_sandbox_merge.dart';
import '../models/code_session_flow.dart';
import '../models/code_workspace_file.dart';
import 'hoxi_request_ledger_helper.dart';
import 'hoxi_turn_diff_scope.dart';

export 'hoxi_turn_diff_scope.dart';

class HoxiSessionTarget {
  final String hoxiId, directory, projectDir, branch, sandboxMode, runtime;

  const HoxiSessionTarget({
    required this.hoxiId,
    required this.directory,
    required this.projectDir,
    required this.branch,
    this.sandboxMode = 'local',
    this.runtime = 'native',
  });

  bool get isIsolatedWorktree =>
      sandboxMode == 'worktree' ||
      directory.replaceAll(r'\', '/').contains('/.hoxi/worktrees/');

  bool get isRunnerSession =>
      HoxiSessionDiffScope.isRunnerSessionId(hoxiId, runtime: runtime);
}

class HoxiRawSessionDiffs {
  final List<dynamic> diffs;
  final bool fromSessionEndpoint;

  const HoxiRawSessionDiffs({
    required this.diffs,
    required this.fromSessionEndpoint,
  });
}

/// Hoxi 节点的工作树 Git、文件浏览、合并交付与质量记忆适配器
class HoxiGitArtifactAdapter {
  final ApiClient _apiClient;

  const HoxiGitArtifactAdapter(this._apiClient);

  Future<HoxiSessionDiffScope> resolveLatestTurnScope(
    List<dynamic> turns, {
    required String projectDir,
    required String worktreeDir,
  }) async {
    final initial = HoxiSessionDiffScope.fromLatestTurn(
      turns,
      projectDir: projectDir,
      worktreeDir: worktreeDir,
    );
    if (initial.subagentSessionIds.isEmpty) return initial;
    final ids = initial.subagentSessionIds.take(6).toList();
    final fetched = await Future.wait<List<dynamic>?>(
      ids.map((childId) async {
        try {
          final res = await _apiClient.get<dynamic>(
            '/api/hoxi/sessions/${Uri.encodeComponent(childId)}/message',
            queryParameters: {'directory': worktreeDir, 'limit': 200},
          );
          return res.data is List ? res.data as List<dynamic> : null;
        } catch (_) {
          return null;
        }
      }),
    );
    final childTurns = <String, List<dynamic>>{};
    for (var i = 0; i < ids.length; i++) {
      final list = fetched[i];
      if (list != null && list.isNotEmpty) {
        childTurns[ids[i]] = list;
      }
    }
    if (childTurns.isEmpty) return initial;
    return HoxiSessionDiffScope.fromLatestTurn(
      turns,
      projectDir: projectDir,
      worktreeDir: worktreeDir,
      childTurnsById: childTurns,
    );
  }

  Future<HoxiRawSessionDiffs> fetchRawSessionDiffs(
    HoxiSessionTarget ref,
  ) async {
    if (ref.hoxiId.isNotEmpty) {
      try {
        final res = await _apiClient.get<dynamic>(
          '/api/hoxi/sessions/${Uri.encodeComponent(ref.hoxiId)}/diff',
          queryParameters: {'directory': ref.directory},
        );
        if (res.data is List) {
          final list = res.data as List;
          if (list.isNotEmpty || !ref.isIsolatedWorktree) {
            return HoxiRawSessionDiffs(
              diffs: list,
              fromSessionEndpoint: true,
            );
          }
        }
      } catch (_) {
        // 兼容旧版节点或未实现 /sessions/{id}/diff 的环境，回退到 worktree/diff
      }
    }
    final res = await _apiClient.get<dynamic>(
      '/api/hoxi/worktree/diff',
      queryParameters: {'sessionID': ref.hoxiId, 'directory': ref.directory},
    );
    return HoxiRawSessionDiffs(
      diffs: res.data is List ? (res.data as List) : const [],
      fromSessionEndpoint: false,
    );
  }

  CodeGitStatus buildGitStatus(
    HoxiSessionTarget ref,
    HoxiRawSessionDiffs raw, {
    HoxiSessionDiffScope? scope,
  }) {
    final shouldFilterByTurns = !ref.isIsolatedWorktree &&
        scope != null &&
        scope.turnsLoaded &&
        (!raw.fromSessionEndpoint ||
            !ref.isRunnerSession ||
            !scope.hasSubagentCalls);
    final files = <Map<String, dynamic>>[];
    var totalAdditions = 0;
    var totalDeletions = 0;
    for (final d in raw.diffs.whereType<Map>()) {
      final map = d.cast<String, dynamic>();
      final file = (map['file'] ?? map['path'] ?? '').toString();
      if (file.isEmpty) continue;
      if (shouldFilterByTurns &&
          !scope.matchesFile(
            file,
            projectDir: ref.projectDir,
            worktreeDir: ref.directory,
          )) {
        continue;
      }
      final additions = (map['additions'] as num?)?.toInt() ?? 0;
      final deletions = (map['deletions'] as num?)?.toInt() ?? 0;
      final rawStatus = (map['status'] ?? '').toString().toLowerCase();
      final worktreeStatus = rawStatus == 'added'
          ? 'A'
          : (rawStatus == 'deleted' ? 'D' : 'M');
      totalAdditions += additions;
      totalDeletions += deletions;
      files.add({
        'path': file,
        'oldPath': '',
        'workspacePath': file,
        'indexStatus': ' ',
        'worktreeStatus': worktreeStatus,
        'staged': false,
        'changed': true,
        'untracked': rawStatus == 'added',
        'additions': additions,
        'deletions': deletions,
      });
    }
    return CodeGitStatus.fromJson({
      'available': true,
      'reason': '',
      'files': files.length,
      'staged': 0,
      'changed': files.length,
      'untracked': 0,
      'additions': totalAdditions,
      'deletions': totalDeletions,
      'stagedAdditions': 0,
      'stagedDeletions': 0,
      'repositories': [
        {
          'id': 'primary',
          'name': _basename(ref.projectDir),
          'branch': ref.branch.isEmpty ? 'HEAD' : ref.branch,
          'files': files,
          'stagedCount': 0,
          'changedCount': files.length,
          'untrackedCount': 0,
          'additions': totalAdditions,
          'deletions': totalDeletions,
          'stagedAdditions': 0,
          'stagedDeletions': 0,
          'truncated': false,
          'isolated': ref.isIsolatedWorktree,
          'savedCommits': 0,
          'headCommit': '',
        },
      ],
    });
  }

  Future<CodeGitStatus> getGitStatus(
    HoxiSessionTarget ref, {
    HoxiSessionDiffScope? scope,
  }) async {
    final raw = await fetchRawSessionDiffs(ref);
    return buildGitStatus(ref, raw, scope: scope);
  }

  Future<CodeGitDiff> getGitDiff({
    required HoxiSessionTarget ref,
    required String path,
  }) async {
    if (ref.hoxiId.isNotEmpty) {
      try {
        final sessionRes = await _apiClient.get<dynamic>(
          '/api/hoxi/sessions/${Uri.encodeComponent(ref.hoxiId)}/diff',
          queryParameters: {'directory': ref.directory},
        );
        if (sessionRes.data is List) {
          final matched = _findMatchingDiffEntry(
            sessionRes.data as List,
            path,
            projectDir: ref.projectDir,
            worktreeDir: ref.directory,
          );
          if (matched != null) {
            final patch =
                (matched['patch'] ?? matched['diff'] ?? '').toString();
            final after = (matched['after'] ?? '').toString();
            if (patch.isNotEmpty || after.isNotEmpty) {
              return _buildCodeGitDiff(path, matched);
            }
          }
        }
      } catch (_) {}
    }
    final res = await _apiClient.get<dynamic>(
      '/api/hoxi/worktree/diff',
      queryParameters: {
        'sessionID': ref.hoxiId,
        'directory': ref.directory,
        'file': path,
      },
    );
    if (res.data is Map) {
      final map = (res.data as Map).cast<String, dynamic>();
      final file = (map['file'] ?? map['path'] ?? '').toString();
      final patch = (map['patch'] ?? map['diff'] ?? '').toString();
      final after = (map['after'] ?? '').toString();
      if (file.isNotEmpty || patch.isNotEmpty || after.isNotEmpty) {
        return _buildCodeGitDiff(path, map);
      }
    }
    final diffs = res.data is List ? (res.data as List) : const [];
    final matched = _findMatchingDiffEntry(
      diffs,
      path,
      projectDir: ref.projectDir,
      worktreeDir: ref.directory,
    );
    if (matched != null) {
      return _buildCodeGitDiff(path, matched);
    }
    return CodeGitDiff.fromJson({'path': path, 'content': ''});
  }

  static Map<String, dynamic>? _findMatchingDiffEntry(
    List<dynamic> diffs,
    String path, {
    required String projectDir,
    required String worktreeDir,
  }) {
    for (final d in diffs.whereType<Map>()) {
      final map = d.cast<String, dynamic>();
      final file = (map['file'] ?? map['path'] ?? '').toString();
      if (file == path) return map;
    }
    for (final d in diffs.whereType<Map>()) {
      final map = d.cast<String, dynamic>();
      final file = (map['file'] ?? map['path'] ?? '').toString();
      if (HoxiSessionDiffScope.pathsMatch(
        file,
        path,
        projectDir: projectDir,
        worktreeDir: worktreeDir,
      )) {
        return map;
      }
    }
    return null;
  }

  static CodeGitDiff _buildCodeGitDiff(
    String path,
    Map<String, dynamic> map,
  ) {
    final after = (map['after'] ?? '').toString();
    final patch = (map['patch'] ?? map['diff'] ?? '').toString();
    final rawStatus = (map['status'] ?? '').toString().toLowerCase();
    final kind = rawStatus == 'added' || rawStatus == 'deleted'
        ? rawStatus
        : 'modified';
    return CodeGitDiff.fromJson({
      'repositoryId': 'primary',
      'path': path,
      'kind': kind,
      'content': patch.isNotEmpty
          ? patch
          : '--- a/$path\n+++ b/$path\n$after',
      'truncated': map['large'] == true,
    });
  }

  Future<CodeGitSaveResult> saveGitChanges(
    HoxiSessionTarget ref,
    String message, {
    String? clientRequestId,
  }) {
    return HoxiRequestLedgerHelper.commitWorktreeWithRecovery(
      _apiClient,
      ref: ref,
      message: message,
      clientRequestId: clientRequestId,
    );
  }

  Future<CodeStructureResult> getSessionStructure(
    HoxiSessionTarget ref, {
    String path = '',
  }) async {
    final res = await _apiClient.get<dynamic>(
      '/api/hoxi/file/list',
      queryParameters: {
        'path': path,
        'directory': ref.directory,
        if (ref.hoxiId.isNotEmpty) 'sessionID': ref.hoxiId,
      },
    );
    final list = res.data is List ? (res.data as List) : const [];
    final entries = <Map<String, dynamic>>[];
    for (final raw in list.whereType<Map>()) {
      final map = raw.cast<String, dynamic>();
      final name = (map['name'] ?? '').toString();
      final itemPath = (map['path'] ?? name).toString();
      final isDir = map['type'] == 'directory' || map['isDir'] == true;
      entries.add({
        'name': name.isNotEmpty ? name : _basename(itemPath),
        'path': itemPath,
        'isDir': isDir,
        'extension': isDir || !name.contains('.') ? '' : name.split('.').last,
      });
    }
    return CodeStructureResult.fromJson({
      'path': path,
      'truncated': false,
      'entries': entries,
    });
  }

  Future<CodeSessionFile> getSessionFile(HoxiSessionTarget ref, String path) async {
    final norm = HoxiSessionDiffScope.normalizeSessionRelPath(
      path, projectDir: ref.projectDir, worktreeDir: ref.directory,
    );
    final targetPath = norm.isNotEmpty ? norm : path;
    final res = await _apiClient.get<Map<String, dynamic>>(
      '/api/hoxi/file/content',
      queryParameters: {
        'path': targetPath,
        'directory': ref.directory,
        if (ref.hoxiId.isNotEmpty) 'sessionID': ref.hoxiId,
      },
    );
    return CodeSessionFile.fromHoxiContentJson(targetPath, res.data);
  }

  Future<({List<int> bytes, String filename})> downloadSessionFileBytes(
    HoxiSessionTarget ref,
    String path,
  ) async {
    final norm = HoxiSessionDiffScope.normalizeSessionRelPath(
      path, projectDir: ref.projectDir, worktreeDir: ref.directory,
    );
    final targetPath = norm.isNotEmpty ? norm : path;
    final res = await _apiClient.get<dynamic>(
      '/api/hoxi/file/content',
      queryParameters: {
        'path': targetPath, 'directory': ref.directory, 'raw': '1',
        if (ref.hoxiId.isNotEmpty) 'sessionID': ref.hoxiId,
      },
      options: Options(responseType: ResponseType.bytes),
    );
    final raw = res.data;
    final bytes = raw is List<int> ? raw : (raw is String ? utf8.encode(raw) : const <int>[]);
    return (bytes: bytes, filename: _basename(targetPath));
  }

  Future<CodeSessionFile> saveSessionFile(
    HoxiSessionTarget ref, {
    required CodeSessionFile file,
    required String content,
  }) async {
    final payload = {
      'path': file.path,
      'directory': ref.directory,
      'content': content,
      if (file.version.isNotEmpty) 'baseVersion': file.version,
    };
    Map<String, dynamic>? data;
    try {
      final res = await _apiClient.put<Map<String, dynamic>>(
        '/file/content',
        queryParameters: {'path': file.path, 'directory': ref.directory},
        data: payload,
      );
      data = res.data;
    } on DioException catch (e) {
      final code = e.response?.statusCode ?? 0;
      if (code != 404 && code != 405) rethrow;
      final res = await _apiClient.post<Map<String, dynamic>>(
        '/file/content',
        queryParameters: {'path': file.path, 'directory': ref.directory},
        data: payload,
      );
      data = res.data;
    }
    final nextVersion = (data?['version'] ?? '').toString().trim();
    return CodeSessionFile(
      path: (data?['path'] ?? file.path).toString(),
      content: content,
      extension: file.extension,
      size: (data?['size'] as num?)?.toInt() ?? utf8.encode(content).length,
      version: nextVersion.isNotEmpty
          ? nextVersion
          : 'hoxi-${DateTime.now().microsecondsSinceEpoch}',
    );
  }

  Future<Map<String, dynamic>> applyWorktree(HoxiSessionTarget ref, {
    String message = '',
    SandboxMergeReview? review,
  }) async {
    final res = await _apiClient.post<Map<String, dynamic>>(
      '/api/hoxi/worktree/apply',
      queryParameters: {'directory': ref.directory},
      data: {
        'sessionID': ref.hoxiId,
        'mode': 'merge',
        if (message.isNotEmpty) 'message': message,
        if (review != null) 'mergeReview': {
          'source': {'branch': review.source.branch, 'commit': review.source.commit},
          'target': {'branch': review.target.branch, 'commit': review.target.commit},
        },
      },
    );
    if (res.data?['ok'] != true) {
      throw const FormatException('Missing worktree merge acknowledgement');
    }
    return res.data!;
  }

  Future<CodeDeliveryJob> startDelivery(int sessionId, HoxiSessionTarget ref) async {
    final result = await applyWorktree(ref);
    final resultCommit = (result['commitHash'] ?? result['commit'] ?? '').toString();
    return CodeDeliveryJob.fromJson({
      'id': sessionId,
      'sessionId': sessionId,
      'status': 'completed',
      'stage': 'completed',
      'progress': 100,
      'resultCommit': resultCommit,
    });
  }

  Future<CodeSessionFlow> getSessionFlow() async =>
      CodeSessionFlow.fromJson(const {});

  Future<List<CodeQualityCheck>> getQualityChecks(HoxiSessionTarget ref) async {
    try {
      final res = await _apiClient.get<dynamic>(
        '/api/hoxi/quality-checks',
        queryParameters: {'sessionID': ref.hoxiId, 'directory': ref.directory},
      );
      final data = res.data;
      final list = data is Map
          ? (data['items'] as List<dynamic>? ?? const [])
          : (data is List ? data : const []);
      return list
          .whereType<Map>()
          .map(
            (item) => CodeQualityCheck.fromJson(item.cast<String, dynamic>()),
          )
          .toList();
    } catch (_) {
      return const [];
    }
  }

  Future<CodeQualityCheckResult> runQualityCheck(
    HoxiSessionTarget ref,
    String checkId, {
    Duration? receiveTimeout,
  }) async {
    final res = await _apiClient.post<Map<String, dynamic>>(
      '/api/hoxi/quality-checks/run',
      queryParameters: {'sessionID': ref.hoxiId, 'directory': ref.directory},
      data: {
        'sessionID': ref.hoxiId,
        'directory': ref.directory,
        'checkId': checkId,
      },
      options: receiveTimeout == null
          ? null
          : Options(receiveTimeout: receiveTimeout),
    );
    return CodeQualityCheckResult.fromJson(
      res.data ?? const <String, dynamic>{},
    );
  }

  Future<CodeMemoryExtractionStatus> getSessionMemoryStatus() async =>
      CodeMemoryExtractionStatus.fromJson(const {'status': 'idle'});

  Future<CodeMemoryExtractionStatus> extractSessionMemory(
    HoxiSessionTarget ref,
  ) async {
    try {
      final res = await _apiClient.post<Map<String, dynamic>>(
        '/api/hoxi/sessions/${ref.hoxiId}/memory/extract',
        queryParameters: {'directory': ref.directory},
        data: {'sessionID': ref.hoxiId, 'directory': ref.directory},
      );
      final statusData = res.data?['status'] is Map<String, dynamic>
          ? res.data!['status'] as Map<String, dynamic>
          : res.data ?? const <String, dynamic>{'status': 'completed'};
      return CodeMemoryExtractionStatus.fromJson(statusData);
    } catch (_) {
      return getSessionMemoryStatus();
    }
  }

  Future<List<CodeMemoryEntry>> getMemories() async => const [];

  Future<CodeExecutionRunDetail> getExecutionRun(int runId) async =>
      CodeExecutionRunDetail.fromJson({'id': runId, 'status': 'completed'});

  static String _basename(String path) {
    final parts = path.split(RegExp(r'[/\\]')).where((s) => s.isNotEmpty);
    return parts.isEmpty ? path : parts.last;
  }
}
