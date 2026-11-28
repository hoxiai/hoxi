import 'dart:convert';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/active_node_context.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_turn_media_helper.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';
import 'package:hoxi/features/ai_workspace/models/chat_message.dart';
import 'package:hoxi/features/ai_workspace/models/code_tool_step_detail.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_chat_message_item.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_markdown_image.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_tool_detail_sheet.dart';

final List<int> _kPngBytes = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=',
);
final List<int> _kPngBytesB = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC',
);
final String _kPngDataUrl = 'data:image/png;base64,${base64Encode(_kPngBytes)}';
final String _kPngDataUrlB =
    'data:image/png;base64,${base64Encode(_kPngBytesB)}';

class _StubMediaApiClient extends ApiClient {
  _StubMediaApiClient({required this.onGet, this.onPost})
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
  test(
    'HoxiTurnMediaHelper resolves workspace & attachment images and blocks unsafe schemes',
    () async {
      final fetched = <String>[];
      final client = _StubMediaApiClient(
        onGet: (path, query) async {
          fetched.add('$path?$query');
          if (path == '/api/hoxi/file/content' && query?['raw'] == '1') {
            return _kPngBytes;
          }
          if (path == '/api/hoxi/attachments/att_img1/content') {
            return _kPngBytesB;
          }
          return null;
        },
      );

      final helper = HoxiTurnMediaHelper(client);

      expect(
        await helper.resolveImageSource(_kPngDataUrl, directory: '/repo'),
        _kPngDataUrl,
      );

      expect(
        await helper.resolveImageSource('javascript:alert(1)', directory: '/repo'),
        isNull,
      );
      expect(
        await helper.resolveImageSource('file:///etc/passwd', directory: '/repo'),
        isNull,
      );
      expect(
        await helper.resolveImageSource(
          'data:image/svg+xml;base64,PHN2Zz4=',
          directory: '/repo',
        ),
        isNull,
      );
      expect(
        await helper.resolveImageSource('../secret.png', directory: '/repo'),
        isNull,
      );

      final wsImg = await helper.resolveImageSource(
        'output/mockup.png',
        directory: '/repo',
        sessionId: 'ses_1',
      );
      expect(wsImg, startsWith('data:image/png;base64,'));

      final attImg = await helper.resolveImageSource(
        '/api/hoxi/attachments/att_img1/content',
        directory: '/repo',
        sessionId: 'ses_1',
      );
      expect(attImg, startsWith('data:image/png;base64,'));

      final toolImgs = await helper.resolveToolMetadataImages(
        {
          'metadata': {
            'images': [
              {'path': 'output/mockup.png'},
              {'url': '/api/hoxi/attachments/att_img1/content'},
            ],
          },
        },
        directory: '/repo',
        sessionId: 'ses_1',
      );
      expect(toolImgs.length, 2);
      expect(fetched.length, 2);
    },
  );

  test(
    'HoxiWorkspaceAdapter parses assistant multi-images, CodeToolStepDetail, and stop-tool',
    () async {
      Map<String, dynamic>? stopBody;
      final client = _StubMediaApiClient(
        onGet: (path, query) async {
          if (path == '/api/hoxi/workspaces') {
            return {
              'workspaces': [
                {'name': 'Hoxi', 'path': '/repo'},
              ],
            };
          }
          if (path == '/api/hoxi/sessions') {
            return [
              {
                'id': 'ses_media_1',
                'directory': '/repo',
                'title': 'Media & Tool Session',
                'runtime': 'native',
                'canSteer': true,
              },
            ];
          }
          if (path == '/api/hoxi/sessions/status') return <String, dynamic>{};
          if (path == '/api/hoxi/sessions/ses_media_1/message') {
            return [
              {
                'info': {
                  'id': 'msg_u1',
                  'role': 'user',
                  'agent': 'build',
                  'time': {'created': 1700000001000},
                },
                'parts': [
                  {'type': 'text', 'text': 'Generate two variations'},
                  {'type': 'file', 'mime': 'image/png', 'url': _kPngDataUrl},
                ],
              },
              {
                'info': {
                  'id': 'msg_a1',
                  'role': 'assistant',
                  'agent': 'build',
                  'time': {'created': 1700000002000, 'completed': 1700000005000},
                  'tokens': {'input': 1200, 'output': 300, 'cache': {'read': 800}},
                },
                'parts': [
                  {
                    'id': 'prt_tool_1',
                    'type': 'tool',
                    'tool': 'bash',
                    'callID': 'call_99',
                    'state': {
                      'status': 'completed',
                      'title': 'Run tests',
                      'input': {'command': 'go test ./...'},
                      'output': 'PASS ok 1.2s',
                      'time': {'start': 1000, 'end': 2200},
                    },
                  },
                  {'type': 'file', 'mime': 'image/png', 'url': _kPngDataUrl},
                  {
                    'type': 'file',
                    'mime': 'image/png',
                    'url': '/api/hoxi/attachments/att_a2/content',
                  },
                  {'type': 'text', 'text': 'Here are your variations.'},
                ],
              },
            ];
          }
          if (path == '/api/hoxi/attachments/att_a2/content') return _kPngBytesB;
          if (path == '/api/hoxi/permission' ||
              path == '/api/hoxi/question' ||
              path == '/api/hoxi/sessions/ses_media_1/diff' ||
              path == '/api/hoxi/worktree/diff') {
            return const <dynamic>[];
          }
          return <String, dynamic>{};
        },
        onPost: (path, data) async {
          if (path == '/api/hoxi/sessions/ses_media_1/stop-tool') {
            stopBody = data;
            return {'ok': true, 'stopped': 1};
          }
          return {'ok': true};
        },
      );

      final adapter = HoxiWorkspaceAdapter(client);
      final sessions = await adapter.getSessions();
      expect(sessions, hasLength(1));
      expect(sessions.first.canSteer, isTrue);

      final state = await adapter.getSessionState(sessions.first.id);
      expect(state.contextInputTokens, 1200);
      expect(state.contextCachedTokens, 800);
      expect(state.contextOutputTokens, 300);
      expect(state.recentMessages, hasLength(2));

      final assistant = state.recentMessages.last;
      expect(assistant.allImageDataUrls, hasLength(2));
      expect(assistant.toolDetails, hasLength(1));
      expect(assistant.toolDetails.first.callId, 'call_99');
      expect(assistant.toolDetails.first.command, 'go test ./...');
      expect(assistant.toolDetails.first.outputText, 'PASS ok 1.2s');
      expect(assistant.toolDetails.first.durationMs, 1200);

      final stopped = await adapter.stopToolCommand(
        sessions.first.id,
        callId: 'call_99',
        partId: 'prt_tool_1',
        command: 'go test ./...',
      );
      expect(stopped, isTrue);
      expect(stopBody?['callID'], 'call_99');
      expect(stopBody?['partID'], 'prt_tool_1');
    },
  );

  testWidgets(
    'AiChatMessageItem renders assistant multi-image gallery and opens AiToolDetailSheet with Stop Tool',
    (tester) async {
      CodeToolStepDetail? stoppedDetail;
      const detail = CodeToolStepDetail(
        callId: 'call_live',
        partId: 'prt_live',
        tool: 'bash',
        summary: 'bash · npm test',
        status: 'running',
        command: 'npm test',
        outputText: 'running suite...',
      );
      final msg = ChatMessage(
        id: 'a-1',
        text: 'Running checks',
        isUser: false,
        timestamp: DateTime(2026),
        toolSteps: const ['bash · npm test'],
        toolDetails: const [detail],
        imageDataUrls: [_kPngDataUrl, _kPngDataUrlB],
      );

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: SingleChildScrollView(
              child: AiChatMessageItem(
                message: msg,
                onStopTool: (d) async {
                  stoppedDetail = d;
                  return true;
                },
              ),
            ),
          ),
        ),
      );

      expect(find.byKey(const ValueKey('ai_message_image_gallery')), findsOneWidget);
      expect(find.byKey(const ValueKey('ai_message_compare_ab_btn')), findsOneWidget);

      await tester.tap(find.text('npm test'));
      await tester.pumpAndSettle();

      expect(find.byType(AiToolDetailSheet), findsOneWidget);
      expect(find.text('running suite...'), findsOneWidget);

      await tester.tap(find.byKey(const ValueKey('tool_detail_stop_btn')));
      await tester.pumpAndSettle();
      expect(stoppedDetail?.callId, 'call_live');
    },
  );

  testWidgets(
    'AiMarkdownImage resolves workspace paths via callback and defers external http URLs',
    (tester) async {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: Column(
              children: [
                AiMarkdownImage(
                  src: 'assets/chart.png',
                  alt: 'Chart',
                  onResolveImage: (_) async => _kPngDataUrl,
                ),
                const AiMarkdownImage(
                  src: 'https://tracker.example.com/pixel.png',
                  alt: 'Tracker',
                ),
              ],
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      expect(find.byType(Image), findsOneWidget);
      expect(find.text('Chart'), findsOneWidget);
      expect(find.text('Tracker'), findsOneWidget);
    },
  );
}
