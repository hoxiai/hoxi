part of 'ai_workspace_controller.dart';

/// Extended Hoxi desktop-aligned controller actions:
/// agent mode switching, Markdown image resolution, single-tool stop,
/// workspace file search, turn revert/unrevert/fork, server history pagination,
/// and interrupted `prompt_async` recovery.
mixin _AiWorkspaceHoxiActions
    on Notifier<AiWorkspaceState>, _AiWorkspaceConvoyAndQueue {
  final Map<int, List<ChatMessage>> _earlierServerMessagesBySessionId = {};

  String _activeNodeKey(ActiveNodeContext node) {
    final url = (node.url ?? '').trim();
    return url.isNotEmpty ? '${node.nodeType}:$url' : node.nodeType;
  }

  void setAgentMode(String mode) {
    final normalized = mode.trim().toLowerCase();
    const allowed = {'build', 'plan', 'ask', 'debug'};
    if (!allowed.contains(normalized) || normalized == state.agentMode) return;
    state = state.copyWith(agentMode: normalized);
  }

  Future<String?> resolveMarkdownImageDataUrl(String rawSrc) async {
    final sessionId = state.currentSession?.id;
    if (sessionId == null || rawSrc.trim().isEmpty) return null;
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return null;
    return nodeRequest.repository.resolveMarkdownImageDataUrl(
      sessionId,
      rawSrc,
    );
  }

  Future<bool> stopToolCommand(CodeToolStepDetail detail) async {
    final sessionId = state.currentSession?.id;
    if (sessionId == null) return false;
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
    try {
      final ok = await nodeRequest.repository.stopToolCommand(
        sessionId,
        callId: detail.callId,
        partId: detail.partId,
        command: detail.command,
      );
      if (ok && ref.mounted && nodeRequest.isCurrent(_repo)) {
        unawaited(refreshCurrentSession());
      }
      return ok;
    } catch (_) {
      return false;
    }
  }

  Future<List<CodeStructureEntry>> searchWorkspaceFiles(
    String query, {
    int limit = 40,
  }) async {
    final sessionId = state.currentSession?.id;
    if (sessionId == null || query.trim().isEmpty) return const [];
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return const [];
    try {
      return await nodeRequest.repository.searchWorkspaceFiles(
        sessionId,
        query,
        limit: limit,
      );
    } catch (_) {
      return const [];
    }
  }

  Future<bool> revertToMessage(String hoxiMessageId) async {
    final session = state.currentSession;
    if (session == null || hoxiMessageId.trim().isEmpty || state.isActionLoading) {
      return false;
    }
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
    state = state.copyWith(isActionLoading: true, clearError: true);
    try {
      final updated = await nodeRequest.repository.revertSession(
        session.id,
        messageId: hoxiMessageId.trim(),
      );
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
      _earlierServerMessagesBySessionId.remove(session.id);
      _replaceSession(updated);
      state = state.copyWith(isActionLoading: false);
      await refreshCurrentSession(trustServerState: true);
      return true;
    } catch (error) {
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
      state = state.copyWith(
        isActionLoading: false,
        errorMessage: '回滚会话失败：$error',
      );
      return false;
    }
  }

  Future<bool> dismissAwaitingReply() async {
    final session = state.currentSession;
    if (session == null || !session.awaitingReply || state.isActionLoading) {
      return false;
    }
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
    state = state.copyWith(isActionLoading: true, clearError: true);
    try {
      final updated = await nodeRequest.repository.dismissAwaitingReply(
        session.id,
      );
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
      _replaceSession(updated);
      if (state.currentStage == 'awaiting_reply') {
        state = state.copyWith(currentStage: 'idle');
      }
      state = state.copyWith(isActionLoading: false);
      return true;
    } catch (error) {
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
      state = state.copyWith(
        isActionLoading: false,
        errorMessage: '标记已处理失败：$error',
      );
      return false;
    }
  }

  Future<bool> unrevertSession() async {
    final session = state.currentSession;
    if (session == null || state.isActionLoading) return false;
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
    state = state.copyWith(isActionLoading: true, clearError: true);
    try {
      final updated = await nodeRequest.repository.unrevertSession(session.id);
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
      _earlierServerMessagesBySessionId.remove(session.id);
      _replaceSession(updated);
      state = state.copyWith(isActionLoading: false);
      await refreshCurrentSession(trustServerState: true);
      return true;
    } catch (error) {
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return false;
      state = state.copyWith(
        isActionLoading: false,
        errorMessage: '恢复回滚失败：$error',
      );
      return false;
    }
  }

  Future<AiDevSession?> forkSession({String? messageId}) async {
    final session = state.currentSession;
    if (session == null || state.isActionLoading) return null;
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return null;
    state = state.copyWith(isActionLoading: true, clearError: true);
    try {
      final forked = await nodeRequest.repository.forkSession(
        session.id,
        messageId: messageId,
      );
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return null;
      state = state.copyWith(
        isActionLoading: false,
        sessions: upsertWorkspaceSession(state.sessions, forked),
        tasks: syncWorkspaceTasksWithSession(state.tasks, forked),
      );
      _notifyTaskCenterSession(forked);
      await selectSession(forked);
      return forked;
    } catch (error) {
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return null;
      state = state.copyWith(
        isActionLoading: false,
        errorMessage: '分叉会话失败：$error',
      );
      return null;
    }
  }

  Future<int> loadEarlierHistoryFromServer() async {
    final session = state.currentSession;
    final beforeId = state.oldestTurnId.trim();
    if (session == null ||
        beforeId.isEmpty ||
        !state.hasOlderTurns ||
        state.isLoadingOlderTurns) {
      return 0;
    }
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return 0;
    state = state.copyWith(isLoadingOlderTurns: true, clearError: true);
    try {
      final page = await nodeRequest.repository.loadEarlierSessionTurns(
        session.id,
        beforeMessageId: beforeId,
      );
      if (!ref.mounted ||
          !nodeRequest.isCurrent(_repo) ||
          state.currentSession?.id != session.id) {
        return 0;
      }
      final existingIds = <String>{
        for (final m in state.chatHistory) ...[
          m.id,
          if (m.hoxiMessageId.isNotEmpty) m.hoxiMessageId,
        ],
      };
      final added = <ChatMessage>[
        for (final m in page.messages)
          if (!existingIds.contains(m.id) &&
              (m.hoxiMessageId.isEmpty || !existingIds.contains(m.hoxiMessageId)))
            m,
      ];
      final prevPrepended =
          _earlierServerMessagesBySessionId[session.id] ?? const <ChatMessage>[];
      _earlierServerMessagesBySessionId[session.id] = [
        ...added,
        ...prevPrepended,
      ];
      final nextOldest = page.oldestTurnId.trim().isNotEmpty
          ? page.oldestTurnId.trim()
          : (added.isNotEmpty && added.first.hoxiMessageId.isNotEmpty
                ? added.first.hoxiMessageId
                : beforeId);
      state = state.copyWith(
        isLoadingOlderTurns: false,
        chatHistory: added.isEmpty ? state.chatHistory : [...added, ...state.chatHistory],
        oldestTurnId: nextOldest,
        hasOlderTurns: page.hasMore && added.isNotEmpty,
      );
      return added.length;
    } catch (error) {
      if (!ref.mounted ||
          !nodeRequest.isCurrent(_repo) ||
          state.currentSession?.id != session.id) {
        return 0;
      }
      state = state.copyWith(
        isLoadingOlderTurns: false,
        errorMessage: '加载更早历史失败：$error',
      );
      return 0;
    }
  }

  List<ChatMessage> _mergePrependedEarlierMessages(
    int sessionId,
    List<ChatMessage> latestBase,
  ) {
    final prepended = _earlierServerMessagesBySessionId[sessionId];
    if (prepended == null || prepended.isEmpty) return latestBase;
    final latestIds = <String>{
      for (final m in latestBase) ...[
        m.id,
        if (m.hoxiMessageId.isNotEmpty) m.hoxiMessageId,
      ],
    };
    final prefix = <ChatMessage>[
      for (final m in prepended)
        if (!latestIds.contains(m.id) &&
            (m.hoxiMessageId.isEmpty || !latestIds.contains(m.hoxiMessageId)))
          m,
    ];
    return prefix.isEmpty ? latestBase : [...prefix, ...latestBase];
  }

  Future<bool> hasPendingPromptForSession(
    int sessionId, {
    ActiveNodeContext? node,
  }) async {
    final activeNode = node ?? NodeRequestGuard(_repo).node;
    if (!activeNode.isHoxi) return false;
    final rec = await HoxiPendingPromptStore.getForSession(
      nodeKey: _activeNodeKey(activeNode),
      sessionId: sessionId,
    );
    return rec != null;
  }

  Future<void> loadPendingPromptForSession(int sessionId) async {
    final nodeRequest = NodeRequestGuard(_repo);
    if (!nodeRequest.node.isHoxi) return;
    final rec = await HoxiPendingPromptStore.getForSession(
      nodeKey: _activeNodeKey(nodeRequest.node),
      sessionId: sessionId,
    );
    if (!ref.mounted ||
        !nodeRequest.isCurrent(_repo) ||
        state.currentSession?.id != sessionId) {
      return;
    }
    state = state.copyWith(
      pendingPromptRecord: rec,
      clearPendingPrompt: rec == null,
    );
  }

  Future<void> recheckPendingPrompt() async {
    final rec = state.pendingPromptRecord;
    final sessionId = state.currentSession?.id;
    if (rec == null || sessionId == null || state.isActionLoading) return;
    final nodeRequest = NodeRequestGuard(_repo);
    if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return;
    state = state.copyWith(isActionLoading: true, clearError: true);
    try {
      final inspected = await nodeRequest.repository.inspectPromptRequest(
        clientRequestId: rec.clientRequestId,
        hoxiSessionId: rec.hoxiSessionId,
        directory: rec.directory,
      );
      if (!ref.mounted ||
          !nodeRequest.isCurrent(_repo) ||
          state.currentSession?.id != sessionId) {
        return;
      }
      if (inspected != null && (inspected.isCompleted || inspected.isNotAdmitted)) {
        await HoxiPendingPromptStore.remove(
          nodeKey: rec.nodeKey,
          sessionId: rec.sessionId,
        );
        state = state.copyWith(isActionLoading: false, clearPendingPrompt: true);
        if (inspected.isCompleted) {
          await refreshCurrentSession(trustServerState: true);
        }
        return;
      }
      final updated = rec.copyWith(
        status: inspected?.status ?? 'outcome_unknown',
        lastError: inspected?.errorMessage ?? rec.lastError,
      );
      await HoxiPendingPromptStore.save(updated);
      state = state.copyWith(
        isActionLoading: false,
        pendingPromptRecord: updated,
      );
    } catch (error) {
      if (!ref.mounted || !nodeRequest.isCurrent(_repo)) return;
      state = state.copyWith(
        isActionLoading: false,
        errorMessage: '核查挂起请求失败：$error',
      );
    }
  }

  Future<void> clearPendingPromptManually() async {
    final rec = state.pendingPromptRecord;
    if (rec == null) return;
    await HoxiPendingPromptStore.remove(
      nodeKey: rec.nodeKey,
      sessionId: rec.sessionId,
    );
    if (!ref.mounted) return;
    state = state.copyWith(clearPendingPrompt: true, clearError: true);
  }
}
