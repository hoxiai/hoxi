import 'package:flutter/material.dart';

import '../../models/code_workspace_file.dart';
import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';

class CodeWorkspaceEditor extends StatefulWidget {
  const CodeWorkspaceEditor({
    super.key,
    required this.file,
    required this.content,
    required this.isDirty,
    required this.isSaving,
    required this.onChanged,
    required this.onSave,
    this.readOnly = false,
  });

  final CodeSessionFile file;
  final String content;
  final bool isDirty;
  final bool isSaving;
  final ValueChanged<String> onChanged;
  final VoidCallback onSave;
  final bool readOnly;

  @override
  State<CodeWorkspaceEditor> createState() => _CodeWorkspaceEditorState();
}

class _CodeWorkspaceEditorState extends State<CodeWorkspaceEditor> {
  late final TextEditingController _textController;
  final _verticalScrollController = ScrollController();
  final _horizontalScrollController = ScrollController();
  final _focusNode = FocusNode();

  @override
  void initState() {
    super.initState();
    _textController = TextEditingController(text: widget.content);
  }

  @override
  void dispose() {
    _textController.dispose();
    _verticalScrollController.dispose();
    _horizontalScrollController.dispose();
    _focusNode.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return Column(
      children: [
        Container(
          width: double.infinity,
          decoration: BoxDecoration(
            color: AppTheme.surfaceMuted,
            border: Border(bottom: BorderSide(color: AppTheme.border)),
          ),
          padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 8),
          child: Row(
            children: [
              Expanded(
                child: Text(
                  '${widget.readOnly ? (context.isChineseLocale ? '只读预览' : 'Read-only') : context.l10n.codeWsFilesEditing} · ${_formatSize(widget.file.size)} · ${widget.file.path}',
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(color: AppTheme.textSecondary, fontSize: 11),
                ),
              ),
              const SizedBox(width: 8),
              if (widget.readOnly)
                Container(
                  key: const ValueKey('workspace_editor_readonly_badge'),
                  padding: const EdgeInsets.symmetric(
                    horizontal: 6,
                    vertical: 2,
                  ),
                  decoration: BoxDecoration(
                    color: AppTheme.surface,
                    borderRadius: BorderRadius.circular(6),
                    border: Border.all(color: AppTheme.border),
                  ),
                  child: Text(
                    context.isChineseLocale ? '只读' : 'Read-only',
                    style: TextStyle(
                      color: AppTheme.textSecondary,
                      fontSize: 10.5,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                )
              else
                Text(
                  widget.isDirty
                      ? context.l10n.codeWsFilesUnsaved
                      : context.l10n.codeWsFilesSaved,
                  style: TextStyle(
                    color: widget.isDirty ? AppTheme.warning : AppTheme.success,
                    fontSize: 11,
                    fontWeight: FontWeight.w700,
                  ),
                ),
            ],
          ),
        ),
        Expanded(
          child: ColoredBox(
            color: AppTheme.surface,
            child: Scrollbar(
              controller: _verticalScrollController,
              child: SingleChildScrollView(
                controller: _verticalScrollController,
                padding: const EdgeInsets.all(12),
                child: Scrollbar(
                  controller: _horizontalScrollController,
                  notificationPredicate: (notification) =>
                      notification.metrics.axis == Axis.horizontal,
                  child: SingleChildScrollView(
                    controller: _horizontalScrollController,
                    scrollDirection: Axis.horizontal,
                    child: SizedBox(
                      width: MediaQuery.sizeOf(context).width < 900
                          ? 900
                          : MediaQuery.sizeOf(context).width - 24,
                      child: TextField(
                        controller: _textController,
                        focusNode: _focusNode,
                        readOnly: widget.readOnly,
                        onChanged: widget.readOnly ? null : widget.onChanged,
                        maxLines: null,
                        minLines: 24,
                        keyboardType: TextInputType.multiline,
                        textInputAction: TextInputAction.newline,
                        autocorrect: false,
                        enableSuggestions: false,
                        smartDashesType: SmartDashesType.disabled,
                        smartQuotesType: SmartQuotesType.disabled,
                        style: TextStyle(
                          color: AppTheme.textPrimary,
                          fontFamily: 'monospace',
                          fontSize: 13,
                          height: 1.55,
                        ),
                        cursorColor: AppTheme.primaryBlue,
                        decoration: const InputDecoration(
                          isCollapsed: true,
                          filled: false,
                          border: InputBorder.none,
                          enabledBorder: InputBorder.none,
                          focusedBorder: InputBorder.none,
                          contentPadding: EdgeInsets.zero,
                        ),
                      ),
                    ),
                  ),
                ),
              ),
            ),
          ),
        ),
        if (!widget.readOnly)
          SafeArea(
            top: false,
            child: Container(
              padding: const EdgeInsets.fromLTRB(12, 8, 12, 10),
              decoration: BoxDecoration(
                color: AppTheme.surface,
                border: Border(top: BorderSide(color: AppTheme.border)),
              ),
              child: SizedBox(
                width: double.infinity,
                child: FilledButton.icon(
                  onPressed: widget.isDirty && !widget.isSaving
                      ? widget.onSave
                      : null,
                  icon: widget.isSaving
                      ? const SizedBox.square(
                          dimension: 16,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        )
                      : const Icon(Icons.save_outlined),
                  label: Text(context.l10n.codeWsFilesSave),
                ),
              ),
            ),
          ),
      ],
    );
  }

  String _formatSize(int bytes) {
    if (bytes < 1024) return '$bytes B';
    if (bytes < 1024 * 1024) return '${(bytes / 1024).toStringAsFixed(1)} KB';
    return '${(bytes / 1024 / 1024).toStringAsFixed(1)} MB';
  }
}
