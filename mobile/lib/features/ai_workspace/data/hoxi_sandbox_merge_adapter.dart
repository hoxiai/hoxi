part of 'hoxi_workspace_adapter.dart';

extension HoxiSandboxMergeAdapter on HoxiWorkspaceAdapter {
  Future<CodeSandboxMergeStatus> getSandboxMergeStatus(
    int sessionId,
    String directory,
  ) async {
    final ref = await _resolveSessionRef(sessionId);
    if (ref.directory != directory || directory.isEmpty) {
      throw StateError('Worktree directory changed');
    }
    final res = await _apiClient.get<Map<String, dynamic>>(
      '/api/hoxi/worktree/status',
      queryParameters: {
        'sessionID': ref.hoxiId,
        'directory': directory,
        'mergeReview': 'true',
      },
    );
    final data = res.data;
    if (data == null ||
        data['sessionID'] != ref.hoxiId ||
        data['isolated'] is! bool) {
      throw const FormatException('Invalid worktree status');
    }
    final isolated = data['isolated'] == true;
    if (isolated && data['directory'] != directory) {
      throw StateError('Worktree directory changed');
    }
    return (
      isolated: isolated,
      review: _parseMergeReview(data['mergeReview']),
      reviewSupported: data.containsKey('mergeReview'),
      dirty: data['dirty'] == true,
      files: (data['changedFiles'] as num?)?.toInt() ?? 0,
      additions: (data['additions'] as num?)?.toInt() ?? 0,
      deletions: (data['deletions'] as num?)?.toInt() ?? 0,
      ahead:
          (data[data.containsKey('mergeReview') ? 'mergeAhead' : 'aheadCount']
                  as num?)
              ?.toInt() ??
          0,
    );
  }

  /// Uses the already-scoped reference, without another asynchronous lookup
  /// between the controller's confirmation guard and dispatching the mutation.
  Future<void> mergeSandbox(
    int sessionId,
    String directory,
    SandboxMergeReview review,
    String message,
  ) async {
    final ref = _sessionsById[sessionId];
    if (ref == null || ref.directory != directory || directory.isEmpty) {
      throw StateError('Worktree directory changed');
    }
    await _gitAdapter.applyWorktree(
      ref.toTarget(),
      review: review,
      message: message,
    );
  }

  Future<CodeSessionGitInfo?> getSessionGitInfo(int sessionId) async {
    final ref = await _resolveSessionRef(sessionId);
    if (ref.directory.isEmpty) return null;
    final res = await _apiClient.get<Map<String, dynamic>>(
      '/api/hoxi/worktree/status',
      queryParameters: {
        'sessionID': ref.hoxiId,
        'directory': ref.directory,
        'mergeReview': 'true',
      },
    );
    final data = res.data;
    if (data == null) return null;
    final respSessionId = (data['sessionID'] ?? '').toString().trim();
    if (respSessionId.isNotEmpty && respSessionId != ref.hoxiId) return null;
    final info = CodeSessionGitInfo.fromHoxiWorktreeStatus(
      data,
      fallbackBranch: ref.branch,
      fallbackIsolated: ref.toTarget().isIsolatedWorktree,
    );
    if (info.hasBranch && info.branch != ref.branch) {
      final latest = _sessionsById[sessionId];
      if (latest != null && latest.hoxiId == ref.hoxiId) {
        _sessionsById[sessionId] = latest.copyWith(branch: info.branch);
      }
    }
    return info;
  }

  Future<CodeDeliveryJob> startDelivery(int sessionId) async {
    final ref = await _resolveSessionRef(sessionId);
    final job = await _gitAdapter.startDelivery(sessionId, ref.toTarget());
    _deliveriesBySessionId[sessionId] = job;
    return job;
  }
}

SandboxMergeReview? _parseMergeReview(Object? value) {
  if (value == null) return null;
  SandboxMergeHead parseHead(Object? raw) {
    if (raw case {
      'branch': final String branch,
      'commit': final String commit,
    } when branch.isNotEmpty && branch != 'HEAD' && commit.isNotEmpty) {
      return (branch: branch, commit: commit);
    }
    throw const FormatException('Invalid worktree merge review');
  }

  if (value case {'source': final source, 'target': final target}) {
    final reviewed = (source: parseHead(source), target: parseHead(target));
    if (reviewed.source.branch != reviewed.target.branch) return reviewed;
  }
  throw const FormatException('Invalid worktree merge review');
}
