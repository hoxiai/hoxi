import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/storage_service.dart';
import 'package:hoxi/features/ai_workspace/data/ai_workspace_repository.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/models/code_model_catalog.dart';
import 'package:hoxi/features/ai_workspace/models/code_model_quick_access.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/ai_workspace_controller.dart';
import 'package:hoxi/features/ai_workspace/presentation/screens/code_session_sheet.dart';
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

  test('CodeModelCatalog persists reasoning effort and prioritizes last selected > configured default > fallbackSession', () async {
    await CodeModelCatalog.saveLastSelection(
      model: 'openai/gpt-5.4',
      executorId: 'native',
      reasoningEffort: 'high',
    );
    expect(CodeModelCatalog.lastSelectedEffort, 'high');
    expect((await CodeModelCatalog.loadLastSelection())?.reasoningEffort, 'high');

    await CodeModelCatalog.saveLastEffort('low');
    expect(CodeModelCatalog.lastSelection?.model, 'openai/gpt-5.4');
    expect(CodeModelCatalog.lastSelectedEffort, 'low');

    await CodeModelCatalog.saveLastEffort('');
    expect(CodeModelCatalog.lastSelectedEffort, '');
    expect(CodeModelCatalog.lastSelection?.reasoningEffort, isNull);

    await CodeModelCatalog.clearLastSelection();
    expect(CodeModelCatalog.lastSelection, isNull);
    expect(CodeModelCatalog.lastSelectedEffort, '');

    const executorWithDefault = CodeExecutor(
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
        CodeExecutorOption(value: 'anthropic/claude-sonnet-4-6', label: 'Claude Sonnet 4.6'),
        CodeExecutorOption(value: 'openai/gpt-5.4', label: 'GPT-5.4'),
        CodeExecutorOption(value: 'google/gemini-3.1-pro', label: 'Gemini 3.1 Pro'),
        CodeExecutorOption(value: 'deepseek/deepseek-chat', label: 'DeepSeek Chat'),
      ],
    );
    final oldSession = AiDevSession(
      id: 9,
      userId: 1,
      projectId: 1,
      title: 'Old Historical Session',
      agentName: 'native',
      workDir: '/work/demo',
      sourceWorkDir: '/work/demo',
      worktreeBranch: '',
      isolationMode: 'local',
      status: 'idle',
      currentStage: 'idle',
      approvalPolicy: 'safe_auto',
      providerModel: 'deepseek/deepseek-chat',
      lastTaskId: 9,
      currentTaskTitle: 'Old Historical Session',
      createdAt: DateTime.utc(2026, 1, 1),
      updatedAt: DateTime.utc(2026, 1, 1),
      lastInstructionAt: DateTime.utc(2026, 1, 1),
    );

    // Without manual selection, configured default beats historical session.
    expect(
      CodeModelCatalog.resolvePreferredModelForExecutors(
        [executorWithDefault],
        fallbackSession: oldSession,
      )?.value,
      'google/gemini-3.1-pro',
    );

    // Manual selection beats configured default.
    await CodeModelCatalog.saveLastSelection(model: 'openai/gpt-5.4', executorId: 'native');
    expect(
      CodeModelCatalog.resolvePreferredModelForExecutors(
        [executorWithDefault],
        fallbackSession: oldSession,
      )?.value,
      'openai/gpt-5.4',
    );

    // Unavailable/removed manual selection falls back to configured default (not historical session).
    await CodeModelCatalog.saveLastSelection(model: 'removed/deleted-model', executorId: 'other');
    expect(
      CodeModelCatalog.resolvePreferredModelForExecutors(
        [executorWithDefault],
        fallbackSession: oldSession,
      )?.value,
      'google/gemini-3.1-pro',
    );

    // Without manual selection or configured default, falls back to historical session before first model.
    await CodeModelCatalog.clearLastSelection();
    const executorNoDefault = CodeExecutor(
      id: 'native',
      name: 'Hoxi Native',
      description: '',
      available: true,
      version: '1.0',
      reason: '',
      nativeTerminal: false,
      capabilities: ['automation'],
      approvalPolicies: ['safe_auto'],
      modelOptions: [
        CodeExecutorOption(value: 'anthropic/claude-sonnet-4-6', label: 'Claude Sonnet 4.6'),
        CodeExecutorOption(value: 'deepseek/deepseek-chat', label: 'DeepSeek Chat'),
      ],
    );
    expect(
      CodeModelCatalog.resolvePreferredModelForExecutors(
        [executorNoDefault],
        fallbackSession: oldSession,
      )?.value,
      'deepseek/deepseek-chat',
    );
  });

  test('HoxiWorkspaceAdapter persists effort-only change without hijacking last model and reuses clamped effort on createSession', () async {
    await CodeModelCatalog.saveLastSelection(
      model: 'openai/gpt-5.4',
      executorId: 'native',
      reasoningEffort: 'medium',
    );

    final client = _EffortStubApiClient();
    final adapter = HoxiWorkspaceAdapter(client);
    await adapter.getExecutors();
    final existing = (await adapter.getSessions()).single;

    // Effort-only update on an older session using a different model must not overwrite lastSelectedModel.
    await adapter.updateSessionModel(existing.id, reasoningEffort: 'max');
    expect(CodeModelCatalog.lastSelection?.model, 'openai/gpt-5.4');
    expect(CodeModelCatalog.lastSelectedEffort, 'max');

    // New session inherits lastSelectedEffort clamped to target model's supported efforts ('max' -> 'high').
    final created = await adapter.createSession(
      projectId: 1,
      executorId: 'native',
      approvalPolicy: 'safe_auto',
      model: 'openai/gpt-5.4',
    );
    expect(created.reasoningEffort, 'high');
    // Preserves user's preferred effort ('max') instead of overwriting with the clamped value.
    expect(CodeModelCatalog.lastSelectedEffort, 'max');
  });

  testWidgets('CodeSessionSheet remembers reasoning effort across new sessions and clamps per model', (tester) async {
    final repo = _FakeEffortRepo();
    final state = AiWorkspaceState(
      projects: const [
        CodeProject(id: 1, name: 'Demo', workDir: '/work/demo', sourceDirs: ['/work/demo']),
      ],
      executors: const [
        CodeExecutor(
          id: 'native',
          name: 'Hoxi Native',
          description: '',
          available: true,
          version: '1.0',
          reason: '',
          nativeTerminal: false,
          capabilities: ['automation'],
          approvalPolicies: ['safe_auto'],
          modelOptions: [
            CodeExecutorOption(
              value: 'openai/gpt-5.4',
              label: 'OpenAI · GPT-5.4',
              efforts: ['low', 'medium', 'high'],
            ),
            CodeExecutorOption(
              value: 'anthropic/claude-haiku-4-5',
              label: 'Anthropic · Claude Haiku 4.5',
            ),
          ],
        ),
      ],
      isLoading: false,
    );

    final firstController = _FakeEffortSessionController(state);
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          aiWorkspaceRepositoryProvider.overrideWithValue(repo),
          aiWorkspaceControllerProvider.overrideWith(() => firstController),
        ],
        child: MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: const Scaffold(body: CodeSessionSheet()),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final highChip = find.byKey(const ValueKey('session_effort_high'));
    await tester.ensureVisible(highChip);
    await tester.pumpAndSettle();
    await tester.tap(highChip);
    await tester.pumpAndSettle();
    expect(CodeModelCatalog.lastSelectedEffort, 'high');

    // Reopen CodeSessionSheet: high effort should be pre-selected and applied on create.
    final secondController = _FakeEffortSessionController(state);
    await tester.pumpWidget(
      ProviderScope(
        key: const ValueKey('reopened_effort_sheet'),
        overrides: [
          aiWorkspaceRepositoryProvider.overrideWithValue(repo),
          aiWorkspaceControllerProvider.overrideWith(() => secondController),
        ],
        child: MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: const Scaffold(body: CodeSessionSheet()),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final restoredChip = tester.widget<ChoiceChip>(
      find.byKey(const ValueKey('session_effort_high')),
    );
    expect(restoredChip.selected, isTrue);

    final createBtn = find.widgetWithText(FilledButton, '新建');
    await tester.ensureVisible(createBtn);
    await tester.pumpAndSettle();
    await tester.tap(createBtn);
    await tester.pumpAndSettle();

    expect(secondController.lastModel, 'openai/gpt-5.4');
    expect(secondController.lastReasoningEffort, 'high');
  });
}

class _EffortStubApiClient extends ApiClient {
  _EffortStubApiClient() : super.forNode(StorageService.activeNodeContext);

  @override
  Future<ApiResponse<T>> get<T>(
    String path, {
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final Object data = switch (path) {
      '/api/hoxi/workspaces' => const {
        'workspaces': [{'name': 'Demo', 'path': '/work/demo'}],
      },
      '/api/hoxi/system-info' => const {'nativeEngineReady': true},
      '/api/hoxi/provider/models' => const {
        'providers': [
          {
            'id': 'openai',
            'models': [
              {'id': 'gpt-5.4', 'efforts': ['low', 'medium', 'high']},
            ],
          },
          {
            'id': 'anthropic',
            'models': [
              {'id': 'claude-sonnet-4-6', 'efforts': ['low', 'medium', 'high', 'max']},
            ],
          },
        ],
      },
      '/api/hoxi/sessions' => const [
        {
          'id': 'ses_old',
          'title': 'Old Session',
          'directory': '/work/demo',
          'runtime': 'native',
          'providerID': 'anthropic',
          'modelID': 'claude-sonnet-4-6',
        },
      ],
      _ => const <String, dynamic>{},
    };
    return ApiResponse<T>(code: 200, msg: 'ok', data: data as T);
  }

  @override
  Future<ApiResponse<T>> post<T>(
    String path, {
    Object? data,
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final res = path == '/api/hoxi/sessions'
        ? const {
            'id': 'ses_new',
            'title': 'New Session',
            'directory': '/work/demo',
            'runtime': 'native',
            'providerID': 'openai',
            'modelID': 'gpt-5.4',
          }
        : const <String, dynamic>{'ok': true};
    return ApiResponse<T>(code: 200, msg: 'ok', data: res as T);
  }
}

class _FakeEffortRepo extends AiWorkspaceRepository {
  _FakeEffortRepo() : super(ApiClient());
}

class _FakeEffortSessionController extends AiWorkspaceController {
  _FakeEffortSessionController(this._initial);

  final AiWorkspaceState _initial;
  String? lastModel;
  String? lastReasoningEffort;

  @override
  AiWorkspaceState build() => _initial;

  @override
  Future<bool> updateSessionModel({
    String? model,
    String? reasoningEffort,
    String? executorId,
  }) async {
    if (model != null) lastModel = model;
    if (reasoningEffort != null) lastReasoningEffort = reasoningEffort;
    return true;
  }

  @override
  Future<AiDevSession> createSession({
    required int projectId,
    required String executorId,
    required String approvalPolicy,
    String title = '',
    bool isolated = false,
    String model = '',
  }) async {
    lastModel = model;
    return AiDevSession(
      id: 99,
      userId: 1,
      projectId: projectId,
      title: 'New Session',
      agentName: executorId,
      workDir: '/work/demo',
      sourceWorkDir: '/work/demo',
      worktreeBranch: '',
      isolationMode: 'local',
      status: 'active',
      currentStage: 'idle',
      approvalPolicy: approvalPolicy,
      providerModel: model,
      lastTaskId: 99,
      currentTaskTitle: 'New Session',
      createdAt: DateTime.utc(2026, 1, 1),
      updatedAt: DateTime.utc(2026, 1, 1),
      lastInstructionAt: DateTime.utc(2026, 1, 1),
    );
  }
}
