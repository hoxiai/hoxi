import 'dart:async';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_exception.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/storage_service.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';
import 'package:hoxi/features/ai_workspace/models/chat_message.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/ai_workspace_controller.dart';
import 'package:hoxi/features/ai_workspace/presentation/screens/ai_chat_screen.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_sandbox_merge_card.dart';
import 'package:hoxi/l10n/gen/app_localizations.dart';
import 'package:shared_preferences/shared_preferences.dart';

const _id = 'ses_nat_sandbox';
const _directory = '/project/.hoxi/worktrees/$_id';
const _title = 'Sandbox task finished — merge into release?';
const _review = {
  'source': {'branch': 'hoxi/$_id', 'commit': 'rev-a'},
  'target': {'branch': 'release', 'commit': 'rev-b'},
};
const _worktree = <String, dynamic>{
  'sessionID': _id,
  'directory': _directory,
  'isolated': true,
  'mergeReview': _review,
  'dirty': false,
  'changedFiles': 0,
  'mergeAhead': 2,
};

void main() {
  setUp(() async {
    SharedPreferences.setMockInitialValues({});
    FlutterSecureStorage.setMockInitialValues({});
    await StorageService.init();
    await StorageService.setActiveServerNodeType('hoxi');
  });

  testWidgets(
    'only prompts below the latest settled reply; dismissal is per turn',
    (tester) async {
      final client = _SandboxApiClient();
      final controller = await _mountChat(tester, client, stage: 'running');
      expect(find.byType(CodeSandboxMergeCard), findsNothing);
      expect(client.statusRequests, 0);

      controller.stage('idle');
      await tester.pumpAndSettle();
      final card = find.byType(CodeSandboxMergeCard);
      expect(card, findsOneWidget);
      expect(
        tester.getTopLeft(card).dy,
        greaterThan(tester.getBottomLeft(find.text('Task completed')).dy),
      );
      expect(find.text(_title), findsOneWidget);
      expect(client.statusRequests, 1);

      await tester.tap(
        find.descendant(of: card, matching: find.byIcon(Icons.close_rounded)),
      );
      await tester.pumpAndSettle();
      expect(card, findsNothing);
      controller.nextTurn();
      await tester.pumpAndSettle();
      expect(card, findsOneWidget);
      expect(client.statusRequests, 2);
      expect(client.posts, isEmpty);
    },
  );

  testWidgets(
    'clean sandbox with ahead commits merges only after confirmation',
    (tester) async {
      final client = _SandboxApiClient();
      await _mountChat(tester, client);
      expect(find.text('Unified delivery'), findsNothing);
      expect(find.textContaining('2 commits ahead'), findsOneWidget);
      await _openDialog(tester);
      expect(client.posts, isEmpty);
      expect(find.textContaining('does not push'), findsOneWidget);
      await tester.enterText(
        find.byType(TextField).last,
        'Finish sandbox task',
      );
      await _confirm(tester);

      expect(client.posts, [
        {
          'sessionID': _id,
          'mode': 'merge',
          'message': 'Finish sandbox task',
          'mergeReview': _review,
        },
      ]);
      expect(client.statusRequests, 2);
      expect(
        find.text('Merged into release. Sandbox kept; nothing was pushed.'),
        findsOneWidget,
      );
      expect(find.byType(CodeSandboxMergeCard), findsNothing);
    },
  );

  testWidgets('uncommitted work prompts; a clean non-ahead sandbox does not', (
    tester,
  ) async {
    final client = _SandboxApiClient()
      ..worktree = {..._worktree, 'mergeAhead': 0, 'aheadCount': 8};
    final controller = await _mountChat(tester, client);
    expect(client.statusRequests, 1);
    expect(find.byType(CodeSandboxMergeCard), findsNothing);

    client.worktree = {...client.worktree, 'dirty': true, 'changedFiles': 1};
    controller.nextTurn();
    await tester.pumpAndSettle();
    expect(find.textContaining('1 uncommitted file'), findsOneWidget);
    await _openDialog(tester);
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(client.posts, isEmpty);
  });

  testWidgets('a changed base branch requires a new confirmation', (
    tester,
  ) async {
    final client = _SandboxApiClient();
    await _mountChat(tester, client);
    await _openDialog(tester);
    client.worktree = {
      ..._worktree,
      'mergeReview': {
        ..._review,
        'target': {'branch': 'main', 'commit': 'rev-b'},
      },
    };
    await _confirm(tester);
    expect(client.posts, isEmpty);
    expect(
      find.text('Sandbox task finished — merge into main?'),
      findsOneWidget,
    );
    expect(find.textContaining('target changed'), findsOneWidget);
  });

  testWidgets('does not offer merging a detached sandbox', (tester) async {
    final client = _SandboxApiClient()
      ..worktree = {..._worktree, 'mergeReview': null, 'mergeAhead': 0};
    await _mountChat(tester, client);
    expect(client.statusRequests, 1);
    expect(find.byType(CodeSandboxMergeCard), findsNothing);
    expect(client.posts, isEmpty);
  });

  testWidgets('older desktop cannot silently use an unreviewed merge', (
    tester,
  ) async {
    final client = _SandboxApiClient()
      ..worktree = {..._worktree, 'aheadCount': 2}
      ..worktree.remove('mergeReview');
    await _mountChat(tester, client);
    expect(
      find.text('Update Hoxi Desktop to merge from your phone'),
      findsOneWidget,
    );
    expect(find.text('Merge and commit'), findsNothing);
    expect(client.posts, isEmpty);
  });

  testWidgets(
    'host rejects a race after the last GET and no POST is replayed',
    (tester) async {
      final client = _SandboxApiClient()..rejectReview = true;
      await _mountChat(tester, client);
      await _openDialog(tester);
      await _confirm(tester);
      expect(client.posts, hasLength(1));
      expect(client.statusRequests, 3);
      expect(find.textContaining('target changed'), findsOneWidget);
      expect(find.textContaining('Merged into'), findsNothing);
    },
  );

  testWidgets('a node switch while rechecking status prevents the mutation', (
    tester,
  ) async {
    final client = _SandboxApiClient();
    await _mountChat(tester, client);
    await _openDialog(tester);
    final status = client.nextStatus = Completer();
    await _confirm(tester);
    expect(client.statusRequests, 2);
    await StorageService.setActiveServerNodeType('gopanel');
    status.complete(_worktree);
    await tester.pumpAndSettle();
    expect(client.posts, isEmpty);
    expect(find.textContaining('Merged into'), findsNothing);
  });

  testWidgets(
    'an unacknowledged merge is not reported as successful or retried',
    (tester) async {
      final client = _SandboxApiClient()..acknowledge = false;
      await _mountChat(tester, client);
      await _openDialog(tester);
      await _confirm(tester);
      expect(client.posts, hasLength(1));
      expect(
        find.textContaining('Could not confirm the merge'),
        findsOneWidget,
      );
      expect(find.textContaining('Merged into'), findsNothing);
      expect(find.byType(CodeSandboxMergeCard), findsOneWidget);
    },
  );
}

Future<_WorkspaceController> _mountChat(
  WidgetTester tester,
  _SandboxApiClient client, {
  String stage = 'idle',
}) async {
  final adapter = HoxiWorkspaceAdapter(client);
  final sessions = adapter.registerSessionList({
    'items': [
      {
        'id': _id,
        'directory': _directory,
        'sandboxMode': 'worktree',
        'title': 'Sandbox task',
      },
    ],
  }, fallbackProjectKey: '/project');
  final controller = _WorkspaceController(
    AiWorkspaceState(
      currentSession: sessions.single,
      currentStage: stage,
      chatHistory: [
        _message('user-1', 'Do the task', isUser: true),
        _message('reply-1', 'Task completed'),
      ],
    ),
  );
  await tester.pumpWidget(
    ProviderScope(
      overrides: [
        hoxiWorkspaceAdapterProvider.overrideWithValue(adapter),
        aiWorkspaceControllerProvider.overrideWith(() => controller),
      ],
      child: const MaterialApp(
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: AiChatScreen(),
      ),
    ),
  );
  await tester.pumpAndSettle();
  return controller;
}

ChatMessage _message(String id, String text, {bool isUser = false}) =>
    ChatMessage(
      id: id,
      text: text,
      isUser: isUser,
      timestamp: DateTime.utc(2026),
    );

Future<void> _openDialog(WidgetTester tester) async {
  final action = find.text('Merge and commit');
  await tester.ensureVisible(action);
  await tester.tap(action);
  await tester.pumpAndSettle();
  expect(find.byType(AlertDialog), findsOneWidget);
}

Future<void> _confirm(WidgetTester tester) async {
  await tester.tap(find.text('Confirm merge'));
  await tester.pumpAndSettle();
}

class _WorkspaceController extends AiWorkspaceController {
  _WorkspaceController(this.initial);

  final AiWorkspaceState initial;

  @override
  AiWorkspaceState build() => initial;

  void stage(String stage) => state = state.copyWith(currentStage: stage);

  void nextTurn() => state = state.copyWith(
    chatHistory: [
      ...state.chatHistory,
      _message('user-2', 'Follow up', isUser: true),
      _message('reply-2', 'Follow-up completed'),
    ],
  );

  @override
  Future<void> resumeConversationStream() async {}

  @override
  Future<void> suspendConversationStream() async {}

  @override
  Future<void> refreshCurrentSession({
    bool showLoading = false,
    bool trustServerState = false,
  }) async {}
}

class _SandboxApiClient extends ApiClient {
  _SandboxApiClient() : super.forNode(StorageService.activeNodeContext);

  Map<String, dynamic> worktree = _worktree;
  Completer<Map<String, dynamic>>? nextStatus;
  int statusRequests = 0;
  bool acknowledge = true;
  bool rejectReview = false;
  final posts = <Map<String, dynamic>>[];

  @override
  Future<ApiResponse<T>> get<T>(
    String path, {
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    expect(path, '/api/hoxi/worktree/status');
    expect(queryParameters, {
      'sessionID': _id,
      'directory': _directory,
      'mergeReview': 'true',
    });
    statusRequests++;
    final pending = nextStatus;
    nextStatus = null;
    return ApiResponse<T>(
      code: 200,
      msg: 'ok',
      data: (pending == null ? worktree : await pending.future) as T,
    );
  }

  @override
  Future<ApiResponse<T>> post<T>(
    String path, {
    dynamic data,
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    expect(path, '/api/hoxi/worktree/apply');
    expect(queryParameters, {'directory': _directory});
    posts.add((data as Map).cast<String, dynamic>());
    if (rejectReview) {
      throw ApiException(
        code: 409,
        msg: 'changed',
        data: {'code': 'merge_review_changed'},
      );
    }
    return ApiResponse<T>(
      code: 200,
      msg: 'ok',
      data: <String, dynamic>{'ok': acknowledge} as T,
    );
  }
}
