import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/models/code_model_catalog.dart';
import 'package:hoxi/features/ai_workspace/models/code_model_quick_access.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_model_selector_sheet.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_project_selector_field.dart';
import 'package:shared_preferences/shared_preferences.dart';

void main() {
  setUp(() async {
    SharedPreferences.setMockInitialValues({});
    await CodeModelCatalog.clearLastSelection();
    await CodeRecentProjectStore.clear();
  });

  test('CodeModelCatalog persists bounded deduplicated recent models and honors executor defaultModel', () async {
    await CodeModelCatalog.saveLastSelection(model: 'openai/gpt-5.4', executorId: 'native');
    await CodeModelCatalog.saveLastSelection(model: 'anthropic/claude-sonnet-4-6', executorId: 'native');
    await CodeModelCatalog.saveLastSelection(model: 'openai/gpt-5.4', executorId: 'native');

    expect(CodeModelCatalog.lastSelection?.model, 'openai/gpt-5.4');
    expect(
      CodeModelCatalog.recentSelections.map((e) => e.model).toList(),
      ['openai/gpt-5.4', 'anthropic/claude-sonnet-4-6'],
    );

    const executor = CodeExecutor(
      id: 'native',
      name: 'Hoxi Native',
      description: '',
      available: true,
      version: '1.0',
      reason: '',
      nativeTerminal: false,
      capabilities: ['automation'],
      approvalPolicies: ['safe_auto'],
      defaultModel: 'google/gemini-3.1-pro',
      modelOptions: [
        CodeExecutorOption(value: 'anthropic/claude-sonnet-4-6', label: 'Anthropic · Claude Sonnet 4.6'),
        CodeExecutorOption(value: 'openai/gpt-5.4', label: 'OpenAI · GPT-5.4'),
        CodeExecutorOption(value: 'google/gemini-3.1-pro', label: 'Google · Gemini 3.1 Pro'),
        CodeExecutorOption(value: 'deepseek/deepseek-chat', label: 'DeepSeek · DeepSeek Chat'),
      ],
    );

    final def = CodeModelCatalog.defaultModelForExecutors([executor]);
    expect(def?.value, 'google/gemini-3.1-pro');

    final catalog = CodeModelCatalog.buildUnifiedCatalog(
      executors: [executor],
      selectedExecutor: executor,
      currentModel: 'deepseek/deepseek-chat',
    );
    final partitioned = CodeModelQuickAccess.partition(
      allModels: catalog,
      executors: [executor],
      selectedExecutor: executor,
      currentModel: 'deepseek/deepseek-chat',
    );
    expect(
      partitioned.quick.map((m) => m.value).toList(),
      [
        'google/gemini-3.1-pro',
        'deepseek/deepseek-chat',
        'openai/gpt-5.4',
        'anthropic/claude-sonnet-4-6',
      ],
    );
    expect(partitioned.rest, isEmpty);
  });

  testWidgets('CodeModelSelectorSheet pins default and recent models, collapses >6 models behind view-all, and searches all models', (tester) async {
    await CodeModelCatalog.saveLastSelection(
      model: 'deepseek/deepseek-chat',
      executorId: 'native',
    );

    const executor = CodeExecutor(
      id: 'native',
      name: 'Hoxi Native',
      description: '',
      available: true,
      version: '1.0',
      reason: '',
      nativeTerminal: false,
      capabilities: ['automation'],
      approvalPolicies: ['safe_auto'],
      defaultModel: 'google/gemini-3.1-pro',
      modelOptions: [
        CodeExecutorOption(value: 'anthropic/claude-sonnet-4-6', label: 'Anthropic · Claude Sonnet 4.6'),
        CodeExecutorOption(value: 'anthropic/claude-opus-4-6', label: 'Anthropic · Claude Opus 4.6'),
        CodeExecutorOption(value: 'openai/gpt-5.4', label: 'OpenAI · GPT-5.4'),
        CodeExecutorOption(value: 'openai/gpt-5.3-codex', label: 'OpenAI · GPT-5.3 Codex'),
        CodeExecutorOption(value: 'google/gemini-3.1-pro', label: 'Google · Gemini 3.1 Pro'),
        CodeExecutorOption(value: 'deepseek/deepseek-chat', label: 'DeepSeek · DeepSeek Chat'),
        CodeExecutorOption(value: 'qwen/qwen3-coder-plus', label: 'Qwen · Qwen3 Coder Plus'),
      ],
    );

    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: Builder(
            builder: (context) => ElevatedButton(
              onPressed: () => CodeModelSelectorSheet.show(
                context,
                executors: const [executor],
                selectedExecutor: executor,
                selectedModel: 'openai/gpt-5.4',
              ),
              child: const Text('Open Sheet'),
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.text('Open Sheet'));
    await tester.pumpAndSettle();

    expect(find.text('默认与最近使用'), findsOneWidget);
    expect(find.byKey(const ValueKey('model_provider___recent__')), findsNothing);
    expect(find.text('默认'), findsWidgets);

    final defaultTop = tester.getTopLeft(
      find.byKey(const ValueKey('code_model_option_native_google/gemini-3.1-pro')),
    );
    final currentTop = tester.getTopLeft(
      find.byKey(const ValueKey('code_model_option_native_openai/gpt-5.4')),
    );
    final recentTop = tester.getTopLeft(
      find.byKey(const ValueKey('code_model_option_native_deepseek/deepseek-chat')),
    );
    expect(defaultTop.dy, lessThan(currentTop.dy));
    expect(currentTop.dy, lessThan(recentTop.dy));

    // >6 models collapses remaining models behind the View All entry.
    expect(find.byKey(const ValueKey('code_model_view_all_button')), findsOneWidget);
    expect(find.text('查看全部模型 (7)'), findsOneWidget);
    expect(
      find.byKey(const ValueKey('code_model_option_native_qwen/qwen3-coder-plus')),
      findsNothing,
    );

    // Search always searches the full model list even while collapsed.
    await tester.enterText(
      find.byKey(const ValueKey('code_model_search_field')),
      'qwen',
    );
    await tester.pumpAndSettle();
    expect(
      find.byKey(const ValueKey('code_model_option_native_qwen/qwen3-coder-plus')),
      findsOneWidget,
    );

    // Clear search and expand all models via View All.
    await tester.enterText(find.byKey(const ValueKey('code_model_search_field')), '');
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('code_model_view_all_button')));
    await tester.pumpAndSettle();
    expect(find.byKey(const ValueKey('code_model_view_all_button')), findsNothing);
    expect(
      find.byKey(const ValueKey('code_model_option_native_anthropic/claude-sonnet-4-6')),
      findsOneWidget,
    );
  });

  testWidgets('CodeProjectSelectorField places current and recently used projects first', (tester) async {
    const projects = [
      CodeProject(id: 1, name: 'Alpha', description: '', workDir: '/work/alpha'),
      CodeProject(id: 2, name: 'Beta', description: '', workDir: '/work/beta'),
      CodeProject(id: 3, name: 'Gamma', description: '', workDir: '/work/gamma'),
    ];
    await CodeRecentProjectStore.record(projects[2]);

    int? picked;
    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: CodeProjectSelectorField(
            projects: projects,
            selectedProjectId: 2,
            onChanged: (id) => picked = id,
          ),
        ),
      ),
    );

    await tester.tap(find.byKey(const ValueKey('code_project_selector_field')));
    await tester.pumpAndSettle();

    final selectedTop = tester.getTopLeft(find.byKey(const ValueKey('code_project_option_2')));
    final recentTop = tester.getTopLeft(find.byKey(const ValueKey('code_project_option_3')));
    final otherTop = tester.getTopLeft(find.byKey(const ValueKey('code_project_option_1')));
    expect(selectedTop.dy, lessThan(recentTop.dy));
    expect(recentTop.dy, lessThan(otherTop.dy));
    expect(find.text('最近'), findsOneWidget);

    await tester.tap(find.byKey(const ValueKey('code_project_option_1')));
    await tester.pumpAndSettle();
    expect(picked, 1);
    expect(CodeRecentProjectStore.recentKeys.first, '/work/alpha');
  });
}
