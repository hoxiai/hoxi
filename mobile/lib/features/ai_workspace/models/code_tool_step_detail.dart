import 'dart:convert';

/// Structured details for a single tool invocation inside an assistant turn.
///
/// Mirrors the desktop `ToolCard` data shape so mobile users can expand any
/// tool step (`bash`, `grep`, `mcp`, `skill`, `hoxi_image`, etc.) to inspect
/// arguments, stdout/stderr, errors, duration, and optional `hoxi.ui/v1` views,
/// or stop a stuck running tool via `POST /api/hoxi/sessions/*/stop-tool`.
class CodeToolStepDetail {
  static const int _maxCapturedChars = 24000;

  final String callId;
  final String partId;
  final String tool;
  final String summary;
  final String status;
  final String title;
  final String command;
  final String inputText;
  final String outputText;
  final String errorText;
  final int durationMs;
  final Map<String, dynamic>? uiView;

  const CodeToolStepDetail({
    required this.tool,
    required this.summary,
    this.callId = '',
    this.partId = '',
    this.status = 'completed',
    this.title = '',
    this.command = '',
    this.inputText = '',
    this.outputText = '',
    this.errorText = '',
    this.durationMs = 0,
    this.uiView,
  });

  bool get isRunning => status == 'running' || status == 'pending';
  bool get isError => status == 'error' || errorText.isNotEmpty;
  bool get hasExpandableContent =>
      command.isNotEmpty ||
      inputText.isNotEmpty ||
      outputText.isNotEmpty ||
      errorText.isNotEmpty ||
      uiView != null;

  static CodeToolStepDetail fromToolPart(
    Map<String, dynamic> part, {
    required String summary,
  }) {
    final tool = (part['tool'] ?? 'tool').toString().trim();
    final callId = (part['callID'] ?? part['callId'] ?? '').toString().trim();
    final partId = (part['id'] ?? '').toString().trim();
    final state = part['state'] is Map
        ? (part['state'] as Map).cast<String, dynamic>()
        : const <String, dynamic>{};
    final status = (state['status'] ?? 'completed').toString().trim().toLowerCase();
    final title = (state['title'] ?? '').toString().trim();
    final input = state['input'];
    final meta = state['metadata'] is Map
        ? (state['metadata'] as Map).cast<String, dynamic>()
        : const <String, dynamic>{};

    var command = '';
    if (input is Map) {
      final rawCmd = input['command'] ?? input['CommandLine'] ?? input['cmd'];
      if (rawCmd is String && rawCmd.trim().isNotEmpty) {
        command = _clip(rawCmd.trim());
      }
    }

    final inputText = _formatInput(input);
    final rawOutput = state['output'] ?? meta['output'];
    final outputText = _formatTextValue(rawOutput);
    final errorText = _clip((state['error'] ?? '').toString().trim());
    final durationMs = _extractDurationMs(state['time']);
    final uiView = _extractUiView(meta, rawOutput);

    return CodeToolStepDetail(
      callId: callId,
      partId: partId,
      tool: tool,
      summary: summary,
      status: status.isEmpty ? 'completed' : status,
      title: title,
      command: command,
      inputText: inputText,
      outputText: outputText,
      errorText: errorText,
      durationMs: durationMs,
      uiView: uiView,
    );
  }

  static int _extractDurationMs(Object? rawTime) {
    if (rawTime is! Map) return 0;
    final start = (rawTime['start'] as num?)?.toInt() ?? 0;
    final end = (rawTime['end'] as num?)?.toInt() ?? 0;
    if (start > 0 && end >= start) return end - start;
    return 0;
  }

  static String _formatInput(Object? input) {
    if (input == null) return '';
    if (input is String) return _clip(input.trim());
    if (input is Map && input.isEmpty) return '';
    try {
      return _clip(const JsonEncoder.withIndent('  ').convert(input));
    } catch (_) {
      return _clip(input.toString());
    }
  }

  static String _formatTextValue(Object? raw) {
    if (raw == null) return '';
    if (raw is String) return _clip(raw.trim());
    try {
      return _clip(const JsonEncoder.withIndent('  ').convert(raw));
    } catch (_) {
      return _clip(raw.toString());
    }
  }

  static Map<String, dynamic>? _extractUiView(
    Map<String, dynamic> meta,
    Object? rawOutput,
  ) {
    final direct = meta['uiView'];
    if (direct is Map) {
      return direct.cast<String, dynamic>();
    }
    final structured = meta['structuredContent'];
    if (structured is Map) {
      final nested = structured['uiView'];
      if (nested is Map) return nested.cast<String, dynamic>();
      if (structured['schemaVersion'] == 'hoxi.ui/v1') {
        return structured.cast<String, dynamic>();
      }
    }
    if (rawOutput is String) {
      final trimmed = rawOutput.trim();
      if (trimmed.startsWith('{') &&
          (trimmed.contains('"uiView"') || trimmed.contains('"hoxi.ui/v1"'))) {
        try {
          final decoded = jsonDecode(trimmed);
          if (decoded is Map) {
            final map = decoded.cast<String, dynamic>();
            if (map['uiView'] is Map) {
              return (map['uiView'] as Map).cast<String, dynamic>();
            }
            if (map['schemaVersion'] == 'hoxi.ui/v1') {
              return map;
            }
          }
        } catch (_) {}
      }
    }
    return null;
  }

  static String _clip(String value) {
    if (value.length <= _maxCapturedChars) return value;
    return '${value.substring(0, _maxCapturedChars)}\n…(truncated)';
  }

  @override
  bool operator ==(Object other) {
    if (identical(this, other)) return true;
    return other is CodeToolStepDetail &&
        other.callId == callId &&
        other.partId == partId &&
        other.tool == tool &&
        other.summary == summary &&
        other.status == status &&
        other.title == title &&
        other.command == command &&
        other.inputText == inputText &&
        other.outputText == outputText &&
        other.errorText == errorText &&
        other.durationMs == durationMs &&
        (uiView == null) == (other.uiView == null);
  }

  @override
  int get hashCode => Object.hash(
    callId,
    partId,
    tool,
    summary,
    status,
    title,
    command,
    inputText,
    outputText,
    errorText,
    durationMs,
    uiView != null,
  );
}
