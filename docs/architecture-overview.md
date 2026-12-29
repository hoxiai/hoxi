# Hoxi 架构概览（现状、目录与规划）

本文从根目录 `AGENTS.md` 移出，内容为模块现状、目录结构与未实现规划，不常驻 AI 会话上下文。以下情况先读本文：定位模块或目录归属、判断某能力是否已经实现、在注释或 UI 文案中描述现有能力。写代码必须遵守的约束仍以 `AGENTS.md` 为准；文档与代码冲突时以代码和测试为准并同步修正文档。

## 一、现状

### 1.1 桌面端

- **macOS 渲染内存保护**（`internal/app/webview_memory_darwin.*`、`web/src/store/renderer-memory.ts`）每 5 秒及应用即将失去焦点时尝试读取主窗口 WebContent 的物理内存占用（`ri_phys_footprint`）。进程标识依赖 WebKit 可选的非公开接口 `_webProcessIdentifier`，不可用时仅依靠 macOS 内存压力通知。考虑到后台内存限制可能更低，达到 1.5 GiB 或收到系统内存警告时即释放空闲会话与可重建缓存，暂停会话代码块和文件预览的语法高亮，卸载屏幕外的本地图片，每分钟重试回收。达到 3 GiB 提醒保存草稿并每 15 秒重试回收，回落到 2 GiB 及以下解除提醒，回落到 1 GiB 及以下且系统压力解除后退出减负模式。减负期间页面不可见时，暂停渲染可重建的消息行，保留有行内输入或媒体正在播放的时间线。页面重新可见后按最新会话内容恢复消息和阅读位置。保护逻辑不会终止任务或主动重载窗口，也不能保证内存硬上限。WebContent 被系统终止后的恢复仍由 `webview_recovery.go` 处理。

- **项目原生配置**（底座 `internal/hoxiconfig`）：执行目录的 `hoxi.json` 只读加载 Skills 路径、MCP 与权限约束，JSONC/类型/路径校验失败明确报错；本机 Provider/Model 仍走 `.hoxi/models.json`。项目 allow 不绕过统一审批，本地 MCP 启动额外询问；有效配置不回写全局，详见 [`hoxi-config.md`](hoxi-config.md)

- **宿主与状态栏**（`internal/app` + `internal/statusbar`）：Wails v2（`WKWebView` / `WebView2`），按主屏可用工作区自适应初始窗口尺寸并记忆用户手动调整后的尺寸（`~/.hoxi/window-state.json`），单实例锁、关窗隐藏驻留；WebView 经 AssetServer 进程内交网关，回环监听桥接端口（release `127.0.0.1:5410`、dev `127.0.0.1:5420`，占用回落随机端口）供 WS 与 CLI 使用。原生托盘显示 `Running` / `Attention`，待审批新增时回调一次（不含命令文本）
- **原生桌面悬浮窗引擎**（`internal/overlay` + `internal/gateway/desktop_overlay.go` + `internal/app/overlay.go`）：跨平台原生透明置顶 WebView 浮窗底座（macOS `NSPanel` + 非持久透明 `WKWebView` + 穿透解锁徽章、Windows Win32 分层置顶窗口 + `WebView2`、Linux/无头自动降级），支持无边框原生拖动、防录屏隐身（`NSWindowSharingNone` / `WDA_EXCLUDEFROMCAPTURE`）、点击穿透锁定与离屏自愈位置记忆（`~/.hoxi/overlay-state.json`），仅限桌面本机使用（远程一律 403），详见 [`desktop-overlay.md`](desktop-overlay.md)
- **默认原生 Agent 与 OpenCode 兼容**（独立模块 `github.com/hoxiai/hoxi-agent` + `internal/gateway/native_agent.go` + `internal/runner`）：默认使用进程内 Go Agent（已抽离为独立可复用库 `github.com/hoxiai/hoxi-agent` 供 Hoxi 与 GoPanel 共用），不在启动时运行 `opencode serve`；OpenCode 可作为按需 CLI 运行时使用，旧会话经迁移导入 Runner 存储。原生引擎提供 Anthropic、OpenAI Chat/Responses、Gemini 协议，内置文件/命令/代码索引工具及 Hoxi 宿主能力、Skills、MCP。旧守护进程监管与回收代码仍保留在 `internal/opencode` / `internal/reclaim`
- **原生能力保真边界**：子 Agent 默认继承主会话模型，显式角色/调用配置可覆盖模型。可写子任务继承父任务的推理强度，只读子任务将 `xhigh` / `max` 限为 `high`；经济模型仅在显式选择时使用。子任务继承父任务取消和截止时间，仍受步数、单次工具与网络超时限制。常规 75% 水位裁剪在 12 消息量化块内折叠已被后续编辑或覆盖重读取代的旧 `read` 快照、收紧通过态命令日志并保留中间诊断行与子目录规则块，不跨量化块改写早期前缀；手动摘要按所选模型预算分段并逐层合并。自动溢出压缩优先复用主模型热缓存，回退时先折叠已被覆盖的读文件结果、大段成功写入参数及通过的验证日志，保留失败诊断和当前任务，再使用已配置的摘要模型、轻量模型或同提供商经济模型，失败可重试当前主模型；摘要模型回报的用量计入会话累计并单列，媒体只在摘要中保留描述。原生轮次在交接或中断恢复时以独立用户内容块携带会话摘要，普通续聊重放已有历史，用户编辑的会话笔记位于用户上下文开头，项目指引继续进入系统提示。MCP 工具目录支持按服务器游标续页，MCP 原始结果保留于工具元数据，结构化结果与嵌入文本进入上下文，图片/PDF/音频进入媒体链路，资源链接不自动读取；Anthropic/OpenAI 适配器对当前不支持的媒体（如音频）明确提示，Gemini 按 inlineData 发送。Go 同名方法图优先使用当前索引包的类型信息，未能解析的调用会标记为候选；在具备系统级 OS 沙箱的环境（macOS Seatbelt / Linux `bwrap`）下，网关默认启用按会话隔离、只读工作区、禁网、凭据脱敏且支持可取消 IPC 写的常驻多语言 LSP（`internal/lsp` + `sandbox.LSPProfile`），为 `hoxi_code_index` 提供 `definition`/`hover`/`implementations`/`diagnostics`/`workspace/symbol` 及跨包引用与搜索增强，并为编辑后语言诊断优先走 LSP、超时或无系统沙箱（如 Windows）时无缝回退至 CLI 检查；第三方 OpenCode 插件兼容及真实任务能力等效仍需独立验收
- **原生编码工具**：Build 默认按需加载浏览器、电脑控制和媒体参数。工具参数计入历史裁剪预算。补丁按定位行、文件末尾或统一 diff 坐标匹配，多文件写盘途中失败会报告已写文件；搜索支持按匹配行续页；TS/TSX 索引可按类名定位跨行方法。前台命令长输出在当前轮次保留最近 4 份、每份前 4 MiB，可用 `bash action=output` 按字节偏移回读
- **多运行时与统一审批**（`internal/runner` + 子包 `turnstream`、`shellpolicy`、`procgroup`）：统一驱动 OpenCode、Codex、Claude Code、Antigravity（`agy`）、Gemini CLI（`gemini`）、Qoder、CodeBuddy 为统一事件流（`turnstream`）；原生 CLI 遇瞬态错误由 `turn_retry.go` 退避重试，OpenCode 推理截断或过渡动作断流由 `opencode_turn_recovery.go` 自动续跑。PreToolUse / BeforeTool Hook 接入 `shellpolicy/decision.go`（`~/.hoxi/approval-policy.json`），支持桌面专属 `trusted` 完全信任与 `unattended` 无人值守模式（隔离 worktree + Seatbelt 沙箱）
- **前端工作区**（`web/`）：Vite + SolidJS + Tailwind 三栏布局；SSE 经 `requestAnimationFrame` 批处理；聊天跟随尾部时限制自动挂载窗口，阅读历史期间保留锚点，回到底部后回收旧 DOM；长流式 Markdown 按长度限制解析发布频率，聊天代码高亮由共享、有界且可回收的 Worker 执行，等待高亮时继续显示完整文本；时间线与上下文贡献值按 turn/part 缓存响应式计算；会话搜索在输入关键词后按 200 turn 分页扫描，冷页不直接挂入响应式正文，选择匹配项时才加载导航所需历史；正则匹配与高亮范围计算在独立 Worker 执行，每批超时 1.5 秒并终止，换关键词/会话或关闭时取消旧任务，DOM 高亮优先当前目标并限制节点、字符、范围与收集耗时；本地 Markdown 图片近视口加载，共享缓存按 16 MiB 字符串预算淘汰，浏览器预览帧用可回收 Blob URL；支持多图自动画廊与 A/B 滑块对比、工具 `hoxi.ui/v1` 结构化富卡片/KPI 指标条与 `hoxi-context v1` 反向勾选回流（详见 [`chat-rich-views.md`](chat-rich-views.md)）；侧边栏将非归档子会话归组在根父会话下，主视图含嵌套时间线、`ThoughtBox`、`ToolCard`、`@pierre/diffs`、`@xterm/xterm`、内置浏览器检视器（`internal/browser`）及 Chrome Link 扩展（`extensions/chrome`，详见 [`BROWSER.md`](../BROWSER.md)）
- **会话存储与实时更新**（`internal/runner/sessionstore` + `memstore` + `taskledger`）：编辑路径及子会话链接按工具 part 增量维护，文本 delta 不使文件清单缓存失效；历史冷分页按 `turns.index.json` 偏移读取目标消息的 upsert 记录，索引同时缓存编辑路径与子会话摘要，后续 Diff 查询不挂载完整正文；旧日志首次访问按需建索引，索引损坏先备份重建。标题/归档、项目归属及部分运行时标量元数据更新经类型受限的 `UpdateMetadata`，不加载或复制正文、不失效编辑摘要，保留冷撤销历史及排队中的流式写入；正文/工作树/运行时迁移继续走完整更新路径。宿主生命周期启用异步持久化后，流式快照先更新内存与广播，约 25ms 合并落盘（最多 4 个后台写入任务，256 个待写键触发同步回压）；`idle`/`error` 与退出保留 flush + fsync 屏障，流式日志压缩及索引维护在后台执行
- **原生电脑控制**（`internal/computer` + `internal/gateway/computer_hud.go`）：macOS 与 Windows 单窗口读取与三档执行引擎（`hoxi_computer`：无障碍语义后台优先 → macOS 进程定向后台事件 → 用户活跃避让与物理鼠标接管中止式前台兜底），活跃授权期间自动挂载跨应用原生防录屏悬浮控制条（`computer.hud`）、前台操作点击穿透落点脉冲环（`computer.beacon`）与按需物理双击 `Esc` 全局急停；macOS 单窗口截图维护 12 秒空闲自动释放的本地热 `SCStream` 缓存（暂停/撤销/停止即时释放、输入后等待新帧），条件 `wait` 采用自适应轮询（前 2 秒 150ms、之后 350ms），输入回执附带界面变化判定 `changed`。按会话与工作树原生弹窗授权单个运行中应用（禁终端、密码管理器、系统设置），非手动/无人值守模式下授权后默认开启连续输入免确认（原生弹窗明示，电脑控制面板可随时切回逐次确认、切换执行模式、暂停或撤销），手动模式与关闭免确认时走本机单次审批并支持卡片一键重开（无人值守模式与远程隧道始终拒绝），只截目标窗口（详见 [`COMPUTER.md`](../COMPUTER.md)）
- **会话、接管与 Skills**：Git Worktree 隔离（`internal/worktree`，`?directory=` 作用域）、历史分页（`session-history.ts` 首屏取最新 200 条）、Steer / Stop、Revert / Fork、`/goal` 目标（`[[goal:complete]]` / `[[goal:blocked]]` 或 `goal_report`）；8 维记忆共享 `internal/opencode/memory_compaction.js`，落盘 `<project>/.hoxi/memory/sessions/<session>.md`。`internal/handoff` 接管外部 CLI 会话；`internal/skills` 管理本地技能与可选市场目录
- **本地文档**：`internal/attachment`、`hoxi doc inspect|read`（`extract` 是读取别名）与 `office-docs` 支持 `.pdf`、`.xlsx`/`.xls`/`.ods`/`.csv`/`.tsv`、`.docx`、`.pptx` 解析与预览。检视器的表格单元格编辑仍使用本地表格读写库。文档生成和批量编辑命令由可选扩展通过 `cli.RegisterDocAction` 按动作注册，不能替换只读命令或继承其审批豁免。以 `hoxi doc help` 列出的本机操作为准；未注册的动作直接报错，不启动会话
- **远程协同通道**（不开放公网端口，复用同一远程路由白名单）：① **GoPanel 反向隧道**（`internal/tunnel` + `gateway/tunnel.go`），含 APNs 计数推送；② **局域网配对直连**（`internal/pairing` + `gateway/lan.go`，监听 `:5417`，仅限局域网，令牌存 `~/.hoxi/pairing.json`）；③ **Cloudflare Tunnel 与反向代理入口**（`internal/cloudflared` + `gateway/ingress.go`，监听 `127.0.0.1:5418`，仅认独立 `relayToken`，凭据存 `~/.hoxi/cloudflared.json`）
- **提供商、中转、自动选模与多模态生成**（`internal/provider` + `gateway/media_routes.go`）：① 回环 OpenAI 兼容中转（`relay.go` + `relay_keys.go`，`hk-*` 哈希存 `~/.hoxi/relay-keys.json`，永不入隧道）；② BYOK 与 MCP OAuth 2.1 PKCE（`mcp_oauth.go`）；③ `hoxi-auto` 自动池与熔断（`auto_router.go` + `breaker.go` + `quota_reset.go`，存 `~/.hoxi/provider-breakers.json`），前端 `auto-models.ts` 会话粘性选模保 KV Cache，`auto-failover.ts` 遇限流/额度/鉴权/模型错误立即换候选，多轮会话遇瞬态网络/5xx 优先同模型重试 1 次保缓存后再切换；④ 本机图片、视频、图片翻译与语音能力（`hoxi_image` / `hoxi_video` / `hoxi_speech`、`/api/hoxi/media/{capabilities,image,image-translate,video,speech,roles}`，默认角色存 `~/.hoxi/media-roles.json`）基于统一模型能力词表与业务槽位规范（[`model-capabilities.md`](model-capabilities.md)）严格按能力过滤，并执行三级自检：先查当前会话模型自身原生输出能力（`session_self`），再查用户在「默认与辅助模型分配」设定的槽位默认模型（`role_default`，含存量 `imageModel` 向 `image_edit` 的能力感知继承）或本机已配置专职模型（`configured_model`），无本机能力时返回 `missingCapability`，引导配置本地模型或改用 SVG，不自动转发至云工具。

- **任务总览、定时与条件触发器、持久化工作流与受限自治租约**（`internal/scheduler` + `internal/workflow` + `internal/runner/autonomy_*.go` + `web/src/store/task-overview.ts` + `web/src/store/schedules.ts`）：已完成、失败或取消的编队子任务和子会话可从桌面任务列表移除（本地显示偏好，不删除会话或代码改动；运行中的行不可移除）。工作区级定时与条件触发任务存本机 `~/.hoxi/schedules.json`（受 `hoxipaths` 与审批策略保护、不入远程隧道），支持 Cron/固定间隔/声明式事件条件触发、绑定固定会话或按次新建会话（默认 `local` 不强制 worktree，可选 `worktree` 与命令沙箱）、可选绑定 Skill 与显式模型配置，并可通过原生 `hoxi_schedule` 工具经桌面一次性审批确认创建（定时会话自身禁止递归修改）及 `hoxi schedule` CLI 管理。持久化工作流运行态与单店串行锁由 `internal/workflow` 原子落盘管理，支持审批挂起/恢复与浏览器人工接管（`browser.handoff`）；桌面显式签发的受限自治租约与全局/单店急停开关存本机 `~/.hoxi/autonomy-leases.json`（仅限携带本机网关令牌的桌面管理面操作，绝不入远程隧道，且永不绕过硬红线）。

- **可选会话上下文**：扩展按 Runner 实例注册 `SessionContextPolicy`，提供接管判断、上下文分段和运行时隔离条件。宿主在目录校验和模式解析后拼接提示，原生续接复用账本已有分段，外部 CLI 按运行时和分段摘要去重。隔离模式及其委派子会话不挂载会话扩展包和动态 MCP；普通分叉按自身模式判断。未注册时宿主不识别扩展专属模式或标签。原生工作流指引通过可选 SDK 方法 `SetWorkflowGuidance` 传递（`hoxi-agent v0.1.19` 已移除内置旧应用标签判断），不能放宽工具审批。
- **会话扩展包与命令沙箱**：扩展自行选择安装版本，通过 `SessionBundleResolver` 给出技能目录、追加到 `PATH` 末尾的工具目录、非敏感环境变量和只读执行根。宿主不按应用 ID 查找版本；Runner 复核会话与实际目录、校验路径并过滤环境变量。空会话 ID 仅供草稿发现技能。原生命令和 CLI 每次启动各取一份快照，环境与沙箱共用；解析失败或 CLI 重试时快照改变则不启动。`sandbox.WithReadOnlyExecRoots` 只收紧写权限，不解除已有的拒读、拒执行或路径限制。按需票据不叠加第二层沙箱，只接受其已保护的执行根。未启用命令沙箱时，目录声明本身不提供系统级写隔离。
- **扩展一次性桌面审批**：进程内扩展调用 `runner.Service.RequestDesktopApproval`，提供动作名、展示范围与 JSON 快照；没有新增 HTTP 发起入口。Runner 分配审批 ID、标记高风险、校验托管会话、实际目录和继承的工具禁令，沿用 SSE、托盘、超时与审计。只接受桌面本机的一次性回答，策略与会话授权均不能代答；无人值守、取消、关停或到期不会放行。审批回执仅确认回答已送达，不代表执行成功。扩展仍须复核资源归属、时效与版本并保证一次性消费。

- **扩展安装进程**：`sandbox.InstallerProfile` 按显式的规范目录和单次临时目录构造限制，不推断应用 ID、安装版本或步骤。扩展须用 `CanApply` 判断系统后端可用性，用 `WrapExec` 包装实际命令。探测可只传临时目录并禁止出网。没有系统后端时，进程内扩展可调用 `Gateway.ConfirmUnconfinedCommand` 逐条请求原生桌面确认；无桌面、拒绝、取消、超时或确认冲突均不放行。此接口不提供 HTTP 路由，不代替会话工具审批，也不允许沙箱启动失败后改为直接执行。

- **配对控制器的应用会话**：`internal/gateway/work_app_summary.go` 保留既有[远程协议](gopanel-hoxi-remote-tunnel.md)的配对检查、请求校验和响应字段。已安装应用的会话统计、专属目录准备、创建去重、绑定与失败回滚由可选 `RemoteAppExtension` 实现。未挂载时返回 501，不影响本机定时任务、会话和多 Agent 编排。

### 1.2 目录结构

- **应用联动**：[`hoxi-app/v1`](hoxi-app-protocol.md) 由 `internal/appbridge` 管理本机 PKCE、授权令牌与一次性审批，`internal/gateway` 暴露回环能力 HTTP 和 Host MCP，桌面负责深链、系统回调和授权界面；不加入远程白名单。

```text
/
├── main.go / cmd/hoxi/main.go        # Wails 桌面入口 / CLI & headless 入口（委托 internal/app）
├── internal/
│   ├── app/, cli/                    # [顶层] DesktopApp 生命周期与 Wails 绑定 / 终端 `hoxi` CLI
│   ├── gateway/                      # [网关层] 进程内反向代理、Basic Auth、WS/SSE 桥接、隧道路由白名单
│   ├── runner/ (+ sessionstore/, memstore/, shellpolicy/, turnstream/, procgroup/, taskledger/) # [业务层/底座层] 多运行时协调、存储、8维记忆、审批策略、事件流翻译、进程组与任务账本（默认 Go Agent 引擎来自独立模块 `github.com/hoxiai/hoxi-agent`）
│   ├── opencode/ (+ ocapi/, ocstate/)# [业务层/底座层] OpenCode 监管与插件覆盖层 + 回环客户端与 SQLite 同步
│   ├── provider/                     # [业务层] 提供商配置、llm.Client 实现、本机中转、官方直连、自动池与熔断
│   ├── worktree/, workspace/         # [业务层] Git worktree 沙箱、Diff、快照 / 多工作区配置
│   ├── browser/, computer/, overlay/, termhost/# [业务层] Chrome 检视器、Chrome Link / 原生窗口读取与前台输入 / 原生桌面透明置顶悬浮窗 / 宿主 PTY
│   ├── handoff/, orchestration/, delegation/, scheduler/, workflow/ # [业务层] 跨 CLI 会话接管与桥接 / 多 Agent DAG Convoy 编排 / 跨工作区任务委托与双向关联 / 本机工作区级定时与条件触发调度 / 持久化工作流状态存储与单店串行锁
│   ├── codeindex/, lsp/, recall/, forge/ # [业务层] 符号分块、调用链启发式与向量/BM25 索引 / 会话隔离与 OS 沙箱约束的常驻 LSP 客户端 / 跨会话 BM25 召回 / GitHub (gh CLI)
│   ├── skills/                       # [业务层] Agent Skills 与技能可用性检查
│   ├── tunnel/, pairing/, cloudflared/, remotehost/ # [业务层] GoPanel 隧道 / 扫码配对与 E2EE / Cloudflare Tunnel / 跨平台 `hoxi host` 无头宿主与挂载
│   ├── dataprofiles/ (+ policy/)     # [业务层/底座层] 凭据隔离的数据源与 SSH 运维句柄 / 纯只读与安全策略底座
│   ├── mcpauth/, mcpguard/               # [业务层] 远端 MCP OAuth 2.1 PKCE 与 Bearer 凭据管理 / MCP 工具定义防篡改（Rug-Pull）基线守卫
│   ├── auth/, attachment/, devpulse/, promptassist/, sandbox/, updater/, telemetry/ # [业务层]
│   └── hoxipaths/, hoxiconfig/, canonical/, llm/, agentcli/, agyhook/, claudeconfig/, diagnostics/, buildinfo/, notify/, osopen/, reclaim/, sqlitecli/, statusbar/, subproc/, textindex/, testutil/execstub/ # [底座层/测试辅助]
├── web/src/{components,store,services,policy,i18n,__tests__}/ # 按域 UI、响应式 Store（workspace.ts 扁平导出）、网络层、审批策略 JS 镜像、双语词条与单测
├── web/scripts/                      # check-i18n.ts, check-lines.ts（800 行与分层门禁）, check-cycles.ts, run-tests.ts
├── extensions/chrome/                # Chrome Link MV3 扩展（worker.js, protocol.js, popup）
├── .hoxi/{skills,memory}/            # Hoxi 项目配置与状态根：.hoxi/skills/ 可随仓库共享，.hoxi/{memory,worktrees,attachments}/ 为 git-ignored
├── tools/contractcheck/              # 架构契约门禁（DAG/800行/传输层/插件同步）
└── docs/, scripts/                   # 架构护栏、隧道、更新与构建指南 / 安装、打包与公开检查脚本
```

---

### 1.3 远程请求与断线故障边界

- 桌面消息发送前持久保存有界请求 ID/会话/原目录，不保存提示词或附件正文；断线后按原 ID 回查，未确认（含可能先于原 POST 的 `not_admitted`）阻止重发，确认后刷新历史。桌面输入框上方针对长期停留在未知状态或本地记录损坏的会话提供重新核查与二次确认的人工解除锁定横幅（解除后绝不自动重发原命令）。业务失败后的新执行仍新 ID，等待后复核取消/轮次。暂未覆盖手机或提交/审批客户端持久恢复
- 已存在账本读取失败、JSON 损坏或版本不支持时保留原文件及私有备份，消息/审批/提交准入及回查拒绝，不以空记录覆盖；恢复有效账本并重启后继续，首次安装文件不存在仍正常初始化

- 消息提交、审批答复与工作树提交携带 `clientRequestId` 时，复用现有持久化请求账本；同 ID 内容变化返回 `409 request_conflict`，中断且无法确认的操作返回 `outcome_unknown`，不得自动生成新 ID 重放
- 执行上述操作前必须成功落盘准入记录；失败返回 `503 request_storage_unavailable` 并拒绝启动对应操作，存储恢复后使用原 ID 重试。完成回执丢失时，重启依据已落盘的准入记录保守报告 `outcome_unknown`，而不是重新执行。此保证不扩展到未携带请求 ID 的调用或其他写接口
- SSE 的初始快照、事件、心跳写失败立即结束连接并释放订阅；统一流同时取消其上游事件泵，不依赖外层请求稍后取消。补帧继续复用 `after_seq` 与 `hoxi.stream.resync`，不因重连重发业务命令

### 1.4 可选客户端与扩展

- **手机控制**：[Hoxi Remote 历史源码](https://github.com/hoxiai/hoxi/tree/v0.7.16/mobile)停止同步；Hoxi 客户端独立发布。桌面端仍负责配对、E2EE、隧道白名单、撤销和最终审批，详见[远程契约](remote-access-e2e-contract.md)。
- **QA 测试协作**：账本服务、执行适配、门户、任务视图和对应文案由可选扩展提供。独立构建不读写原 QA 账本，不显示协作入口或轮询任务。网关保留 `/qa` 和 `/api/hoxi/intake` 命名空间，缺扩展时不回退到桌面页面或 CLI 代理。历史会话仍按不可信协作报告解析并展示。
  - 扩展在中继启动前注册 `gateway.Extension` 和 `gateway.PublicPortalExtension`，沿用原账本与有效链接。Web 经 `surfaceExtension` 和 `registerPendingCollabSource` 接入界面与待办统计。门户令牌仅授权对应链接的提单、反馈、附件和脱敏进度；管理和执行审批使用宿主 `DesktopManagementGuard`，执行仍由 Runner 隔离，未新增配对隧道路由。
  - 链接删除落盘成功或到期时，已有 SSE 连接发送 `revoked` 后关闭。门户收到该事件或 HTTP 401 时清空数据并停止重连。中继移除令牌哈希后可能返回与桌面离线相同的 503；此时门户清空旧快照、退避重试，不把临时离线判作撤权。
- **模型目录**：独立构建使用本地模型信息，不请求在线定价、免费额度或推荐网关。扩展可通过 `registerModelDirectory` 注入数据源，并用 `gateway.Extension.RegisterRoutes` 注册桌面路由；缺失时对应路由在本地返回 404，不转发至 CLI。此项不改变已配置的模型请求或其他[辅助联网](telemetry.md)。
- **桌面账号与官方渠道**：独立构建不加载或验签桌面账号，不使用磁盘残留的 `hoxi-official` 凭据。扩展启动时通过 `BindDesktopAccount` 绑定账号和 `RegisterOfficialRoutes`；清理回调就绪后才执行 `VerifyStoredAccount`。注销或 401 清理关联凭据。Web 通过 `registerDesktopAccount` 注入请求，并由扩展提供菜单和设置页。缺扩展时 `/api/hoxi/{auth,provider/official,tools}` 及其子路由在本地返回 404，远程始终拒绝。
- **账号权益**：扩展通过 `registerAccountBenefits` 接入状态。会员查询与签到校验本机 UI、启动令牌及离线设置；`auth.Service.AccountAction` 只访问注册时指定的 JSON 资源，并在取凭据时校验 `/api/hoxi/auth/status` 返回的 `accountRevision`（请求头 `X-Hoxi-Account-Revision`）。版本冲突时重新读取身份，不重放写操作。
- **云工具**：`/api/hoxi/tools/{discover,inspect,run}`、工具技能与 `registerMediaFallback` 对应的按钮由扩展启用，离线时禁止调用。旧版已安装的 Hoxi `tools` 技能保留在磁盘上，缺服务时标记为不可用。工具桥要求本机每次启动生成的 Agent 令牌，不接受 UI 令牌或匿名回环请求；`run` 仍须审批。
- **原生工具目录**：宿主在每轮指定可用的可选工具。独立构建使用 [`go.mod`](../go.mod) 固定的 `hoxi-agent` 版本；本地 `go.work` 联编可能包含尚未发布的引擎改动。通过 `TurnRequest.SetAllowedHostTools` 与 `SupportsHostTool`（含可选 `hoxi_music`/`hoxi_sound`），可同时限制提示、按需加载、直接调用及子任务；网关同时在协议序列化前与审批前保留兜底过滤。实际执行仍需通过网关实时检查。OpenCode 插件只在扩展启用且联网时注册云工具。

## 二、规划（未实现）

勿将以下内容当现有能力或在注释/UI 文案中宣称已支持：

| 项目 | 说明 |
| --- | --- |
| QUIC 直连 NAT 打洞、边缘配对票据服务与路径元数据隐藏 | `hoxi-e2ee-v1` 应用层端到端加密、`v1-sse` 流式加密与跨网首次 X25519 ECDH 密钥协商**已实现**；QUIC 打洞、一次性配对票据服务与请求路径隐藏未实现（[`docs/remote-access-e2e-contract.md`](remote-access-e2e-contract.md)） |
| 隧道 WebSocket / 凭据入钥匙串 / Android 推送 | 远程 `/pty` 严禁开放并返回 403；桌面隧道凭据当前为 `0600` 文件；Android 原生系统推送未实现 |
| 远程隧道公网真机验收 | Hoxi 通道 `prompt_async` 与审批 `reply` 跨重启幂等收据、单步工具排空及 `~/.hoxi/task-ledger.json` 跨重启任务账本自动续跑**已实现**；公网真机验收未完成 |
