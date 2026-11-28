import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../models/code_sandbox_merge.dart';

class CodeSandboxMergeCard extends StatelessWidget {
  const CodeSandboxMergeCard({
    super.key,
    required this.worktree,
    required this.busy,
    required this.onDismiss,
    required this.onRetry,
    required this.onMerge,
  });

  final CodeSandboxMergeStatus? worktree;
  final bool busy;
  final VoidCallback onDismiss, onRetry;
  final VoidCallback? onMerge;

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final status = worktree;
    final review = status?.review;
    final title = switch ((status, review)) {
      (_, final review?) => l10n.codeWsSandboxMergeTitle(review.target.branch),
      (final status?, null) when !status.reviewSupported =>
        l10n.codeWsSandboxMergeUpdateDesktop,
      (null, null) => l10n.codeWsSandboxMergeStatusError,
      _ => l10n.codeWsSandboxMergeUnavailable,
    };
    final colors = Theme.of(context).colorScheme;
    return Card.outlined(
      margin: const EdgeInsets.fromLTRB(16, 0, 16, 10),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(12, 4, 8, 8),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Icon(Icons.merge_type_rounded, color: colors.primary, size: 19),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    title,
                    style: Theme.of(context).textTheme.titleSmall,
                  ),
                ),
                IconButton(
                  onPressed: busy ? null : onDismiss,
                  icon: const Icon(Icons.close_rounded, size: 18),
                  tooltip: MaterialLocalizations.of(context).closeButtonTooltip,
                ),
              ],
            ),
            if (status != null && review != null)
              Padding(
                padding: const EdgeInsets.only(left: 27, right: 8),
                child: Text(
                  _mergeSummary(context, status, review),
                  style: Theme.of(context).textTheme.bodySmall,
                ),
              ),
            const SizedBox(height: 4),
            Align(
              alignment: AlignmentDirectional.centerEnd,
              child: FilledButton.tonal(
                onPressed: busy ? null : (review == null ? onRetry : onMerge),
                child: Text(
                  review == null
                      ? l10n.codeWsSandboxMergeRetry
                      : l10n.codeWsSandboxMergeAction,
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

String _mergeSummary(
  BuildContext context,
  CodeSandboxMergeStatus status,
  SandboxMergeReview review,
) => context.l10n.codeWsSandboxMergeSummary(
  review.source.branch,
  status.files,
  status.ahead,
);

Future<String?> showCodeSandboxMergeDialog(
  BuildContext context,
  CodeSandboxMergeStatus status,
  SandboxMergeReview review,
) => showDialog<String>(
  context: context,
  builder: (_) => _CodeSandboxMergeDialog(status: status, review: review),
);

class _CodeSandboxMergeDialog extends StatefulWidget {
  const _CodeSandboxMergeDialog({required this.status, required this.review});

  final CodeSandboxMergeStatus status;
  final SandboxMergeReview review;

  @override
  State<_CodeSandboxMergeDialog> createState() =>
      _CodeSandboxMergeDialogState();
}

class _CodeSandboxMergeDialogState extends State<_CodeSandboxMergeDialog> {
  String _message = '';

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final status = widget.status;
    return AlertDialog(
      scrollable: true,
      title: Text(l10n.codeWsSandboxMergeTitle(widget.review.target.branch)),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(_mergeSummary(context, status, widget.review)),
          const SizedBox(height: 8),
          Text(l10n.codeWsSandboxMergeDescription),
          const SizedBox(height: 12),
          TextField(
            onChanged: (value) => _message = value,
            maxLines: 3,
            minLines: 1,
            decoration: InputDecoration(
              labelText: l10n.codeWsSandboxMergeMessage,
            ),
          ),
        ],
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: Text(MaterialLocalizations.of(context).cancelButtonLabel),
        ),
        FilledButton(
          onPressed: () => Navigator.of(context).pop(_message),
          child: Text(l10n.codeWsSandboxMergeConfirm),
        ),
      ],
    );
  }
}
