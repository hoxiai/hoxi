import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/active_node_context.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_pending_prompt_store.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';
import 'package:hoxi/features/ai_workspace/models/code_workspace_file.dart';
import 'package:hoxi/features/ai_workspace/models/hoxi_pending_prompt_record.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_context_watermark_pill.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_pending_request_recovery_banner.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_revert_banner.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_workspace_editor.dart';

class _StubRecoveryApiClient extends ApiClient {
  _StubRecoveryApiClient({required this.onGet, this.onPost})
    : super.forNode(
        const ActiveNodeContext(
          url: 'http://127.0.0.1:5417',
          nodeType: 'hoxi',
        ),
      );

  final Future<dynamic> Function(String path, Map<String, dynamic>? query) onGet;
  final Future<dynamic> Function(String path, Map<String, dynamic> data)? onPost;

  @override
  Future<ApiResponse<T>> get<T>(
    String path, {
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final data = await onGet(path, queryParameters);
    return ApiResponse<T>(code: 200, msg: 'ok', data: data as T?);
  }

  @override
  Future<ApiResponse<T>> post<T>(
    String path, {
    dynamic data,
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final map = data is Map
        ? data.cast<String, dynamic>()
        : const <String, dynamic>{};
    final res = onPost != null ? await onPost!(path, map) : <String, dynamic>{};
    return ApiResponse<T>(code: 200, msg: 'ok', data: res as T?);
  }
}

void main() {
  setUp(() {
    SharedPreferences.setMockInitialValues({});
  });

  test(
    'HoxiWorkspaceAdapter supports multi-folder workspaces, file search, revert/unrevert/fork, pagination, and verify-status',
    () async {
      final queriedDirs = <String>[];
      final client = _StubRecoveryApiClient(
        onGet: (path, query) async {
          if (path == '/api/hoxi/workspaces') {
            return {
              'workspaces': [
                {
                  'name': 'Monorepo',
                  'folders': [
                    {'path': '/repo/frontend', 'isPrimary': true},
                    {'path': '/repo/backend', 'isPrimary': false},
                  ],
                },
              ],
            };
          }
          if (path == '/api/hoxi/sessions') {
            final dir = (query?['directory'] ?? '').toString();
            queriedDirs.add(dir);
            if (dir == '/repo/frontend') {
              return [
                {'id': 'ses_fe', 'directory': '/repo/frontend', 'title': 'FE'},
              ];
            }
            if (dir == '/repo/backend') {
              return [
                {'id': 'ses_be', 'directory': '/repo/backend', 'title': 'BE'},
              ];
            }
            return const <dynamic>[];
          }
          if (path == '/api/hoxi/sessions/status') return <String, dynamic>{};
          if (path == '/api/hoxi/file/search') {
            return [
              {'path': 'lib/main.dart', 'name': 'main.dart', 'type': 'file'},
            ];
          }
          if (path == '/api/hoxi/sessions/ses_fe/message') {
            if (query?['before'] == 'msg_u2') {
              return [
                {
                  'info': {'id': 'msg_u1', 'role': 'user', 'time': {'created': 1000}},
                  'parts': [{'type': 'text', 'text': 'older turn'}],
                },
              ];
            }
            return const <dynamic>[];
          }
          if (path == '/api/hoxi/worktree/verify-status') {
            return {
              'directory': '/repo/frontend',
              'setupScript': 'npm ci',
              'setupStatus': 'succeeded',
              'testCommand': 'npm test',
              'activeKind': 'test',
              'runStatus': 'succeeded',
              'output': '12 passed',
              'exitCode': 0,
            };
          }
          return <String, dynamic>{};
        },
        onPost: (path, data) async {
          if (path == '/api/hoxi/sessions/ses_fe/revert') {
            return {'revert': {'messageID': 'msg_u1'}};
          }
          if (path == '/api/hoxi/sessions/ses_fe/unrevert') {
            return {'ok': true};
          }
          if (path == '/api/hoxi/sessions/ses_fe/fork') {
            return {
              'id': 'ses_fe_fork',
              'directory': '/repo/frontend',
              'title': 'FE (Fork)',
            };
          }
          if (path == '/api/hoxi/sessions/ses_fe/prompt_async') {
            return {'ok': true, 'instructionId': 7};
          }
          return {'ok': true};
        },
      );

      final adapter = HoxiWorkspaceAdapter(client);
      final sessions = await adapter.getSessions();
      expect(queriedDirs, containsAll(['/repo/frontend', '/repo/backend']));
      expect(sessions.map((s) => s.title), containsAll(['FE', 'BE']));

      final fe = sessions.firstWhere((s) => s.title == 'FE');
      final hits = await adapter.searchWorkspaceFiles(fe.id, 'main');
      expect(hits, hasLength(1));
      expect(hits.first.path, 'lib/main.dart');

      final reverted = await adapter.revertSession(fe.id, messageId: 'msg_u1');
      expect(reverted.isReverted, isTrue);
      expect(reverted.revertMessageId, 'msg_u1');

      // Sending a new prompt clears the local revert banner boundary immediately.
      final sentAfterRevert = await adapter.sendAiCommand(
        sessionId: fe.id,
        command: 'continue from reverted turn',
      );
      expect(sentAfterRevert.session.isReverted, isFalse);

      await adapter.revertSession(fe.id, messageId: 'msg_u1');
      final restored = await adapter.unrevertSession(fe.id);
      expect(restored.isReverted, isFalse);

      final forked = await adapter.forkSession(fe.id, messageId: 'msg_u1');
      expect(forked.title, 'FE (Fork)');

      final earlier = await adapter.loadEarlierSessionTurns(
        fe.id,
        beforeMessageId: 'msg_u2',
      );
      expect(earlier.messages, hasLength(1));
      expect(earlier.messages.first.text, 'older turn');

      final checks = await adapter.getQualityChecks(fe.id);
      expect(checks.map((c) => c.id), containsAll(['setup', 'test']));
      expect(
        checks.firstWhere((c) => c.id == 'test').lastResult?.isPassed,
        isTrue,
      );
    },
  );

  test('HoxiPendingPromptStore persists metadata only, respects cap and TTL', () async {
    final now = DateTime(2026, 11, 28, 12, 0);
    await HoxiPendingPromptStore.save(
      HoxiPendingPromptRecord(
        nodeKey: 'hoxi:http://127.0.0.1:5417',
        sessionId: 42,
        hoxiSessionId: 'ses_42',
        directory: '/repo',
        clientRequestId: 'prompt-42-abc',
        createdAtMs: now.millisecondsSinceEpoch,
        status: 'outcome_unknown',
      ),
      now: now,
    );

    final loaded = await HoxiPendingPromptStore.getForSession(
      nodeKey: 'hoxi:http://127.0.0.1:5417',
      sessionId: 42,
      now: now,
    );
    expect(loaded?.clientRequestId, 'prompt-42-abc');
    expect(loaded?.toJson().containsKey('text'), isFalse);

    final expired = await HoxiPendingPromptStore.getForSession(
      nodeKey: 'hoxi:http://127.0.0.1:5417',
      sessionId: 42,
      now: now.add(const Duration(hours: 25)),
    );
    expect(expired, isNull);
  });

  testWidgets(
    'Recovery banner requires confirmation before manual unlock; Revert banner, Watermark pill & readOnly editor work',
    (tester) async {
      var rechecked = false;
      var unlocked = false;
      var unreverted = false;
      var forked = false;
      const rec = HoxiPendingPromptRecord(
        nodeKey: 'hoxi:lan',
        sessionId: 1,
        hoxiSessionId: 'ses_1',
        directory: '/repo',
        clientRequestId: 'prompt-1-xyz',
        createdAtMs: 1700000000000,
      );

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: Column(
              children: [
                AiRevertBanner(
                  revertMessageId: 'msg_1',
                  onUnrevert: () => unreverted = true,
                  onFork: () => forked = true,
                ),
                AiPendingRequestRecoveryBanner(
                  record: rec,
                  onRecheck: () => rechecked = true,
                  onManualUnlock: () => unlocked = true,
                ),
                const AiContextWatermarkPill(
                  inputTokens: 10000,
                  cachedTokens: 5000,
                  outputTokens: 1200,
                  totalTokens: 16200,
                ),
                Expanded(
                  child: CodeWorkspaceEditor(
                    file: const CodeSessionFile(
                      path: 'lib/app.dart',
                      content: 'void main() {}',
                      extension: 'dart',
                      size: 14,
                      version: 'v1',
                    ),
                    content: 'void main() {}',
                    isDirty: false,
                    isSaving: false,
                    readOnly: true,
                    onChanged: (_) {},
                    onSave: () {},
                  ),
                ),
              ],
            ),
          ),
        ),
      );

      await tester.tap(find.byKey(const ValueKey('ai_revert_banner_unrevert')));
      await tester.tap(find.byKey(const ValueKey('ai_revert_banner_fork')));
      expect(unreverted, isTrue);
      expect(forked, isTrue);

      await tester.tap(find.byKey(const ValueKey('pending_recovery_recheck_btn')));
      expect(rechecked, isTrue);

      await tester.tap(find.byKey(const ValueKey('pending_recovery_unlock_btn')));
      await tester.pumpAndSettle();
      expect(unlocked, isFalse);
      await tester.tap(find.text('我已核对，解除锁定'));
      await tester.pumpAndSettle();
      expect(unlocked, isTrue);

      expect(find.byKey(const ValueKey('ai_context_watermark_pill')), findsOneWidget);
      expect(find.byKey(const ValueKey('workspace_editor_readonly_badge')), findsOneWidget);
      expect(find.byIcon(Icons.save_outlined), findsNothing);
    },
  );
}
