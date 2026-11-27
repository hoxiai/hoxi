import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/storage_service.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';

class _TaskNode extends ApiClient {
  _TaskNode() : super.forNode(StorageService.activeNodeContext);

  final requests = <String, Map<String, dynamic>>{};

  @override
  Future<ApiResponse<T>> get<T>(
    String path, {
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final Object data = switch (path) {
      '/api/hoxi/workspaces' => const {
        'workspaces': [
          {'name': 'Demo', 'path': '/workspace/demo'},
        ],
      },
      '/api/hoxi/system-info' => const {'nativeEngineReady': true},
      '/api/hoxi/provider/models' => const {
        'providers': [
          {
            'id': 'custom',
            'models': [
              {
                'id': 'model',
                'efforts': ['high'],
              },
            ],
          },
        ],
      },
      '/api/hoxi/sessions' => const [
        {
          'id': 'ses_effort',
          'title': 'Effort',
          'directory': '/workspace/demo',
          'runtime': 'native',
          'providerID': 'custom',
          'modelID': 'model',
          'reasoningEffort': 'max',
        },
      ],
      _ => const <String, dynamic>{},
    };
    return ApiResponse<T>(code: 200, msg: 'ok', data: data as T);
  }

  @override
  Future<ApiResponse<T>> post<T>(
    String path, {
    Map<String, dynamic>? queryParameters,
    Object? data,
    Options? options,
  }) async {
    requests[path] = data as Map<String, dynamic>;
    return ApiResponse<T>(code: 200, msg: 'ok', data: <String, dynamic>{} as T);
  }
}

void main() {
  test(
    'dispatch clamps to catalog capabilities and keeps an explicit reset',
    () async {
      const prompt = '/api/hoxi/sessions/ses_effort/prompt_async';
      final node = _TaskNode();
      final adapter = HoxiWorkspaceAdapter(node);
      await adapter.getExecutors();
      final session = (await adapter.getSessions()).single;
      await adapter.sendAiCommand(sessionId: session.id, command: 'First turn');
      expect(node.requests[prompt]?['variant'], 'high');

      await adapter.updateSessionModel(session.id, reasoningEffort: '');
      expect((await adapter.getSessions()).single.reasoningEffort, '');
      await adapter.sendAiCommand(sessionId: session.id, command: 'Next turn');
      expect(node.requests[prompt]?.containsKey('variant'), isFalse);
      expect(node.requests.keys, [prompt]);
    },
  );
}
