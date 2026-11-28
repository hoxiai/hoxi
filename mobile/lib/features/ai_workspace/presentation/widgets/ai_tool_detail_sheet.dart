import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';
import '../../models/code_rich_view_spec.dart';
import '../../models/code_tool_step_detail.dart';
import 'ai_chat_markdown.dart';
import 'ai_structured_rich_view.dart';

/// Bottom sheet displaying full invocation arguments, stdout/stderr, errors,
/// duration, structured `uiView` card (when present), and optional single-tool
/// stop (`POST /api/hoxi/sessions/*/stop-tool`) for a tool step.
class AiToolDetailSheet extends StatefulWidget {
  const AiToolDetailSheet({
    super.key,
    required this.detail,
    this.isRunning = false,
    this.onStopTool,
    this.onOpenTarget,
    this.openTargetLabel,
    this.onResolveImage,
  });

  final CodeToolStepDetail detail;
  final bool isRunning;
  final Future<bool> Function(CodeToolStepDetail detail)? onStopTool;
  final VoidCallback? onOpenTarget;
  final String? openTargetLabel;
  final Future<String?> Function(String src)? onResolveImage;

  static Future<void> show(
    BuildContext context, {
    required CodeToolStepDetail detail,
    bool isRunning = false,
    Future<bool> Function(CodeToolStepDetail detail)? onStopTool,
    VoidCallback? onOpenTarget,
    String? openTargetLabel,
    Future<String?> Function(String src)? onResolveImage,
  }) {
    return showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      backgroundColor: AppTheme.surface,
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.vertical(top: Radius.circular(18)),
      ),
      builder: (_) => AiToolDetailSheet(
        detail: detail,
        isRunning: isRunning,
        onStopTool: onStopTool,
        onOpenTarget: onOpenTarget,
        openTargetLabel: openTargetLabel,
        onResolveImage: onResolveImage,
      ),
    );
  }

  @override
  State<AiToolDetailSheet> createState() => _AiToolDetailSheetState();
}

class _AiToolDetailSheetState extends State<AiToolDetailSheet> {
  bool _stopping = false;
  String? _stopFeedback;
  String? _copiedSection;
  bool _showRawOutput = false;

  Future<void> _copy(String key, String text) async {
    if (text.trim().isEmpty) return;
    await Clipboard.setData(ClipboardData(text: text));
    if (!mounted) return;
    setState(() => _copiedSection = key);
    Future<void>.delayed(const Duration(seconds: 2), () {
      if (mounted && _copiedSection == key) {
        setState(() => _copiedSection = null);
      }
    });
  }

  Future<void> _handleStop() async {
    final handler = widget.onStopTool;
    if (handler == null || _stopping) return;
    setState(() {
      _stopping = true;
      _stopFeedback = null;
    });
    final ok = await handler(widget.detail);
    if (!mounted) return;
    final isZh = context.isChineseLocale;
    setState(() {
      _stopping = false;
      _stopFeedback = ok
          ? (isZh ? '已发送停止当前工具指令' : 'Stop signal sent to tool')
          : (isZh ? '停止工具失败或已结束' : 'Failed to stop tool or already finished');
    });
  }

  @override
  Widget build(BuildContext context) {
    final d = widget.detail;
    final isZh = context.isChineseLocale;
    final running = widget.isRunning || d.isRunning;
    final statusColor = d.isError
        ? AppTheme.error
        : (running ? AppTheme.primaryBlue : AppTheme.success);
    final statusText = d.isError
        ? (isZh ? '失败' : 'Error')
        : (running ? (isZh ? '运行中' : 'Running') : (isZh ? '已完成' : 'Completed'));
    final durationLabel = d.durationMs >= 1000
        ? '${(d.durationMs / 1000).toStringAsFixed(1)}s'
        : (d.durationMs > 0 ? '${d.durationMs}ms' : '');

    return SafeArea(
      child: ConstrainedBox(
        constraints: BoxConstraints(
          maxHeight: MediaQuery.sizeOf(context).height * 0.78,
        ),
        child: Padding(
          padding: const EdgeInsets.fromLTRB(16, 10, 16, 16),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Center(
                child: Container(
                  width: 36,
                  height: 4,
                  decoration: BoxDecoration(
                    color: AppTheme.border,
                    borderRadius: BorderRadius.circular(99),
                  ),
                ),
              ),
              const SizedBox(height: 12),
              Row(
                children: [
                  Icon(
                    d.isError
                        ? Icons.error_outline_rounded
                        : Icons.handyman_outlined,
                    size: 18,
                    color: statusColor,
                  ),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      d.title.isNotEmpty ? '${d.tool} · ${d.title}' : d.tool,
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        color: AppTheme.textPrimary,
                        fontSize: 15,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  ),
                  Container(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 8,
                      vertical: 3,
                    ),
                    decoration: BoxDecoration(
                      color: statusColor.withValues(alpha: 0.14),
                      borderRadius: BorderRadius.circular(99),
                    ),
                    child: Text(
                      durationLabel.isEmpty
                          ? statusText
                          : '$statusText · $durationLabel',
                      style: TextStyle(
                        color: statusColor,
                        fontSize: 11,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  ),
                ],
              ),
              if (widget.onOpenTarget != null ||
                  (running && widget.onStopTool != null)) ...[
                const SizedBox(height: 10),
                Wrap(
                  spacing: 8,
                  runSpacing: 8,
                  children: [
                    if (running && widget.onStopTool != null)
                      FilledButton.icon(
                        key: const ValueKey('tool_detail_stop_btn'),
                        style: FilledButton.styleFrom(
                          backgroundColor: AppTheme.error,
                          visualDensity: VisualDensity.compact,
                        ),
                        onPressed: _stopping ? null : _handleStop,
                        icon: _stopping
                            ? const SizedBox.square(
                                dimension: 14,
                                child: CircularProgressIndicator(
                                  strokeWidth: 2,
                                  color: Colors.white,
                                ),
                              )
                            : const Icon(Icons.stop_circle_outlined, size: 16),
                        label: Text(isZh ? '停止此工具' : 'Stop Tool'),
                      ),
                    if (widget.onOpenTarget != null)
                      OutlinedButton.icon(
                        style: OutlinedButton.styleFrom(
                          visualDensity: VisualDensity.compact,
                        ),
                        onPressed: () {
                          Navigator.of(context).pop();
                          widget.onOpenTarget!();
                        },
                        icon: const Icon(Icons.open_in_new_rounded, size: 15),
                        label: Text(
                          widget.openTargetLabel ??
                              (isZh ? '打开关联目标' : 'Open target'),
                        ),
                      ),
                  ],
                ),
              ],
              if (_stopFeedback != null)
                Padding(
                  padding: const EdgeInsets.only(top: 6),
                  child: Text(
                    _stopFeedback!,
                    style: TextStyle(
                      color: AppTheme.textSecondary,
                      fontSize: 12,
                    ),
                  ),
                ),
              const SizedBox(height: 10),
              Divider(height: 1, color: AppTheme.border),
              const SizedBox(height: 10),
              Flexible(
                child: SingleChildScrollView(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      if (d.command.isNotEmpty)
                        _CodeSection(
                          title: isZh ? '执行命令' : 'Command',
                          content: d.command,
                          copied: _copiedSection == 'command',
                          onCopy: () => _copy('command', d.command),
                        ),
                      if (d.inputText.isNotEmpty && d.inputText != d.command)
                        _CodeSection(
                          title: isZh ? '调用参数' : 'Arguments',
                          content: d.inputText,
                          copied: _copiedSection == 'input',
                          onCopy: () => _copy('input', d.inputText),
                        ),
                      if (d.errorText.isNotEmpty)
                        _CodeSection(
                          title: isZh ? '错误信息' : 'Error',
                          content: d.errorText,
                          isError: true,
                          copied: _copiedSection == 'error',
                          onCopy: () => _copy('error', d.errorText),
                        ),
                      if (d.uiView != null) ...[
                        Builder(
                          builder: (context) {
                            final spec = CodeRichViewSpec.fromDynamic(d.uiView);
                            if (spec == null) return const SizedBox.shrink();
                            return Column(
                              crossAxisAlignment: CrossAxisAlignment.stretch,
                              children: [
                                Row(
                                  children: [
                                    Text(
                                      isZh ? '结构化视图' : 'Structured View',
                                      style: TextStyle(
                                        color: AppTheme.textSecondary,
                                        fontSize: 12,
                                        fontWeight: FontWeight.w700,
                                      ),
                                    ),
                                    const Spacer(),
                                    TextButton(
                                      style: TextButton.styleFrom(
                                        visualDensity: VisualDensity.compact,
                                        padding: const EdgeInsets.symmetric(
                                          horizontal: 6,
                                        ),
                                      ),
                                      onPressed: () => setState(
                                        () => _showRawOutput = !_showRawOutput,
                                      ),
                                      child: Text(
                                        _showRawOutput
                                            ? (isZh ? '切换卡片' : 'Card View')
                                            : (isZh ? '查看原始输出' : 'Raw Output'),
                                        style: const TextStyle(fontSize: 11.5),
                                      ),
                                    ),
                                  ],
                                ),
                                if (!_showRawOutput)
                                  AiStructuredRichView(
                                    spec: spec,
                                    onResolveImage: widget.onResolveImage,
                                    onOpenLink: openAiChatLink,
                                  ),
                              ],
                            );
                          },
                        ),
                      ],
                      if (d.outputText.isNotEmpty &&
                          (d.uiView == null || _showRawOutput))
                        _CodeSection(
                          title: isZh ? '执行输出' : 'Output',
                          content: d.outputText,
                          copied: _copiedSection == 'output',
                          onCopy: () => _copy('output', d.outputText),
                        ),
                      if (!d.hasExpandableContent)
                        Padding(
                          padding: const EdgeInsets.symmetric(vertical: 16),
                          child: Text(
                            d.summary.isNotEmpty
                                ? d.summary
                                : (isZh ? '暂无更多输出' : 'No additional output'),
                            style: TextStyle(
                              color: AppTheme.textSecondary,
                              fontSize: 13,
                            ),
                          ),
                        ),
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _CodeSection extends StatelessWidget {
  const _CodeSection({
    required this.title,
    required this.content,
    required this.copied,
    required this.onCopy,
    this.isError = false,
  });

  final String title;
  final String content;
  final bool copied;
  final VoidCallback onCopy;
  final bool isError;

  @override
  Widget build(BuildContext context) {
    final isZh = context.isChineseLocale;
    return Padding(
      padding: const EdgeInsets.only(bottom: 12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Text(
                title,
                style: TextStyle(
                  color: isError ? AppTheme.error : AppTheme.textSecondary,
                  fontSize: 12,
                  fontWeight: FontWeight.w700,
                ),
              ),
              const Spacer(),
              InkWell(
                borderRadius: BorderRadius.circular(6),
                onTap: onCopy,
                child: Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 6,
                    vertical: 2,
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Icon(
                        copied ? Icons.check_rounded : Icons.copy_rounded,
                        size: 13,
                        color: copied
                            ? AppTheme.success
                            : AppTheme.textSecondary,
                      ),
                      const SizedBox(width: 3),
                      Text(
                        copied
                            ? (isZh ? '已复制' : 'Copied')
                            : (isZh ? '复制' : 'Copy'),
                        style: TextStyle(
                          color: copied
                              ? AppTheme.success
                              : AppTheme.textSecondary,
                          fontSize: 11,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ],
          ),
          const SizedBox(height: 5),
          Container(
            width: double.infinity,
            padding: const EdgeInsets.all(10),
            decoration: BoxDecoration(
              color: isError ? AppTheme.errorSoft : AppTheme.surfaceMuted,
              borderRadius: BorderRadius.circular(10),
              border: Border.all(
                color: isError
                    ? AppTheme.error.withValues(alpha: 0.35)
                    : AppTheme.border,
              ),
            ),
            child: SelectableText(
              content,
              style: TextStyle(
                color: isError ? AppTheme.error : AppTheme.textPrimary,
                fontFamily: 'monospace',
                fontSize: 12,
                height: 1.45,
              ),
            ),
          ),
        ],
      ),
    );
  }
}
