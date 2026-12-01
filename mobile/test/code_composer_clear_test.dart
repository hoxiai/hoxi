import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/models/node_skill.dart';
import 'package:hoxi/core/storage/active_node_context.dart';
import 'package:hoxi/core/storage/server_connection.dart';
import 'package:hoxi/core/storage/storage_service.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/models/ai_session_state_info.dart';
import 'package:hoxi/features/ai_workspace/models/code_instruction_options.dart';
import 'package:hoxi/features/ai_workspace/models/code_session_flow.dart';
import 'package:hoxi/features/ai_workspace/models/hoxi_pending_prompt_record.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/ai_composer_draft_helper.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/ai_workspace_controller.dart';
import 'package:hoxi/features/ai_workspace/presentation/screens/ai_chat_screen.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_instruction_composer.dart';
import 'package:hoxi/l10n/gen/app_localizations.dart';
import 'package:hoxi/shared/utils/local_file_bridge.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'support/fake_ai_workspace_queue_repository.dart';

class _ComposerTestWorkspaceRepo extends FakeAiWorkspaceQueueRepository {
  @override
  Future<CodeSessionFlow> getSessionFlow(int sessionId) async =>
      CodeSessionFlow.fromJson(const <String, dynamic>{});
}

class _PendingLockWorkspaceController extends AiWorkspaceController {
  _PendingLockWorkspaceController(this._initial);

  final AiWorkspaceState _initial;
  bool markPendingOnFail = false;

  @override
  AiWorkspaceState build() => _initial;

  @override
  Future<void> resumeConversationStream() async {}

  @override
  Future<void> suspendConversationStream() async {}

  @override
  Future<void> onChatScreenExited() async {}

  @override
  Future<bool> hasPendingPromptForSession(
    int sessionId, {
    ActiveNodeContext? node,
  }) async => markPendingOnFail;

  @override
  Future<bool> sendMessage(
    String text, {
    CodeInstructionOptions options = const CodeInstructionOptions(),
    String? imageDataUrl,
    List<String> attachedFiles = const [],
    List<LocalPickedDocument> localDocuments = const [],
    NodeSkillSelection? skillSelection,
    String? agentMode,
    bool bypassQueue = false,
    bool useComposerSkill = true,
  }) async {
    if (markPendingOnFail) {
      state = state.copyWith(
        pendingPromptRecord: HoxiPendingPromptRecord(
          nodeKey: 'hoxi:https://hoxi.test',
          sessionId: state.currentSession!.id,
          hoxiSessionId: 'ses_7',
          directory: '/work',
          clientRequestId: 'prompt-7-1',
          createdAtMs: 1,
          status: 'admitted',
        ),
      );
    }
    return false;
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  Future<void> initNode({String nodeType = 'gopanel'}) async {
    SharedPreferences.setMockInitialValues({});
    FlutterSecureStorage.setMockInitialValues({});
    await StorageService.init();
    await StorageService.activateServer(
      ServerConnection(
        id: 'node-1',
        name: 'Test Node',
        url: 'https://hoxi.test',
        token: 'tok-test',
        lastConnectedAt: DateTime.utc(2026, 11, 29),
        nodeType: nodeType,
      ),
    );
  }

  TextField findComposerField(WidgetTester tester) => tester.widget<TextField>(
    find.descendant(
      of: find.byType(CodeInstructionComposer),
      matching: find.byType(TextField),
    ),
  );

  testWidgets(
    'AiChatScreen clears input, composing range, and draft immediately before network send completes, prevents double-tap duplicate queue, and preserves newly typed text',
    (tester) async {
      await initNode();
      final repo = _ComposerTestWorkspaceRepo();
      final sendCompleter = Completer<AiInstructionSendResult>();
      repo.pendingSendCompleter = sendCompleter;
      addTearDown(() => unawaited(repo.stream.close()));

      final container = ProviderContainer(
        overrides: [aiWorkspaceRepositoryProvider.overrideWithValue(repo)],
      );
      addTearDown(container.dispose);

      await tester.pumpWidget(
        UncontrolledProviderScope(
          container: container,
          child: const MaterialApp(
            locale: Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: AiChatScreen(),
          ),
        ),
      );
      await tester.pumpAndSettle();

      final controller = findComposerField(tester).controller!;
      // Simulate Chinese IME with active composing region before tapping Send.
      controller.value = const TextEditingValue(
        text: '修复登录跳转问题',
        selection: TextSelection.collapsed(offset: 8),
        composing: TextRange(start: 4, end: 8),
      );
      await tester.pump(const Duration(milliseconds: 450));
      expect(StorageService.getCodeInstructionDraft(7), '修复登录跳转问题');

      final sendBtn = find.byKey(const ValueKey('code_composer_send_button'));
      await tester.tap(sendBtn);
      await tester.pump();

      // Network send is STILL pending, yet input, composing range, and saved draft are already cleared.
      expect(sendCompleter.isCompleted, isFalse);
      expect(controller.text, isEmpty);
      expect(controller.value.composing, TextRange.empty);
      expect(StorageService.getCodeInstructionDraft(7), isEmpty);
      expect(repo.sentCommands, ['修复登录跳转问题']);

      // Rapid second tap while first send is in flight must not enqueue a duplicate.
      await tester.tap(sendBtn);
      await tester.pump();
      expect(container.read(aiWorkspaceControllerProvider).queuedPrompts, isEmpty);
      expect(repo.sentCommands, ['修复登录跳转问题']);

      // User starts typing a new follow-up while first send is still in flight.
      controller.text = '顺便补上单测';
      await tester.pump();

      repo.pendingSendCompleter = null;
      sendCompleter.complete(repo.buildSendResult('修复登录跳转问题'));
      await tester.pump();
      await tester.pump();

      // Completing the first send must NOT wipe the user's new draft text.
      expect(controller.text, '顺便补上单测');
      await tester.pumpWidget(const SizedBox.shrink());
      container.dispose();
    },
  );

  testWidgets(
    'leaving AiChatScreen while send is in flight does not persist sent text back into session draft',
    (tester) async {
      await initNode();
      final repo = _ComposerTestWorkspaceRepo();
      final sendCompleter = Completer<AiInstructionSendResult>();
      repo.pendingSendCompleter = sendCompleter;
      addTearDown(() => unawaited(repo.stream.close()));

      final container = ProviderContainer(
        overrides: [aiWorkspaceRepositoryProvider.overrideWithValue(repo)],
      );
      addTearDown(container.dispose);

      Widget buildApp(Widget home) => UncontrolledProviderScope(
        container: container,
        child: MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: home,
        ),
      );

      await tester.pumpWidget(buildApp(const AiChatScreen()));
      await tester.pumpAndSettle();

      final controller = findComposerField(tester).controller!;
      controller.text = '发完立刻退出页面';
      await tester.pump(const Duration(milliseconds: 450));
      expect(StorageService.getCodeInstructionDraft(7), '发完立刻退出页面');

      await tester.tap(find.byKey(const ValueKey('code_composer_send_button')));
      await tester.pump();
      expect(controller.text, isEmpty);

      // Unmount AiChatScreen before the HTTP response returns.
      await tester.pumpWidget(buildApp(const Scaffold(body: Text('home'))));
      await tester.pump();
      expect(StorageService.getCodeInstructionDraft(7), isEmpty);

      repo.pendingSendCompleter = null;
      sendCompleter.complete(repo.buildSendResult('发完立刻退出页面'));
      await tester.pump();
      await tester.pump();
      expect(StorageService.getCodeInstructionDraft(7), isEmpty);

      // Re-opening AiChatScreen shows a clean empty input box.
      await tester.pumpWidget(buildApp(const AiChatScreen()));
      await tester.pump();
      await tester.pump();
      expect(findComposerField(tester).controller!.text, isEmpty);
      await tester.pumpWidget(const SizedBox.shrink());
      container.dispose();
    },
  );

  testWidgets(
    'definite send failure restores text only when composer is still empty, never overwriting newly typed text',
    (tester) async {
      await initNode();
      final repo = _ComposerTestWorkspaceRepo();
      addTearDown(() => unawaited(repo.stream.close()));

      final container = ProviderContainer(
        overrides: [aiWorkspaceRepositoryProvider.overrideWithValue(repo)],
      );
      addTearDown(container.dispose);

      await tester.pumpWidget(
        UncontrolledProviderScope(
          container: container,
          child: const MaterialApp(
            locale: Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: AiChatScreen(),
          ),
        ),
      );
      await tester.pumpAndSettle();

      final controller = findComposerField(tester).controller!;
      final sendBtn = find.byKey(const ValueKey('code_composer_send_button'));

      // Case 1: composer stays empty during failing send -> text is restored.
      repo.failNextSend = true;
      controller.text = '失败后需要恢复的指令';
      await tester.tap(sendBtn);
      await tester.pump();
      await tester.pump();
      expect(controller.text, '失败后需要恢复的指令');
      expect(StorageService.getCodeInstructionDraft(7), '失败后需要恢复的指令');

      // Case 2: user types new text while first send is failing in flight -> keep new text.
      final failCompleter = Completer<AiInstructionSendResult>();
      repo.pendingSendCompleter = failCompleter;
      controller.text = '旧消息';
      await tester.tap(sendBtn);
      await tester.pump();
      expect(controller.text, isEmpty);

      controller.text = '用户新输入的内容';
      await tester.pump();

      repo.pendingSendCompleter = null;
      failCompleter.completeError(Exception('500 server error'));
      await tester.pump();
      await tester.pump();
      expect(controller.text, '用户新输入的内容');
    },
  );

  testWidgets(
    'interrupted Hoxi request that leaves pendingPromptRecord (admitted/outcome_unknown) keeps composer cleared',
    (tester) async {
      await initNode(nodeType: 'hoxi');
      final session = AiDevSession.fromJson(const {
        'id': 7,
        'projectId': 1,
        'title': 'Session 7',
        'agentName': 'codex',
        'status': 'active',
        'currentStage': 'idle',
      });
      final fakeController = _PendingLockWorkspaceController(
        AiWorkspaceState(sessions: [session], currentSession: session),
      )..markPendingOnFail = true;

      await tester.pumpWidget(
        ProviderScope(
          overrides: [
            aiWorkspaceControllerProvider.overrideWith(() => fakeController),
          ],
          child: const MaterialApp(
            locale: Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: AiChatScreen(),
          ),
        ),
      );
      await tester.pumpAndSettle();

      final controller = findComposerField(tester).controller!;
      controller.text = '已入队但响应超时的消息';
      await tester.tap(find.byKey(const ValueKey('code_composer_send_button')));
      await tester.pumpAndSettle();

      expect(controller.text, isEmpty);
      expect(StorageService.getCodeInstructionDraft(7), isEmpty);
    },
  );

  test('canDispatchAiComposerSend respects closed, pending lock, and bypassQueue in-flight guards', () {
    final session = AiDevSession.fromJson(const {
      'id': 7,
      'projectId': 1,
      'title': 'Session 7',
      'agentName': 'codex',
      'status': 'active',
      'currentStage': 'idle',
    });
    expect(
      canDispatchAiComposerSend(
        const AiWorkspaceState(),
        isHoxi: true,
        bypassQueue: false,
      ),
      isFalse,
    );
    expect(
      canDispatchAiComposerSend(
        AiWorkspaceState(
          currentSession: session,
          pendingPromptRecord: const HoxiPendingPromptRecord(
            nodeKey: 'hoxi:https://hoxi.test',
            sessionId: 7,
            hoxiSessionId: 'ses_7',
            directory: '/work',
            clientRequestId: 'req-1',
            createdAtMs: 1,
          ),
        ),
        isHoxi: true,
        bypassQueue: false,
      ),
      isFalse,
    );
    expect(
      canDispatchAiComposerSend(
        AiWorkspaceState(currentSession: session, isSending: true),
        isHoxi: true,
        bypassQueue: true,
      ),
      isFalse,
    );
    expect(
      canDispatchAiComposerSend(
        AiWorkspaceState(currentSession: session, isSending: true),
        isHoxi: true,
        bypassQueue: false,
      ),
      isTrue,
    );
  });
}
