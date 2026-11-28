part of 'ai_chat_screen.dart';

extension _AiChatScreenActions on _AiChatScreenState {
  List<int> _computeSearchMatches(List<ChatMessage> messages, String query) {
    final q = query.trim().toLowerCase();
    if (q.isEmpty) return const [];
    final matches = <int>[];
    for (var i = 0; i < messages.length; i++) {
      final msg = messages[i];
      if (msg.id == 'welcome') continue;
      if (msg.text.toLowerCase().contains(q) ||
          msg.reasoning.toLowerCase().contains(q) ||
          msg.toolSteps.any((s) => s.toLowerCase().contains(q))) {
        matches.add(i);
      }
    }
    return matches;
  }

  void _toggleSearch() {
    _updateScreenState(() {
      _searchOpen = !_searchOpen;
      if (!_searchOpen) {
        _searchController.clear();
        _searchQuery = '';
        _activeMatchCursor = 0;
      } else {
        _visibleMessageLimit = math.max(
          _visibleMessageLimit,
          ref.read(aiWorkspaceControllerProvider).chatHistory.length,
        );
      }
    });
  }

  void _editQueuedPrompt(String id) {
    final popped = _workspaceController.popQueuedPromptForEdit(id);
    if (popped == null) return;
    _setInputText(popped.text);
    _updateScreenState(() {
      _pendingImageDataUrl = popped.imageDataUrl;
      _pendingDocuments = List<LocalPickedDocument>.of(popped.localDocuments);
      _attachedFiles = List<String>.of(popped.attachedFiles);
      _instructionOptions = popped.options;
    });
    _focusNode.requestFocus();
  }

  void _editUserMessage(String text) {
    _setInputText(text);
    _focusNode.requestFocus();
  }

  void _openSessionSheet() {
    dismissChatKeyboard(context);
    showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      showDragHandle: false,
      builder: (_) => const CodeSessionSheet(),
    );
  }

  void _openGitReview() {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    Navigator.of(context).push<void>(
      MaterialPageRoute(builder: (_) => CodeGitReviewScreen(session: session)),
    ).then((_) => _refreshSandboxMerge());
  }

  void _openQualityChecks() {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    Navigator.of(context).push(
      MaterialPageRoute(
        builder: (_) => CodeQualityChecksScreen(
          sessionId: session.id,
          sessionTitle: _sessionTitle(session),
        ),
      ),
    );
  }

  Future<void> _sendCollabPrompt(
    String prompt, {
    required bool clearDraft,
  }) async {
    final state = ref.read(aiWorkspaceControllerProvider);
    if (state.currentSession == null || state.isDevelopmentClosed) return;
    final sessionId = _draftSessionId;
    final sent = await ref
        .read(aiWorkspaceControllerProvider.notifier)
        .sendMessage(
          prompt,
          options: _instructionOptions,
          imageDataUrl: _pendingImageDataUrl,
          attachedFiles: _attachedFiles,
          localDocuments: _pendingDocuments,
        );
    if (!mounted || !sent || _draftSessionId != sessionId) return;
    dismissChatKeyboard(context);
    if (clearDraft) {
      _setInputText('');
      if (sessionId != null) {
        await StorageService.saveCodeInstructionDraft(sessionId, '');
      }
    }
    _updateScreenState(() {
      _pendingImageDataUrl = null;
      _pendingDocuments = const [];
      _attachedFiles = const [];
    });
    _scrollToBottom(animate: true);
  }

  Future<void> _triggerCollabPmSpec() async {
    final state = ref.read(aiWorkspaceControllerProvider);
    if (state.currentSession == null || state.isDevelopmentClosed) return;
    final draft = _inputController.text.trim();
    if (draft.isNotEmpty) {
      final prompt = CodeCollabWorkflow.buildPmSpecPrompt(
        draft,
        isZh: context.isChineseLocale,
        includeConvoyPlan: true,
      );
      await _sendCollabPrompt(prompt, clearDraft: true);
      return;
    }
    dismissChatKeyboard(context);
    final result = await CodeCollabPmSpecSheet.show(context);
    if (!mounted || result == null) return;
    final prompt = CodeCollabWorkflow.buildPmSpecPrompt(
      result.goal,
      isZh: context.isChineseLocale,
      includeConvoyPlan: result.includeConvoyPlan,
    );
    await _sendCollabPrompt(prompt, clearDraft: false);
  }

  Future<void> _triggerCollabQaVerify() async {
    final state = ref.read(aiWorkspaceControllerProvider);
    if (state.currentSession == null || state.isDevelopmentClosed) return;
    final draft = _inputController.text.trim();
    final prompt = CodeCollabWorkflow.buildQaVerifyPrompt(
      focusHint: draft,
      isZh: context.isChineseLocale,
    );
    await _sendCollabPrompt(prompt, clearDraft: draft.isNotEmpty);
  }

  Future<void> _triggerCollabReleaseReview() async {
    final state = ref.read(aiWorkspaceControllerProvider);
    if (state.currentSession == null || state.isDevelopmentClosed) return;
    final draft = _inputController.text.trim();
    final prompt = CodeCollabWorkflow.buildReleaseReviewPrompt(
      focusHint: draft,
      isZh: context.isChineseLocale,
    );
    await _sendCollabPrompt(prompt, clearDraft: draft.isNotEmpty);
  }

  void _openFileDiff(String path) {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    Navigator.of(context).push(
      MaterialPageRoute(
        builder: (_) => CodeGitDiffScreen(
          sessionId: session.id,
          repositoryId: 'primary',
          path: path,
          kind: 'working',
        ),
      ),
    );
  }

  void _openWorkspaceFile(String? path) {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    Navigator.of(context).push(
      MaterialPageRoute(
        builder: (_) => CodeWorkspaceFilesScreen(
          sessionId: session.id,
          sessionTitle: _sessionTitle(session),
          initialPath: path,
        ),
      ),
    );
  }

  String _sessionTitle(AiDevSession session) => session.title.isEmpty
      ? context.l10n.codeWsChatSessionFallback(session.id)
      : session.title;

  void _openRecovery() {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    Navigator.of(context).push(
      MaterialPageRoute(
        builder: (_) => CodeSessionRecoveryScreen(
          sessionId: session.id,
          sessionTitle: _sessionTitle(session),
        ),
      ),
    );
  }

  void _openTaskDetail() {
    final state = ref.read(aiWorkspaceControllerProvider);
    final session = state.currentSession;
    if (session == null) return;
    final task = state.tasks.where((t) => t.sessionId == session.id).firstOrNull;
    final resolvedProjectId = task?.projectId ?? session.projectId;
    final workLabel = widget.workAppName?.trim() ?? '';
    final projectName = workLabel.isNotEmpty
        ? workLabel
        : resolveWorkspaceProjectName(
            projectId: resolvedProjectId,
            projects: state.projects,
            sourceWorkDir: session.sourceWorkDir,
            workDir: session.workDir,
          );
    final entity = buildAiTaskEntity(
      taskId: task?.id ?? (session.lastTaskId > 0 ? session.lastTaskId : session.id),
      sessionId: session.id,
      projectId: resolvedProjectId,
      agentName: session.agentName.isNotEmpty ? session.agentName : (task?.agentName ?? 'opencode'),
      providerModel: session.providerModel.isNotEmpty ? session.providerModel : (task?.providerModel ?? ''),
      projectName: projectName,
      sourceWorkDir: session.sourceWorkDir,
      diffAdditions: session.diffAdditions > 0 ? session.diffAdditions : state.diffAdditions,
      diffDeletions: session.diffDeletions > 0 ? session.diffDeletions : state.diffDeletions,
      title: _sessionTitle(session),
      workDir: session.workDir,
      status: session.status,
      currentStage: state.currentStage.isNotEmpty ? state.currentStage : session.currentStage,
      createdAt: session.createdAt,
      updatedAt: session.updatedAt,
    );
    unawaited(FeatureRouteRegistry.openTaskDetail(context, entity));
  }

  void _openSessionSettings() {
    if (ref.read(aiWorkspaceControllerProvider).currentSession == null) return;
    dismissChatKeyboard(context);
    showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      showDragHandle: true,
      builder: (_) => const CodeSessionSettingsSheet(),
    );
  }

  Future<void> _openModelSelector() async {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    final node = StorageService.activeNodeContext;
    bool isCurrent() =>
        StorageService.isCurrentNode(node) &&
        ref.read(aiWorkspaceControllerProvider).currentSession?.id == session.id;
    dismissChatKeyboard(context);
    final executors = await ref
        .read(aiWorkspaceControllerProvider.notifier)
        .ensureExecutorsLoaded();
    if (!mounted || !isCurrent()) return;
    final executor = executors
        .where((item) => item.id == session.agentName)
        .firstOrNull;
    final selection = await CodeModelSelectorSheet.show(
      context,
      executors: executors,
      selectedExecutor: executor,
      selectedModel: session.providerModel,
      selectedEffort: session.reasoningEffort,
      executorIdHint: session.agentName,
      allowCrossExecutorSelection: true,
      applyEffortImmediately: true,
    );
    if (selection == null || !mounted || !isCurrent()) return;
    await ref
        .read(aiWorkspaceControllerProvider.notifier)
        .updateSessionModel(
          model: selection.effortOnly ? null : selection.model,
          executorId: selection.effortOnly ? null : selection.executorId,
          reasoningEffort: selection.reasoningEffort,
        );
  }

  Future<void> _pickImage(ImageSource source) async {
    dismissChatKeyboard(context);
    try {
      final dataUrl = await const ChatCameraCapture().pickImageDataUrl(
        source: source,
      );
      if (!mounted || dataUrl == null || dataUrl.isEmpty) return;
      _updateScreenState(() => _pendingImageDataUrl = dataUrl);
    } on ChatCameraException catch (e) {
      if (!mounted || e.failure == ChatCameraFailure.cancelled) return;
      final msg = e.failure == ChatCameraFailure.denied
          ? context.l10n.chatCameraPermissionDenied
          : context.l10n.chatCameraUnavailable;
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(msg)));
    }
  }

  Future<void> _pickLocalDocument() async {
    dismissChatKeyboard(context);
    final hasE2ee =
        (StorageService.activeNodeContext.e2eeKey ?? '').trim().isNotEmpty;
    final limitBytes = hasE2ee
        ? 8 * 1024 * 1024
        : LocalFileBridge.defaultMaxUploadBytes;
    try {
      final doc = await const LocalFileBridge().pickDocument(
        maxBytes: limitBytes,
      );
      if (!mounted) return;
      _updateScreenState(() {
        _pendingDocuments = [..._pendingDocuments, doc];
      });
    } on LocalFileBridgeException catch (e) {
      if (!mounted || e.failure == LocalFileBridgeFailure.cancelled) return;
      final l10n = context.l10n;
      final msg = switch (e.failure) {
        LocalFileBridgeFailure.tooLarge =>
          l10n.chatFileTooLarge(limitBytes ~/ (1024 * 1024)),
        LocalFileBridgeFailure.unsupported => l10n.chatFilePickerUnsupported,
        _ => l10n.chatFileReadFailed(
            e.message.isNotEmpty ? e.message : e.failure.name,
          ),
      };
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(msg)));
    }
  }

  Future<void> _pickWorkspaceFile() async {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    final path = await CodeWorkspaceFilePickerSheet.show(
      context,
      sessionId: session.id,
    );
    if (!mounted || path == null || path.trim().isEmpty) return;
    if (!_attachedFiles.contains(path)) {
      _updateScreenState(() => _attachedFiles = [..._attachedFiles, path]);
    }
  }

  Future<void> _pickWorkspaceSkill() async {
    final session = ref.read(aiWorkspaceControllerProvider).currentSession;
    if (session == null) return;
    final dir = session.sourceWorkDir.isNotEmpty
        ? session.sourceWorkDir
        : session.workDir;
    final selected = await CodeSkillPickerSheet.show(context, directory: dir);
    if (!mounted || selected == null) return;
    _workspaceController.selectComposerSkill(selected);
  }

  void _openTerminal() {
    if (StorageService.isActiveHoxi) return;
    final state = ref.read(aiWorkspaceControllerProvider);
    final session = state.currentSession;
    if (session == null) return;
    final executor = state.executors
        .where((item) => item.id == session.agentName)
        .firstOrNull;
    final projectName =
        state.projects
            .where((item) => item.id == session.projectId)
            .firstOrNull
            ?.name ??
        '开发项目';
    Navigator.of(context).push(
      MaterialPageRoute(
        builder: (_) => CodeTerminalScreen(
          session: session,
          terminalId: session.id,
          task: state.currentTask,
          nativeProtocol:
              executor?.nativeTerminal ?? session.agentName != 'terminal',
          projectName: projectName,
        ),
      ),
    );
  }

  Future<void> _confirmStop() async {
    final confirmed = await showAiChatStopConfirmDialog(context);
    if (!confirmed || !mounted) return;
    final stopped = await ref
        .read(aiWorkspaceControllerProvider.notifier)
        .stopCurrentSession();
    if (!mounted || !stopped) return;
    ScaffoldMessenger.of(
      context,
    ).showSnackBar(SnackBar(content: Text(context.l10n.codeWsStopSuccess)));
  }

  void _refreshSandboxMerge() {
    if (!mounted || !StorageService.isActiveHoxi) return;
    final turn = sandboxMergeTurn(
      ref.read(aiWorkspaceControllerProvider),
      StorageService.nodeGeneration.value,
    );
    if (turn != null && turn != _dismissedSandboxMerge) {
      ref.invalidate(codeSandboxMergeStatusProvider(turn));
    }
  }

  Widget _buildSandboxMergeCard(
    SandboxMergeTurn turn,
    AsyncValue<CodeSandboxMergeStatus> status,
  ) {
    final worktree = status.asData?.value;
    if (status.isLoading ||
        (!status.hasError && worktree?.hasUnmergedWork != true)) {
      return const SizedBox.shrink();
    }
    return CodeSandboxMergeCard(
      worktree: worktree,
      busy: _sandboxMergeInProgress,
      onDismiss: () => _updateScreenState(() => _dismissedSandboxMerge = turn),
      onRetry: _refreshSandboxMerge,
      onMerge: worktree != null && worktree.canMerge
          ? () => _confirmSandboxMerge(turn, worktree)
          : null,
    );
  }

  Future<void> _confirmSandboxMerge(
    SandboxMergeTurn turn,
    CodeSandboxMergeStatus status,
  ) async {
    final controller = ref.read(codeSandboxMergeControllerProvider);
    final review = status.review;
    if (review == null || _sandboxMergeInProgress || !controller.isCurrent(turn)) {
      return;
    }
    _updateScreenState(() => _sandboxMergeInProgress = true);
    try {
      final message = await showCodeSandboxMergeDialog(context, status, review);
      if (message == null || !mounted) return;
      final route = ModalRoute.of(context);
      final outcome = await controller.confirm(
        turn, status, message,
        isScreenCurrent: () => mounted && route?.isCurrent == true,
      );
      if (!mounted || route?.isCurrent != true ||
          !controller.isCurrent(turn) || outcome == SandboxMergeOutcome.stale) {
        return;
      }
      final String notice;
      if (outcome == SandboxMergeOutcome.merged) {
        _updateScreenState(() => _dismissedSandboxMerge = turn);
        notice = context.l10n.codeWsSandboxMergeSuccess(review.target.branch);
        unawaited(_workspaceController.refreshCurrentSession());
      } else {
        _refreshSandboxMerge();
        notice = context.l10n.codeWsSandboxMergeChanged;
      }
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(notice)));
    } catch (error) {
      if (!mounted || ModalRoute.of(context)?.isCurrent != true || !controller.isCurrent(turn)) {
        return;
      }
      _refreshSandboxMerge();
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
        content: Text(context.l10n.codeWsSandboxMergeError(error.toString())),
      ));
    } finally {
      _updateScreenState(() => _sandboxMergeInProgress = false);
    }
  }

  Future<void> _confirmDelivery() async {
    final controller = ref.read(aiWorkspaceControllerProvider.notifier);
    final review = await controller.loadDeliveryReview();
    if (!mounted || review == null) return;
    if (!review.ready || review.revision.isEmpty) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(context.l10n.codeWsDeliveryReviewNotReady)),
      );
      return;
    }
    final confirmed = await showAiChatDeliveryConfirmDialog(
      context,
      files: review.files,
      additions: review.additions,
      deletions: review.deletions,
    );
    if (!confirmed || !mounted) return;
    final started = await controller.startDelivery(
      reviewRevision: review.revision,
    );
    if (!mounted || !started) return;
    ScaffoldMessenger.of(
      context,
    ).showSnackBar(SnackBar(content: Text(context.l10n.codeWsDeliveryStarted)));
  }

  Widget _buildServerOlderHistoryBanner(AiWorkspaceState state) {
    final isZh = context.isChineseLocale;
    return Center(
      child: OutlinedButton.icon(
        key: const ValueKey('load_older_history_server_btn'),
        style: OutlinedButton.styleFrom(
          visualDensity: VisualDensity.compact,
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
        ),
        onPressed: state.isLoadingOlderTurns ? null : _loadOlderHistoryFromServer,
        icon: state.isLoadingOlderTurns
            ? const SizedBox.square(
                dimension: 13,
                child: CircularProgressIndicator(strokeWidth: 2),
              )
            : const Icon(Icons.history_rounded, size: 15),
        label: Text(
          state.isLoadingOlderTurns
              ? (isZh ? '正在从桌面端拉取更早记录…' : 'Loading earlier history…')
              : (isZh ? '从桌面端加载更早对话' : 'Load earlier messages from desktop'),
          style: const TextStyle(fontSize: 12),
        ),
      ),
    );
  }

  Future<void> _loadOlderHistoryFromServer() async {
    if (_prependingEarlier) return;
    _prependingEarlier = true;
    _stickToBottom = false;
    _autoScrollGen++;
    final hasClients = _scrollController.hasClients;
    final prevMaxExtent = hasClients ? _scrollController.position.maxScrollExtent : 0.0;
    final prevPixels = hasClients ? _scrollController.position.pixels : 0.0;
    final added = await _workspaceController.loadEarlierHistoryFromServer();
    if (mounted && added > 0) {
      _updateScreenState(() => _visibleMessageLimit += added);
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted && _scrollController.hasClients) {
          final newMaxExtent = _scrollController.position.maxScrollExtent;
          final delta = newMaxExtent - prevMaxExtent;
          if (delta > 0) {
            _scrollController.jumpTo((prevPixels + delta).clamp(0.0, newMaxExtent));
          }
        }
        _prependingEarlier = false;
      });
    } else {
      _prependingEarlier = false;
    }
  }

  Future<void> _confirmRevertMessage(String hoxiMessageId) async {
    final isZh = context.isChineseLocale;
    final action = await showDialog<String>(
      context: context,
      builder: (dialogCtx) => AlertDialog(
        title: Text(isZh ? '回滚到此轮对话？' : 'Revert to this turn?'),
        content: Text(
          isZh
              ? '回滚会撤销该轮之后的对话历史（随时可点顶部横幅「恢复全部」）。如需保留原分支，也可选择直接从此节点分叉新会话。'
              : 'Reverting hides turns after this point (you can restore anytime). You can also fork a new session instead.',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogCtx).pop(),
            child: Text(isZh ? '取消' : 'Cancel'),
          ),
          OutlinedButton(
            onPressed: () => Navigator.of(dialogCtx).pop('fork'),
            child: Text(isZh ? '改为分叉' : 'Fork instead'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogCtx).pop('revert'),
            child: Text(isZh ? '确认回滚' : 'Revert'),
          ),
        ],
      ),
    );
    if (!mounted || action == null) return;
    if (action == 'fork') {
      await _workspaceController.forkSession(messageId: hoxiMessageId);
    } else if (action == 'revert') {
      await _workspaceController.revertToMessage(hoxiMessageId);
    }
  }

  Future<void> _confirmForkFromMessage(String? hoxiMessageId) async {
    final isZh = context.isChineseLocale;
    final ok = await showDialog<bool>(
      context: context,
      builder: (dialogCtx) => AlertDialog(
        title: Text(isZh ? '分叉新会话？' : 'Fork session?'),
        content: Text(
          isZh
              ? '将从选定节点创建一条独立的新会话并自动切换，不会修改当前会话记录。'
              : 'Creates a new session branched from this point without altering the current session.',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogCtx).pop(false),
            child: Text(isZh ? '取消' : 'Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogCtx).pop(true),
            child: Text(isZh ? '创建分叉' : 'Fork'),
          ),
        ],
      ),
    );
    if (ok == true && mounted) {
      await _workspaceController.forkSession(messageId: hoxiMessageId);
    }
  }

  Future<void> _executePlanInBuild(ChatMessage planMessage) async {
    _updateScreenState(() => _dismissedPlanFollowupId = planMessage.id);
    _workspaceController.setAgentMode('build');
    final isZh = context.isChineseLocale;
    await _workspaceController.sendMessage(
      isZh ? '确认按上述计划开始执行修改并验证。' : 'Proceed to implement and verify the plan above.',
      agentMode: 'build',
      bypassQueue: true,
    );
  }

  Future<void> _executePlanInWorktree(ChatMessage planMessage) async {
    final state = ref.read(aiWorkspaceControllerProvider);
    final session = state.currentSession;
    if (session == null) return;
    _updateScreenState(() => _dismissedPlanFollowupId = planMessage.id);
    final created = await _workspaceController.createSession(
      projectId: session.projectId,
      executorId: session.agentName.isNotEmpty ? session.agentName : 'native',
      approvalPolicy: session.approvalPolicy,
      title: '${_sessionTitle(session)} · Build',
      isolated: true,
      model: session.providerModel,
    );
    if (!mounted || created.id <= 0) return;
    await _workspaceController.selectSession(created);
    if (!mounted ||
        ref.read(aiWorkspaceControllerProvider).currentSession?.id != created.id) {
      return;
    }
    _workspaceController.setAgentMode('build');
    final summary = planMessage.text.trim();
    final clipped = summary.length > 3200 ? summary.substring(0, 3200) : summary;
    final isZh = context.isChineseLocale;
    await _workspaceController.sendMessage(
      isZh
          ? '请按以下规划方案开始实现并验证：\n\n$clipped'
          : 'Please implement and verify the following plan:\n\n$clipped',
      agentMode: 'build',
      bypassQueue: true,
    );
  }

  Widget _buildBottomComposerDock({
    required AiWorkspaceState state,
    required AiWorkspaceController controller,
    required AiDevSession? session,
    required bool isHoxi,
    required bool isWorkAppMode,
    required ChatMessage? lastAssistant,
    required String composerModelLabel,
    required String composerEffort,
  }) {
    final showPlanFollowup =
        isHoxi &&
        !isWorkAppMode &&
        session != null &&
        !state.isAiThinking &&
        state.pendingApproval == null &&
        state.pendingPromptRecord == null &&
        lastAssistant != null &&
        lastAssistant.agentMode == 'plan' &&
        lastAssistant.text.trim().length >= 40 &&
        _dismissedPlanFollowupId != lastAssistant.id;
    final composerLockedByRecovery =
        isHoxi && state.pendingPromptRecord != null;
    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        if (session != null && state.pendingApproval != null)
          AiApprovalPrompt(
            approval: state.pendingApproval!,
            loading: state.isActionLoading,
            onDecision: (approved, reason) =>
                controller.decideApproval(approved: approved, reason: reason),
          ),
        if (isHoxi && session != null && state.pendingPromptRecord != null)
          AiPendingRequestRecoveryBanner(
            record: state.pendingPromptRecord!,
            busy: state.isActionLoading,
            onRecheck: controller.recheckPendingPrompt,
            onManualUnlock: controller.clearPendingPromptManually,
          ),
        if (showPlanFollowup)
          AiPlanFollowupBar(
            busy: state.isActionLoading || state.isSending,
            onExecuteBuild: () => _executePlanInBuild(lastAssistant),
            onExecuteInWorktree: session.projectId > 0
                ? () => _executePlanInWorktree(lastAssistant)
                : null,
            onDismiss: () => _updateScreenState(
              () => _dismissedPlanFollowupId = lastAssistant.id,
            ),
          ),
        if (isHoxi &&
            session != null &&
            _activeAtMentionQuery != null &&
            _activeAtMentionQuery!.isNotEmpty)
          CodeAtFileMentionBar(
            query: _activeAtMentionQuery!,
            onSearch: controller.searchWorkspaceFiles,
            onPickPath: (path) {
              _setInputText(replaceActiveAtMention(_inputController.text, path));
              _updateScreenState(() => _activeAtMentionQuery = null);
            },
          ),
        if (session != null && state.isAiThinking)
          AiComposerDiffShelf(
            changedFiles: state.activeTurnChangedFiles,
            changedFileStats: state.activeTurnChangedFileStats,
            additions: state.activeTurnDiffAdditions,
            deletions: state.activeTurnDiffDeletions,
            todos: state.activeTurnTodos,
            onOpenGitReview: _openGitReview,
            onOpenFileDiff: _openFileDiff,
          ),
        if (isHoxi && session != null && state.contextTotalTokens > 0)
          Padding(
            padding: const EdgeInsets.fromLTRB(14, 0, 14, 4),
            child: Align(
              alignment: Alignment.centerRight,
              child: AiContextWatermarkPill(
                inputTokens: state.contextInputTokens,
                cachedTokens: state.contextCachedTokens,
                outputTokens: state.contextOutputTokens,
                totalTokens: state.contextTotalTokens,
              ),
            ),
          ),
        CodeInstructionComposer(
          controller: _inputController,
          focusNode: _focusNode,
          enabled:
              session != null &&
              !state.isDevelopmentClosed &&
              !composerLockedByRecovery,
          closed: state.isDevelopmentClosed,
          options: _instructionOptions,
          onOptionsChanged: (options) =>
              _updateScreenState(() => _instructionOptions = options),
          modelLabel: composerModelLabel,
          reasoningEffort: composerEffort,
          onSelectModel: _openModelSelector,
          pendingImageDataUrl: _pendingImageDataUrl,
          onClearPendingImage: () =>
              _updateScreenState(() => _pendingImageDataUrl = null),
          pendingDocuments: _pendingDocuments,
          onRemovePendingDocument: (doc) => _updateScreenState(
            () => _pendingDocuments = _pendingDocuments
                .where((d) => !identical(d, doc))
                .toList(),
          ),
          onPickDocument: _pickLocalDocument,
          attachedFiles: _attachedFiles,
          onRemoveAttachedFile: (file) => _updateScreenState(
            () => _attachedFiles = _attachedFiles
                .where((f) => f != file)
                .toList(),
          ),
          selectedSkill: state.selectedSkill,
          onClearSelectedSkill: () => controller.selectComposerSkill(null),
          onPickSkill: _pickWorkspaceSkill,
          onTakePhoto: () => _pickImage(ImageSource.camera),
          onPickFromGallery: () => _pickImage(ImageSource.gallery),
          onPickWorkspaceFile: _pickWorkspaceFile,
          onSend: () => _sendMessage(),
          isRunning: session != null && state.isAiThinking,
          isStopping: state.isActionLoading,
          onStop: _confirmStop,
          agentMode: state.agentMode,
          onAgentModeChanged: controller.setAgentMode,
          showModeSwitcher: isHoxi && !isWorkAppMode,
          canSteer: isHoxi && (session?.canSteer ?? false),
          onSteerSend: () => _sendMessage(bypassQueue: true),
        ),
      ],
    );
  }
}
