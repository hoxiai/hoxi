import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/models/node_skill.dart';
import '../../../../core/models/voice_dictation_port.dart';
import '../../../../core/storage/storage_service.dart';
import '../../../../core/theme/app_theme.dart';
import '../../../../shared/utils/local_file_bridge.dart';
import '../../../../shared/widgets/chat_keyboard_dismiss.dart';
import '../../../../shared/widgets/stream_text_pacer.dart';
import '../../models/code_instruction_options.dart';
import '../../models/code_workspace_file.dart';
import '../controllers/ai_workspace_controller.dart';
import 'ai_composer_status_bar.dart';
import 'ai_context_watermark_pill.dart';
import 'code_composer_attachments.dart';
import 'code_composer_mode_and_mentions.dart';

class CodeInstructionComposer extends ConsumerWidget {
  const CodeInstructionComposer({
    super.key,
    required this.controller,
    required this.focusNode,
    required this.enabled,
    required this.closed,
    required this.onSend,
    this.options = const CodeInstructionOptions(),
    this.onOptionsChanged,
    this.modelLabel = '',
    this.reasoningEffort = '',
    this.onSelectModel,
    this.pendingImageDataUrl,
    this.onClearPendingImage,
    this.pendingDocuments = const [],
    this.onRemovePendingDocument,
    this.onPickDocument,
    this.attachedFiles = const [],
    this.onRemoveAttachedFile,
    this.selectedSkill,
    this.onClearSelectedSkill,
    this.onPickSkill,
    this.onTakePhoto,
    this.onPickFromGallery,
    this.onPickWorkspaceFile,
    this.isRunning = false,
    this.isStopping = false,
    this.onStop,
    this.agentMode = 'build',
    this.onAgentModeChanged,
    this.showModeSwitcher = false,
    this.canSteer = false,
    this.onSteerSend,
    this.statusData,
  });

  final TextEditingController controller;
  final FocusNode focusNode;
  final bool enabled;
  final VoidCallback onSend;
  final bool closed;
  final CodeInstructionOptions options;
  final ValueChanged<CodeInstructionOptions>? onOptionsChanged;
  final String modelLabel;
  final String reasoningEffort;
  final VoidCallback? onSelectModel;
  final String? pendingImageDataUrl;
  final VoidCallback? onClearPendingImage;
  final List<LocalPickedDocument> pendingDocuments;
  final ValueChanged<LocalPickedDocument>? onRemovePendingDocument;
  final VoidCallback? onPickDocument;
  final List<String> attachedFiles;
  final ValueChanged<String>? onRemoveAttachedFile;
  final NodeSkillSelection? selectedSkill;
  final VoidCallback? onClearSelectedSkill;
  final VoidCallback? onPickSkill;
  final VoidCallback? onTakePhoto;
  final VoidCallback? onPickFromGallery;
  final VoidCallback? onPickWorkspaceFile;
  final bool isRunning;
  final bool isStopping;
  final VoidCallback? onStop;
  final String agentMode;
  final ValueChanged<String>? onAgentModeChanged;
  final bool showModeSwitcher;
  final bool canSteer;
  final VoidCallback? onSteerSend;
  final AiComposerStatusData? statusData;

  Future<void> _toggleVoiceDictation(
    VoiceDictationPort dictationPort,
    VoiceDictationSnapshot dictation,
  ) async {
    if (!enabled) return;
    if (dictation.isRecording) {
      final transcript = await dictationPort.stopRecording();
      final text = transcript.trim();
      if (text.isEmpty) return;
      final current = controller.text.trim();
      controller.text = current.isEmpty ? text : '$current $text';
      controller.selection = TextSelection.collapsed(
        offset: controller.text.length,
      );
      focusNode.requestFocus();
    } else {
      dismissChatKeyboard();
      await dictationPort.startRecording();
    }
  }

  void _showAttachmentMenu(BuildContext context) {
    if (!enabled) return;
    showCodeComposerAttachmentMenu(
      context,
      onPickDocument: onPickDocument,
      onPickWorkspaceFile: onPickWorkspaceFile,
      onPickSkill: onPickSkill,
      onPickFromGallery: onPickFromGallery,
      onTakePhoto: onTakePhoto,
    );
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final dictationPort = ref.watch(voiceDictationPortProvider);
    final dictation = ref.watch(voiceDictationSnapshotProvider);
    final isRecording = dictation.isRecording;

    final hasPendingImage =
        pendingImageDataUrl != null && pendingImageDataUrl!.trim().isNotEmpty;
    final hasAttachments =
        hasPendingImage ||
        pendingDocuments.isNotEmpty ||
        attachedFiles.isNotEmpty ||
        selectedSkill != null;
    final displayModel = modelLabel.trim().isEmpty ? '默认模型' : modelLabel.trim();
    final effortText = reasoningEffort.trim();
    final effectiveStatus = statusData ?? const AiComposerStatusData();

    return Padding(
      padding: EdgeInsets.fromLTRB(
        12,
        2,
        12,
        MediaQuery.paddingOf(context).bottom + 6,
      ),
      child: ChatKeyboardVisibilityBuilder(
        builder: (context, isKeyboardVisible) =>
            ValueListenableBuilder<TextEditingValue>(
              valueListenable: controller,
              builder: (context, textValue, _) {
                final hasShelfItems = effectiveStatus.hasShelfItems;
                final hasTokens = effectiveStatus.hasTokens;
                final showInlineTokenInInput =
                    hasTokens &&
                    !hasShelfItems &&
                    !isKeyboardVisible &&
                    !isRecording &&
                    textValue.text.isEmpty;
                final showTokensInBar = hasTokens && !showInlineTokenInInput;
                return TextFieldTapRegion(
                  child: Container(
                    padding: const EdgeInsets.fromLTRB(12, 6, 8, 6),
                    decoration: BoxDecoration(
                      color: AppTheme.surfaceMuted,
                      borderRadius: BorderRadius.circular(20),
                      border: isRecording
                          ? Border.all(color: AppTheme.primaryBlue)
                          : null,
                    ),
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        AiComposerStatusBar(
                          data: effectiveStatus,
                          isKeyboardVisible: isKeyboardVisible,
                          showTokensInBar: showTokensInBar,
                        ),
                        if (hasAttachments)
                          CodeComposerAttachmentsBar(
                            selectedSkill: selectedSkill,
                            onClearSelectedSkill: onClearSelectedSkill,
                            pendingImageDataUrl: pendingImageDataUrl,
                            onClearPendingImage: onClearPendingImage,
                            pendingDocuments: pendingDocuments,
                            onRemovePendingDocument: onRemovePendingDocument,
                            attachedFiles: attachedFiles,
                            onRemoveAttachedFile: onRemoveAttachedFile,
                          ),
                        Row(
                          crossAxisAlignment: CrossAxisAlignment.center,
                          children: [
                            Expanded(
                              child: TextField(
                                controller: controller,
                                focusNode: focusNode,
                                enabled: enabled,
                                maxLines: 5,
                                minLines: 1,
                                textInputAction: TextInputAction.send,
                                onTapOutside: (_) =>
                                    dismissChatKeyboard(context),
                                onSubmitted: (_) => onSend(),
                                contextMenuBuilder:
                                    buildConversationContextMenu,
                                style: TextStyle(
                                  color: AppTheme.textPrimary,
                                  fontSize: 15,
                                ),
                                decoration: InputDecoration(
                                  isDense: true,
                                  filled: false,
                                  hintMaxLines: 1,
                                  contentPadding: const EdgeInsets.symmetric(
                                    horizontal: 2,
                                    vertical: 6,
                                  ),
                                  hintText: isRecording
                                      ? (dictation.liveTranscript.isEmpty
                                            ? context.l10n.chatListeningShort
                                            : dictation.liveTranscript)
                                      : closed
                                      ? context.l10n.codeWsInstructionClosedHint
                                      : !enabled
                                      ? context
                                            .l10n
                                            .codeWsInstructionSelectSessionHint
                                      : isRunning
                                      ? (canSteer && onSteerSend != null
                                            ? '输入纠偏插话（点闪电直发，点发送排队）…'
                                            : '输入后续指令（当前执行完后自动发送）…')
                                      : context.l10n.codeWsInstructionInputHint,
                                  hintStyle: TextStyle(
                                    color: isRecording
                                        ? AppTheme.primaryBlue
                                        : AppTheme.textLight,
                                    fontSize: 14.5,
                                  ),
                                  border: InputBorder.none,
                                  enabledBorder: InputBorder.none,
                                  focusedBorder: InputBorder.none,
                                ),
                              ),
                            ),
                            if (showInlineTokenInInput) ...[
                              const SizedBox(width: 6),
                              AiContextWatermarkPill(
                                inputTokens: effectiveStatus.contextInputTokens,
                                cachedTokens:
                                    effectiveStatus.contextCachedTokens,
                                outputTokens:
                                    effectiveStatus.contextOutputTokens,
                                totalTokens: effectiveStatus.contextTotalTokens,
                              ),
                            ],
                          ],
                        ),
                        const SizedBox(height: 2),
                        Row(
                          children: [
                            IconButton(
                              key: const ValueKey(
                                'code_composer_attachment_button',
                              ),
                              visualDensity: VisualDensity.compact,
                              constraints: const BoxConstraints.tightFor(
                                width: 32,
                                height: 32,
                              ),
                              padding: EdgeInsets.zero,
                              tooltip: context.isChineseLocale
                                  ? '附件'
                                  : 'Attach',
                              onPressed: enabled
                                  ? () => _showAttachmentMenu(context)
                                  : null,
                              icon: const Icon(Icons.add_rounded, size: 19),
                              color: !enabled
                                  ? AppTheme.textLight
                                  : hasAttachments
                                  ? AppTheme.primaryBlueText
                                  : AppTheme.textSecondary,
                            ),
                            if (showModeSwitcher &&
                                onAgentModeChanged != null) ...[
                              const SizedBox(width: 2),
                              CodeComposerModeChip(
                                mode: agentMode,
                                enabled: enabled,
                                onChanged: onAgentModeChanged!,
                              ),
                            ],
                            const SizedBox(width: 4),
                            Expanded(
                              child: Align(
                                alignment: Alignment.centerLeft,
                                child: InkWell(
                                  key: const ValueKey('overview_model_chip'),
                                  borderRadius: BorderRadius.circular(99),
                                  onTap: enabled ? onSelectModel : null,
                                  child: Padding(
                                    padding: const EdgeInsets.symmetric(
                                      horizontal: 6,
                                      vertical: 3,
                                    ),
                                    child: Row(
                                      mainAxisSize: MainAxisSize.min,
                                      children: [
                                        Icon(
                                          Icons.memory_rounded,
                                          size: 13.5,
                                          color: enabled
                                              ? AppTheme.primaryBlueText
                                              : AppTheme.textLight,
                                        ),
                                        const SizedBox(width: 4),
                                        Flexible(
                                          child: Text(
                                            effortText.isEmpty
                                                ? displayModel
                                                : '$displayModel · $effortText',
                                            maxLines: 1,
                                            overflow: TextOverflow.ellipsis,
                                            style: TextStyle(
                                              color: enabled
                                                  ? AppTheme.textPrimary
                                                  : AppTheme.textLight,
                                              fontSize: 11.5,
                                              fontWeight: FontWeight.w600,
                                            ),
                                          ),
                                        ),
                                        const SizedBox(width: 2),
                                        Icon(
                                          Icons.keyboard_arrow_down_rounded,
                                          size: 15,
                                          color: enabled
                                              ? AppTheme.textSecondary
                                              : AppTheme.textLight,
                                        ),
                                      ],
                                    ),
                                  ),
                                ),
                              ),
                            ),
                            if (dictationPort != null &&
                                dictation.available) ...[
                              const SizedBox(width: 4),
                              IconButton(
                                key: const ValueKey(
                                  'code_composer_voice_dictation_button',
                                ),
                                visualDensity: VisualDensity.compact,
                                constraints: const BoxConstraints.tightFor(
                                  width: 32,
                                  height: 32,
                                ),
                                padding: EdgeInsets.zero,
                                tooltip: context.l10n.chatTooltipHoldToTalk,
                                onPressed: enabled
                                    ? () => _toggleVoiceDictation(
                                        dictationPort,
                                        dictation,
                                      )
                                    : null,
                                icon: Icon(
                                  isRecording
                                      ? Icons.mic_rounded
                                      : Icons.mic_none_rounded,
                                  size: 19,
                                ),
                                color: isRecording
                                    ? AppTheme.primaryBlue
                                    : AppTheme.textSecondary,
                              ),
                            ],
                            if (isRunning && onStop != null)
                              IconButton(
                                visualDensity: VisualDensity.compact,
                                constraints: const BoxConstraints.tightFor(
                                  width: 32,
                                  height: 32,
                                ),
                                padding: EdgeInsets.zero,
                                tooltip: context.l10n.codeWsActionStop,
                                onPressed: isStopping ? null : onStop,
                                icon: isStopping
                                    ? const SizedBox.square(
                                        dimension: 16,
                                        child: CircularProgressIndicator(
                                          strokeWidth: 2,
                                          color: AppTheme.error,
                                        ),
                                      )
                                    : const Icon(
                                        Icons.stop_circle_rounded,
                                        size: 22,
                                      ),
                                color: AppTheme.error,
                              ),
                            if (isRunning && canSteer && onSteerSend != null)
                              IconButton(
                                key: const ValueKey(
                                  'code_composer_steer_button',
                                ),
                                visualDensity: VisualDensity.compact,
                                constraints: const BoxConstraints.tightFor(
                                  width: 32,
                                  height: 32,
                                ),
                                padding: EdgeInsets.zero,
                                tooltip: '实时纠偏插话 (Steer)',
                                onPressed: enabled ? onSteerSend : null,
                                icon: const Icon(Icons.bolt_rounded, size: 20),
                                color: AppTheme.warning,
                              ),
                            IconButton(
                              key: const ValueKey('code_composer_send_button'),
                              visualDensity: VisualDensity.compact,
                              constraints: const BoxConstraints.tightFor(
                                width: 32,
                                height: 32,
                              ),
                              padding: EdgeInsets.zero,
                              tooltip: isRunning
                                  ? '加入待发送队列'
                                  : context.l10n.codeWsInstructionSend,
                              onPressed: enabled ? onSend : null,
                              icon: Icon(
                                isRunning
                                    ? Icons.schedule_send_rounded
                                    : Icons.send_rounded,
                                size: 19,
                              ),
                              color: AppTheme.primaryBlue,
                            ),
                          ],
                        ),
                      ],
                    ),
                  ),
                );
              },
            ),
      ),
    );
  }
}

class CodeWorkspaceFilePickerSheet extends ConsumerStatefulWidget {
  const CodeWorkspaceFilePickerSheet({super.key, required this.sessionId});

  final int sessionId;

  static Future<String?> show(BuildContext context, {required int sessionId}) {
    return showModalBottomSheet<String>(
      context: context,
      isScrollControlled: true,
      backgroundColor: AppTheme.surface,
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.vertical(top: Radius.circular(18)),
      ),
      builder: (_) => CodeWorkspaceFilePickerSheet(sessionId: sessionId),
    );
  }

  @override
  ConsumerState<CodeWorkspaceFilePickerSheet> createState() =>
      _CodeWorkspaceFilePickerSheetState();
}

class _CodeWorkspaceFilePickerSheetState
    extends ConsumerState<CodeWorkspaceFilePickerSheet> {
  final _searchController = TextEditingController();
  Timer? _searchDebounce;
  String _currentPath = '';
  String _searchQuery = '';
  int _searchGen = 0;
  bool _loading = true;
  String? _error;
  List<CodeStructureEntry> _entries = const [];
  List<CodeStructureEntry> _searchResults = const [];

  @override
  void initState() {
    super.initState();
    _load('');
  }

  @override
  void dispose() {
    _searchDebounce?.cancel();
    _searchController.dispose();
    super.dispose();
  }

  void _onSearchChanged(String raw) {
    final q = raw.trim();
    setState(() => _searchQuery = q);
    _searchDebounce?.cancel();
    if (q.isEmpty) {
      setState(() => _searchResults = const []);
      return;
    }
    final gen = ++_searchGen;
    setState(() {
      _loading = true;
      _error = null;
    });
    _searchDebounce = Timer(const Duration(milliseconds: 220), () async {
      try {
        final hits = await ref
            .read(aiWorkspaceRepositoryProvider)
            .searchWorkspaceFiles(widget.sessionId, q);
        if (!mounted || gen != _searchGen) return;
        setState(() {
          _searchResults = hits;
          _loading = false;
        });
      } catch (e) {
        if (!mounted || gen != _searchGen) return;
        setState(() {
          _error = e.toString();
          _loading = false;
        });
      }
    });
  }

  Future<void> _load(String path) async {
    setState(() {
      _loading = true;
      _error = null;
    });
    try {
      final res = await ref
          .read(aiWorkspaceRepositoryProvider)
          .getSessionStructure(widget.sessionId, path: path);
      if (!mounted) return;
      setState(() {
        _currentPath = res.path;
        _entries = res.entries;
        _loading = false;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = e.toString();
        _loading = false;
      });
    }
  }

  void _openParent() {
    if (_currentPath.isEmpty) return;
    final slash = _currentPath.lastIndexOf('/');
    _load(slash > 0 ? _currentPath.substring(0, slash) : '');
  }

  @override
  Widget build(BuildContext context) {
    final isSearching = _searchQuery.isNotEmpty;
    final visibleEntries = isSearching ? _searchResults : _entries;
    final canSearch = StorageService.isActiveHoxi;
    return SafeArea(
      child: ConstrainedBox(
        constraints: BoxConstraints(
          maxHeight: MediaQuery.sizeOf(context).height * 0.72,
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            const SizedBox(height: 10),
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
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 12, 16, 8),
              child: Row(
                children: [
                  if (!isSearching && _currentPath.isNotEmpty)
                    IconButton(
                      visualDensity: VisualDensity.compact,
                      onPressed: _openParent,
                      icon: const Icon(Icons.arrow_back_rounded, size: 18),
                    ),
                  Expanded(
                    child: Text(
                      isSearching
                          ? '搜索文件'
                          : (_currentPath.isEmpty ? '选择要引用的文件' : _currentPath),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        color: AppTheme.textPrimary,
                        fontSize: 15,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  ),
                ],
              ),
            ),
            if (canSearch)
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 0, 16, 10),
                child: TextField(
                  key: const ValueKey('workspace_file_picker_search_input'),
                  controller: _searchController,
                  onChanged: _onSearchChanged,
                  style: TextStyle(color: AppTheme.textPrimary, fontSize: 13.5),
                  decoration: InputDecoration(
                    isDense: true,
                    prefixIcon: const Icon(Icons.search_rounded, size: 18),
                    suffixIcon: isSearching
                        ? IconButton(
                            onPressed: () {
                              _searchController.clear();
                              _onSearchChanged('');
                            },
                            icon: const Icon(Icons.close_rounded, size: 16),
                          )
                        : null,
                    hintText: '输入文件名或路径模糊搜索…',
                    border: OutlineInputBorder(
                      borderRadius: BorderRadius.circular(10),
                    ),
                  ),
                ),
              ),
            Divider(height: 1, color: AppTheme.border),
            if (_loading)
              const Padding(
                padding: EdgeInsets.all(24),
                child: Center(child: CircularProgressIndicator()),
              )
            else if (_error != null)
              Padding(
                padding: const EdgeInsets.all(16),
                child: Text(
                  _error!,
                  style: const TextStyle(color: AppTheme.error, fontSize: 13),
                ),
              )
            else
              Flexible(
                child: ListView.separated(
                  shrinkWrap: true,
                  itemCount: visibleEntries.length,
                  separatorBuilder: (_, _) =>
                      Divider(height: 1, color: AppTheme.border),
                  itemBuilder: (context, index) {
                    final entry = visibleEntries[index];
                    return ListTile(
                      dense: true,
                      leading: Icon(
                        entry.isDirectory
                            ? Icons.folder_outlined
                            : Icons.description_outlined,
                        size: 19,
                        color: entry.isDirectory
                            ? AppTheme.primaryBlue
                            : AppTheme.textSecondary,
                      ),
                      title: Text(
                        isSearching ? entry.path : entry.name,
                        style: TextStyle(
                          color: AppTheme.textPrimary,
                          fontSize: 13.5,
                          fontFamily: entry.isDirectory ? null : 'monospace',
                        ),
                      ),
                      trailing: entry.isDirectory
                          ? Icon(
                              Icons.chevron_right_rounded,
                              size: 18,
                              color: AppTheme.textSecondary,
                            )
                          : null,
                      onTap: () {
                        if (entry.isDirectory) {
                          _searchController.clear();
                          _searchQuery = '';
                          _load(entry.path);
                        } else {
                          Navigator.of(context).pop(entry.path);
                        }
                      },
                    );
                  },
                ),
              ),
          ],
        ),
      ),
    );
  }
}
