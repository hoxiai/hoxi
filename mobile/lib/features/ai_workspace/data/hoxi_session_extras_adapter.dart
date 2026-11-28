part of 'hoxi_workspace_adapter.dart';

/// Extended Hoxi desktop session operations aligned with `tunnelRoutes`:
/// Markdown image resolution, single-tool stop (`stop-tool`), workspace file
/// search (`file/search`), turn revert/unrevert/fork, and read-only worktree
/// verify-status mapping.
extension HoxiSessionExtrasAdapter on HoxiWorkspaceAdapter {
  Future<String?> resolveMarkdownImageDataUrl(
    int sessionId,
    String rawSrc,
  ) async {
    final ref = await _resolveSessionRef(sessionId);
    return _mediaHelper.resolveImageSource(
      rawSrc,
      directory: ref.directory,
      sessionId: ref.hoxiId,
    );
  }

  Future<bool> stopToolCommand(
    int sessionId, {
    String callId = '',
    String partId = '',
    String command = '',
  }) async {
    final ref = await _resolveSessionRef(sessionId);
    final res = await _apiClient.post<Map<String, dynamic>>(
      '/api/hoxi/sessions/${Uri.encodeComponent(ref.hoxiId)}/stop-tool',
      queryParameters: {'directory': ref.directory},
      data: <String, dynamic>{
        if (callId.trim().isNotEmpty) 'callID': callId.trim(),
        if (partId.trim().isNotEmpty) 'partID': partId.trim(),
        if (command.trim().isNotEmpty) 'command': command.trim(),
      },
    );
    return res.data?['ok'] == true;
  }

  Future<List<CodeStructureEntry>> searchWorkspaceFiles(
    int sessionId,
    String query, {
    int limit = 40,
  }) async {
    final q = query.trim();
    if (q.isEmpty) return const [];
    final ref = await _resolveSessionRef(sessionId);
    final res = await _apiClient.get<dynamic>(
      '/api/hoxi/file/search',
      queryParameters: {
        'q': q,
        'directory': ref.directory,
        if (ref.hoxiId.isNotEmpty) 'sessionID': ref.hoxiId,
        'limit': limit.clamp(1, 80),
      },
    );
    final list = res.data is List ? res.data as List : const [];
    final out = <CodeStructureEntry>[];
    for (final raw in list.whereType<Map>()) {
      final map = raw.cast<String, dynamic>();
      final path = (map['path'] ?? '').toString().trim();
      final name = (map['name'] ?? '').toString().trim();
      if (path.isEmpty) continue;
      final isDir = map['type'] == 'directory' || map['isDir'] == true;
      final displayName = name.isNotEmpty ? name : path.split('/').last;
      final ext = isDir || !displayName.contains('.')
          ? ''
          : displayName.split('.').last;
      out.add(
        CodeStructureEntry(
          name: displayName,
          path: path,
          isDirectory: isDir,
          extension: ext,
        ),
      );
    }
    return out;
  }

  Future<AiDevSession> revertSession(
    int sessionId, {
    required String messageId,
    String? partId,
  }) async {
    final ref = await _resolveSessionRef(sessionId);
    final trimmedMsgId = messageId.trim();
    if (trimmedMsgId.isEmpty) {
      throw ArgumentError('messageId is required');
    }
    final res = await _apiClient.post<Map<String, dynamic>>(
      '/api/hoxi/sessions/${Uri.encodeComponent(ref.hoxiId)}/revert',
      queryParameters: {'directory': ref.directory},
      data: <String, dynamic>{
        'messageID': trimmedMsgId,
        if (partId != null && partId.trim().isNotEmpty)
          'partID': partId.trim(),
      },
    );
    final revertMap = res.data?['revert'] is Map
        ? (res.data!['revert'] as Map).cast<String, dynamic>()
        : null;
    final nextBoundary =
        (revertMap?['messageID'] ?? trimmedMsgId).toString().trim();
    final updated = ref.copyWith(
      revertMessageId: nextBoundary,
      updatedAt: DateTime.now(),
    );
    _sessionsById[sessionId] = updated;
    _inflightParsedTurns.remove(sessionId);
    return _toDevSession(sessionId, updated);
  }

  Future<AiDevSession> unrevertSession(int sessionId) async {
    final ref = await _resolveSessionRef(sessionId);
    await _apiClient.post<Map<String, dynamic>>(
      '/api/hoxi/sessions/${Uri.encodeComponent(ref.hoxiId)}/unrevert',
      queryParameters: {'directory': ref.directory},
      data: const <String, dynamic>{},
    );
    final updated = ref.copyWith(
      revertMessageId: '',
      updatedAt: DateTime.now(),
    );
    _sessionsById[sessionId] = updated;
    _inflightParsedTurns.remove(sessionId);
    return _toDevSession(sessionId, updated);
  }

  Future<AiDevSession> forkSession(
    int sessionId, {
    String? messageId,
  }) async {
    final ref = await _resolveSessionRef(sessionId);
    final trimmedMsgId = messageId?.trim() ?? '';
    final res = await _apiClient.post<Map<String, dynamic>>(
      '/api/hoxi/sessions/${Uri.encodeComponent(ref.hoxiId)}/fork',
      queryParameters: {'directory': ref.directory},
      data: <String, dynamic>{
        if (trimmedMsgId.isNotEmpty) 'messageID': trimmedMsgId,
      },
    );
    final data = res.data ?? const <String, dynamic>{};
    final registered = registerSingleSession(
      data,
      fallbackProjectKey: ref.projectDir.isNotEmpty ? ref.projectDir : ref.directory,
    );
    if (registered != null) {
      final forkedRef = _sessionsById[registered.id];
      if (forkedRef != null && forkedRef.projectId != ref.projectId) {
        _sessionsById[registered.id] = _HoxiSessionRef(
          hoxiId: forkedRef.hoxiId,
          parentHoxiId: forkedRef.parentHoxiId,
          directory: forkedRef.directory,
          projectDir: ref.projectDir,
          projectId: ref.projectId,
          runtime: forkedRef.runtime,
          title: forkedRef.title,
          sandboxMode: forkedRef.sandboxMode,
          branch: forkedRef.branch,
          modelId: forkedRef.modelId,
          reasoningEffort: forkedRef.reasoningEffort,
          approvalPolicy: forkedRef.approvalPolicy,
          canSteer: forkedRef.canSteer,
          revertMessageId: forkedRef.revertMessageId,
          diffAdditions: forkedRef.diffAdditions,
          diffDeletions: forkedRef.diffDeletions,
          createdAt: forkedRef.createdAt,
          updatedAt: forkedRef.updatedAt,
        );
        return registered.copyWith(projectId: ref.projectId);
      }
      return registered;
    }
    throw const FormatException('Fork response missing session info');
  }

  /// Fetches read-only verification status from desktop `GET /api/hoxi/worktree/verify-status`
  /// (which is whitelisted on the remote tunnel) and adapts it into [CodeQualityCheck] items.
  Future<List<CodeQualityCheck>> getQualityChecks(int sessionId) async {
    final ref = await _resolveSessionRef(sessionId);
    try {
      final res = await _apiClient.get<Map<String, dynamic>>(
        '/api/hoxi/worktree/verify-status',
        queryParameters: {'sessionID': ref.hoxiId, 'directory': ref.directory},
      );
      final data = res.data;
      if (data == null || data.isEmpty) return const [];
      return _parseWorktreeVerifyChecks(data, ref.directory);
    } catch (_) {
      return const [];
    }
  }

  static List<CodeQualityCheck> _parseWorktreeVerifyChecks(
    Map<String, dynamic> data,
    String fallbackDir,
  ) {
    final dir = (data['directory'] ?? fallbackDir).toString().trim();
    final activeKind = (data['activeKind'] ?? '').toString().trim();
    final runStatus = (data['runStatus'] ?? 'idle').toString().trim();
    final output = (data['output'] ?? '').toString();
    final exitCode = (data['exitCode'] as num?)?.toInt() ?? 0;
    final updatedAt = DateTime.tryParse((data['updatedAt'] ?? '').toString());
    final items = <CodeQualityCheck>[];

    CodeQualityCheckResult? buildResult(
      String id,
      String status,
      String out,
      int code,
    ) {
      if (status.isEmpty || status == 'none' || status == 'idle') return null;
      final normalized = switch (status) {
        'succeeded' || 'passed' => 'passed',
        'running' => 'running',
        _ => 'failed',
      };
      return CodeQualityCheckResult(
        checkId: id,
        status: normalized,
        exitCode: normalized == 'passed' ? 0 : (code == 0 ? 1 : code),
        durationMs: 0,
        output: out,
        outputTruncated: false,
        startedAt: updatedAt,
        completedAt: normalized == 'running' ? null : updatedAt,
        revision: '',
        current: true,
      );
    }

    final setupScript = (data['setupScript'] ?? '').toString().trim();
    final setupStatus = (data['setupStatus'] ?? 'none').toString().trim();
    if (setupScript.isNotEmpty ||
        (setupStatus.isNotEmpty && setupStatus != 'none')) {
      final setupOut = [
        (data['setupOutput'] ?? '').toString().trim(),
        (data['setupError'] ?? '').toString().trim(),
      ].where((s) => s.isNotEmpty).join('\n');
      items.add(
        CodeQualityCheck(
          id: 'setup',
          kind: 'setup',
          label: 'Worktree Setup',
          command: setupScript,
          workDir: dir,
          lastResult: buildResult('setup', setupStatus, setupOut, 0),
        ),
      );
    }

    final testCmd = (data['testCommand'] ?? '').toString().trim();
    if (testCmd.isNotEmpty || activeKind == 'test') {
      items.add(
        CodeQualityCheck(
          id: 'test',
          kind: 'test',
          label: 'Verify Test',
          command: testCmd,
          workDir: dir,
          lastResult: activeKind == 'test' || activeKind.isEmpty
              ? buildResult('test', runStatus, output, exitCode)
              : null,
        ),
      );
    }

    final runCmd = (data['runCommand'] ?? '').toString().trim();
    if (runCmd.isNotEmpty || activeKind == 'run') {
      items.add(
        CodeQualityCheck(
          id: 'run',
          kind: 'run',
          label: 'Verify Run',
          command: runCmd,
          workDir: dir,
          lastResult: activeKind == 'run'
              ? buildResult('run', runStatus, output, exitCode)
              : null,
        ),
      );
    }
    return items;
  }

  Future<CodeSessionFlow> getSessionFlow(int sessionId) async =>
      _gitAdapter.getSessionFlow();

  Future<CodeQualityCheckResult> runQualityCheck(
    int sessionId,
    String checkId, {
    Duration? receiveTimeout,
  }) async {
    throw UnsupportedError('Worktree verify execution is desktop-only');
  }

  Future<CodeMemoryExtractionStatus> getSessionMemoryStatus(
    int sessionId,
  ) async => _gitAdapter.getSessionMemoryStatus();

  Future<CodeMemoryExtractionStatus> extractSessionMemory(int sessionId) async {
    throw UnsupportedError('Session memory extraction is desktop-only');
  }

  Future<List<CodeMemoryEntry>> getMemories({int? projectId}) async =>
      _gitAdapter.getMemories();

  Future<CodeExecutionRunDetail> getExecutionRun(int runId) =>
      _loadExecutionRun(runId);

  /// Loads an older page of turns (`before=<oldestHoxiMessageId>&limit=<pageSize>`)
  /// for progressive history browsing on long sessions.
  Future<({List<ChatMessage> messages, String oldestTurnId, bool hasMore})>
  loadEarlierSessionTurns(
    int sessionId, {
    required String beforeMessageId,
    int limit = 200,
  }) async {
    final ref = await _resolveSessionRef(sessionId);
    final parsed = await _loadParsedSessionTurnsInternal(
      sessionId,
      ref,
      isBusy: false,
      limit: limit,
      beforeMessageId: beforeMessageId,
      updateSessionCaches: false,
    );
    return (
      messages: parsed.chatMessages,
      oldestTurnId: parsed.oldestTurnId,
      hasMore: parsed.hasOlderTurns,
    );
  }

  Future<({String hoxiSessionId, String directory})?> resolveSessionTargetInfo(
    int sessionId,
  ) async {
    try {
      final ref = await _resolveSessionRef(sessionId);
      if (ref.hoxiId.trim().isEmpty) return null;
      return (hoxiSessionId: ref.hoxiId.trim(), directory: ref.directory.trim());
    } catch (_) {
      return null;
    }
  }

  Future<HoxiRequestInspectResult?> inspectPromptRequest({
    required String clientRequestId,
    required String hoxiSessionId,
    required String directory,
  }) {
    return HoxiRequestLedgerHelper.inspectWithRetry(
      _apiClient,
      clientRequestId: clientRequestId,
      kind: 'prompt',
      scope: hoxiSessionId,
      directory: directory,
    );
  }
}
