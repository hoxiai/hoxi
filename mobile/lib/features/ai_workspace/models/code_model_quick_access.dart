import 'ai_dev_session.dart';
import 'code_model_catalog.dart';
import 'code_model_recents.dart';

/// 移动端 AI 工作台模型选择器的「默认与最近使用」置顶分区与搜索排序助手。
class CodeModelQuickAccess {
  const CodeModelQuickAccess._();

  static const int compactModelThreshold = 6;

  static bool shouldAutoExpand({
    required int quickCount,
    required int totalCount,
  }) => quickCount == 0 || totalCount <= compactModelThreshold;

  static bool isExplicitDefaultModel(
    CodeSelectableModel item,
    List<CodeExecutor> executors,
  ) {
    for (final exec in executors) {
      if (exec.id == item.executorId &&
          exec.defaultModel.trim().isNotEmpty &&
          exec.defaultModel.trim() == item.value) {
        return true;
      }
    }
    return false;
  }

  static CodeSelectableModel? resolveExplicitDefaultModel({
    required List<CodeSelectableModel> catalog,
    required List<CodeExecutor> executors,
    CodeExecutor? preferredExecutor,
  }) {
    final ordered = <CodeExecutor>[
      ?preferredExecutor,
      for (final exec in executors)
        if (exec.id != preferredExecutor?.id &&
            CodeModelCatalog.isCoreEngine(exec.id))
          exec,
      for (final exec in executors)
        if (exec.id != preferredExecutor?.id &&
            !CodeModelCatalog.isCoreEngine(exec.id))
          exec,
    ];
    for (final exec in ordered) {
      final target = exec.defaultModel.trim();
      if (target.isEmpty) continue;
      for (final item in catalog) {
        if (item.executorId == exec.id && item.value == target) {
          return item;
        }
      }
    }
    return null;
  }

  static List<CodeSelectableModel> resolveRecentModels(
    List<CodeSelectableModel> allModels, {
    List<CodeRecentModelEntry>? entries,
    int limit = CodeModelRecents.maxRecentModels,
  }) {
    final source = entries ?? CodeModelRecents.recentModels;
    if (source.isEmpty || allModels.isEmpty) return const [];
    final out = <CodeSelectableModel>[];
    final seen = <String>{};
    for (final entry in source) {
      if (out.length >= limit) break;
      final model = entry.model.trim();
      final exec = entry.executorId.trim();
      if (model.isEmpty) continue;
      CodeSelectableModel? match;
      if (exec.isNotEmpty) {
        for (final item in allModels) {
          if (item.executorId == exec && item.value == model) {
            match = item;
            break;
          }
        }
      }
      match ??= allModels.where((item) => item.value == model).firstOrNull;
      if (match == null) continue;
      final key = '${match.executorId}::${match.value}';
      if (seen.add(key)) {
        out.add(match);
      }
    }
    return out;
  }

  static ({
    List<CodeSelectableModel> quick,
    List<CodeSelectableModel> rest,
  }) partition({
    required List<CodeSelectableModel> allModels,
    required List<CodeExecutor> executors,
    CodeExecutor? selectedExecutor,
    String currentModel = '',
    String executorIdHint = '',
    List<CodeRecentModelEntry>? recentEntries,
    int maxQuick = 5,
  }) {
    final quick = <CodeSelectableModel>[];
    final seen = <String>{};
    void push(CodeSelectableModel? item) {
      if (item == null || quick.length >= maxQuick) return;
      final key = '${item.executorId}::${item.value}';
      if (seen.add(key)) quick.add(item);
    }

    push(
      resolveExplicitDefaultModel(
        catalog: allModels,
        executors: executors,
        preferredExecutor: selectedExecutor,
      ),
    );
    final trimmedCurrent = currentModel.trim();
    if (trimmedCurrent.isNotEmpty) {
      final activeExecId = selectedExecutor?.id ?? executorIdHint.trim();
      CodeSelectableModel? currentMatch;
      if (activeExecId.isNotEmpty) {
        for (final item in allModels) {
          if (item.executorId == activeExecId && item.value == trimmedCurrent) {
            currentMatch = item;
            break;
          }
        }
      }
      currentMatch ??= allModels
          .where((item) => item.value == trimmedCurrent)
          .firstOrNull;
      push(currentMatch);
    }
    for (final recent in resolveRecentModels(allModels, entries: recentEntries)) {
      push(recent);
    }

    final rest = [
      for (final item in allModels)
        if (!seen.contains('${item.executorId}::${item.value}')) item,
    ];
    return (quick: quick, rest: rest);
  }

  /// 搜索结果按匹配度稳定重排：把命中的默认、当前、最近使用模型自然排在最前。
  static List<CodeSelectableModel> prioritizeMatches({
    required List<CodeSelectableModel> matches,
    required List<CodeExecutor> executors,
    CodeExecutor? selectedExecutor,
    String currentModel = '',
    String executorIdHint = '',
    List<CodeRecentModelEntry>? recentEntries,
  }) {
    if (matches.length <= 1) return matches;
    final partitioned = partition(
      allModels: matches,
      executors: executors,
      selectedExecutor: selectedExecutor,
      currentModel: currentModel,
      executorIdHint: executorIdHint,
      recentEntries: recentEntries,
      maxQuick: matches.length,
    );
    return [...partitioned.quick, ...partitioned.rest];
  }
}
