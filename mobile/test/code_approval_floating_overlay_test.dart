import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/navigation/navigation_guard.dart';
import 'package:hoxi/core/storage/server_connection.dart';
import 'package:hoxi/core/storage/storage_service.dart';
import 'package:hoxi/features/ai_workspace/data/task_attention_repository.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/ai_workspace_controller.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/code_attention_controller.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/workspace_screen_visibility.dart';
import 'package:hoxi/features/ai_workspace/presentation/screens/code_attention_screen.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_approval_floating_overlay.dart';
import 'package:hoxi/shared/models/task_attention.dart';
import 'package:shared_preferences/shared_preferences.dart';

class _TestAttentionController extends CodeAttentionController {
  _TestAttentionController(this._initial);

  final CodeAttentionState _initial;
  final List<({TaskAttention attention, TaskAttentionAction action})> executed =
      [];

  @override
  CodeAttentionState build() => _initial;

  void emit(CodeAttentionState next) => state = next;

  @override
  Future<void> load() async {}

  @override
  Future<void> reloadSilently() async {}

  @override
  Future<bool> execute(
    TaskAttention attention,
    TaskAttentionAction action,
  ) async {
    executed.add((attention: attention, action: action));
    state = state.copyWith(
      items: state.items.where((i) => i.id != attention.id).toList(),
      clearAction: true,
    );
    return true;
  }
}

class _TestWorkspaceController extends AiWorkspaceController {
  _TestWorkspaceController([this._initial = const AiWorkspaceState()]);

  final AiWorkspaceState _initial;

  @override
  AiWorkspaceState build() => _initial;
}

TaskAttention _permAttention({
  required String id,
  required int sessionId,
  String severity = 'warning',
  String title = '安全确认 · bash',
  String summary = 'flutter test --no-pub',
  String reasonCode = '',
  bool isPatch = false,
  bool approveRequiresConfirmation = false,
  DateTime? expiresAt,
}) {
  return TaskAttention(
    id: id,
    type: 'approval_pending',
    severity: severity,
    title: title,
    summary: summary,
    sessionId: sessionId,
    taskId: sessionId,
    approvalId: sessionId,
    updatedAt: DateTime(2026, 11, 29, 6, 0),
    expiresAt: expiresAt,
    reasonCode: reasonCode,
    isPatch: isPatch,
    actions: [
      if (!isPatch)
        TaskAttentionAction(
          type: 'approve',
          label: '允许执行',
          method: 'POST',
          path: '/api/hoxi/permission/$id/reply',
          requiresConfirmation: approveRequiresConfirmation,
        ),
      TaskAttentionAction(
        type: 'reject',
        label: '拒绝',
        method: 'POST',
        path: '/api/hoxi/permission/$id/reply?reject=1',
        requiresConfirmation: false,
      ),
      const TaskAttentionAction(
        type: 'open_session',
        label: '打开会话',
        method: '',
        path: '',
        requiresConfirmation: false,
      ),
    ],
  );
}

TaskAttention _questionAttention({
  required String id,
  required int sessionId,
  required List<String> options,
  bool isPlanConsent = false,
  bool isComplexQuestion = false,
}) {
  return TaskAttention(
    id: id,
    type: 'approval_pending',
    severity: 'warning',
    title: isPlanConsent ? '执行计划待确认' : '待回答问题',
    summary: '请选择数据库迁移策略',
    sessionId: sessionId,
    taskId: sessionId,
    approvalId: sessionId,
    updatedAt: DateTime(2026, 11, 29, 6, 0),
    questionOptions: options,
    questionText: '请选择数据库迁移策略',
    isPlanConsent: isPlanConsent,
    isComplexQuestion: isComplexQuestion,
    actions: [
      TaskAttentionAction(
        type: 'approve',
        label: options.isNotEmpty ? '选择「${options.first}」' : '确认回答',
        method: 'POST',
        path: '/api/hoxi/question/$id/reply?count=1',
        requiresConfirmation: false,
      ),
      const TaskAttentionAction(
        type: 'open_session',
        label: '打开会话选择',
        method: '',
        path: '',
        requiresConfirmation: false,
      ),
      TaskAttentionAction(
        type: 'reject',
        label: '跳过问题',
        method: 'POST',
        path: '/api/hoxi/question/$id/reject',
        requiresConfirmation: false,
      ),
    ],
  );
}

Future<void> _activateHoxiNode() async {
  final conn = ServerConnection(
    id: 'hoxi_test_node',
    name: 'Mac Studio',
    url: 'http://127.0.0.1:5417',
    entrance: '',
    token: 'tok',
    nodeType: 'hoxi',
    lastConnectedAt: DateTime(2026, 11, 29),
  );
  await StorageService.saveServerConnection(conn);
  await StorageService.activateServer(conn);
}

Widget _wrapOverlay({
  required _TestAttentionController attentionCtrl,
  _TestWorkspaceController? workspaceCtrl,
  Duration actionArmDelay = Duration.zero,
  bool wrapOutsideNavigator = false,
}) {
  final overrides = [
    codeAttentionControllerProvider.overrideWith(() => attentionCtrl),
    aiWorkspaceControllerProvider.overrideWith(
      () => workspaceCtrl ?? _TestWorkspaceController(),
    ),
  ];
  if (wrapOutsideNavigator) {
    final router = AppNavigationGuard.bindRouter(
      GoRouter(
        routes: [
          GoRoute(
            path: '/',
            builder: (_, _) =>
                const Scaffold(body: Center(child: Text('Main Body'))),
          ),
        ],
      ),
    );
    return ProviderScope(
      overrides: overrides,
      child: MaterialApp.router(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        routerConfig: router,
        builder: (context, child) => CodeApprovalFloatingOverlay(
          actionArmDelay: actionArmDelay,
          foregroundPollInterval: null,
          child: child ?? const SizedBox.shrink(),
        ),
      ),
    );
  }
  return ProviderScope(
    overrides: overrides,
    child: MaterialApp(
      locale: const Locale('zh'),
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      home: CodeApprovalFloatingOverlay(
        actionArmDelay: actionArmDelay,
        foregroundPollInterval: null,
        child: const Scaffold(body: Center(child: Text('Main Body'))),
      ),
    ),
  );
}

class _ControlledAttentionRepository implements TaskAttentionRepository {
  final List<Completer<List<TaskAttention>>> listCompleters = [];
  List<TaskAttention> serverItems = const [];
  final List<TaskAttentionAction> executedActions = [];

  @override
  Future<List<TaskAttention>> list() {
    if (listCompleters.isNotEmpty) {
      return listCompleters.removeAt(0).future;
    }
    return Future<List<TaskAttention>>.value(serverItems);
  }

  @override
  Future<void> execute(
    TaskAttentionAction action, {
    String? clientRequestId,
  }) async {
    executedActions.add(action);
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  setUp(() async {
    SharedPreferences.setMockInitialValues({});
    FlutterSecureStorage.setMockInitialValues({});
    await StorageService.init();
    AppNavigationGuard.resetForTesting();
    WorkspaceScreenVisibility.resetForTesting();
    await _activateHoxiNode();
  });

  tearDown(() async {
    await StorageService.clearActiveServer();
    WorkspaceScreenVisibility.resetForTesting();
    AppNavigationGuard.resetForTesting();
  });

  test('sortFloatingApprovalItems prioritizes fresh, critical, and soonest expiry', () {
    final now = DateTime(2026, 11, 29, 6, 0);
    final oldCritical = _permAttention(
      id: 'old_crit',
      sessionId: 1,
      severity: 'error',
      expiresAt: now.add(const Duration(seconds: 30)),
    );
    final freshWarningLate = _permAttention(
      id: 'fresh_warn_late',
      sessionId: 2,
      expiresAt: now.add(const Duration(minutes: 5)),
    );
    final freshWarningSoon = _permAttention(
      id: 'fresh_warn_soon',
      sessionId: 3,
      expiresAt: now.add(const Duration(seconds: 40)),
    );
    final freshCritical = _permAttention(
      id: 'fresh_crit',
      sessionId: 4,
      severity: 'error',
      expiresAt: now.add(const Duration(minutes: 2)),
    );

    final ordered = sortFloatingApprovalItems(
      [oldCritical, freshWarningLate, freshWarningSoon, freshCritical],
      dismissedIds: const {'old_crit'},
    );

    expect(
      ordered.map((e) => e.id).toList(),
      ['fresh_crit', 'fresh_warn_soon', 'fresh_warn_late', 'old_crit'],
    );
  });

  testWidgets(
    'cold-start backlog renders calm pill, expands on tap, minimizes back, and jumps to full list',
    (tester) async {
      final normal = _permAttention(
        id: 'hoxi_perm:normal_1',
        sessionId: 10,
        summary: 'dart format .',
      );
      final critical = _permAttention(
        id: 'hoxi_perm:crit_1',
        sessionId: 11,
        severity: 'error',
        summary: 'rm -rf dist/',
        reasonCode: 'destructive',
      );
      final ctrl = _TestAttentionController(
        CodeAttentionState(isLoading: false, items: [normal, critical]),
      );

      await tester.pumpWidget(_wrapOverlay(attentionCtrl: ctrl));
      await tester.pumpAndSettle();

      // Cold-start backlog starts collapsed as a pill instead of a surprise popup.
      expect(
        find.byKey(const ValueKey('approval_overlay_collapsed_pill')),
        findsOneWidget,
      );
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);
      expect(find.text('2 项安全确认待处理'), findsOneWidget);

      // Tapping pill expands floating card, prioritizing the critical item first.
      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_pill_expand_button')),
      );
      await tester.pumpAndSettle();

      expect(
        find.byKey(const ValueKey('approval_overlay_card')),
        findsOneWidget,
      );
      expect(find.text('高危拦截'), findsOneWidget);
      expect(find.text('破坏性指令'), findsOneWidget);
      expect(find.text('rm -rf dist/'), findsOneWidget);
      expect(find.text('还有 1 项'), findsOneWidget);
      expect(find.text('查看全部 (2)'), findsOneWidget);

      // Minimize button collapses card back into the top pill.
      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_minimize_button')),
      );
      await tester.pumpAndSettle();
      expect(
        find.byKey(const ValueKey('approval_overlay_collapsed_pill')),
        findsOneWidget,
      );

      // Tapping the list chevron opens CodeAttentionScreen and suppresses overlay.
      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_pill_list_button')),
      );
      await tester.pumpAndSettle();

      expect(find.byType(CodeAttentionScreen), findsOneWidget);
      expect(
        find.byKey(const ValueKey('approval_overlay_collapsed_pill')),
        findsNothing,
      );
    },
  );

  testWidgets(
    'new normal approval auto-pops card, blocks accidental tap during arm delay, then approves in one tap',
    (tester) async {
      final ctrl = _TestAttentionController(
        const CodeAttentionState(isLoading: false, items: []),
      );
      final wsCtrl = _TestWorkspaceController(
        AiWorkspaceState(
          projects: const [
            CodeProject(
              id: 7,
              name: 'hoxi-client',
              description: '',
              workDir: '/repo/client',
            ),
          ],
          sessions: const [
            AiDevSession(
              id: 42,
              userId: 1,
              projectId: 7,
              title: '修复登录鉴权',
              agentName: 'native',
              workDir: '/repo/client',
              sourceWorkDir: '/repo/client',
              worktreeBranch: '',
              isolationMode: 'local',
              status: 'active',
              currentStage: 'awaiting_approval',
              approvalPolicy: 'safe_auto',
              lastTaskId: 42,
              currentTaskTitle: '修复登录鉴权',
              createdAt: null,
              updatedAt: null,
              lastInstructionAt: null,
            ),
          ],
        ),
      );

      await tester.pumpWidget(
        _wrapOverlay(
          attentionCtrl: ctrl,
          workspaceCtrl: wsCtrl,
          actionArmDelay: const Duration(milliseconds: 450),
        ),
      );
      await tester.pump();
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);

      // Emit a newly arrived approval.
      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [
            _permAttention(
              id: 'hoxi_perm:new_1',
              sessionId: 42,
              summary: 'flutter test test/auth_test.dart',
            ),
          ],
        ),
      );
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 200));

      expect(
        find.byKey(const ValueKey('approval_overlay_card')),
        findsOneWidget,
      );
      expect(find.text('hoxi-client · 修复登录鉴权'), findsOneWidget);

      // Tap during the 450ms anti-accidental-tap guard: must be ignored.
      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_approve_button')),
      );
      await tester.pump();
      expect(ctrl.executed, isEmpty);

      // Wait until armed (>450ms elapsed), then tap approve -> executes directly and clears card.
      await tester.pump(const Duration(milliseconds: 300));
      await tester.pump();
      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_approve_button')),
      );
      await tester.pumpAndSettle();

      expect(ctrl.executed, hasLength(1));
      expect(ctrl.executed.single.action.type, 'approve');
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);
    },
  );

  testWidgets(
    'critical approval expands full command and executes directly without a second confirmation dialog',
    (tester) async {
      final ctrl = _TestAttentionController(
        const CodeAttentionState(isLoading: false, items: []),
      );
      await tester.pumpWidget(_wrapOverlay(attentionCtrl: ctrl));
      await tester.pump();

      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [
            _permAttention(
              id: 'hoxi_perm:crit_rm',
              sessionId: 8,
              severity: 'error',
              summary: 'git push --force origin main',
              reasonCode: 'destructive',
            ),
          ],
        ),
      );
      await tester.pumpAndSettle();

      expect(find.text('高危拦截'), findsOneWidget);
      expect(find.text('git push --force origin main'), findsOneWidget);

      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_approve_button')),
      );
      await tester.pumpAndSettle();

      expect(find.byType(AlertDialog), findsNothing);
      expect(ctrl.executed, hasLength(1));
      expect(ctrl.executed.single.attention.id, 'hoxi_perm:crit_rm');
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);
    },
  );

  testWidgets(
    'server-flagged confirmation dialog hides floating card while open so it never covers the dialog',
    (tester) async {
      final ctrl = _TestAttentionController(
        const CodeAttentionState(isLoading: false, items: []),
      );
      await tester.pumpWidget(
        _wrapOverlay(attentionCtrl: ctrl, wrapOutsideNavigator: true),
      );
      await tester.pump();

      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [
            _permAttention(
              id: 'gopanel:req_confirm',
              sessionId: 9,
              summary: 'restart nginx',
              approveRequiresConfirmation: true,
            ),
          ],
        ),
      );
      await tester.pumpAndSettle();

      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_approve_button')),
      );
      await tester.pumpAndSettle();

      // Dialog is visible and floating card is hidden so it cannot cover the dialog.
      expect(find.byType(AlertDialog), findsOneWidget);
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);
      expect(ctrl.executed, isEmpty);

      // Cancelling restores the floating card.
      await tester.tap(find.text('取消'));
      await tester.pumpAndSettle();
      expect(find.byType(AlertDialog), findsNothing);
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsOneWidget);
      expect(ctrl.executed, isEmpty);

      // Confirming executes the action and clears the card.
      await tester.tap(
        find.byKey(const ValueKey('approval_overlay_approve_button')),
      );
      await tester.pumpAndSettle();
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);
      await tester.tap(find.text('确认'));
      await tester.pumpAndSettle();

      expect(ctrl.executed, hasLength(1));
      expect(ctrl.executed.single.attention.id, 'gopanel:req_confirm');
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);
    },
  );

  test(
    'CodeAttentionController drops stale load and syncItems snapshots after execute',
    () async {
      final repo = _ControlledAttentionRepository();
      final item = _permAttention(id: 'hoxi_perm:race_1', sessionId: 12);
      final staleLoad = Completer<List<TaskAttention>>();
      repo.listCompleters.add(staleLoad);
      repo.serverItems = const [];

      final container = ProviderContainer(
        overrides: [
          codeAttentionRepositoryProvider.overrideWithValue(repo),
          aiWorkspaceControllerProvider.overrideWith(
            () => _TestWorkspaceController(),
          ),
        ],
      );
      addTearDown(container.dispose);

      // Seed initial item and kick off an in-flight reload that will finish late.
      final notifier = container.read(codeAttentionControllerProvider.notifier);
      notifier.syncItems([item]);
      final inFlightReload = notifier.reloadSilently();

      // User confirms the approval before the stale reload returns.
      final ok = await notifier.execute(item, item.actions.first);
      expect(ok, isTrue);
      expect(container.read(codeAttentionControllerProvider).items, isEmpty);

      // Stale in-flight reload returns the old item: must be ignored.
      staleLoad.complete([item]);
      await inFlightReload;
      expect(container.read(codeAttentionControllerProvider).items, isEmpty);

      // Stale TaskCenterController syncItems returns the old item: must be filtered.
      notifier.syncItems([item]);
      expect(container.read(codeAttentionControllerProvider).items, isEmpty);
    },
  );

  testWidgets(
    'patch reviews, complex questions, and simple choice questions enforce risk-tiered actions',
    (tester) async {
      final ctrl = _TestAttentionController(
        const CodeAttentionState(isLoading: false, items: []),
      );
      await tester.pumpWidget(_wrapOverlay(attentionCtrl: ctrl));
      await tester.pump();

      // 1. Patch approval: must NEVER render direct approve button.
      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [
            _permAttention(
              id: 'hoxi_perm:patch_1',
              sessionId: 21,
              severity: 'error',
              title: 'apply_patch',
              summary: '.env.production',
              reasonCode: 'patch_secret',
              isPatch: true,
            ),
          ],
        ),
      );
      await tester.pumpAndSettle();
      expect(
        find.byKey(const ValueKey('approval_overlay_approve_button')),
        findsNothing,
      );
      expect(
        find.byKey(const ValueKey('approval_overlay_review_patch_button')),
        findsOneWidget,
      );
      expect(
        find.byKey(const ValueKey('approval_overlay_reject_button')),
        findsOneWidget,
      );

      // 2. Plan consent / complex question: routes to session, no blind approve.
      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [
            _questionAttention(
              id: 'hoxi_question:plan_1',
              sessionId: 22,
              options: const ['开始执行', '重新规划'],
              isPlanConsent: true,
              isComplexQuestion: true,
            ),
          ],
        ),
      );
      await tester.pumpAndSettle();
      expect(
        find.byKey(const ValueKey('approval_overlay_answer_in_session_button')),
        findsOneWidget,
      );
      expect(
        find.byKey(const ValueKey('approval_overlay_option_0')),
        findsNothing,
      );

      // 3. Simple single-choice question: lets user pick option 2 directly.
      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [
            _questionAttention(
              id: 'hoxi_question:simple_1',
              sessionId: 23,
              options: const ['保留旧表', '重建开发库'],
            ),
          ],
        ),
      );
      await tester.pumpAndSettle();
      expect(
        find.byKey(const ValueKey('approval_overlay_option_0')),
        findsOneWidget,
      );
      expect(
        find.byKey(const ValueKey('approval_overlay_option_1')),
        findsOneWidget,
      );

      await tester.tap(find.byKey(const ValueKey('approval_overlay_option_1')));
      await tester.pumpAndSettle();

      expect(ctrl.executed, hasLength(1));
      final uri = Uri.parse(ctrl.executed.single.action.path);
      expect(uri.queryParameters['answer'], '重建开发库');
    },
  );

  testWidgets(
    'suppresses approvals for currently viewed session while surfacing other sessions and respecting modal suppressors',
    (tester) async {
      final ctrl = _TestAttentionController(
        const CodeAttentionState(isLoading: false, items: []),
      );
      await tester.pumpWidget(_wrapOverlay(attentionCtrl: ctrl));
      await tester.pump();

      final chatOwner = Object();
      WorkspaceScreenVisibility.enterChat(chatOwner, sessionId: () => 50);

      // Session 50 is currently open: floating card must stay hidden.
      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [_permAttention(id: 'hoxi_perm:s50', sessionId: 50)],
        ),
      );
      await tester.pumpAndSettle();
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);
      expect(
        find.byKey(const ValueKey('approval_overlay_collapsed_pill')),
        findsNothing,
      );

      // Session 51 triggers an approval while viewing Session 50: MUST surface!
      ctrl.emit(
        CodeAttentionState(
          isLoading: false,
          items: [
            _permAttention(id: 'hoxi_perm:s50', sessionId: 50),
            _permAttention(
              id: 'hoxi_perm:s51',
              sessionId: 51,
              summary: 'cargo test',
            ),
          ],
        ),
      );
      await tester.pumpAndSettle();
      expect(
        find.byKey(const ValueKey('approval_overlay_card')),
        findsOneWidget,
      );
      expect(find.text('cargo test'), findsOneWidget);

      // Opening a full-screen suppressor (e.g. QuickInbox / VoiceCall) hides overlay.
      final modalOwner = Object();
      WorkspaceScreenVisibility.enterApprovalSuppressor(modalOwner);
      await tester.pumpAndSettle();
      expect(find.byKey(const ValueKey('approval_overlay_card')), findsNothing);

      WorkspaceScreenVisibility.leaveApprovalSuppressor(modalOwner);
      await tester.pumpAndSettle();
      expect(
        find.byKey(const ValueKey('approval_overlay_card')),
        findsOneWidget,
      );

      WorkspaceScreenVisibility.leaveChat(chatOwner);
    },
  );
}
