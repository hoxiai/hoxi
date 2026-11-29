# internal/runner/shellpolicy/AGENTS.md

修改审批策略、命令解析或路径风险判定前，遵守以下硬红线；完整模式矩阵与历史绕过细则见 [`docs/shellpolicy-spec.md`](../../../docs/shellpolicy-spec.md)。

## 核心不变式

1. **只解析一次，失败即 ask（fail-closed）**
   - 严禁把解析结果重新拼回 Shell 字符串再二次解析；拆好的命令段逐段判定。
   - 无法确定语义的输入（词内反斜杠/拼词引号、`$'…'`、反引号、`$(`、未闭合引号、未知重定向/变量作命令名）一律不得走安全白名单。
   - 白名单按完整 token 锚定，严禁使用 `\b` 边界；显式拦截安全命令的危险参数（`find -exec/-delete`、`fd -x/-X`、`rg --pre`、`git diff|log|show --output`、`go env -w`、`go * -exec/-toolexec/-vettool/-o`）。
2. **数据参数遮蔽与不透明展开只用于判定**
   - `maskCommandDataArguments`、`stripBenignHeredocs`、常量代入与有界循环展开只替换可证明无副作用的字面量；展开/代入后的文本必须重新跑完整危险判定与密钥判定，重定向目标永不算数据。
3. **任何模式（含 `trusted`）不可放宽的硬底线**
   - 读密钥/凭据（`.env*`、凭据文件、`$KUBECONFIG`/`$*_KEY`/`$*_TOKEN` 及凭据外发）、受保护路径（`.git`、`.opencode`、`.claude`、`.hoxi`、`.agents`、`.envrc`、`.vscode/settings.json`、`hoxi.json`）、`sudo`/`su`/`doas`、`git push --force`/删远端分支、发布命令、非本会话 `kill`/`pkill`/`killall`、磁盘系统命令、管道/动态执行、`unsandboxed` 与 `doom_loop`。
   - 审批超时永远拒绝；无人值守（`unattended`）硬拒绝类（密钥、任何 `git push`、发布、提权、凭据外发、动态代码）优先于任何模式或会话授权。
4. **Go 与 JS 策略 100% 对齐 + 共享回归用例**
   - 任何规则改动必须同步修改 `web/src/policy/` 对应模块，并按 `AGENTS.md` 一节的 `esbuild` 命令重编 `internal/opencode/browser_plugin.mjs`（`tools/contractcheck` 字节级校验）。
   - 每条新增放行路径或绕过修复，必须同时写**允许用例 + 绕过/越界拒绝用例**（引号、反斜杠、`;`/`&&`/`|`、`$(...)`、软链等）到共享 fixture：`testdata/permission-policy.cases.json`、`testdata/permission-request.cases.json`、`testdata/opaque-command.cases.json`、`testdata/unattended.cases.json`。
