import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_approval_gate_helper.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/presentation/widgets/ai_approval_prompt.dart';
import 'package:hoxi/l10n/gen/app_localizations.dart';

void main() {
  const body = '--- a/old.txt\n+++ b/new.txt\n';
  for (final missing in [false, true]) {
    testWidgets('isolated move: preview missing=$missing', (tester) async {
      final item = {
        'permission': 'edit',
        'patterns': ['/workspace/old.txt', '/other/new.txt'],
        'metadata': {
          'tool': 'apply_patch',
          'nativePatchReason': 'patch_external',
          'patchWorkspace': 'isolated',
          'patchRemoves': true,
          'destructive': true,
          'args': {if (!missing) 'patch': body},
        },
      };
      final patch = AiPatchApproval.fromPermission(item)!;
      final details = HoxiApprovalGateHelper.formatApprovalDetails(item);
      expect(details.riskLevel, 'critical');
      expect(details.content, isNot(contains(body)));
      final approval = AiApproval(
        id: 1,
        sessionId: 2,
        taskId: 2,
        instructionId: 0,
        requestUserId: 1,
        approveUserId: 0,
        title: details.title,
        content: details.content,
        riskLevel: details.riskLevel,
        status: 'pending',
        decision: '',
        decisionReason: '',
        createdAt: null,
        updatedAt: null,
        decisionAt: null,
        patch: patch,
      );
      await tester.pumpWidget(
        MaterialApp(
          locale: const Locale('en'),
          supportedLocales: AppLocalizations.supportedLocales,
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          home: Scaffold(
            body: SingleChildScrollView(
              child: AiApprovalPrompt(
                approval: approval,
                loading: false,
                onDecision: (_, _) async {},
              ),
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(
        find.text('This patch writes outside the isolated worktree.'),
        findsOneWidget,
      );
      expect(find.text('This patch deletes or moves a file.'), findsOneWidget);
      expect(
        tester.widget<FilledButton>(find.byType(FilledButton)).onPressed ==
            null,
        missing,
      );
      if (!missing) {
        await tester.tap(find.text('View patch'));
        await tester.pumpAndSettle();
        expect(find.text(body), findsOneWidget);
      }
    });
  }
}
