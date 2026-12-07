import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:url_launcher/url_launcher.dart';

import '../../../core/l10n/l10n.dart';
import '../../../core/navigation/navigation_guard.dart';
import '../data/web_projects_repository.dart';
import '../models/web_project.dart';
import 'web_project_scanner.dart';
import 'web_projects_controller.dart';

Future<void> openWebProject(BuildContext context, Uri uri) async {
  try {
    if (await launchUrl(uri, mode: LaunchMode.externalApplication)) return;
  } catch (_) {
    // Do not log URLs: a link opened once may contain temporary credentials.
  }
  if (context.mounted) {
    ScaffoldMessenger.of(
      context,
    ).showSnackBar(SnackBar(content: Text(context.l10n.webProjectsOpenFailed)));
  }
}

class WebProjectEditor extends ConsumerStatefulWidget {
  const WebProjectEditor({super.key, this.project});

  final WebProject? project;

  @override
  ConsumerState<WebProjectEditor> createState() => _WebProjectEditorState();
}

class _WebProjectEditorState extends ConsumerState<WebProjectEditor> {
  late final _name = TextEditingController(text: widget.project?.name);
  late final _url = TextEditingController(text: widget.project?.uri.toString());
  bool _saving = false;
  bool _opening = false;
  bool _showValidation = false;
  String? _saveError;

  @override
  void dispose() {
    _name.dispose();
    _url.dispose();
    super.dispose();
  }

  Future<void> _scan() async {
    FocusScope.of(context).unfocus();
    final uri = await AppNavigationGuard.pushMaterialPage<Uri>(
      context,
      (_) => const WebProjectScanner(),
    );
    if (!mounted || uri == null) return;
    _url.text = uri.toString();
    _urlChanged(_url.text);
  }

  void _urlChanged(String _) => setState(() {
    _showValidation = false;
    _saveError = null;
  });

  Future<void> _openOnce() async {
    if (_opening || _saving) return;
    final uri = parseWebsiteLink(_url.text);
    if (uri == null) return;
    setState(() => _opening = true);
    await openWebProject(context, uri);
    if (mounted) setState(() => _opening = false);
  }

  Future<void> _save() async {
    if (_saving || _opening) return;
    final uri = parseWebsiteLink(_url.text);
    if (uri == null || !isBookmarkableWebsiteLink(uri)) {
      setState(() => _showValidation = true);
      return;
    }
    final l10n = context.l10n;
    setState(() {
      _saving = true;
      _saveError = null;
    });
    try {
      final project = WebProject.create(_name.text, uri.toString());
      await ref
          .read(webProjectsProvider.notifier)
          .save(project, replacing: widget.project);
      if (mounted) Navigator.of(context).pop();
    } catch (error) {
      if (!mounted) return;
      setState(() {
        _saving = false;
        _saveError = switch (error) {
          WebProjectFailure.duplicate => l10n.webProjectsDuplicate,
          WebProjectFailure.changed => l10n.webProjectsChanged,
          _ => l10n.webProjectsSaveFailed,
        };
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = context.l10n;
    final uri = parseWebsiteLink(_url.text);
    final canSaveUrl = uri != null && isBookmarkableWebsiteLink(uri);
    final busy = _saving || _opening;
    return PopScope(
      canPop: !_saving,
      child: Scaffold(
        appBar: AppBar(
          title: Text(
            widget.project == null ? l10n.webProjectsAdd : l10n.webProjectsEdit,
          ),
        ),
        body: SafeArea(
          child: ListView(
            padding: const EdgeInsets.all(20),
            children: [
              TextField(
                controller: _url,
                enabled: !busy,
                keyboardType: TextInputType.url,
                autocorrect: false,
                enableSuggestions: false,
                onChanged: _urlChanged,
                decoration: InputDecoration(
                  labelText: l10n.webProjectsUrl,
                  hintText: 'https://antigravity.google.com',
                  errorText: _showValidation && uri == null
                      ? l10n.webProjectsInvalidLink
                      : null,
                  suffixIcon: IconButton(
                    tooltip: l10n.webProjectsScan,
                    onPressed: busy ? null : _scan,
                    icon: const Icon(Icons.qr_code_scanner_rounded),
                  ),
                ),
              ),
              if (uri != null) ...[
                const SizedBox(height: 8),
                Text(uri.origin, style: Theme.of(context).textTheme.titleSmall),
                if (!canSaveUrl) Text(l10n.webProjectsTemporaryLink),
              ],
              const SizedBox(height: 16),
              TextField(
                controller: _name,
                enabled: !busy,
                maxLength: 80,
                decoration: InputDecoration(labelText: l10n.webProjectsName),
              ),
              if (_saveError case final error?)
                Text(
                  error,
                  style: TextStyle(color: Theme.of(context).colorScheme.error),
                ),
              const SizedBox(height: 12),
              FilledButton.icon(
                icon: const Icon(Icons.bookmark_add_outlined),
                onPressed: busy || (uri != null && !canSaveUrl) ? null : _save,
                label: Text(l10n.commonSave),
              ),
              OutlinedButton.icon(
                icon: const Icon(Icons.open_in_new_rounded),
                onPressed: busy || uri == null ? null : _openOnce,
                label: Text(l10n.webProjectsOpenOnce),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
