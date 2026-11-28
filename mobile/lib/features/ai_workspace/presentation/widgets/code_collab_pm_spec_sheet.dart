import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';

/// PM 拆单输入结果：一句话需求目标 + 是否附带一键可执行 `hoxi-convoy` 编队块。
typedef PmSpecSheetResult = ({String goal, bool includeConvoyPlan});

/// 当底部输入框为空时弹出的轻量「PM 需求拆单与编队」面板。
class CodeCollabPmSpecSheet extends StatefulWidget {
  const CodeCollabPmSpecSheet({
    super.key,
    this.initialGoal = '',
    this.initialIncludeConvoy = true,
  });

  final String initialGoal;
  final bool initialIncludeConvoy;

  static Future<PmSpecSheetResult?> show(
    BuildContext context, {
    String initialGoal = '',
    bool initialIncludeConvoy = true,
  }) {
    return showModalBottomSheet<PmSpecSheetResult>(
      context: context,
      isScrollControlled: true,
      backgroundColor: AppTheme.surface,
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.vertical(top: Radius.circular(20)),
      ),
      builder: (_) => CodeCollabPmSpecSheet(
        initialGoal: initialGoal,
        initialIncludeConvoy: initialIncludeConvoy,
      ),
    );
  }

  @override
  State<CodeCollabPmSpecSheet> createState() => _CodeCollabPmSpecSheetState();
}

class _CodeCollabPmSpecSheetState extends State<CodeCollabPmSpecSheet> {
  late final TextEditingController _goalController;
  late bool _includeConvoyPlan;

  @override
  void initState() {
    super.initState();
    _goalController = TextEditingController(text: widget.initialGoal);
    _includeConvoyPlan = widget.initialIncludeConvoy;
  }

  @override
  void dispose() {
    _goalController.dispose();
    super.dispose();
  }

  void _submit() {
    Navigator.of(context).pop<PmSpecSheetResult>((
      goal: _goalController.text.trim(),
      includeConvoyPlan: _includeConvoyPlan,
    ));
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final bottomInset = MediaQuery.viewInsetsOf(context).bottom;
    return SafeArea(
      top: false,
      child: Padding(
        padding: EdgeInsets.fromLTRB(16, 10, 16, bottomInset + 16),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Center(
              child: Container(
                width: 36,
                height: 4,
                decoration: BoxDecoration(
                  color: AppTheme.border,
                  borderRadius: BorderRadius.circular(999),
                ),
              ),
            ),
            const SizedBox(height: 14),
            Text(
              l10n.codeWsCollabPmSheetTitle,
              style: TextStyle(
                color: AppTheme.textPrimary,
                fontSize: 16,
                fontWeight: FontWeight.w700,
              ),
            ),
            const SizedBox(height: 4),
            Text(
              l10n.codeWsCollabPmSheetSubtitle,
              style: TextStyle(
                color: AppTheme.textSecondary,
                fontSize: 12.5,
                height: 1.4,
              ),
            ),
            const SizedBox(height: 12),
            Container(
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
              decoration: BoxDecoration(
                color: AppTheme.surfaceMuted,
                borderRadius: BorderRadius.circular(14),
                border: Border.all(color: AppTheme.border),
              ),
              child: TextField(
                key: const ValueKey('collab_pm_goal_input'),
                controller: _goalController,
                autofocus: true,
                minLines: 2,
                maxLines: 4,
                textInputAction: TextInputAction.send,
                onSubmitted: (_) => _submit(),
                style: TextStyle(color: AppTheme.textPrimary, fontSize: 14.5),
                decoration: InputDecoration(
                  isDense: true,
                  border: InputBorder.none,
                  enabledBorder: InputBorder.none,
                  focusedBorder: InputBorder.none,
                  hintText: l10n.codeWsCollabPmInputHint,
                  hintStyle: TextStyle(color: AppTheme.textLight, fontSize: 14),
                ),
              ),
            ),
            const SizedBox(height: 10),
            Container(
              decoration: BoxDecoration(
                color: AppTheme.surfaceMuted.withValues(alpha: 0.65),
                borderRadius: BorderRadius.circular(14),
                border: Border.all(color: AppTheme.border),
              ),
              child: SwitchListTile.adaptive(
                key: const ValueKey('collab_pm_convoy_switch'),
                dense: true,
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 2,
                ),
                value: _includeConvoyPlan,
                onChanged: (val) => setState(() => _includeConvoyPlan = val),
                title: Text(
                  l10n.codeWsCollabPmConvoyTitle,
                  style: TextStyle(
                    color: AppTheme.textPrimary,
                    fontSize: 13.5,
                    fontWeight: FontWeight.w600,
                  ),
                ),
                subtitle: Text(
                  l10n.codeWsCollabPmConvoySubtitle,
                  style: TextStyle(
                    color: AppTheme.textSecondary,
                    fontSize: 11.5,
                  ),
                ),
              ),
            ),
            const SizedBox(height: 14),
            FilledButton.icon(
              key: const ValueKey('collab_pm_submit_btn'),
              onPressed: _submit,
              icon: const Icon(Icons.send_rounded, size: 17),
              label: Text(l10n.codeWsCollabPmSendAction),
              style: FilledButton.styleFrom(
                backgroundColor: AppTheme.primaryBlue,
                foregroundColor: Colors.white,
                padding: const EdgeInsets.symmetric(vertical: 12),
                shape: RoundedRectangleBorder(
                  borderRadius: BorderRadius.circular(12),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
