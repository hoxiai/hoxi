import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/active_node_context.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_catalog_approval_adapter.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';
import 'package:hoxi/features/ai_workspace/models/code_rich_view_spec.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_chat_markdown.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_structured_rich_view.dart';

const String _kPngDataUrl =
    'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=';

class _StubRichApiClient extends ApiClient {
  _StubRichApiClient({required this.onGet})
    : super.forNode(
        const ActiveNodeContext(
          url: 'http://127.0.0.1:5417',
          nodeType: 'hoxi',
        ),
      );

  final Future<dynamic> Function(String path) onGet;

  @override
  Future<ApiResponse<T>> get<T>(
    String path, {
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final data = await onGet(path);
    return ApiResponse<T>(code: 200, msg: 'ok', data: data as T?);
  }
}

void main() {
  test('CodeRichViewSpec enforces bounds and sanitizes unsafe URLs/images', () {
    final spec = CodeRichViewSpec.fromDynamic({
      'schemaVersion': 'hoxi.ui/v1',
      'title': 'Benchmark',
      'metrics': List.generate(
        20,
        (i) => {'label': 'M$i', 'value': '$i', 'tone': 'success'},
      ),
      'entities': [
        {
          'title': 'Safe Item',
          'url': 'https://example.com/item',
          'thumbnailUrl': 'output/thumb.png',
        },
        {
          'title': 'Unsafe Links Item',
          'url': 'javascript:alert(1)',
          'thumbnailUrl': '../etc/passwd',
        },
      ],
      'links': [
        {'label': 'OK', 'url': 'https://example.com'},
        {'label': 'Bad', 'url': 'file:///tmp/x'},
      ],
    });

    expect(spec, isNotNull);
    expect(spec!.metrics, hasLength(CodeRichViewSpec.maxMetrics));
    expect(spec.metrics.first.tone, 'ok');
    expect(spec.entities[0].url, 'https://example.com/item');
    expect(spec.entities[0].thumbnailUrl, 'output/thumb.png');
    expect(spec.entities[1].url, isEmpty);
    expect(spec.entities[1].thumbnailUrl, isEmpty);
    expect(spec.links, hasLength(1));
  });

  test('splitMarkdownWithRichBlocks parses hoxi-cards & falls back on bad JSON', () {
    const md = '''
Before text

```hoxi-metrics
{"title": "Summary", "metrics": [{"label": "Pass", "value": "99%", "tone": "ok"}]}
```

```hoxi-cards
{broken json
```
''';
    final segs = splitMarkdownWithRichBlocks(md);
    expect(segs.where((s) => s.richView != null), hasLength(1));
    expect(segs.firstWhere((s) => s.richView != null).richView!.title, 'Summary');
  });

  test('HoxiCatalogApprovalAdapter discovers Codex runner models', () async {
    final client = _StubRichApiClient(
      onGet: (path) async {
        if (path == '/api/hoxi/runner/codex/models') {
          return {
            'available': true,
            'default': 'gpt-5.3-codex',
            'models': [
              {'id': 'gpt-5.3-codex', 'name': 'GPT-5.3 Codex'},
            ],
          };
        }
        if (path == '/api/hoxi/system-info') {
          return {'nativeEngineReady': true};
        }
        return {'available': false};
      },
    );

    final catalog = HoxiCatalogApprovalAdapter(
      client,
      HoxiWorkspaceAdapter.stablePositiveIntId,
    );
    final executors = await catalog.getExecutors();
    final codex = executors.where((e) => e.id == 'codex').firstOrNull;
    expect(codex, isNotNull);
    expect(codex!.modelOptions.first.value, 'gpt-5.3-codex');
  });

  testWidgets(
    'AiChatMarkdown renders hoxi-cards block and AiImageCompareSheet slider updates cleanly',
    (tester) async {
      const md = '''
```hoxi-cards
{
  "title": "Candidates",
  "badge": "2 items",
  "entities": [
    {"title": "Option Alpha", "subtitle": "Fast", "badge": "Recommended", "badgeTone": "ok"},
    {"title": "Option Beta", "subtitle": "Compact"}
  ]
}
```
''';
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: SingleChildScrollView(
              child: Column(
                children: [
                  const AiChatMarkdown(text: md),
                  const AiImageCompareSheet(
                    beforeUrl: _kPngDataUrl,
                    afterUrl: _kPngDataUrl,
                  ),
                ],
              ),
            ),
          ),
        ),
      );

      expect(find.byKey(const ValueKey('ai_structured_rich_view')), findsOneWidget);
      expect(find.text('Option Alpha'), findsOneWidget);
      expect(find.text('50%'), findsOneWidget);

      final slider = tester.widget<Slider>(
        find.byKey(const ValueKey('ai_image_compare_slider')),
      );
      slider.onChanged!(0.75);
      await tester.pump();
      expect(find.text('75%'), findsOneWidget);
    },
  );
}
