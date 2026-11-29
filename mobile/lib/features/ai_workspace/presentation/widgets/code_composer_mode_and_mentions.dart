import 'dart:async';

import 'package:flutter/material.dart';

import '../../../../core/l10n/l10n.dart';
import '../../../../core/theme/app_theme.dart';
import '../../models/code_workspace_file.dart';

/// Compact composer mode selector (`Build` / `Plan` / `Ask` / `Debug`) aligned
/// with desktop `ModeSwitcher.tsx`.
class CodeComposerModeChip extends StatelessWidget {
  const CodeComposerModeChip({
    super.key,
    required this.mode,
    required this.enabled,
    required this.onChanged,
  });

  final String mode;
  final bool enabled;
  final ValueChanged<String> onChanged;

  static const List<({String id, IconData icon, String zh, String en, String zhDesc, String enDesc})>
  modes = [
    (
      id: 'build',
      icon: Icons.construction_rounded,
      zh: '构建',
      en: 'Build',
      zhDesc: '默认执行模式：可读写文件、执行工具并修改代码',
      enDesc: 'Default mode: read/write files and run tools',
    ),
    (
      id: 'plan',
      icon: Icons.explore_outlined,
      zh: '规划',
      en: 'Plan',
      zhDesc: '先分析方案与影响面，确认后再切回构建执行',
      enDesc: 'Design and verify the plan before applying edits',
    ),
    (
      id: 'ask',
      icon: Icons.help_outline_rounded,
      zh: '问答',
      en: 'Ask',
      zhDesc: '只读答疑与代码理解，不修改工作区文件',
      enDesc: 'Read-only Q&A without modifying workspace files',
    ),
    (
      id: 'debug',
      icon: Icons.bug_report_outlined,
      zh: '调试',
      en: 'Debug',
      zhDesc: '聚焦根因定位、日志复现与最小化修复验证',
      enDesc: 'Focus on root-cause diagnostics and minimal fixes',
    ),
  ];

  void _openPicker(BuildContext context) {
    final isZh = context.isChineseLocale;
    showModalBottomSheet<void>(
      context: context,
      backgroundColor: AppTheme.surface,
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.vertical(top: Radius.circular(18)),
      ),
      builder: (sheetCtx) => SafeArea(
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
              Text(
                isZh ? '切换协作模式' : 'Agent Mode',
                style: TextStyle(
                  color: AppTheme.textPrimary,
                  fontSize: 15,
                  fontWeight: FontWeight.w700,
                ),
              ),
              const SizedBox(height: 8),
              for (final item in modes)
                ListTile(
                  key: ValueKey('composer_mode_option_${item.id}'),
                  dense: true,
                  contentPadding: const EdgeInsets.symmetric(horizontal: 6),
                  leading: Icon(
                    item.icon,
                    size: 19,
                    color: item.id == mode
                        ? AppTheme.primaryBlue
                        : AppTheme.textSecondary,
                  ),
                  title: Text(
                    isZh ? '${item.zh} (${item.en})' : item.en,
                    style: TextStyle(
                      color: item.id == mode
                          ? AppTheme.primaryBlueText
                          : AppTheme.textPrimary,
                      fontWeight: FontWeight.w600,
                      fontSize: 13.5,
                    ),
                  ),
                  subtitle: Text(
                    isZh ? item.zhDesc : item.enDesc,
                    style: TextStyle(
                      color: AppTheme.textSecondary,
                      fontSize: 11.5,
                    ),
                  ),
                  trailing: item.id == mode
                      ? const Icon(
                          Icons.check_rounded,
                          size: 18,
                          color: AppTheme.primaryBlue,
                        )
                      : null,
                  onTap: () {
                    Navigator.of(sheetCtx).pop();
                    onChanged(item.id);
                  },
                ),
            ],
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final isZh = context.isChineseLocale;
    final current = modes.firstWhere(
      (m) => m.id == mode.toLowerCase(),
      orElse: () => modes.first,
    );
    final isHighlighted = current.id != 'build';
    final modeLabel = isZh ? current.zh : current.en;
    final tooltipText = isZh ? '模式：$modeLabel' : 'Mode: $modeLabel';
    return Tooltip(
      message: tooltipText,
      child: Semantics(
        button: true,
        enabled: enabled,
        label: tooltipText,
        child: InkWell(
          key: const ValueKey('code_composer_mode_chip'),
          borderRadius: BorderRadius.circular(99),
          onTap: enabled ? () => _openPicker(context) : null,
          child: isHighlighted
              ? Container(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 7,
                    vertical: 3,
                  ),
                  decoration: BoxDecoration(
                    color: AppTheme.primaryBlueLight,
                    borderRadius: BorderRadius.circular(99),
                    border: Border.all(color: AppTheme.primaryBlueBorder),
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Icon(
                        current.icon,
                        size: 13,
                        color: !enabled
                            ? AppTheme.textLight
                            : AppTheme.primaryBlue,
                      ),
                      const SizedBox(width: 3),
                      Text(
                        modeLabel,
                        style: TextStyle(
                          color: !enabled
                              ? AppTheme.textLight
                              : AppTheme.primaryBlueText,
                          fontSize: 11.5,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                    ],
                  ),
                )
              : SizedBox(
                  width: 30,
                  height: 30,
                  child: Center(
                    child: Icon(
                      current.icon,
                      size: 16.5,
                      color: !enabled
                          ? AppTheme.textLight
                          : AppTheme.textSecondary,
                    ),
                  ),
                ),
        ),
      ),
    );
  }
}

/// Extracts an active trailing `@query` token at the end of composer text
/// (e.g. `"check @lib/auth"` -> `"lib/auth"`), or returns null when inactive.
String? extractActiveAtMentionQuery(String text) {
  final match = RegExp(r'(?:^|\s)@([^\s@]{1,64})$').firstMatch(text);
  return match?.group(1);
}

/// Replaces the trailing `@query` in [text] with `@selectedPath `.
String replaceActiveAtMention(String text, String selectedPath) {
  return text.replaceFirst(
    RegExp(r'(^|\s)@[^\s@]{1,64}$'),
    '\$1@$selectedPath ',
  );
}

/// Inline `@` file mention suggestion bar displayed directly above the composer
/// while typing `@<query>`, powered by `GET /api/hoxi/file/search`.
class CodeAtFileMentionBar extends StatefulWidget {
  const CodeAtFileMentionBar({
    super.key,
    required this.query,
    required this.onSearch,
    required this.onPickPath,
  });

  final String query;
  final Future<List<CodeStructureEntry>> Function(String query) onSearch;
  final ValueChanged<String> onPickPath;

  @override
  State<CodeAtFileMentionBar> createState() => _CodeAtFileMentionBarState();
}

class _CodeAtFileMentionBarState extends State<CodeAtFileMentionBar> {
  Timer? _debounce;
  List<CodeStructureEntry> _results = const [];
  bool _loading = false;
  int _reqGen = 0;

  @override
  void initState() {
    super.initState();
    _scheduleSearch(widget.query);
  }

  @override
  void didUpdateWidget(covariant CodeAtFileMentionBar oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.query != widget.query) {
      _scheduleSearch(widget.query);
    }
  }

  @override
  void dispose() {
    _debounce?.cancel();
    super.dispose();
  }

  void _scheduleSearch(String query) {
    _debounce?.cancel();
    final trimmed = query.trim();
    if (trimmed.isEmpty) {
      setState(() {
        _results = const [];
        _loading = false;
      });
      return;
    }
    setState(() => _loading = true);
    final gen = ++_reqGen;
    _debounce = Timer(const Duration(milliseconds: 220), () async {
      final hits = await widget.onSearch(trimmed);
      if (!mounted || gen != _reqGen) return;
      setState(() {
        _results = hits.where((e) => !e.isDirectory).take(8).toList();
        _loading = false;
      });
    });
  }

  @override
  Widget build(BuildContext context) {
    if (!_loading && _results.isEmpty) return const SizedBox.shrink();
    return Container(
      key: const ValueKey('code_at_file_mention_bar'),
      margin: const EdgeInsets.fromLTRB(12, 0, 12, 4),
      constraints: const BoxConstraints(maxHeight: 170),
      decoration: BoxDecoration(
        color: AppTheme.surface,
        borderRadius: BorderRadius.circular(12),
        border: Border.all(color: AppTheme.border),
      ),
      child: _loading && _results.isEmpty
          ? const Padding(
              padding: EdgeInsets.symmetric(vertical: 10),
              child: Center(
                child: SizedBox.square(
                  dimension: 15,
                  child: CircularProgressIndicator(strokeWidth: 1.8),
                ),
              ),
            )
          : ListView.separated(
              shrinkWrap: true,
              padding: const EdgeInsets.symmetric(vertical: 4),
              itemCount: _results.length,
              separatorBuilder: (_, _) =>
                  Divider(height: 1, color: AppTheme.border),
              itemBuilder: (context, index) {
                final entry = _results[index];
                return InkWell(
                  onTap: () => widget.onPickPath(entry.path),
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 10,
                      vertical: 7,
                    ),
                    child: Row(
                      children: [
                        Icon(
                          Icons.description_outlined,
                          size: 15,
                          color: AppTheme.primaryBlue,
                        ),
                        const SizedBox(width: 8),
                        Expanded(
                          child: Text(
                            entry.path,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(
                              color: AppTheme.textPrimary,
                              fontFamily: 'monospace',
                              fontSize: 12,
                            ),
                          ),
                        ),
                      ],
                    ),
                  ),
                );
              },
            ),
    );
  }
}
