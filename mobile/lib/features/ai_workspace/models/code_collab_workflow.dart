/// 小屏友好的 PM → 编码 → QA 协同工作流指令构建器。
///
/// 纯模型层实现（无上层依赖、无商业私有词条），同时兼容完整版 `Hoxi` 与开源版 `Hoxi Remote`：
/// 1. **PM 拆单（只读规格 + 可选 `hoxi-convoy` 依赖编队）**：先不改代码，输出验收清单（DoD）与
///    一键可启动的 `impl -> qa-verify` 编队 JSON 块（由 `AiInlineConvoyPlanCard` 渲染执行按钮）。
/// 2. **QA 门禁验收**：以独立 QA 视角执行测试/门禁、核查边界条件与回归风险，不擅自偷改业务逻辑。
/// 3. **PM + QA 交付联审**：合并前对照会话目标与当前 Git Diff 做完整性与安全性终审。
enum CodeCollabWorkflowKind {
  pmSpec,
  qaVerify,
  releaseReview,
}

class CodeCollabWorkflow {
  const CodeCollabWorkflow._();

  /// 构建「PM 需求拆单 + 可选 Convoy 编码/QA 编队」提示词。
  static String buildPmSpecPrompt(
    String rawRequirement, {
    required bool isZh,
    bool includeConvoyPlan = true,
  }) {
    final cleanGoal = rawRequirement.trim();
    if (isZh) {
      final buffer = StringBuffer()
        ..writeln('请先以 **PM（产品与架构拆单）** 角色进行只读分析，**本轮暂不直接修改业务源码**：')
        ..writeln()
        ..writeln('### 需求目标')
        ..writeln(cleanGoal.isNotEmpty ? cleanGoal : '请结合当前项目上下文梳理下一项待推进需求。')
        ..writeln()
        ..writeln('### 请输出以下内容')
        ..writeln('1. **改动范围与边界**：定位涉及的核心模块与文件，明确哪些做、哪些不做（避免过度设计）。')
        ..writeln('2. **验收标准（DoD）**：列出 3～5 条可客观核验的完成标准与关键异常/边界场景。');
      if (includeConvoyPlan) {
        buffer
          ..writeln(
            '3. **可执行编队方案**：在回复末尾输出一个语言标记为 `hoxi-convoy` 的围栏代码块（不含注释），拆分为编码实现与 QA 门禁验收两个有依赖关系的子任务（`qa-verify` 依赖 `impl`），方便我在手机端确认后一键启动执行。JSON 结构如下：',
          )
          ..writeln()
          ..writeln('```json')
          ..writeln('{')
          ..writeln('  "title": "简明需求标题",')
          ..writeln('  "concurrency": 2,')
          ..writeln('  "tasks": [')
          ..writeln(
            '    {"id": "impl", "prompt": "按既定验收标准完成最小增量实现并补充对应单测"},',
          )
          ..writeln(
            '    {"id": "qa-verify", "dependsOn": ["impl"], "prompt": "以 QA 角色运行项目门禁与相关测试，核查边界条件并输出通过/阻塞结论"}',
          )
          ..writeln('  ]')
          ..writeln('}')
          ..writeln('```');
      } else {
        buffer.writeln('3. **实施确认**：请等待我在手机端确认上述验收标准后，再进入编码阶段。');
      }
      return buffer.toString().trimRight();
    }

    final buffer = StringBuffer()
      ..writeln(
        'Act as **PM (Product & Spec Planner)** in **read-only mode** for this turn — **do NOT modify source files yet**:',
      )
      ..writeln()
      ..writeln('### Goal')
      ..writeln(
        cleanGoal.isNotEmpty
            ? cleanGoal
            : 'Identify and scope the next actionable requirement from the current workspace context.',
      )
      ..writeln()
      ..writeln('### Deliverables')
      ..writeln(
        '1. **Scope & Non-Goals**: Identify affected modules/files and state explicit boundaries.',
      )
      ..writeln(
        '2. **Acceptance Criteria (DoD)**: Provide 3–5 testable criteria plus key edge/failure cases.',
      );
    if (includeConvoyPlan) {
      buffer
        ..writeln(
          '3. **Executable Convoy Plan**: End your reply with a fenced code block tagged `hoxi-convoy` (valid JSON, no comments) splitting implementation and dependent QA verification (`qa-verify` depends on `impl`) so I can launch it in one tap from mobile:',
        )
        ..writeln()
        ..writeln('```json')
        ..writeln('{')
        ..writeln('  "title": "Concise task title",')
        ..writeln('  "concurrency": 2,')
        ..writeln('  "tasks": [')
        ..writeln(
          '    {"id": "impl", "prompt": "Implement the scoped changes minimally and add/update unit tests"},',
        )
        ..writeln(
          '    {"id": "qa-verify", "dependsOn": ["impl"], "prompt": "Act as QA: run project tests/lints, verify edge cases, and report pass/blocker findings"}',
        )
        ..writeln('  ]')
        ..writeln('}')
        ..writeln('```');
    } else {
      buffer.writeln(
        '3. **Confirmation Gate**: Wait for my confirmation before editing files.',
      );
    }
    return buffer.toString().trimRight();
  }

  /// 构建「QA 门禁与边界验收」提示词。
  static String buildQaVerifyPrompt({
    String focusHint = '',
    required bool isZh,
  }) {
    final cleanFocus = focusHint.trim();
    if (isZh) {
      return [
        '请以独立 **QA（质量与回归验收）** 角色核验当前工作区改动（只做检查、运行测试门禁与截图/日志取证，**不要擅自改写业务逻辑**）：',
        if (cleanFocus.isNotEmpty) '\n重点关注：$cleanFocus',
        '',
        '1. 检查当前 `git status` / `git diff` 涉及的全部改动文件，核对是否存在未处理异常、越界状态、硬编码或遗留调试代码。',
        '2. 运行项目对应的静态检查与单元/回归测试命令（若涉及前端界面且环境支持预览截图，请一并抓取关键状态截图）。',
        '3. 按 **「通过项 · 阻塞缺陷 · 边界风险与修复建议」** 三段简明汇报验收结论。',
      ].join('\n');
    }
    return [
      'Act as an independent **QA Engineer** to verify the current workspace changes (inspect diffs and run test/lint gates only — **do NOT silently rewrite product logic**):',
      if (cleanFocus.isNotEmpty) '\nFocus area: $cleanFocus',
      '',
      '1. Inspect `git status` / `git diff` for unhandled errors, state races, hardcoded values, or leftover debug code.',
      '2. Run the relevant static analysis and unit/regression test suites (and capture preview screenshots if UI routes changed and browser preview is available).',
      '3. Report a concise verdict structured into **Passed Checks**, **Blocking Defects**, and **Edge-Case Risks**.',
    ].join('\n');
  }

  /// 构建「PM + QA 合并前交付联审」提示词。
  static String buildReleaseReviewPrompt({
    String focusHint = '',
    required bool isZh,
  }) {
    final cleanFocus = focusHint.trim();
    if (isZh) {
      return [
        '请对当前会话改动执行合并前的 **PM + QA 交付联审**（只读审查，不直接改代码）：',
        if (cleanFocus.isNotEmpty) '\n补充核对项：$cleanFocus',
        '',
        '1. **PM 需求对齐度**：逐项核对会话中的目标需求是否已完整闭环，有无偏题、漏项或多余的镀金改动。',
        '2. **QA 上线安全性**：核对测试覆盖、错误兜底、向后兼容性与行数/分层规范是否达标。',
        '3. **终审结论**：明确给出 **「可合并交付」** 或 **「合并前必改清单」**（精炼要点，便于手机端快速决策）。',
      ].join('\n');
    }
    return [
      'Perform a joint **PM + QA Pre-Delivery Review** on the current session changes (read-only audit, do not edit files):',
      if (cleanFocus.isNotEmpty) '\nAdditional check: $cleanFocus',
      '',
      '1. **PM Requirement Fit**: Verify every requested capability in this session is satisfied without missing pieces or scope creep.',
      '2. **QA Release Safety**: Verify test coverage, failure handling, backward compatibility, and architecture gates.',
      '3. **Final Verdict**: State **Ready to Merge** or list **Must-Fix Blockers** concisely for mobile decision-making.',
    ].join('\n');
  }
}
