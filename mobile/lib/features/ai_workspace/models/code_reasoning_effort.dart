import 'ai_dev_session.dart';
import 'code_model_catalog.dart';

class CodeReasoningEffort {
  const CodeReasoningEffort._();

  static const _options = CodeModelCatalog.defaultReasoningEfforts;
  static const _standard = ['low', 'medium', 'high'];
  static const _withMax = ['low', 'medium', 'high', 'max'];

  static List<CodeExecutorOption> forModel(
    String model, {
    CodeExecutor? executor,
    String executorId = '',
  }) {
    final id = model.trim();
    if (id.isEmpty) return const [];
    final modelOption = executor?.modelOptions
        .where((option) => option.value == id)
        .firstOrNull;
    final supported =
        modelOption?.efforts ??
        _infer(id, executor?.id ?? executorId, executor?.reasoningEfforts);
    final values = supported.map((value) => value.trim().toLowerCase()).toSet();
    return _options.where((option) => values.contains(option.value)).toList();
  }

  // Older nodes omit per-model capabilities. Infer common model families
  // without showing every effort tier on every model.
  static List<String> _infer(
    String id,
    String executorId,
    List<CodeExecutorOption>? executorOptions,
  ) {
    final slash = id.indexOf('/');
    final provider = slash < 0 ? executorId : id.substring(0, slash);
    final model = id.substring(slash + 1).toLowerCase();
    if (executorId == 'gemini-cli' ||
        RegExp(
          r'haiku|deepseek-flash|glm-.*flash|flash-lite|(?:^|[-/])(?:embed(?:ding)?|rerank|whisper|tts|image)(?:[-./]|$)',
        ).hasMatch(model)) {
      return const [];
    }
    if (provider == 'hoxi-auto') {
      return _options.map((item) => item.value).toList();
    }
    if (provider == 'antigravity' || executorId == 'antigravity') {
      return model.contains('oss-') ? const ['medium'] : _standard;
    }
    if (model.contains('claude') ||
        provider.contains('anthropic') ||
        executorId == 'claude-code') {
      return _options.map((item) => item.value).toList();
    }
    if (model.contains('gpt') ||
        model.contains('codex') ||
        RegExp(r'^o\d+(?:-|$)').hasMatch(model) ||
        provider.contains('openai') ||
        provider.contains('codex')) {
      if (model.contains('oss-')) return const ['medium'];
      final major = int.tryParse(
        RegExp(r'gpt-(\d+)(?:[./-]|$)').firstMatch(model)?.group(1) ?? '',
      );
      if (major != null && major >= 5 && model.endsWith('-pro')) {
        return const ['high'];
      }
      if (major != null && major >= 6) {
        return _options.map((item) => item.value).toList();
      }
      return const ['low', 'medium', 'high', 'xhigh'];
    }
    if (model.contains('gemini') || provider.contains('google')) {
      return _withMax;
    }
    if (executorOptions != null && executorOptions.isNotEmpty) {
      return executorOptions.map((item) => item.value).toList();
    }
    return _standard;
  }

  static String clamp(String requested, List<CodeExecutorOption> supported) {
    final index = _options.indexWhere(
      (option) => option.value == requested.trim().toLowerCase(),
    );
    if (index < 0 || supported.isEmpty) return '';
    var best = '';
    var distance = _options.length;
    for (var i = 0; i < _options.length; i++) {
      final value = _options[i].value;
      if (!supported.any((option) => option.value == value)) continue;
      final nextDistance = (i - index).abs();
      if (nextDistance <= distance) {
        best = value;
        distance = nextDistance;
      }
    }
    return best;
  }
}
