import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/features/ai_workspace/models/ai_session_state_info.dart';
import 'package:hoxi/features/ai_workspace/models/code_git_review.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_composer_status_bar.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/code_instruction_composer.dart';
import 'package:shared_preferences/shared_preferences.dart';

void main() {
  setUp(() {
    SharedPreferences.setMockInitialValues({});
  });

  testWidgets(
    'removes obsolete preview/approval chips and provides model selector and attachments',
    (tester) async {
      final controller = TextEditingController();
      final focusNode = FocusNode();
      addTearDown(controller.dispose);
      addTearDown(focusNode.dispose);
      var modelTapped = 0;
      var filePicked = 0;
      var galleryPicked = 0;
      var removedFile = '';

      Widget subject() => ProviderScope(
        child: MaterialApp(
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: CodeInstructionComposer(
              controller: controller,
              focusNode: focusNode,
              enabled: true,
              closed: false,
              modelLabel: 'claude-sonnet-4-5',
              reasoningEffort: 'high',
              onSelectModel: () => modelTapped++,
              attachedFiles: const ['lib/main.dart'],
              onRemoveAttachedFile: (f) => removedFile = f,
              onPickWorkspaceFile: () => filePicked++,
              onPickFromGallery: () => galleryPicked++,
              onSend: () {},
            ),
          ),
        ),
      );

      await tester.pumpWidget(subject());

      // 不再渲染「自动收集预览」「危险操作先审批」等冗余胶囊；附件入口改为纯图标降噪
      expect(find.text('自动收集预览'), findsNothing);
      expect(find.text('危险操作先审批'), findsNothing);
      expect(find.text('附件'), findsNothing);

      // 展示当前模型与推理强度，点击可切换；右侧按钮贴右对齐
      expect(find.text('claude-sonnet-4-5 · high'), findsOneWidget);
      final composerRight = tester
          .getRect(find.byType(CodeInstructionComposer))
          .right;
      final sendRight = tester
          .getRect(find.byKey(const ValueKey('code_composer_send_button')))
          .right;
      expect(composerRight - sendRight, lessThanOrEqualTo(24));
      await tester.tap(find.byKey(const ValueKey('overview_model_chip')));
      expect(modelTapped, 1);

      // 展示已挂载文件胶囊并支持移除
      expect(find.text('@lib/main.dart'), findsOneWidget);
      await tester.tap(find.byIcon(Icons.close_rounded));
      expect(removedFile, 'lib/main.dart');

      // 点击「附件」弹出选择菜单（引用项目文件 / 从相册选择图片）
      await tester.tap(
        find.byKey(const ValueKey('code_composer_attachment_button')),
      );
      await tester.pumpAndSettle();
      expect(find.text('引用工作区文件 (@文件)'), findsOneWidget);
      await tester.tap(find.byKey(const ValueKey('code_composer_attach_file')));
      await tester.pumpAndSettle();
      expect(filePicked, 1);

      await tester.tap(
        find.byKey(const ValueKey('code_composer_attachment_button')),
      );
      await tester.pumpAndSettle();
      await tester.tap(
        find.byKey(const ValueKey('code_composer_attach_gallery')),
      );
      await tester.pumpAndSettle();
      expect(galleryPicked, 1);
    },
  );

  testWidgets('disables model, attachment, and send actions with no active session', (
    tester,
  ) async {
    final controller = TextEditingController();
    final focusNode = FocusNode();
    addTearDown(controller.dispose);
    addTearDown(focusNode.dispose);
    var modelTapped = 0;
    var sends = 0;

    await tester.pumpWidget(
      ProviderScope(
        child: MaterialApp(
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: CodeInstructionComposer(
              controller: controller,
              focusNode: focusNode,
              enabled: false,
              closed: false,
              onSelectModel: () => modelTapped++,
              onSend: () => sends++,
            ),
          ),
        ),
      ),
    );

    await tester.tap(find.byKey(const ValueKey('overview_model_chip')));
    await tester.tap(find.byKey(const ValueKey('code_composer_send_button')));
    expect(modelTapped, 0);
    expect(sends, 0);
  });

  testWidgets(
    'inlines compact token badge on empty input row and opens breakdown sheet on tap',
    (tester) async {
      tester.view.devicePixelRatio = 1;
      tester.view.physicalSize = const Size(375, 812);
      addTearDown(tester.view.reset);

      final controller = TextEditingController();
      final focusNode = FocusNode();
      addTearDown(controller.dispose);
      addTearDown(focusNode.dispose);

      await tester.pumpWidget(
        ProviderScope(
          child: MaterialApp(
            locale: const Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: Scaffold(
              body: Align(
                alignment: Alignment.bottomCenter,
                child: CodeInstructionComposer(
                  controller: controller,
                  focusNode: focusNode,
                  enabled: true,
                  closed: false,
                  onSend: () {},
                  statusData: const AiComposerStatusData(
                    contextInputTokens: 10000,
                    contextCachedTokens: 5000,
                    contextOutputTokens: 1200,
                    contextTotalTokens: 15000,
                  ),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      // 空输入且无代码改动时不额外占顶行，微标直接内联在输入框右侧
      expect(
        find.byKey(const ValueKey('ai_composer_status_bar')),
        findsNothing,
      );
      final pillFinder = find.byKey(const ValueKey('ai_context_watermark_pill'));
      expect(pillFinder, findsOneWidget);
      expect(find.text('15.0k · 33%'), findsOneWidget);

      final fieldCenterY = tester.getCenter(find.byType(TextField)).dy;
      final pillCenterY = tester.getCenter(pillFinder).dy;
      expect((fieldCenterY - pillCenterY).abs(), lessThanOrEqualTo(4));

      // 点击打开完整 Token 拆解弹窗
      await tester.tap(pillFinder);
      await tester.pumpAndSettle();
      expect(find.text('上下文 Token 用量'), findsOneWidget);
      expect(find.text('5.0k (33%)'), findsOneWidget);
      expect(find.text('1.2k'), findsOneWidget);
      Navigator.of(tester.element(find.text('上下文 Token 用量'))).pop();
      await tester.pumpAndSettle();

      // 输入草稿文本后自动移入顶部状态眉，保持输入框全宽
      controller.text = 'Refactor composer status strip';
      await tester.pumpAndSettle();
      expect(
        find.byKey(const ValueKey('ai_composer_status_bar')),
        findsOneWidget,
      );
      expect(pillFinder, findsOneWidget);

      // 弹键盘时 Token 微标与收起键盘共享同一行（不叠两行）
      await tester.showKeyboard(find.byType(TextField));
      tester.view.viewInsets = const FakeViewPadding(bottom: 300);
      await tester.pumpAndSettle();
      final hideBtn = find.byKey(
        const ValueKey('code_composer_hide_keyboard_button'),
      );
      expect(hideBtn, findsOneWidget);
      expect(pillFinder, findsOneWidget);
      expect(
        (tester.getCenter(pillFinder).dy - tester.getCenter(hideBtn).dy).abs(),
        lessThanOrEqualTo(4),
      );
    },
  );

  testWidgets(
    'unifies compact code diffs, todos, token badge, and keyboard dismiss into one strip',
    (tester) async {
      tester.view.devicePixelRatio = 1;
      tester.view.physicalSize = const Size(375, 812);
      addTearDown(tester.view.reset);

      final controller = TextEditingController();
      final focusNode = FocusNode();
      addTearDown(controller.dispose);
      addTearDown(focusNode.dispose);

      var reviewOpened = 0;
      String? diffFileOpened;

      await tester.pumpWidget(
        ProviderScope(
          child: MaterialApp(
            locale: const Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: Scaffold(
              body: Align(
                alignment: Alignment.bottomCenter,
                child: CodeInstructionComposer(
                  controller: controller,
                  focusNode: focusNode,
                  enabled: true,
                  closed: false,
                  isRunning: true,
                  onSend: () {},
                  statusData: AiComposerStatusData(
                    changedFiles: const [
                      'lib/a.dart',
                      'lib/features/b.dart',
                    ],
                    changedFileStats: const [
                      CodeGitFile(
                        path: 'lib/a.dart',
                        oldPath: '',
                        workspacePath: '/repo',
                        indexStatus: 'M',
                        worktreeStatus: 'M',
                        staged: false,
                        changed: true,
                        untracked: false,
                        additions: 30,
                        deletions: 5,
                      ),
                      CodeGitFile(
                        path: 'lib/features/b.dart',
                        oldPath: '',
                        workspacePath: '/repo',
                        indexStatus: 'M',
                        worktreeStatus: 'M',
                        staged: false,
                        changed: true,
                        untracked: false,
                        additions: 12,
                        deletions: 3,
                      ),
                    ],
                    diffAdditions: 42,
                    diffDeletions: 8,
                    todos: const [
                      CodeTodoItem(
                        id: 't1',
                        content: '精简状态栏',
                        status: 'completed',
                      ),
                      CodeTodoItem(
                        id: 't2',
                        content: '补充回归测试',
                        status: 'in_progress',
                      ),
                    ],
                    onOpenGitReview: () => reviewOpened++,
                    onOpenFileDiff: (path) => diffFileOpened = path,
                    contextInputTokens: 11200,
                    contextCachedTokens: 5000,
                    contextOutputTokens: 900,
                    contextTotalTokens: 16200,
                  ),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      final diffChip = find.byKey(const ValueKey('ai_composer_diff_chip'));
      final todoChip = find.byKey(const ValueKey('ai_composer_todo_chip'));
      final tokenPill = find.byKey(const ValueKey('ai_context_watermark_pill'));

      expect(diffChip, findsOneWidget);
      expect(todoChip, findsOneWidget);
      expect(tokenPill, findsOneWidget);
      expect(find.text('2'), findsOneWidget);
      expect(find.text('+42'), findsOneWidget);
      expect(find.text('-8'), findsOneWidget);
      expect(find.text('1/2'), findsOneWidget);
      expect(find.text('16.2k · 31%'), findsOneWidget);

      // 三者共享同一条顶部状态眉（同一水平行）
      final diffY = tester.getCenter(diffChip).dy;
      final todoY = tester.getCenter(todoChip).dy;
      final tokenY = tester.getCenter(tokenPill).dy;
      expect((diffY - todoY).abs(), lessThanOrEqualTo(4));
      expect((diffY - tokenY).abs(), lessThanOrEqualTo(4));

      // 点击代码改动展开文件列表并支持单文件与全部审查跳转
      await tester.tap(diffChip);
      await tester.pumpAndSettle();
      expect(find.text('b.dart'), findsOneWidget);
      await tester.tap(find.text('b.dart'));
      expect(diffFileOpened, 'lib/features/b.dart');
      await tester.tap(
        find.byKey(const ValueKey('ai_composer_open_git_review')),
      );
      expect(reviewOpened, 1);

      // 切换展开任务清单
      await tester.tap(todoChip);
      await tester.pumpAndSettle();
      expect(find.text('精简状态栏'), findsOneWidget);
      expect(find.text('补充回归测试'), findsOneWidget);

      // 弹键盘时收起按钮合并入同一行右侧，不额外叠行
      await tester.showKeyboard(find.byType(TextField));
      tester.view.viewInsets = const FakeViewPadding(bottom: 300);
      await tester.pumpAndSettle();
      final hideBtn = find.byKey(
        const ValueKey('code_composer_hide_keyboard_button'),
      );
      expect(hideBtn, findsOneWidget);
      expect(tokenPill, findsNothing);
      expect(
        (tester.getCenter(diffChip).dy - tester.getCenter(hideBtn).dy).abs(),
        lessThanOrEqualTo(4),
      );
    },
  );

  testWidgets(
    'renders attachment and default build mode as icon-only and reveals label for non-default modes',
    (tester) async {
      final controller = TextEditingController();
      final focusNode = FocusNode();
      addTearDown(controller.dispose);
      addTearDown(focusNode.dispose);
      var mode = 'build';

      await tester.pumpWidget(
        ProviderScope(
          child: MaterialApp(
            locale: const Locale('zh'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: StatefulBuilder(
              builder: (context, setState) => Scaffold(
                body: CodeInstructionComposer(
                  controller: controller,
                  focusNode: focusNode,
                  enabled: true,
                  closed: false,
                  showModeSwitcher: true,
                  agentMode: mode,
                  onAgentModeChanged: (next) => setState(() => mode = next),
                  onSend: () {},
                ),
              ),
            ),
          ),
        ),
      );

      // 默认构建态与附件按钮仅保留图标，不显示冗余文字
      expect(find.text('附件'), findsNothing);
      expect(find.text('构建'), findsNothing);
      expect(
        find.byKey(const ValueKey('code_composer_attachment_button')),
        findsOneWidget,
      );
      expect(
        find.byKey(const ValueKey('code_composer_mode_chip')),
        findsOneWidget,
      );

      // 切换至非默认「规划」模式后，展示高亮文字提示避免误操作
      await tester.tap(find.byKey(const ValueKey('code_composer_mode_chip')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const ValueKey('composer_mode_option_plan')));
      await tester.pumpAndSettle();
      expect(mode, 'plan');
      expect(find.text('规划'), findsOneWidget);
    },
  );
}
