import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/core/storage/active_node_context.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_approval_gate_helper.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_workspace_adapter.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/models/ai_plan_consent.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_approval_prompt.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_plan_consent_card.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_instruction_composer.dart';

class _StubApprovalApiClient extends ApiClient {
  _StubApprovalApiClient({required this.onGet, this.onPost})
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
    'HoxiApprovalGateHelper parses plan_consent, expiresAt, and structured reasonCode',
    () async {
      final futureMs = DateTime.now()
          .add(const Duration(minutes: 5))
          .millisecondsSinceEpoch;
      final client = _StubApprovalApiClient(
        onGet: (path, query) async {
          if (path == '/api/hoxi/permission') {
            return [
              {
                'id': 'per_1',
                'sessionID': 'ses_1',
                'permission': 'bash',
                'expiresAt': futureMs,
                'metadata': {
                  'command': 'rm -rf build/',
                  'reason': 'destructive',
                },
              },
            ];
          }
          if (path == '/api/hoxi/question') {
            return [
              {
                'id': 'que_plan_1',
                'sessionID': 'ses_1',
                'kind': 'plan_consent',
                'expiresAt': futureMs,
                'plan': {
                  'title': 'Refactor Auth Pipeline',
                  'summary': 'Split OAuth token refresh from HTTP transport.',
                  'steps': ['Extract refresh service', 'Add retry tests'],
                  'files': ['lib/auth/refresh.dart', 'test/auth_test.dart'],
                  'risks': ['Existing cached tokens need re-validation'],
                },
                'questions': [
                  {
                    'header': 'Plan Approval',
                    'question': 'Proceed with this plan?',
                    'options': [
                      {'label': 'Approve & Build'},
                      {'label': 'Revise Plan'},
                    ],
                  },
                ],
              },
            ];
          }
          return const <dynamic>[];
        },
      );

      final refs = <int, HoxiApprovalRef>{};
      final approvals = await HoxiApprovalGateHelper.fetchApprovals(
        client,
        stableId: HoxiWorkspaceAdapter.stablePositiveIntId,
        approvalsById: refs,
        resolveSessionDir: (_) => '/repo',
      );

      expect(approvals, hasLength(2));
      final perm = approvals.firstWhere((a) => !a.isQuestion);
      expect(perm.reasonCode, 'destructive');
      expect(perm.expiresAt, isNotNull);

      final planQ = approvals.firstWhere((a) => a.isQuestion);
      expect(planQ.isPlanConsent, isTrue);
      expect(planQ.planConsent?.title, 'Refactor Auth Pipeline');
      expect(planQ.planConsent?.steps, hasLength(2));
      expect(planQ.planConsent?.files, contains('lib/auth/refresh.dart'));
      expect(planQ.planConsent?.risks, hasLength(1));
      expect(planQ.expiresAt, isNotNull);
    },
  );

  test(
    'HoxiWorkspaceAdapter.sendAiCommand forwards explicit agentMode (plan/ask/debug)',
    () async {
      final sentAgents = <dynamic>[];
      final client = _StubApprovalApiClient(
        onGet: (path, query) async {
          if (path == '/api/hoxi/workspaces') {
            return {
              'workspaces': [
                {'name': 'Repo', 'path': '/repo'},
              ],
            };
          }
          if (path == '/api/hoxi/sessions') {
            return [
              {
                'id': 'ses_mode_1',
                'directory': '/repo',
                'title': 'Mode Test',
                'runtime': 'native',
                'model': 'openai/gpt-5.4',
              },
            ];
          }
          return <String, dynamic>{};
        },
        onPost: (path, data) async {
          if (path == '/api/hoxi/sessions/ses_mode_1/prompt_async') {
            sentAgents.add(data['agent']);
            return {'ok': true, 'instructionId': 1};
          }
          return {'ok': true};
        },
      );

      final adapter = HoxiWorkspaceAdapter(client);
      final sessions = await adapter.getSessions();
      await adapter.sendAiCommand(
        sessionId: sessions.first.id,
        command: 'Draft migration plan',
        agentMode: 'plan',
      );
      await adapter.sendAiCommand(
        sessionId: sessions.first.id,
        command: 'Explain router',
        agentMode: 'ask',
      );
      expect(sentAgents, ['plan', 'ask']);
    },
  );

  testWidgets(
    'AiApprovalPrompt renders plan_consent preview card and expiry countdown badge',
    (tester) async {
      final approval = AiApproval(
        id: 11,
        sessionId: 1,
        taskId: 1,
        instructionId: 0,
        requestUserId: 1,
        approveUserId: 0,
        title: '计划确认 · Migrate DB',
        content: 'Proceed?',
        riskLevel: 'normal',
        status: 'pending',
        decision: '',
        decisionReason: '',
        createdAt: DateTime.now(),
        updatedAt: DateTime.now(),
        decisionAt: null,
        expiresAt: DateTime.now().add(const Duration(minutes: 4)),
        planConsent: const AiPlanConsent(
          title: 'Migrate DB',
          summary: 'Add composite index safely',
          steps: ['Create migration', 'Run dry-run'],
          files: ['db/001.sql'],
          risks: ['Brief lock during index creation'],
        ),
        questions: const [
          AiQuestionItem(
            question: 'Execute plan?',
            options: [AiQuestionOption(label: 'Yes')],
          ),
        ],
      );

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: AiApprovalPrompt(
              approval: approval,
              loading: false,
              onDecision: (_, _) async {},
            ),
          ),
        ),
      );

      expect(find.byKey(const ValueKey('ai_plan_consent_card')), findsOneWidget);
      expect(find.text('Migrate DB'), findsOneWidget);
      expect(find.text('db/001.sql'), findsOneWidget);
      expect(find.byKey(const ValueKey('approval_expiry_badge')), findsOneWidget);
    },
  );

  testWidgets(
    'CodeInstructionComposer shows mode switcher, Steer button when canSteer, and AiPlanFollowupBar',
    (tester) async {
      var mode = 'build';
      var steered = false;
      var builtPlan = false;
      final textCtrl = TextEditingController();
      final focus = FocusNode();
      addTearDown(() {
        textCtrl.dispose();
        focus.dispose();
      });

      await tester.pumpWidget(
        ProviderScope(
          child: MaterialApp(
            locale: const Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: Scaffold(
              body: Column(
                mainAxisAlignment: MainAxisAlignment.end,
                children: [
                  AiPlanFollowupBar(
                    onExecuteBuild: () => builtPlan = true,
                    onDismiss: () {},
                  ),
                  CodeInstructionComposer(
                    controller: textCtrl,
                    focusNode: focus,
                    enabled: true,
                    closed: false,
                    onSend: () {},
                    isRunning: true,
                    canSteer: true,
                    onSteerSend: () => steered = true,
                    showModeSwitcher: true,
                    agentMode: mode,
                    onAgentModeChanged: (next) => mode = next,
                  ),
                ],
              ),
            ),
          ),
        ),
      );

      await tester.tap(find.byKey(const ValueKey('plan_followup_build_btn')));
      expect(builtPlan, isTrue);

      await tester.tap(find.byKey(const ValueKey('code_composer_steer_button')));
      expect(steered, isTrue);

      await tester.tap(find.byKey(const ValueKey('code_composer_mode_chip')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const ValueKey('composer_mode_option_plan')));
      await tester.pumpAndSettle();
      expect(mode, 'plan');
    },
  );
}
