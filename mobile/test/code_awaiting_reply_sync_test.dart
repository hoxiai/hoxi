import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/active_node_context.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';
import 'package:hoxi/features/ai_workspace/data/task_ai_utils.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/models/code_conversation_stream.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_awaiting_reply_banner.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_hub_cards.dart';

class _StubAwaitingApiClient extends ApiClient {
  _StubAwaitingApiClient({this.onPatch})
    : super.forNode(
        const ActiveNodeContext(
          url: 'http://127.0.0.1:5417',
          nodeType: 'hoxi',
        ),
      );

  final Future<dynamic> Function(
    String path,
    Map<String, dynamic> data,
    Map<String, dynamic>? query,
  )? onPatch;

  @override
  Future<ApiResponse<T>> patch<T>(
    String path, {
    dynamic data,
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final map = data is Map
        ? data.cast<String, dynamic>()
        : const <String, dynamic>{};
    final res = onPatch != null
        ? await onPatch!(path, map, queryParameters)
        : <String, dynamic>{};
    return ApiResponse<T>(code: 200, msg: 'ok', data: res as T?);
  }
}

void main() {
  test('CodeConversationStreamParser syncs awaitingReply from session.updated SSE', () {
    final parser = CodeConversationStreamParser(
      targetSessionId: 'ses_nat_1',
    );
    final events = parser.add(
      'data: {"type":"session.updated","properties":{"info":{"id":"ses_nat_1","title":"Plan review","awaitingReply":true}}}\n\n'
      'data: {"type":"session.updated","properties":{"info":{"id":"ses_nat_1","title":"Plan review"}}}\n\n',
    );
    expect(events, hasLength(2));
    expect(events[0].type, 'session_updated');
    expect(events[0].content, 'Plan review');
    expect(events[0].status, 'awaiting_reply');
    expect(events[1].type, 'session_updated');
    expect(events[1].status, 'idle');
  });

  test('HoxiWorkspaceAdapter parses awaitingReply and dismisses via PATCH', () async {
    String? patchedPath;
    Map<String, dynamic>? patchedBody;
    final adapter = HoxiWorkspaceAdapter(
      _StubAwaitingApiClient(
        onPatch: (path, data, query) async {
          patchedPath = path;
          patchedBody = data;
          return <String, dynamic>{
            'id': 'ses_nat_confirm',
            'title': 'Confirm migration',
            'awaitingReply': false,
          };
        },
      ),
    );

    final sessions = adapter.registerSessionList(
      <String, dynamic>{
        'items': <Map<String, dynamic>>[
          <String, dynamic>{
            'id': 'ses_nat_confirm',
            'title': 'Confirm migration',
            'directory': '/repo',
            'runtime': 'native',
            'awaitingReply': true,
            'time': <String, int>{'created': 1000, 'updated': 2000},
          },
          <String, dynamic>{
            'id': 'ses_nat_busy',
            'title': 'Running task',
            'directory': '/repo',
            'runtime': 'native',
            'awaitingReply': true,
            'time': <String, int>{'created': 1000, 'updated': 2000},
          },
        ],
        'statuses': <String, dynamic>{
          'ses_nat_busy': <String, String>{'type': 'busy'},
        },
      },
      fallbackProjectKey: '/repo',
    );

    final confirmSession = sessions.firstWhere(
      (s) => s.title == 'Confirm migration',
    );
    final busySession = sessions.firstWhere((s) => s.title == 'Running task');

    expect(confirmSession.awaitingReply, isTrue);
    expect(confirmSession.currentStage, 'awaiting_reply');
    expect(resolveAiSessionTaskStatus(confirmSession), 'awaiting_reply');
    expect(isHotAiDevSession(confirmSession), isTrue);
    expect(resolveCodeSessionCardStage(confirmSession), 'awaiting_reply');

    expect(busySession.currentStage, 'running');
    expect(busySession.awaitingReply, isFalse);

    final dismissed = await adapter.dismissAwaitingReply(confirmSession.id);
    expect(patchedPath, '/api/hoxi/sessions/ses_nat_confirm');
    expect(patchedBody, <String, dynamic>{'awaitingReply': false});
    expect(dismissed.awaitingReply, isFalse);
    expect(dismissed.currentStage, 'idle');
  });

  testWidgets('AiAwaitingReplyBanner renders localized copy and dismisses', (
    tester,
  ) async {
    var dismissed = false;
    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: AiAwaitingReplyBanner(onDismiss: () => dismissed = true),
        ),
      ),
    );
    expect(find.byKey(const ValueKey('ai_awaiting_reply_banner')), findsOneWidget);
    expect(find.text('标记已处理'), findsOneWidget);

    await tester.tap(
      find.byKey(const ValueKey('ai_awaiting_reply_banner_dismiss')),
    );
    expect(dismissed, isTrue);
  });

  test('AiDevSession.fromJson reads awaitingReply flag', () {
    final s = AiDevSession.fromJson(const <String, dynamic>{
      'id': 42,
      'title': 'Check plan',
      'status': 'active',
      'currentStage': 'idle',
      'awaitingReply': true,
    });
    expect(s.awaitingReply, isTrue);
    expect(
      resolveEffectiveAiSessionStage(
        status: s.status,
        currentStage: s.currentStage,
        awaitingReply: s.awaitingReply,
      ),
      'awaiting_reply',
    );
  });
}
