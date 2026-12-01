import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../../core/navigation/navigation_guard.dart';
import '../../../../core/storage/active_node_provider.dart';
import '../../../../core/storage/storage_service.dart';
import '../../../../shared/models/task_attention.dart';
import '../../data/task_attention_repository.dart';
import '../controllers/ai_workspace_controller.dart';
import '../controllers/code_attention_controller.dart';
import '../controllers/workspace_screen_visibility.dart';
import 'code_approval_collapsed_pill.dart';
import 'code_approval_floating_card.dart';
import 'code_attention_action_helper.dart';

/// Orders pending approvals for floating presentation:
/// 1. Undismissed (newly arrived) items first;
/// 2. Critical risk (`severity == 'error'`) before warnings;
/// 3. Earliest timeout (`expiresAt`) first;
/// 4. Newest `updatedAt` first.
List<TaskAttention> sortFloatingApprovalItems(
  List<TaskAttention> items, {
  Set<String> dismissedIds = const <String>{},
}) {
  final sorted = List<TaskAttention>.of(items);
  sorted.sort((a, b) {
    final aFresh = !dismissedIds.contains(a.id);
    final bFresh = !dismissedIds.contains(b.id);
    if (aFresh != bFresh) return aFresh ? -1 : 1;
    if (a.isCritical != b.isCritical) return a.isCritical ? -1 : 1;
    if (a.expiresAt != null || b.expiresAt != null) {
      if (a.expiresAt == null) return 1;
      if (b.expiresAt == null) return -1;
      final cmp = a.expiresAt!.compareTo(b.expiresAt!);
      if (cmp != 0) return cmp;
    }
    final aTime = a.updatedAt ?? DateTime.fromMillisecondsSinceEpoch(0);
    final bTime = b.updatedAt ?? DateTime.fromMillisecondsSinceEpoch(0);
    return bTime.compareTo(aTime);
  });
  return sorted;
}

/// Root-level non-blocking security approval overlay shared across commercial,
/// China-console, and open-source `Hoxi Remote` entrypoints.
///
/// Always keeps [child] in a stable [Stack] so appearing/disappearing approval
/// banners never remount the navigator subtree or lose form/scroll state.
class CodeApprovalFloatingOverlay extends StatelessWidget {
  const CodeApprovalFloatingOverlay({
    super.key,
    required this.child,
    this.actionArmDelay = const Duration(milliseconds: 450),
    this.foregroundPollInterval = const Duration(seconds: 10),
  });

  final Widget child;

  /// Short grace delay after a card appears/changes before approve/reject taps
  /// are accepted, guarding against accidental taps while typing or scrolling.
  final Duration actionArmDelay;

  /// Optional lightweight foreground poll interval while connected to a dev
  /// node (covers LAN / no-push setups). Set to `null` to disable polling.
  final Duration? foregroundPollInterval;

  @override
  Widget build(BuildContext context) {
    return Stack(
      fit: StackFit.expand,
      children: [
        child,
        _CodeApprovalOverlayLayer(
          actionArmDelay: actionArmDelay,
          foregroundPollInterval: foregroundPollInterval,
        ),
      ],
    );
  }
}

class _CodeApprovalOverlayLayer extends ConsumerStatefulWidget {
  const _CodeApprovalOverlayLayer({
    required this.actionArmDelay,
    required this.foregroundPollInterval,
  });

  final Duration actionArmDelay;
  final Duration? foregroundPollInterval;

  @override
  ConsumerState<_CodeApprovalOverlayLayer> createState() =>
      _CodeApprovalOverlayLayerState();
}

class _CodeApprovalOverlayLayerState
    extends ConsumerState<_CodeApprovalOverlayLayer>
    with WidgetsBindingObserver {
  String? _activeNodeKey;
  String? _seededNodeKey;
  final Set<String> _seenIds = <String>{};
  final Set<String> _dismissedIds = <String>{};
  bool _manuallyExpanded = false;
  bool _actionsArmed = false;
  bool _actionFlowActive = false;
  bool _confirmDialogOpen = false;
  String? _armedCardId;
  bool _isAppResumed = true;
  Timer? _armTimer;
  Timer? _pollTimer;

  static const Set<String> _suppressedRoutePrefixes = <String>{
    '/qr_scanner',
    '/login',
    '/add_node',
  };

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    WorkspaceScreenVisibility.enterInAppApprovalOverlay(this);
    WorkspaceScreenVisibility.revision.addListener(_onVisibilityChanged);
    AppNavigationGuard.routeRevision.addListener(_onVisibilityChanged);
    final nodeKey = _currentNodeKey();
    _activeNodeKey = nodeKey;
    final initialState = ref.read(codeAttentionControllerProvider);
    _ingestAttentionState(nodeKey, initialState, allowSetState: false);
    _syncForegroundPoll(initialState);
  }

  @override
  void dispose() {
    _armTimer?.cancel();
    _pollTimer?.cancel();
    WorkspaceScreenVisibility.revision.removeListener(_onVisibilityChanged);
    AppNavigationGuard.routeRevision.removeListener(_onVisibilityChanged);
    WorkspaceScreenVisibility.leaveInAppApprovalOverlay(this);
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    final resumed = state == AppLifecycleState.resumed;
    _isAppResumed = resumed;
    if (resumed) {
      if (_isConnectedDevNode) {
        unawaited(
          ref.read(codeAttentionControllerProvider.notifier).reloadSilently(),
        );
      }
      _syncForegroundPoll(ref.read(codeAttentionControllerProvider));
    } else {
      _pollTimer?.cancel();
      _pollTimer = null;
    }
  }

  bool get _isConnectedDevNode =>
      StorageService.activeNodeContext.isConnected &&
      !StorageService.isActiveBusinessService;

  String _currentNodeKey() {
    final ctx = StorageService.activeNodeContext;
    return '${ctx.generation}|${ctx.url ?? ''}';
  }

  bool _isSuppressedRoute() {
    final path = AppNavigationGuard.currentLocationPath ?? '';
    if (path.isEmpty) return false;
    return _suppressedRoutePrefixes.any(
      (prefix) => path == prefix || path.startsWith('$prefix/'),
    );
  }

  void _onVisibilityChanged() {
    if (!mounted) return;
    if (!WorkspaceScreenVisibility.isViewingAttention) {
      _syncForegroundPoll(ref.read(codeAttentionControllerProvider));
    }
    setState(() {});
  }

  void _resetForNode(String nodeKey) {
    _activeNodeKey = nodeKey;
    _seededNodeKey = null;
    _seenIds.clear();
    _dismissedIds.clear();
    _manuallyExpanded = false;
    _armedCardId = null;
    _actionsArmed = false;
    _armTimer?.cancel();
    _pollTimer?.cancel();
    _pollTimer = null;
  }

  void _ingestAttentionState(
    String nodeKey,
    CodeAttentionState next, {
    required bool allowSetState,
  }) {
    if (!_isConnectedDevNode) return;
    if (next.isLoading || next.errorMessage != null) return;
    final currentIds = next.items.map((e) => e.id).toSet();

    if (_seededNodeKey != nodeKey) {
      _seededNodeKey = nodeKey;
      _seenIds
        ..clear()
        ..addAll(currentIds);
      // Cold-start / node-switch backlog starts collapsed as a calm top pill.
      _dismissedIds
        ..clear()
        ..addAll(currentIds);
      _manuallyExpanded = false;
      return;
    }

    if (currentIds.isEmpty) {
      final hadState =
          _seenIds.isNotEmpty || _dismissedIds.isNotEmpty || _manuallyExpanded;
      _seenIds.clear();
      _dismissedIds.clear();
      _manuallyExpanded = false;
      _armedCardId = null;
      _actionsArmed = false;
      _armTimer?.cancel();
      if (allowSetState && hadState && mounted) setState(() {});
      return;
    }

    var arrivedVisibleNew = false;
    for (final item in next.items) {
      if (_seenIds.add(item.id)) {
        final alreadyHandledOnScreen =
            WorkspaceScreenVisibility.isViewingAttention ||
            WorkspaceScreenVisibility.isViewingSession(item.sessionId);
        if (alreadyHandledOnScreen) {
          _dismissedIds.add(item.id);
        } else {
          arrivedVisibleNew = true;
        }
      }
    }
    _seenIds.retainAll(currentIds);
    _dismissedIds.retainAll(currentIds);

    if (arrivedVisibleNew && allowSetState && mounted) {
      setState(() {});
    }
  }

  void _syncForegroundPoll(CodeAttentionState state) {
    final interval = widget.foregroundPollInterval;
    if (interval == null ||
        !_isAppResumed ||
        !_isConnectedDevNode ||
        state.isLoading ||
        state.errorMessage != null) {
      _pollTimer?.cancel();
      _pollTimer = null;
      return;
    }
    if (_pollTimer?.isActive == true) return;
    _pollTimer = Timer(interval, () {
      _pollTimer = null;
      if (!mounted || !_isAppResumed || !_isConnectedDevNode) return;
      if (!WorkspaceScreenVisibility.isViewingAttention) {
        unawaited(
          ref.read(codeAttentionControllerProvider.notifier).reloadSilently(),
        );
      }
    });
  }

  void _syncActionArming(String? activeExpandedCardId) {
    if (activeExpandedCardId == null) {
      _armTimer?.cancel();
      _armTimer = null;
      _armedCardId = null;
      _actionsArmed = false;
      return;
    }
    if (_armedCardId == activeExpandedCardId) return;
    _armedCardId = activeExpandedCardId;
    _armTimer?.cancel();
    if (widget.actionArmDelay <= Duration.zero) {
      _actionsArmed = true;
      return;
    }
    _actionsArmed = false;
    _armTimer = Timer(widget.actionArmDelay, () {
      if (!mounted || _armedCardId != activeExpandedCardId) return;
      setState(() => _actionsArmed = true);
    });
  }

  BuildContext? _resolveNavigatorContext(BuildContext context) {
    final rootCtx = AppNavigationGuard.rootNavigatorContext;
    if (rootCtx != null && rootCtx.mounted) return rootCtx;
    if (Navigator.maybeOf(context) != null) return context;
    return null;
  }

  Future<void> _handleExecuteAction(
    TaskAttention attention,
    TaskAttentionAction action,
  ) async {
    if (_actionFlowActive) return;
    _actionFlowActive = true;
    final needsConfirmDialog =
        action.type != 'open_session' && action.requiresConfirmation;
    if (needsConfirmDialog && mounted) {
      setState(() => _confirmDialogOpen = true);
    }
    try {
      final navCtx = _resolveNavigatorContext(context);
      if (action.type == 'open_session') {
        if (navCtx != null) {
          await openCodeAttentionSession(navCtx, ref, attention.sessionId);
        }
        return;
      }
      final dialogCtx = navCtx ?? context;
      if (!dialogCtx.mounted) return;
      await executeCodeAttentionActionWithFeedback(
        context: dialogCtx,
        ref: ref,
        attention: attention,
        action: action,
      );
    } finally {
      _actionFlowActive = false;
      if (_confirmDialogOpen && mounted) {
        setState(() => _confirmDialogOpen = false);
      }
    }
  }

  Future<void> _handleSelectQuestionOption(
    TaskAttention attention,
    String option,
  ) async {
    final approveAction = attention.actions
        .where((a) => a.type == 'approve')
        .firstOrNull;
    if (approveAction == null) return;
    final answered = TaskAttentionRepository.withQuestionAnswer(
      approveAction,
      option,
    );
    await _handleExecuteAction(attention, answered);
  }

  Future<void> _handleOpenSession(int sessionId) async {
    final navCtx = _resolveNavigatorContext(context);
    if (navCtx == null || !navCtx.mounted) return;
    await openCodeAttentionSession(navCtx, ref, sessionId);
  }

  Future<void> _handleOpenList() async {
    final navCtx = _resolveNavigatorContext(context);
    if (navCtx == null || !navCtx.mounted) return;
    await openCodeAttentionList(navCtx, ref);
  }

  void _minimizeItems(List<TaskAttention> visibleItems) {
    setState(() {
      for (final item in visibleItems) {
        _dismissedIds.add(item.id);
      }
      _manuallyExpanded = false;
    });
  }

  @override
  Widget build(BuildContext context) {
    ref.watch(activeNodeGenerationProvider);
    final nodeKey = _currentNodeKey();
    if (_activeNodeKey != nodeKey) {
      _resetForNode(nodeKey);
    }

    ref.listen<CodeAttentionState>(codeAttentionControllerProvider, (
      previous,
      next,
    ) {
      _ingestAttentionState(_currentNodeKey(), next, allowSetState: true);
      _syncForegroundPoll(next);
    });

    final attentionState = _isConnectedDevNode
        ? ref.watch(codeAttentionControllerProvider)
        : const CodeAttentionState(isLoading: false);

    if (_isConnectedDevNode &&
        _seededNodeKey != nodeKey &&
        !attentionState.isLoading &&
        attentionState.errorMessage == null) {
      _ingestAttentionState(nodeKey, attentionState, allowSetState: false);
      _syncForegroundPoll(attentionState);
    }

    final shouldSuppress =
        !_isConnectedDevNode ||
        _confirmDialogOpen ||
        WorkspaceScreenVisibility.isViewingAttention ||
        WorkspaceScreenVisibility.isApprovalOverlaySuppressed ||
        _isSuppressedRoute();

    final visibleItems = shouldSuppress
        ? const <TaskAttention>[]
        : sortFloatingApprovalItems(
            attentionState.items
                .where(
                  (item) => !WorkspaceScreenVisibility.isViewingSession(
                    item.sessionId,
                  ),
                )
                .toList(),
            dismissedIds: _dismissedIds,
          );

    if (visibleItems.isEmpty) {
      _syncActionArming(null);
      return const SizedBox.shrink();
    }

    final hasUndismissed = visibleItems.any(
      (item) => !_dismissedIds.contains(item.id),
    );
    final showExpandedCard = hasUndismissed || _manuallyExpanded;
    final primary = visibleItems.first;
    _syncActionArming(showExpandedCard ? primary.id : null);

    final workspace = showExpandedCard
        ? ref.watch(aiWorkspaceControllerProvider)
        : const AiWorkspaceState();
    final contextLabel = showExpandedCard
        ? resolveCodeAttentionContextLabel(context, primary, workspace)
        : '';

    final topPadding = MediaQuery.maybePaddingOf(context)?.top ?? 0.0;

    return Positioned(
      top: topPadding + 8,
      left: 12,
      right: 12,
      child: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 520),
          child: AnimatedSwitcher(
            duration: const Duration(milliseconds: 220),
            switchInCurve: Curves.easeOutCubic,
            switchOutCurve: Curves.easeInCubic,
            transitionBuilder: (child, animation) => FadeTransition(
              opacity: animation,
              child: SlideTransition(
                position: Tween<Offset>(
                  begin: const Offset(0, -0.18),
                  end: Offset.zero,
                ).animate(animation),
                child: child,
              ),
            ),
            child: showExpandedCard
                ? Dismissible(
                    key: ValueKey('approval_dismiss_${primary.id}'),
                    direction: DismissDirection.up,
                    onDismissed: (_) => _minimizeItems(visibleItems),
                    child: CodeApprovalFloatingCard(
                      attention: primary,
                      contextLabel: contextLabel,
                      totalCount: visibleItems.length,
                      actionKey: attentionState.actionKey,
                      actionsArmed: _actionsArmed,
                      onExecuteAction: (action) =>
                          unawaited(_handleExecuteAction(primary, action)),
                      onSelectQuestionOption: (option) => unawaited(
                        _handleSelectQuestionOption(primary, option),
                      ),
                      onOpenSession: () =>
                          unawaited(_handleOpenSession(primary.sessionId)),
                      onOpenList: () => unawaited(_handleOpenList()),
                      onMinimize: () => _minimizeItems(visibleItems),
                    ),
                  )
                : CodeApprovalCollapsedPill(
                    key: ValueKey(
                      'approval_pill_${visibleItems.length}_${visibleItems.any((e) => e.isCritical)}',
                    ),
                    count: visibleItems.length,
                    hasCritical: visibleItems.any((e) => e.isCritical),
                    onExpand: () => setState(() => _manuallyExpanded = true),
                    onOpenList: () => unawaited(_handleOpenList()),
                  ),
          ),
        ),
      ),
    );
  }
}
