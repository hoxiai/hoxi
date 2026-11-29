# AI 编码红线（Guardrails）

本文汇总 AI 在本仓库**真实犯过**的边界错误（来源：2026-10-21 提交审查及后续回归），把每类错误固化为可执行规则与提交前自检清单。细则已按子系统下沉到对应的子目录 `AGENTS.md`（Hoxi 在读/改对应目录文件时自动按需注入），本文保持精简作为全局索引与复核清单；规则与 [`AGENTS.md`](../AGENTS.md) 冲突时以更严格者为准。

> 核心原则：**静态检查和测试全绿 ≠ 安全 / 无边界缺陷**。新增能力时必须为“攻击者 / 异常输入 / 失败回滚 / 并发清理”写测试，而不只为正常路径写测试。

## 按目录自动加载的子系统红线

- 审批策略与命令解析 → [`internal/runner/shellpolicy/AGENTS.md`](../internal/runner/shellpolicy/AGENTS.md)（完整细则见 [`docs/shellpolicy-spec.md`](shellpolicy-spec.md)）
- JS 策略镜像与插件同步 → [`web/src/policy/AGENTS.md`](../web/src/policy/AGENTS.md)
- 多运行时 Hook、进程控制与会话内存态 → [`internal/runner/AGENTS.md`](../internal/runner/AGENTS.md)
- GoPanel 隧道白名单与网关外发 → [`internal/gateway/AGENTS.md`](../internal/gateway/AGENTS.md)
- 工作区/工作树身份迁移与原子落盘 → [`internal/worktree/AGENTS.md`](../internal/worktree/AGENTS.md)
- 前端分层、SolidJS 响应式与异步卫生 → [`web/src/AGENTS.md`](../web/src/AGENTS.md)

---

## 1. 审批门控（PreToolUse Hook / `internal/runner/shellpolicy/`）

**事故**：`normalizeCommandForPolicy` 先剥离 `cd <tok>`（按空白切分、不识别引号），再用 `" && "` 拼回字符串重新解析，导致 `cd .' ls' ; r\m -rf .` 被判为 `allow`。

核心红线（完整模式矩阵、AST/Shell 展开、不透明命令、按需沙箱与补丁 IO 细则见 [`docs/shellpolicy-spec.md`](shellpolicy-spec.md)）：
- **只解析一次，失败即 ask（fail-closed）**：严禁把解析结果重拼回 Shell 字符串再解析；无法确定语义的输入（词内反斜杠/拼词引号、`$'…'`、反引号、`$(`、未闭合引号）一律不得走安全白名单。
- **白名单按 token 锚定**（禁 `\b`）；显式拦截安全命令的危险参数（`find -exec/-delete`、`fd -x/-X`、`rg --pre`、`git diff|log|show --output`、`go env -w`、`go * -exec/-toolexec/-vettool/-o`）。
- **未知工具一律 ask**：禁按工具名前缀放行；所有会执行 Shell 命令的运行时工具（`Bash`/`Monitor`/`run_shell_command`/`run_command`）必须走 `gateCommand`；网络类工具按外发策略判定。
- **硬底线永不放宽**：读密钥/凭据（`.env*`、凭据文件、`$KUBECONFIG`/`$*_KEY`/`$*_TOKEN` 与凭据外发）、受保护路径（`.git`、`.opencode`、`.claude`、`.hoxi`、`.agents`、`.envrc`、`.vscode/settings.json`、`hoxi.json`）、`sudo`/`su`/`doas`、`git push --force`/删远端分支、发布命令、非本会话 `kill`/`pkill`/`killall`、磁盘系统命令、管道/动态执行、`unsandboxed` 与 `doom_loop`。
- **超时只拒绝、硬拒绝不放宽、OpenCode 隔离**：审批超时永远 `reject`；无人值守硬拒绝类优先于任何模式与会话授权；OpenCode 保持 `"*": "ask"` 且永不向 OpenCode 发送 `always`；待处理清单 `/api/hoxi/permission/deferred` 不入隧道。
- **Go / JS 双端对齐 + 共享回归用例**：规则改动须同步修改 `internal/runner/shellpolicy/` 与 `web/src/policy/`、重编 `internal/opencode/browser_plugin.mjs`，并把允许与绕过拒绝用例写入 `internal/runner/shellpolicy/testdata/*.cases.json`。

自检：对每条新增的 `allow` 路径，尝试用引号、反斜杠、`;`/`&&`/`|`、`$(...)` 与软链构造绕过并写成拒绝用例。

## 2. GoPanel 隧道白名单

**事故**：白名单按前缀放行 `/api/hoxi/worktree`、`/api/hoxi/file`，导致手机端可经 `verify-run` 执行任意 `sh -c`、经 `file/open` 启动程序、经 `file/content` 读取凭据。

规则（详见 [`internal/gateway/AGENTS.md`](../internal/gateway/AGENTS.md)）：
- 只用显式 **「方法 + 路由」** 清单，禁前缀匹配（`tools/contractcheck` 阻断 `tunnelRoutePrefixes`）；新增路由默认不可经隧道访问。
- 永不入隧道：命令执行/写执行配置（`verify-run`/`verify-config`/Hook 安装）、`open`/启动程序、工作区外文件读写/列目录、账号/提供商/凭据/更新器/浏览器、回环中转 `relay`、`/api/hoxi/pty`、`/api/hoxi/permission/deferred`、OpenCode 原始透传。
- 经隧道的文件读取限于已注册工作区与会话 worktree；桌面读/开敏感凭据路径须每次弹原生确认（永不记忆），远程永远直接 403。
- 开放新隧道路由须同步更新 [`docs/gopanel-hoxi-remote-tunnel.md`](gopanel-hoxi-remote-tunnel.md)，并在 `TestTunnelRouteAllowlist` 补**允许用例 + 相邻路由拒绝用例**。

## 3. 状态与身份迁移（工作区 / 项目 / 会话）

**事故**：`changedFolderPaths` 按下标对比新旧文件夹，而 `validateWorkspaceFolders` 静默丢弃不存在路径并重排主文件夹，导致删除中间项并改名后把会话误迁到无关兄弟仓库。

规则（详见 [`internal/worktree/AGENTS.md`](../internal/worktree/AGENTS.md)）：
- **禁止启发式推断破坏性操作**（按下标或 `os.Stat` 猜移动）；仅执行客户端显式意图（`folderID -> newPath`）。
- **校验函数不得静默丢弃输入**再交给按位置对比的逻辑；要丢就返回错误或显式标记。
- 迁移前确认目标不归属其他工作区/文件夹，运行中会话拒绝迁移或先持锁；外部 `git` 副作用失败必须回滚内存绑定；被引用实体 ID 删除/重建时可恢复。
- 必须覆盖四类测试：**删除中间项 / 删除主项 / 重排 / 显式替换**。

## 4. 持久化

**事故**：`workspaces.json` 用 `_ = os.WriteFile(...)` 直写吞错，解析失败时用新种子覆盖损坏文件。

规则：
- `~/.hoxi/`、`.hoxi/` 下所有状态文件：加锁取快照 → 锁外写同目录临时文件 → `fsync` → `os.Rename`，禁止 `_ = os.WriteFile(...)` 吞错，禁止持全局锁做磁盘 I/O，用单调序号丢弃过期写入。
- 解析失败时**先备份损坏文件**，不得用空/默认数据直接覆盖。

## 5. 进程控制

**事故**：单命令“停止”在找不到 runner 进程时扫描共享 `opencode serve` 子进程，匹配不到竟回退为杀掉全部候选。

规则（详见 [`internal/runner/AGENTS.md`](../internal/runner/AGENTS.md)）：
- 杀进程严格限定在**本会话自己的进程树**，找不到即返回未找到；**禁止“匹配不到就扩大范围”的回退**，绝不波及共享守护进程、PTY 与 MCP。
- 审批侧结束本会话进程放行（`owned_process.go`）只认运行时记录的进程组，`pkill` 任一目标不属本会话或含动态参数即询问。
- 并发安装/启动走同一锁或 `singleflight`；下载在每个源循环内做 SHA256 校验，校验失败绝不落到未校验安装。

## 6. 网络外发

**事故**：commit message、会话标题等后台 LLM 调用在未配置模型时静默回退到用户未选择的提供商，把 Diff 和首条提示词发出。

规则：
- 后台 LLM 调用只能使用用户为该角色**明确配置**的模型；没有就走本地启发式或跳过，禁止自动回退到未选提供商。
- 新增辅助外发须在 UI 说明目的地与内容范围；APNs 推送载荷只含数量与标识，绝不含提示词、代码、路径或会话内容。

## 7. 前端分层与异步

**事故**：组件直接调 `window.runtime.EventsOn/EventsOff`、自管轮询与世代号、复制改歪 store 排序、`<For>` 重建节点冲掉展开态、跨项目深链永不过期。

规则（详见 [`web/src/AGENTS.md`](../web/src/AGENTS.md)）：
- 严格遵循 `components/ -> store/ -> (services/ | policy/)`；平台 API、HTTP、SSE 仅限 `services/`，组件订阅须使用 unsubscribe；严禁在 `components/` 复制改写 `store/` 领域聚合逻辑。
- 列表行/卡片局部状态按稳定 ID 有界存储在 Store 或模块级集合，禁挂组件局部 Signal 或无界累积；避开深层 Proxy 时用写入口递增的 Revision Signal。
- 挂起动作（pending deep link）必须有过期条件；异步写 Store（含弹窗）校验当前目录/世代号；派生全局状态（`activeProjectID`）保持单一写入口。

## 8. 会话级内存状态、轮询幂等与跨层契约卫生

**事故**：`lastDispatchBySession` 漏清理导致迟到错误重发上轮大图；轮询路径无幂等保护派生重复 `/reject`；`runner.Service` 多个 `sync.Map` 漏清理且重启丢失子会话映射；覆写子会话 `sessionID` 导致残留卡片无法清理。

规则：
- 按 `sessionID` / `messageID` 索引的 Go `sync.Map` 与前端 Store Map，必须在**轮次 `idle` 与会话删除**时成对清理，禁新增“只写不删”旁路 Map。
- 影响会话归属或父子层级的关系必须持久化到 `SessionRecord` 并在启动恢复；归一化父会话 ID 时在 `metadata` 保留 `subagentSessionID`。
- `GET /permission`、`GET /question` 等轮询路径触发的后台清理必须通过单次 claim/settled 状态机防重。
- 跨层错误与冷却解析（`runner/turn_retry.go`、`provider/quota_reset.go`、`web/src/store/auto-failover.ts`）保持语义一致。

## 9. 测试纪律

- 新增 Go 代码必须通过 `go test -race`；测试不得在 `t.Cleanup` 修改仍被后台 goroutine 读取的全局变量。
- 复现 bug 的测试直接转为正式回归测试，严禁遗留 `zz_scratch_*`（`tools/contractcheck` 阻断）。
- 安全与边界改动必须包含**拒绝路径 / 异常路径**测试，而不只是正常路径。

---

## 提交前自检清单

- [ ] 新增的每个 allow / 放行 / 白名单项，是否有对应的绕过尝试与拒绝用例？
- [ ] 是否有任何“推断”或“匹配不到扩大范围”的逻辑执行了破坏性操作？
- [ ] 新路由是否会被隧道前缀自动暴露？是否更新了契约文档与允许/相邻拒绝测试？
- [ ] 状态文件写入是否原子、错误是否处理、解析失败是否先备份？
- [ ] Go / JS 审批策略是否同步、`*.cases.json` 是否更新、`browser_plugin.mjs` 是否重编？
- [ ] 后台外发的目的地是否是用户明确选择的？
- [ ] 前端是否遵守单向分层、稳定 ID 有界状态、防过期响应与 `onCleanup`？
- [ ] 新增的按 `sessionID` / `messageID` 索引的内存 Map/Set，是否在轮次 `idle` 和会话删除时成对清理？轮询触发的后台清理是否幂等？
- [ ] `go run ./tools/contractcheck`、`go test -race ./...`、`npm --prefix web run lint && npm --prefix web test && npm --prefix web run build` 是否全绿？
