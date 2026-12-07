import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/l10n/l10n.dart';
import '../../../core/navigation/navigation_guard.dart';
import '../models/web_project.dart';
import 'web_project_editor.dart';
import 'web_projects_controller.dart';

enum _ProjectAction { edit, remove }

class WebProjectsPanel extends ConsumerStatefulWidget {
  const WebProjectsPanel({super.key});

  @override
  ConsumerState<WebProjectsPanel> createState() => _WebProjectsPanelState();
}

class _WebProjectsPanelState extends ConsumerState<WebProjectsPanel> {
  bool _busy = false;

  void _edit([WebProject? project]) =>
      AppNavigationGuard.pushMaterialPage<void>(
        context,
        (_) => WebProjectEditor(project: project),
      );

  Future<void> _open(WebProject project) async {
    if (_busy) return;
    setState(() => _busy = true);
    await openWebProject(context, project.uri);
    if (mounted) setState(() => _busy = false);
  }

  Future<void> _remove(WebProject project) async {
    if (_busy) return;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(context.l10n.webProjectsRemove),
        content: Text(context.l10n.webProjectsRemoveConfirm(project.name)),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: Text(context.l10n.commonCancel),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: Text(context.l10n.webProjectsRemove),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    setState(() => _busy = true);
    try {
      await ref.read(webProjectsProvider.notifier).remove(project);
    } catch (_) {
      if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
          SnackBar(content: Text(context.l10n.webProjectsRemoveFailed)),
        );
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    return ref
        .watch(webProjectsProvider)
        .when(
          loading: () => const Padding(
            padding: EdgeInsets.all(24),
            child: Center(child: CircularProgressIndicator()),
          ),
          error: (_, _) => Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(l10n.webProjectsLoadFailed),
              TextButton(
                onPressed: () => ref.invalidate(webProjectsProvider),
                child: Text(l10n.commonRetry),
              ),
            ],
          ),
          data: (projects) => Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Text(l10n.webProjectsDescription),
              const SizedBox(height: 8),
              Align(
                alignment: AlignmentDirectional.centerStart,
                child: OutlinedButton.icon(
                  onPressed: _busy ? null : _edit,
                  icon: const Icon(Icons.add_rounded),
                  label: Text(l10n.webProjectsAdd),
                ),
              ),
              const SizedBox(height: 8),
              if (projects.isEmpty) Text(l10n.webProjectsEmpty),
              for (final project in projects)
                Card(
                  key: ValueKey(project.uri),
                  child: ListTile(
                    enabled: !_busy,
                    leading: const Icon(Icons.language_rounded),
                    title: Text(
                      project.name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                    ),
                    subtitle: Text(
                      project.uri.toString(),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                    ),
                    onTap: () => _open(project),
                    trailing: PopupMenuButton<_ProjectAction>(
                      enabled: !_busy,
                      onSelected: (action) {
                        switch (action) {
                          case _ProjectAction.edit:
                            _edit(project);
                          case _ProjectAction.remove:
                            _remove(project);
                        }
                      },
                      itemBuilder: (_) => [
                        PopupMenuItem(
                          value: _ProjectAction.edit,
                          child: Text(l10n.webProjectsEdit),
                        ),
                        PopupMenuItem(
                          value: _ProjectAction.remove,
                          child: Text(l10n.webProjectsRemove),
                        ),
                      ],
                    ),
                  ),
                ),
            ],
          ),
        );
  }
}
