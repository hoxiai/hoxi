import 'dart:math' as math;
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';
import 'package:flutter/services.dart';

import '../../../../core/theme/app_theme.dart';
import '../../../../shared/models/hoxi_context_protocol.dart';
import '../../../../shared/widgets/hoxi_context_blocks.dart';
import '../../../../shared/widgets/stream_text_pacer.dart';
import '../../models/chat_message.dart';
import '../../models/code_convoy_plan.dart';
import '../../models/code_git_review.dart';
import '../../models/code_tool_step_detail.dart';
import 'ai_chat_changed_files_card.dart';
import 'ai_chat_markdown.dart';
import 'ai_chat_message_parts.dart';
import 'ai_chat_state_widgets.dart';
import 'ai_markdown_image.dart';
import 'ai_structured_rich_view.dart';

class AiChatMessageItem extends StatefulWidget {
  const AiChatMessageItem({
    super.key,
    required this.message,
    this.changedFiles = const [],
    this.changedFileStats = const [],
    this.diffAdditions = 0,
    this.diffDeletions = 0,
    this.convoyPlans = const [],
    this.subagents = const [],
    this.workDir = '',
    this.isSearchHighlighted = false,
    this.onOpenGitReview,
    this.onOpenFileDiff,
    this.onOpenFile,
    this.onOpenSession,
    this.onStartConvoyPlan,
    this.onCancelConvoyPlan,
    this.onRetryConvoyPlan,
    this.onMergeConvoyPlan,
    this.onSummarizeConvoyPlan,
    this.onEditUserMessage,
    this.onRetry,
    this.onResolveImage,
    this.onStopTool,
    this.onRevertMessage,
    this.onForkMessage,
  });

  final ChatMessage message;
  final List<String> changedFiles;
  final List<CodeGitFile> changedFileStats;
  final int diffAdditions, diffDeletions;
  final List<CodeConvoyPlan> convoyPlans;
  final List<CodeSubagentItem> subagents;
  final String workDir;
  final bool isSearchHighlighted;
  final VoidCallback? onOpenGitReview, onRetry;
  final ValueChanged<String>? onOpenFileDiff,
      onOpenFile,
      onCancelConvoyPlan,
      onRetryConvoyPlan,
      onMergeConvoyPlan,
      onEditUserMessage,
      onRevertMessage,
      onForkMessage;
  final ValueChanged<int>? onOpenSession;
  final ValueChanged<CodeConvoyPlan>? onStartConvoyPlan, onSummarizeConvoyPlan;
  final Future<String?> Function(String src)? onResolveImage;
  final Future<bool> Function(CodeToolStepDetail detail)? onStopTool;

  @override
  State<AiChatMessageItem> createState() => _AiChatMessageItemState();
}

class _AiChatMessageItemState extends State<AiChatMessageItem>
    with SingleTickerProviderStateMixin {
  Widget? _cachedChild;
  bool? _userReasoningExpanded;
  bool _copied = false;

  late final StreamTextPacer _textPacer;
  late final StreamTextPacer _reasoningPacer;
  late final Ticker _ticker;
  final Stopwatch _wallClock = Stopwatch()..start();
  double _virtualNowMs = 0;
  int _lastWallElapsedMs = 0;
  Duration? _lastTickElapsed;
  int _measuredDurationMs = 0;

  double _advanceClock([Duration? tickElapsed]) {
    final wallMs = _wallClock.elapsedMilliseconds;
    final wallDelta = math.max(0, wallMs - _lastWallElapsedMs);
    _lastWallElapsedMs = wallMs;

    var tickDelta = 0.0;
    if (tickElapsed != null) {
      if (_lastTickElapsed != null) {
        tickDelta = (tickElapsed - _lastTickElapsed!).inMicroseconds / 1000.0;
      } else {
        tickDelta = StreamTextPacer.frameMs;
      }
      _lastTickElapsed = tickElapsed;
    }
    _virtualNowMs += math.max(wallDelta.toDouble(), tickDelta);
    return _virtualNowMs;
  }

  bool get _effectiveReasoningExpanded {
    if (_userReasoningExpanded != null) return _userReasoningExpanded!;
    return widget.message.isStreaming &&
        widget.message.text.trim().isEmpty &&
        widget.message.toolSteps.isEmpty;
  }

  @override
  void initState() {
    super.initState();
    _textPacer = StreamTextPacer(initial: widget.message.text, nowMs: 0);
    _reasoningPacer = StreamTextPacer(initial: widget.message.reasoning, nowMs: 0);
    _ticker = createTicker(_onTick);
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _cachedChild = null;
  }

  @override
  void didUpdateWidget(covariant AiChatMessageItem oldWidget) {
    super.didUpdateWidget(oldWidget);
    final now = _advanceClock();
    final msg = widget.message;
    final oldId = oldWidget.message.id;
    final isSameTurnTransition =
        !oldWidget.message.isUser &&
        !msg.isUser &&
        (oldId.startsWith('stream-') || msg.id.startsWith('stream-'));

    if ((oldId != msg.id && !isSameTurnTransition) ||
        oldWidget.message.isUser != msg.isUser ||
        msg.isUser) {
      _stopTicker();
      _measuredDurationMs = 0;
      _userReasoningExpanded = null;
      _textPacer.reset(msg.text, now);
      _reasoningPacer.reset(msg.reasoning, now);
      _cachedChild = null;
      return;
    }

    if (oldWidget.message.isStreaming && !msg.isStreaming) {
      _measuredDurationMs = math.max(_measuredDurationMs, now.round());
    }

    final disableAnimations = MediaQuery.maybeDisableAnimationsOf(context) ?? false;
    final shouldPaceText = !disableAnimations && (msg.isStreaming || _textPacer.pending);
    if (!shouldPaceText || !_textPacer.push(msg.text, now)) {
      _textPacer.reset(msg.text, now);
    }

    final shouldPaceReasoning = !disableAnimations && (msg.isStreaming || _reasoningPacer.pending);
    if (!shouldPaceReasoning || !_reasoningPacer.push(msg.reasoning, now)) {
      _reasoningPacer.reset(msg.reasoning, now);
    }

    if (_textPacer.pending || _reasoningPacer.pending) {
      if (!_ticker.isActive) {
        _lastTickElapsed = null;
        _ticker.start();
      }
    } else {
      _stopTicker();
    }

    if (oldWidget.message != msg ||
        oldWidget.isSearchHighlighted != widget.isSearchHighlighted ||
        !listEquals(oldWidget.changedFiles, widget.changedFiles) ||
        !listEquals(oldWidget.convoyPlans, widget.convoyPlans) ||
        !listEquals(oldWidget.subagents, widget.subagents) ||
        oldWidget.changedFileStats.length != widget.changedFileStats.length ||
        oldWidget.diffAdditions != widget.diffAdditions ||
        oldWidget.diffDeletions != widget.diffDeletions ||
        (oldWidget.onRetry == null) != (widget.onRetry == null) ||
        (oldWidget.onStopTool == null) != (widget.onStopTool == null) ||
        (oldWidget.onResolveImage == null) != (widget.onResolveImage == null)) {
      _cachedChild = null;
    }
  }

  void _stopTicker() {
    if (_ticker.isActive) _ticker.stop();
    _lastTickElapsed = null;
  }

  void _onTick(Duration elapsed) {
    final now = _advanceClock(elapsed);
    final prevText = _textPacer.shown;
    final prevReasoning = _reasoningPacer.shown;
    final nextText = _textPacer.step(now);
    final nextReasoning = _reasoningPacer.step(now);

    if (!_textPacer.pending && !_reasoningPacer.pending) _stopTicker();
    if (nextText != prevText || nextReasoning != prevReasoning) {
      setState(() => _cachedChild = null);
    }
  }

  @override
  void dispose() {
    _ticker.dispose();
    super.dispose();
  }

  Future<void> _copyText() async {
    final text = widget.message.text.trim();
    final content = text.isNotEmpty
        ? (widget.message.isUser ? formatContextPromptForClipboard(text) : text)
        : widget.message.reasoning.trim();
    if (content.isEmpty) return;
    await Clipboard.setData(ClipboardData(text: content));
    if (!mounted) return;
    setState(() {
      _copied = true;
      _cachedChild = null;
    });
    Future<void>.delayed(const Duration(seconds: 2), () {
      if (!mounted) return;
      setState(() {
        _copied = false;
        _cachedChild = null;
      });
    });
  }

  void _toggleReasoning() {
    setState(() {
      _userReasoningExpanded = !_effectiveReasoningExpanded;
      _cachedChild = null;
    });
  }

  DescribedToolStep _describeToolStep(String step, List<CodeGitFile> fileStats) =>
      describeAiToolStep(
        step: step,
        fileStats: fileStats,
        subagents: widget.subagents,
        workDir: widget.workDir,
      );

  @override
  Widget build(BuildContext context) {
    return _cachedChild ??= RepaintBoundary(child: _buildBubble());
  }

  Widget _buildBubble() {
    final message = widget.message;
    if (message.isUser) {
      final hasImage = message.hasImage;
      final hasUserText = message.text.trim().isNotEmpty;
      final parsedContext = hasUserText
          ? parseHoxiContextPrompt(message.text)
          : const ParsedHoxiContextPrompt(
              envelopes: [],
              bodyText: '',
              hasContext: false,
            );
      final visibleBody = parsedContext.hasContext
          ? parsedContext.bodyText
          : message.text;
      final hasVisibleBody = visibleBody.trim().isNotEmpty;
      return Align(
        alignment: Alignment.centerRight,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.end,
          mainAxisSize: MainAxisSize.min,
          children: [
            Container(
              constraints: const BoxConstraints(maxWidth: 310),
              padding: const EdgeInsets.symmetric(horizontal: 15, vertical: 10),
              decoration: BoxDecoration(
                color: AppTheme.primaryBlue,
                borderRadius: const BorderRadius.only(
                  topLeft: Radius.circular(18),
                  topRight: Radius.circular(18),
                  bottomLeft: Radius.circular(18),
                  bottomRight: Radius.circular(4),
                ),
                border: widget.isSearchHighlighted
                    ? Border.all(color: AppTheme.warning, width: 2)
                    : null,
              ),
              child: Column(
                crossAxisAlignment: parsedContext.hasContext
                    ? CrossAxisAlignment.stretch
                    : CrossAxisAlignment.end,
                mainAxisSize: MainAxisSize.min,
                children: [
                  if (hasImage)
                    AiMessageImagesView(
                      images: message.allImageDataUrls,
                      maxSingleWidth: 220,
                      onComparePair: (a, b) => AiImageCompareSheet.show(
                        context,
                        beforeUrl: a,
                        afterUrl: b,
                      ),
                    ),
                  if (hasImage && hasUserText) const SizedBox(height: 8),
                  if (parsedContext.hasContext)
                    HoxiContextBlocks(envelopes: parsedContext.envelopes),
                  if (parsedContext.hasContext && hasVisibleBody)
                    const SizedBox(height: 8),
                  if (hasVisibleBody)
                    SelectableText(
                      visibleBody,
                      scrollPhysics: const NeverScrollableScrollPhysics(),
                      contextMenuBuilder: buildConversationContextMenu,
                      style: const TextStyle(color: Colors.white, fontSize: 14.5, height: 1.5),
                    ),
                ],
              ),
            ),
            AiUserMessageActionRow(
              message: message,
              copied: _copied,
              onCopy: _copyText,
              onEditUserMessage: widget.onEditUserMessage,
              onRevertMessage: widget.onRevertMessage,
              onForkMessage: widget.onForkMessage,
            ),
          ],
        ),
      );
    }

    final displayedReasoning = _reasoningPacer.displayedText;
    final displayedText = _textPacer.displayedText;
    final isActivelyPacing =
        message.isStreaming || _textPacer.pending || _reasoningPacer.pending;
    final hasReasoning = displayedReasoning.trim().isNotEmpty;
    final hasText = displayedText.trim().isNotEmpty;
    final toolSteps = message.toolSteps;
    final hasToolSteps = toolSteps.isNotEmpty;
    final statusLabel = message.activity.trim().isNotEmpty ? message.activity.trim() : '正在思考...';
    final agentLabel = message.agentLabel.trim();
    final reasoningTicker = hasReasoning
        ? extractLiveReasoningTicker(displayedReasoning, isStreaming: isActivelyPacing)
        : '';
    final isThinkingPhase = isActivelyPacing && !hasText && !hasToolSteps;
    final lastToolIdx = toolSteps.lastIndexWhere((s) => !s.startsWith('note · '));

    return Align(
      alignment: Alignment.centerLeft,
      child: _SearchHighlightFrame(
        highlighted: widget.isSearchHighlighted,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            if (agentLabel.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(bottom: 5),
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    const Icon(Icons.auto_awesome_rounded, size: 13, color: AppTheme.primaryBlue),
                    const SizedBox(width: 5),
                    Flexible(
                      child: Text(
                        agentLabel,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(color: AppTheme.textSecondary, fontSize: 11.5, fontWeight: FontWeight.w600),
                      ),
                    ),
                  ],
                ),
              ),
            if (hasReasoning) ...[
              InkWell(
                borderRadius: BorderRadius.circular(6),
                onTap: _toggleReasoning,
                child: Padding(
                  padding: const EdgeInsets.symmetric(vertical: 2),
                  child: Row(
                    children: [
                      if (isThinkingPhase)
                        const SizedBox.square(
                          dimension: 12,
                          child: CircularProgressIndicator(strokeWidth: 1.8, color: AppTheme.primaryBlue),
                        )
                      else
                        Icon(Icons.psychology_outlined, size: 14, color: AppTheme.textSecondary),
                      const SizedBox(width: 6),
                      Text(
                        isThinkingPhase ? '正在深度思考...' : '思考过程',
                        style: TextStyle(
                          color: isThinkingPhase ? AppTheme.primaryBlue : AppTheme.textSecondary,
                          fontSize: 12,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                      if (reasoningTicker.isNotEmpty && !_effectiveReasoningExpanded) ...[
                        const SizedBox(width: 4),
                        Flexible(
                          child: Text(
                            '· $reasoningTicker',
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(color: AppTheme.textLight, fontSize: 12),
                          ),
                        ),
                      ],
                      const SizedBox(width: 2),
                      Icon(
                        _effectiveReasoningExpanded ? Icons.expand_less_rounded : Icons.expand_more_rounded,
                        size: 15,
                        color: AppTheme.textSecondary,
                      ),
                    ],
                  ),
                ),
              ),
              if (_effectiveReasoningExpanded)
                Container(
                  width: double.infinity,
                  constraints: const BoxConstraints(maxHeight: 220),
                  margin: const EdgeInsets.only(top: 4, left: 2, bottom: 4),
                  padding: const EdgeInsets.only(left: 10, top: 2, bottom: 2),
                  decoration: BoxDecoration(border: Border(left: BorderSide(color: AppTheme.border, width: 2))),
                  child: SingleChildScrollView(
                    reverse: isActivelyPacing,
                    physics: const ClampingScrollPhysics(),
                    child: SelectableText(
                      displayedReasoning.trim(),
                      scrollPhysics: const NeverScrollableScrollPhysics(),
                      contextMenuBuilder: buildConversationContextMenu,
                      style: TextStyle(color: AppTheme.textSecondary, fontSize: 12.5, height: 1.5),
                    ),
                  ),
                ),
            ],
            if (hasToolSteps) ...[
              if (hasReasoning) const SizedBox(height: 4),
              for (var i = 0, toolIdx = 0; i < toolSteps.length; i++)
                if (toolSteps[i].startsWith('note · '))
                  Padding(
                    padding: EdgeInsets.only(top: i == 0 ? 0 : 6, bottom: 2),
                    child: AiChatMarkdown(
                      text: toolSteps[i].substring(7).trim(),
                      convoyPlans: widget.convoyPlans,
                      subagents: widget.subagents,
                      onOpenSession: widget.onOpenSession,
                      onStartConvoyPlan: widget.onStartConvoyPlan,
                      onCancelConvoyPlan: widget.onCancelConvoyPlan,
                      onRetryConvoyPlan: widget.onRetryConvoyPlan,
                      onMergeConvoyPlan: widget.onMergeConvoyPlan,
                      onSummarizeConvoyPlan: widget.onSummarizeConvoyPlan,
                      onResolveImage: widget.onResolveImage,
                    ),
                  )
                else
                  Builder(
                    builder: (context) {
                      final currentToolIdx = toolIdx++;
                      final step = toolSteps[i];
                      final parsed = _describeToolStep(step, widget.changedFileStats);
                      final isStepRunning = isActivelyPacing && !hasText && i == lastToolIdx;
                      final detail = resolveToolDetailForStep(
                        message: message,
                        nonNoteToolIndex: currentToolIdx,
                        rawStep: step,
                        fallbackToolLabel: parsed.label,
                        isRunning: isStepRunning,
                      );
                      final filePath = parsed.path;
                      final subSid = parsed.subagentSessionId;
                      final canOpenFile = filePath.isNotEmpty;
                      final canOpenSubagent = subSid != null && subSid > 0 && widget.onOpenSession != null;
                      final canOpen = canOpenFile || canOpenSubagent;
                      final VoidCallback? directTargetTap = canOpenSubagent
                          ? () => widget.onOpenSession!(subSid)
                          : (canOpenFile
                                ? (parsed.isEdit && widget.onOpenFileDiff != null
                                      ? () => widget.onOpenFileDiff!(filePath)
                                      : (widget.onOpenFile != null
                                            ? () => widget.onOpenFile!(filePath)
                                            : null))
                                : null);
                      void openDetails() => openToolStepDetailSheet(
                        context,
                        detail: detail,
                        isRunning: isStepRunning || detail.isRunning,
                        onStopTool: widget.onStopTool,
                        onOpenTarget: directTargetTap,
                        openTargetLabel: canOpenSubagent ? '进入子会话' : (parsed.isEdit ? '查看 Diff' : '打开文件'),
                        onResolveImage: widget.onResolveImage,
                      );
                      final onTap = directTargetTap ?? openDetails;
                      final row = Padding(
                        padding: const EdgeInsets.symmetric(vertical: 2),
                        child: Row(
                          children: [
                            if (isStepRunning)
                              const SizedBox.square(
                                dimension: 12,
                                child: CircularProgressIndicator(strokeWidth: 1.8, color: AppTheme.primaryBlue),
                              )
                            else
                              Icon(
                                parsed.icon,
                                size: 13.5,
                                color: canOpen ? AppTheme.primaryBlueText : AppTheme.textSecondary,
                              ),
                            const SizedBox(width: 6),
                            Text(
                              parsed.label,
                              style: TextStyle(
                                color: isStepRunning ? AppTheme.primaryBlue : AppTheme.textSecondary,
                                fontSize: 12,
                                fontWeight: FontWeight.w500,
                              ),
                            ),
                            if (parsed.detail.isNotEmpty) ...[
                              const SizedBox(width: 6),
                              Flexible(
                                child: Text(
                                  parsed.detail,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: TextStyle(
                                    color: canOpen ? AppTheme.textPrimary : AppTheme.textLight,
                                    fontSize: 12,
                                    fontFamily: 'monospace',
                                    decoration: canOpen ? TextDecoration.underline : null,
                                    decorationColor: AppTheme.textLight,
                                  ),
                                ),
                              ),
                              if (parsed.readMeta.isNotEmpty) ...[
                                const SizedBox(width: 6),
                                Text(
                                  parsed.readMeta,
                                  style: TextStyle(color: AppTheme.textSecondary, fontSize: 11, fontFamily: 'monospace'),
                                ),
                              ],
                            ],
                            if (parsed.additions > 0 || parsed.deletions > 0) ...[
                              const SizedBox(width: 6),
                              AiDiffStatBadges(additions: parsed.additions, deletions: parsed.deletions, fontSize: 11),
                            ],
                            if (canOpenSubagent) ...[
                              const SizedBox(width: 4),
                              Icon(Icons.open_in_new_rounded, size: 12, color: AppTheme.primaryBlueText),
                            ],
                            if (directTargetTap != null && (detail.hasExpandableContent || isStepRunning)) ...[
                              const SizedBox(width: 4),
                              InkWell(
                                borderRadius: BorderRadius.circular(4),
                                onTap: openDetails,
                                child: Icon(Icons.info_outline_rounded, size: 13, color: AppTheme.textSecondary),
                              ),
                            ],
                            if (isStepRunning && widget.onStopTool != null) ...[
                              const SizedBox(width: 4),
                              InkWell(
                                key: ValueKey('tool_step_stop_$currentToolIdx'),
                                borderRadius: BorderRadius.circular(4),
                                onTap: () => widget.onStopTool!(detail),
                                child: const Icon(Icons.stop_circle_outlined, size: 14, color: AppTheme.error),
                              ),
                            ],
                          ],
                        ),
                      );
                      return Tooltip(
                        message: canOpenSubagent ? '点击进入子会话' : (canOpenFile ? filePath : '查看工具详情'),
                        child: InkWell(borderRadius: BorderRadius.circular(6), onTap: onTap, child: row),
                      );
                    },
                  ),
              AiPromotedToolRichViews(
                toolDetails: message.toolDetails,
                onResolveImage: widget.onResolveImage,
              ),
            ],
            if (message.hasImage) ...[
              if (hasReasoning || hasToolSteps) const SizedBox(height: 8),
              AiMessageImagesView(
                images: message.allImageDataUrls,
                maxSingleWidth: 260,
                onComparePair: (a, b) => AiImageCompareSheet.show(
                  context,
                  beforeUrl: a,
                  afterUrl: b,
                ),
              ),
            ],
            if (hasText) ...[
              if (hasReasoning || hasToolSteps || message.hasImage) const SizedBox(height: 8),
              AiChatMarkdown(
                text: displayedText,
                convoyPlans: widget.convoyPlans,
                subagents: widget.subagents,
                onOpenSession: widget.onOpenSession,
                onStartConvoyPlan: widget.onStartConvoyPlan,
                onCancelConvoyPlan: widget.onCancelConvoyPlan,
                onRetryConvoyPlan: widget.onRetryConvoyPlan,
                onMergeConvoyPlan: widget.onMergeConvoyPlan,
                onSummarizeConvoyPlan: widget.onSummarizeConvoyPlan,
                onResolveImage: widget.onResolveImage,
              ),
            ] else if (isActivelyPacing && !hasReasoning && !hasToolSteps && !message.hasImage) ...[
              Padding(
                padding: const EdgeInsets.symmetric(vertical: 4),
                child: Row(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    const SizedBox.square(
                      dimension: 12,
                      child: CircularProgressIndicator(strokeWidth: 1.8, color: AppTheme.primaryBlue),
                    ),
                    const SizedBox(width: 8),
                    Flexible(
                      child: Text(statusLabel, style: TextStyle(color: AppTheme.textSecondary, fontSize: 13)),
                    ),
                  ],
                ),
              ),
            ],
            if (!isActivelyPacing && widget.changedFiles.isNotEmpty) ...[
              const SizedBox(height: 10),
              AiChatChangedFilesCard(
                changedFiles: widget.changedFiles,
                changedFileStats: widget.changedFileStats,
                additions: widget.diffAdditions,
                deletions: widget.diffDeletions,
                onOpenGitReview: widget.onOpenGitReview,
                onOpenFileDiff: widget.onOpenFileDiff,
              ),
            ],
            if (!isActivelyPacing &&
                (hasText ||
                    hasReasoning ||
                    hasToolSteps ||
                    message.hasImage ||
                    widget.onRetry != null))
              AssistantTurnFooter(
                copied: _copied,
                onCopy: _copyText,
                onRetry: widget.onRetry,
                durationMs: message.durationMs > 0 ? message.durationMs : _measuredDurationMs,
                totalTokens: message.totalTokens,
                timestamp: message.timestamp,
              ),
          ],
        ),
      ),
    );
  }
}

class _SearchHighlightFrame extends StatelessWidget {
  final bool highlighted;
  final Widget child;

  const _SearchHighlightFrame({
    required this.highlighted,
    required this.child,
  });

  @override
  Widget build(BuildContext context) {
    if (!highlighted) {
      return Padding(
        padding: const EdgeInsets.symmetric(vertical: 2),
        child: child,
      );
    }
    return Container(
      padding: const EdgeInsets.symmetric(vertical: 2, horizontal: 6),
      decoration: BoxDecoration(
        color: AppTheme.warningSoft.withValues(alpha: 0.35),
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: AppTheme.warning),
      ),
      child: child,
    );
  }
}
