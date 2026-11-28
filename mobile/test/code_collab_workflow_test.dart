import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/features/ai_workspace/models/code_collab_workflow.dart';
import 'package:hoxi/features/ai_workspace/models/code_convoy_plan.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_collab_pm_spec_sheet.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/task_context_app_bar_widgets.dart';

void main() {
  group('CodeCollabWorkflow prompt builders & convoy contract', () {
    test(
      'buildPmSpecPrompt builds read-only PM spec with dependent impl -> qa-verify convoy template',
      () {
        final zhPrompt = CodeCollabWorkflow.buildPmSpecPrompt(
          '优化订单列表分页加载性能',
          isZh: true,
          includeConvoyPlan: true,
        );
        expect(zhPrompt, contains('PM（产品与架构拆单）'));
        expect(zhPrompt, contains('本轮暂不直接修改业务源码'));
        expect(zhPrompt, contains('优化订单列表分页加载性能'));
        expect(zhPrompt, contains('hoxi-convoy'));
        expect(zhPrompt, contains('"id": "impl"'));
        expect(zhPrompt, contains('"id": "qa-verify"'));
        expect(zhPrompt, contains('"dependsOn": ["impl"]'));
        // User prompt itself must NOT trigger inline convoy block rendering before AI replies.
        final userPromptSegments = splitMarkdownWithConvoyBlocks(zhPrompt);
        expect(userPromptSegments.where((s) => s.convoyPlan != null), isEmpty);

        // Extract the JSON template inside ```json ... ``` and verify parseSubtaskPlanBlock compatibility.
        final jsonStart = zhPrompt.indexOf('{');
        final jsonEnd = zhPrompt.lastIndexOf('}');
        expect(jsonStart, greaterThan(0));
        expect(jsonEnd, greaterThan(jsonStart));
        final parsedPlan = parseSubtaskPlanBlock(
          zhPrompt.substring(jsonStart, jsonEnd + 1),
        );
        expect(parsedPlan, isNotNull);
        expect(parsedPlan!.concurrency, 2);
        expect(parsedPlan.tasks, hasLength(2));
        expect(parsedPlan.tasks[0].id, 'impl');
        expect(parsedPlan.tasks[0].dependsOn, isEmpty);
        expect(parsedPlan.tasks[1].id, 'qa-verify');
        expect(parsedPlan.tasks[1].dependsOn, equals(['impl']));
      },
    );

    test('buildPmSpecPrompt supports spec-only mode and English locale', () {
      final enSpecOnly = CodeCollabWorkflow.buildPmSpecPrompt(
        '',
        isZh: false,
        includeConvoyPlan: false,
      );
      expect(enSpecOnly, contains('PM (Product & Spec Planner)'));
      expect(enSpecOnly, contains('do NOT modify source files yet'));
      expect(enSpecOnly, isNot(contains('hoxi-convoy')));
      expect(enSpecOnly, contains('Wait for my confirmation'));
    });

    test(
      'buildQaVerifyPrompt and buildReleaseReviewPrompt enforce read-only verification boundaries',
      () {
        final qaZh = CodeCollabWorkflow.buildQaVerifyPrompt(
          focusHint: '空状态与断网重连',
          isZh: true,
        );
        expect(qaZh, contains('QA（质量与回归验收）'));
        expect(qaZh, contains('不要擅自改写业务逻辑'));
        expect(qaZh, contains('重点关注：空状态与断网重连'));
        expect(qaZh, contains('通过项 · 阻塞缺陷 · 边界风险与修复建议'));

        final reviewEn = CodeCollabWorkflow.buildReleaseReviewPrompt(
          focusHint: 'backward compatibility',
          isZh: false,
        );
        expect(reviewEn, contains('PM + QA Pre-Delivery Review'));
        expect(reviewEn, contains('Additional check: backward compatibility'));
        expect(reviewEn, contains('Ready to Merge'));
      },
    );
  });

  group('Development workflow menu and PM sheet', () {
    testWidgets(
      'shows workflow actions only in More and dispatches selections',
      (tester) async {
        await tester.binding.setSurfaceSize(const Size(390, 560));
        addTearDown(() => tester.binding.setSurfaceSize(null));
        String? selectedMenu;
        const actions = {
          'PM 拆单': 'pm_spec',
          'QA 验收': 'qa_verify',
          '交付联审': 'release_review',
          '质量门禁': 'quality_checks',
        };

        await tester.pumpWidget(
          MaterialApp(
            locale: const Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: Scaffold(
              appBar: AppBar(
                actions: [
                  AiChatHeaderActionCapsule(
                    hasSession: true,
                    searchOpen: false,
                    isWorkAppMode: false,
                    onOpenSessionSheet: () {},
                    onMenuSelected: (value) => selectedMenu = value,
                  ),
                ],
              ),
            ),
          ),
        );

        for (final action in actions.entries) {
          expect(find.text(action.key), findsNothing);
          await tester.tap(find.byKey(const ValueKey('ai_chat_more_menu_btn')));
          await tester.pumpAndSettle();
          expect(find.text('研发流程'), findsOneWidget);
          final item = find.text(action.key);
          expect(item, findsOneWidget);
          await tester.ensureVisible(item);
          await tester.tap(item);
          await tester.pumpAndSettle();
          expect(selectedMenu, action.value);
        }
      },
    );

    testWidgets('closed coding sessions keep only the quality gate', (
      tester,
    ) async {
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('en'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            appBar: AppBar(
              actions: [
                AiChatHeaderActionCapsule(
                  hasSession: true,
                  searchOpen: false,
                  isDevelopmentClosed: true,
                  onOpenSessionSheet: () {},
                  onMenuSelected: (_) {},
                ),
              ],
            ),
          ),
        ),
      );

      await tester.tap(find.byKey(const ValueKey('ai_chat_more_menu_btn')));
      await tester.pumpAndSettle();
      expect(find.text('Development Workflow'), findsOneWidget);
      expect(
        find.byWidgetPredicate(
          (widget) =>
              widget is PopupMenuItem<String> &&
              widget.value == 'quality_checks',
        ),
        findsOneWidget,
      );
      expect(find.text('PM Spec'), findsNothing);
      expect(find.text('QA Verify'), findsNothing);
      expect(find.text('Release Check'), findsNothing);
    });

    testWidgets(
      'AiChatHeaderActionCapsule gates terminal to GoPanel and fork_session to Hoxi nodes',
      (tester) async {
        String? selected;

        Widget buildHarness({required bool isHoxi, bool isWorkAppMode = false}) {
          return MaterialApp(
            locale: const Locale('en'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: Scaffold(
              appBar: AppBar(
                actions: [
                  AiChatHeaderActionCapsule(
                    hasSession: true,
                    searchOpen: false,
                    isHoxi: isHoxi,
                    isWorkAppMode: isWorkAppMode,
                    onOpenSessionSheet: () {},
                    onMenuSelected: (v) => selected = v,
                  ),
                ],
              ),
            ),
          );
        }

        // GoPanel node: terminal shown, fork_session hidden.
        await tester.pumpWidget(buildHarness(isHoxi: false));
        await tester.tap(find.byKey(const ValueKey('ai_chat_more_menu_btn')));
        await tester.pumpAndSettle();
        final terminalItem = find.byWidgetPredicate(
          (w) => w is PopupMenuItem<String> && w.value == 'terminal',
        );
        final forkItem = find.byWidgetPredicate(
          (w) => w is PopupMenuItem<String> && w.value == 'fork_session',
        );
        expect(terminalItem, findsOneWidget);
        expect(forkItem, findsNothing);
        await tester.tap(terminalItem);
        await tester.pumpAndSettle();
        expect(selected, 'terminal');

        // Hoxi Desktop node: terminal hidden, fork_session shown.
        selected = null;
        await tester.pumpWidget(buildHarness(isHoxi: true));
        await tester.tap(find.byKey(const ValueKey('ai_chat_more_menu_btn')));
        await tester.pumpAndSettle();
        expect(terminalItem, findsNothing);
        expect(forkItem, findsOneWidget);
        await tester.ensureVisible(forkItem);
        await tester.tap(forkItem);
        await tester.pumpAndSettle();
        expect(selected, 'fork_session');

        // Hoxi Work App mode: both terminal and fork_session hidden.
        await tester.pumpWidget(buildHarness(isHoxi: true, isWorkAppMode: true));
        await tester.tap(find.byKey(const ValueKey('ai_chat_more_menu_btn')));
        await tester.pumpAndSettle();
        expect(terminalItem, findsNothing);
        expect(forkItem, findsNothing);
      },
    );

    testWidgets('CodeCollabPmSpecSheet collects goal and convoy switch state', (
      tester,
    ) async {
      PmSpecSheetResult? sheetResult;

      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: Builder(
              builder: (context) => ElevatedButton(
                onPressed: () async {
                  sheetResult = await CodeCollabPmSpecSheet.show(context);
                },
                child: const Text('open'),
              ),
            ),
          ),
        ),
      );

      await tester.tap(find.text('open'));
      await tester.pumpAndSettle();

      expect(find.text('PM 需求拆单与编队'), findsOneWidget);
      await tester.enterText(
        find.byKey(const ValueKey('collab_pm_goal_input')),
        '给工作台增加门禁状态徽标',
      );
      await tester.tap(find.byKey(const ValueKey('collab_pm_convoy_switch')));
      await tester.pump();
      await tester.tap(find.byKey(const ValueKey('collab_pm_submit_btn')));
      await tester.pumpAndSettle();

      expect(sheetResult, isNotNull);
      expect(sheetResult!.goal, '给工作台增加门禁状态徽标');
      expect(sheetResult!.includeConvoyPlan, isFalse);
    });
  });
}
