# 原生电脑控制

Hoxi 的电脑控制在 macOS、Windows 和 Linux 上提供同一套会话授权、单窗口读取与**三档分层执行引擎（后台无障碍语义优先 → 进程定向后台事件 → 礼让式前台兜底）**。**默认原生 Go Agent 会话、OpenCode 会话以及外部 CLI 运行时（Antigravity / `agy`、Claude Code、Gemini CLI、Codex、CodeBuddy、Qoder，经按轮次限域的本机回环 `hoxi-computer` MCP 桥接 `/api/hoxi/computer/mcp`）均内置 `hoxi_computer` 工具**，右侧检视器的「电脑控制」面板与全局悬浮状态条负责授权、模式切换、可选 BYOK 视觉定位副模型配置与一键急停。

## 使用

1. 打开目标应用，保持窗口可见，并在 Hoxi 中选择一个非只读模式会话（原生 Agent、OpenCode，或 Antigravity / Claude Code / Gemini CLI / Codex / CodeBuddy / Qoder 等外部 CLI 会话）。
2. 从检视器的更多标签或命令面板打开「电脑控制」。
3. macOS 先申请「屏幕录制」和「辅助功能」权限，在系统设置中手动允许 Hoxi；系统要求时重启。Windows 需保持桌面解锁，普通权限 Hoxi 无法控制管理员或受保护窗口。
4. 选择运行中的应用，点击「授权」，在 Hoxi 原生弹窗中确认应用路径、会话及数据发送范围。
5. 让智能体使用 `hoxi_computer` 完成操作。它先读取窗口；在非「手动确认」且非「无人值守」模式下，经原生弹窗授权的应用会默认开启「连续输入免确认（`autoApprove`）」，点击与输入不再逐次弹窗（你随时可在「电脑控制」面板关闭开关、暂停或撤销）；在「手动确认」模式或关闭开关/暂停恢复后，每次输入会通过 Hoxi 审批卡申请本机单次审批，并可在审批卡上直接一键为当前已授权应用重新开启连续免确认。输入发出后会尝试重新采样；如果采样失败，应重新读取而不是重发。智能体也可以在读取时传 `app` 请求控制另一个应用，这同样会弹出原生确认弹窗，并标明是 AI 发起的请求。

**在其他应用里正常工作时**，先在「电脑控制」面板开启「所有会话仅后台操作」，再授权目标应用。它对本机当前 Hoxi 实例中已有和新建的授权都生效，包括由 AI 请求切换的应用。开启时取消正在等待的前台输入，并等已经进入系统的前台调用返回；已经投递的事件不能撤回。关闭开关不会自动把现有授权改回前台。重启后保留限制，不保留应用授权或免确认状态。

如果拖拽、移鼠标或控件操作必须使用前台，Hoxi 会拒绝这一步，面板与悬浮条会显示被拦截的动作名。可手动完成后让 AI 重新读取，不会自动重发。该开关不会阻止目标软件自行弹出窗口，也不隔离你和 AI 在同一应用中对内容或焦点的修改。需要独立操作网页时，选用 [浏览器 → 后台](BROWSER.md)，而不是授权整个 Chrome 应用。

未开启全局限制时，每个应用授权支持三种执行模式（默认 `auto` 智能后台优先）。当前授权选择「仅后台」后，直接切换应用也会沿用这一限制：

- **智能后台优先（`auto`，默认）**：按 `elementID` 点击标准控件或向文本字段输入时，优先走无障碍语义通道（macOS `AXPress` / `AXValue` 回验、Windows UIA `Invoke`/`Toggle`/`SelectionItem`/`ValuePattern` 回验），**不拉前台、不移动鼠标光标、窗口被遮挡也可执行**；macOS 上 `scroll` 同样优先走按 PID 定向的后台滚轮事件。仅当目标控件不支持后台语义动作（如自绘视图、拖拽、复杂组合键或读回校验未生效）时，自动降级到前台执行。
- **仅后台不抢焦点（`background`）**：严格禁止激活目标应用与移动物理鼠标光标；优先走无障碍语义通道，macOS 上不支持语义动作的点击/滚动/输入改用按 PID 定向投递（`CGEventPostToPid` + 目标窗口号），`focus`/`drag`/`move` 及 Windows 非语义输入直接拒绝而不抢前台。
- **始终前台（`foreground`）**：始终激活目标应用到前台并使用系统键鼠，点击与拖动前检查坐标是否被其他窗口遮挡。

**用户活跃避让（`yieldToUser`，默认开启）与物理急停**：凡是需要降级到前台执行的动作，在激活窗口前会检测本机键鼠空闲时长（排除 Hoxi 自身上一次前台输入，并在连续前台输入与多步 `type` 过程中检测鼠标是否被人工大幅移离上一次合成坐标）；若你正在打字或接管鼠标，AI 会自动等待停手间隙（最多 8 秒，悬浮条会提示“等待你停手”）或直接中止剩余步骤返回 `user_active_foreground_deferred` 而不强行抢走焦点。只要本机存在活跃且未暂停的应用授权，桌面宿主会自动挂载**跨应用置顶防录屏悬浮控制条（`computer.hud`）**与**物理双击 `Esc` 全局急停**（600ms 内连续轻按两次物理 `Esc`，不记录任何其他按键、并忽略 Hoxi 自身发出的合成按键），随时可一键「暂停」「面板」或「急停」清除全部应用授权与待处理电脑审批；无活跃授权时立即卸载急停监听与悬浮条。前台执行成功后，还会通过点击穿透防录屏的局部脉冲环（`computer.beacon`，下次前台输入前自动隐藏，不干扰遮挡校验也不入截图）短暂标示本次操作落点。面板截图是手动刷新的静态预览；已发给系统的一次鼠标/键盘事件无法撤回，原生拖动约 200ms，前台后续事件会检查目标是否仍在前台。

### 识别正在操作的项目

桌面置顶控制条和 Hoxi 内的悬浮条显示 **项目名 → 目标应用**，以授权会话为准，不跟随当前打开的项目切换。隔离工作树显示所属项目名。悬停在项目名上可看会话和模式，点击「面板」定位到该会话。授权确认框也列出项目、会话和会话 ID。

多个应用获授权时，点 `+N` 展开列表，可逐项定位、暂停或恢复。暂停后恢复不会重新开启免确认。「急停」和「全部停止」仍针对所有会话。控制条优先显示正在避让或输入的会话；没有操作时，「待命」只表示授权仍在，不表示 AI 正在输入。应用内侧栏的电脑图标标记检测到正在输入或避让的项目和会话。

## 已实现的接口

`hoxi_computer` 支持：

| 动作 | 行为 |
| --- | --- |
| `status`、`apps` | 当前会话授权状态、运行中应用的名称与可执行文件身份（macOS 已授辅助功能权限时同时附带非受保护应用的 Dock 未读角标 `badge`，可零截图轮询未读变化） |
| `state`、`screenshot` | 授权应用的窗口列表及**选定窗口**的界面元素（优先保留可见交互控件，含 `windowBounds`、`depth` 及可选 `focused`/`disabled`/`checked`/`selected`/`expanded`/`source` 标记）；`screenshot` 附带单窗口 JPEG，Agent 调用默认叠加 Set-of-Mark `elementID` 编号徽章（`annotate: false` 关闭）、AX 稀疏时自动融合系统本地 OCR 文本框（`role: "OCRText"`，`ocr: true/false` 可显式开关），并支持 `region` 局部高清裁切放大 |
| `wait` | 固定等待或按条件等待（`seconds: 1..60`，默认 5 秒），支持 `element_present`/`element_absent`（`match: "exact"\|"contains"`）、`text_present`/`text_absent`（AX 稀疏窗口自动启用本地 OCR 校验且不把原始截图回传给未请求截图的调用方）、`window_changed`、`ui_stable` 与 **`badge_changed`**（macOS 只读监测 Dock 未读角标变化，传入 `app` 时无需窗口控制授权、零截图零切焦点，仍拒绝受保护应用），不发送输入、不需要输入审批；可用 `screenshot: true` 获取最终截图 |
| `locate` | 只读 BYOK 视觉定位：使用用户在「电脑控制」面板显式配置的视觉定位副模型（如 `UI-TARS`/`Qwen-VL`/`Gemini`/`Claude`/`GPT`，支持两阶段 2x 高清裁切精定位），根据自然语言 `target` 描述定位无 AX/OCR 的图标或画布目标并返回窗口坐标与 `observationID`；发送前自动涂黑密码区，绝不静默回退其他提供商 |
| `menu` | 不传 `menuPath` 时只读枚举应用顶栏菜单树（macOS `AXMenuBar`）；传 `menuPath`（如 `["File", "Save"]`）时走语义后台触发菜单项（受常规输入审批约束） |
| `batch` | 推测式多步动作批执行（`steps`: 1..8 步共享同一 `observationID`/`windowID` 与单次审批），每步前实时重验控件并支持 UI 偏移即时熔断，结束后统一返回现场观测与增量 Diff |
| `focus`、`move`、`click`、`drag` | 聚焦窗口、移动光标、单/双/三击（`click` 支持 `modifiers`: `Control`/`Alt`/`Shift`/`Meta`）、拖动；`move`/`click`/`scroll`/`type` 支持 `elementID`（含 OCR 文本目标）或直接传 `target` 触发 BYOK 视觉定位；手动坐标支持 `coordinateSpace`: `"window"`（默认）/ `"image"`（含裁切图坐标自动映射）/ `"normalized"`（0..1000） |
| `scroll`、`type`、`key` | 横纵滚动、Unicode 文本和组合键。`scroll`/`type` 支持 `elementID`；`type` 可先点击聚焦、用 `clear: true` 清空，再输入并按可选的 `key`（例如 `"Enter"`）；多行文本在 `AXTextArea`/`ControlType.Document` 上优先走语义写入，前台换行以 `Shift+Enter` 发送；macOS 前台另支持 **`paste: true`**（原子剪贴板粘贴：备份原剪贴板 → 写入文本 → `Meta+V` → `changeCount` 校验后无损还原，适合微信/Qt/Electron 长中文防吞字）与 **`imagePath`**（将工作区内或 `.hoxi/attachments/` 的 PNG/JPEG/WebP/GIF/BMP/TIFF 图片原子粘贴至焦点输入框，禁与 `text` 同传、严禁密码框与后台模式调用） |

`observationID` 只绑定该次读取所选的 `windowID`。同一应用的其他窗口（含浮层/弹窗）虽出现在 `windows` 列表里，也须单独读取后才能输入。用 `elementID` 操作时，输入前会重新核对该窗口里的控件，包括可取得的原生标识、角色、文本和相对位置（允许 3px 级微抖动，超过则拒绝）；OCR 文本目标点击前同样校验不与任何密码框重叠。按 `elementID` 输入文字时，还会在清空、输入和随后的按键前核对该控件仍获得焦点；无法确认就中止剩余动作。手动坐标支持显式指定 `coordinateSpace: "image"`（按回传截图含局部裁切图的像素自动换算）或 `"normalized"`（0..1000 归一化空间），默认 `"window"`（原始窗口逻辑尺寸）。读取结果最多保留 5 分钟；一次输入会清除该授权下的旧观测。历史截图只保留最近几帧供模型参考，且传给模型的元素视图会自动省略冗余每项 `windowID` 与屏幕绝对坐标。

**输入回执不代表业务完成。** `inputStatus: "dispatched"` 表示输入已发出，`dispatchTier` 标明实际投递通道（`"semantic"` / `"background"` / `"foreground"`，降级时附带 `fallbackReason`），`changed`（可选布尔值）对比输入前后可读界面/原图摘要，`diff` 提供结构化界面变化摘要（`windowChanged` / `focusChanged` / `added` / `removed` / `valueChanged` / `stateChanged`）。`observationStatus: "observed"` 带新观测与可选截图（若操作关闭了临时浮窗/搜索弹框，会自动回落观测目标应用顶层可见窗口并标出 `windowChanged: true`）；`"unavailable"` 表示读回失败，返回原因，不返回新观测。前置于系统输入的避让/模式拒绝（如 `user_active_foreground_deferred`、`background_mode_requires_foreground`）保留原 `observationID`，停手后可直接复用重试；输入过程中出错时可能已发出部分事件（`inputStatus: "uncertain"`）；应先检查界面，不要盲目重试。

**需要验证结果时用条件等待。** `wait` 传 `windowID` 与 `condition: { kind: "element_present" | "element_absent" | "text_present" | "text_absent" | "window_changed" | "ui_stable", name?, role?, match?: "exact" | "contains" }`；条件轮询前 2 秒采用 150ms 快轮询、之后回落至 350ms。`conditionStatus: "matched"` 返回匹配时的观测；`"timed_out"` 不返回可用于输入的新观测，也不代表应用操作失败。元素采样不完整时不确认消失。这些条件只证明可观测的界面状态。

支持 DOM 风格键名 `Enter`、`Tab`、`Escape`、`Backspace`、`Delete`、方向键、`Home`、`End`、`PageUp`、`PageDown`、`Space`、`F1`–`F12` 与单字符键；修饰键为 `Control`、`Alt`、`Shift`、`Meta`。macOS `Meta` 表示 Command，Windows 不开放 Windows 系统键。应用切换、关闭窗口（`Alt+F4`）、Mission Control（`Meta+F3` / `Meta+F11`）、锁屏、安全桌面等全局快捷键不开放。输入正文使用 `type`，避免依赖键盘布局。

## 授权与数据边界

- 应用授权绑定 **已注册会话 + 解析后的工作树目录 + 进程 PID/启动时间/可执行路径**，只保存在当前 Hoxi 进程内。同一个应用不能同时交给两个会话。
- 每次应用授权都必须通过原生确认弹窗，弹窗列出应用名称、路径与会话。授权可以从桌面面板发起，也可以由智能体在 `state` / `screenshot` 时传 `app` 请求（弹窗标明是 AI 请求，同一时间只弹一个）；输入动作不能顺带切换应用。模型工具没有跳过弹窗、恢复授权、申请系统权限或运行任意脚本的入口。命令行无窗口模式无法确认新授权。
- 在 `auto` / `smart` / `trusted` 审批模式下，经原生确认弹窗授权的单个应用默认开启「连续输入免确认（`autoApprove`）」（原生弹窗会明确告知）；用户可随时在桌面「电脑控制」面板关闭该开关、暂停、切换应用、撤销或点击「全部停止」，一旦暂停、撤销或停止，该状态立即失效。在 `manual` 手动确认模式（或关闭连续输入/暂停后恢复）下，每次模型输入均由 Go 后端通过统一 `/api/hoxi/permission` 平面审批（仅接受本机桌面的「允许一次」，或经桌面专属按钮按精确 `appID` 重新开启当前应用免确认；不接受通用 `always`、会话类别授权、自动审查替代或远程批准）。无人值守（`unattended`）模式始终拒绝开启连续输入及一切电脑输入。
- 截图只截授权应用选定的窗口，不回落到整个桌面。可读元素最多 300 个，系统标记的密码字段不返回名称/值，也拒绝文本与键盘输入。自绘应用可能没有可读元素，截图中的可见内容仍会发送给模型。
- 授权应用的可读界面、窗口标题及截图会进入当前会话选择的模型上下文。它们可能含私人内容或恶意指令，工具系统提示将其视为不可信数据。该操作发生在工作树沙箱之外，不能把应用授权当作文件隔离。
- Hoxi 自身、系统授权界面、已识别的密码管理器，以及终端与脚本工具（Terminal、iTerm2、Warp、Ghostty、kitty、Alacritty、WezTerm、脚本编辑器、自动操作、快捷指令；Windows Terminal、PowerShell、cmd、WSL、注册表编辑器、任务管理器等）不允许授权：在终端里打字等于绕过 Shell 审批与命令沙箱。规则见 `internal/computer/blocked.go`。输入前检查前台应用与目标坐标是否被其他应用遮挡；目标关闭、变化或拒绝系统输入时返回失败，不扩大控制范围。
- `/api/hoxi/computer/*`（含 `/api/hoxi/computer/mcp`、`badges`、`badges/watch`、`background-only`、`grounding` 与 `virtual-desktop` 配置端点）不经 GoPanel 隧道、局域网配对或公开代理开放。原生模型调用使用每次启动的本机工具令牌，外部 CLI 运行时使用按轮次签发、仅限本机回环且禁止浏览器源头的短期 Bearer MCP 令牌（轮次结束或会话删除立即吊销），浏览器 UI 不持有任何模型令牌。全局限制由桌面 UI 通过 `POST /api/hoxi/computer/background-only` 设置，`GET /api/hoxi/computer/permissions` 返回 `backgroundOnly` 与 `groundingEnabled`/`groundingProviderID`/`groundingModelID`。本机仅以 `~/.hoxi/computer-background-only` 与 `~/.hoxi/computer-grounding.json` 记住限制与视觉定位配置，不持久化应用授权或临时容器。

## 平台实现与验证

macOS 使用 NSWorkspace / Accessibility（含 `AXPress`/`AXValue`/`AXConfirm`/`AXPick` 语义动作、`AXMenuBar` 菜单栏枚举与触发、挂载于授权窗口的 `AXSheet` / `openAndSavePanelService` / 打印面板白名单支持、`AXManualAccessibility` 与稀疏控件树按需 `AXEnhancedUserInterface` 回退探测、只读 Dock `AXStatusLabel` 未读角标以及含 `AXPress` 自定义可点击容器探测）/ Vision.framework（本地 `VNRecognizeTextRequest` 文本识别融合）/ ScreenCaptureKit（单窗口无阴影按需热缓存流 `stream_cache_darwin.m`：4 FPS 脏区驱动、12 秒空闲自动释放、暂停/撤销/停止即时释放、输入后等待新帧避免返回旧图，以及 `SCScreenshotManager` 原生 2x Retina 区域裁切）/ CGEvent（含 `CGEventPostToPid` 进程定向后台事件、修饰键点击、`CGEventSourceSecondsSinceLastEventType` 空闲检测、光标接管检测与仅监听物理双击 `Esc` 的按需急停）; Windows 使用 Win32 窗口与进程身份、`GetLastInputInfo` 空闲检测、`GetCursorPos` 光标接管检测、轻量 `GetAsyncKeyState(VK_ESCAPE)` 按需双击急停、常驻热编译 UIA/截图/OCR 隔离工作进程（`platform_windows_worker.go`，基于 `CacheRequest` 批量遍历，支持 `Invoke`/`Toggle`/`SelectionItem`/`ExpandCollapse`/`ScrollItem`/`ValuePattern`、`PrintWindow` 黑帧自动回落、原生高 DPI 区域直采、内置 `Windows.Media.Ocr` 融合，单次超时即强杀重建、空闲 60 秒或暂停/撤销自动释放）和 SendInput（含前台锁回落与修饰键点击）; Linux 使用纯 Go D-Bus AT-SPI2（`platform_linux_atspi.go`，支持跨 X11/Wayland 后台语义 `Action.DoAction` 与 `EditableText.SetTextContents`、`/proc/<pid>` 进程复用防护与 `password text` 隔离）、单窗口及原生区域裁切截图（X11 `import` / Wayland `grim`）、X11 `xdotool` / `xprintidle` 空闲避让与前台兜底、以及可选 `tesseract` 本地 OCR 融合; **跨平台独立隔离虚拟桌面**（`virtual_desktop.go` / `virtual_desktop_backend.go`）支持通过本机 Podman 或 Docker 启动一次性 Debian 13 + Xvfb + Openbox + AT-SPI2 + `xdotool` + ImageMagick + Tesseract 沙箱容器（`--rm --cap-drop=ALL --security-opt=no-new-privileges --pids-limit=256 --memory=2g --network=none`，零宿主机端口暴露、仅通过 stdin/stdout 通道通信、可选只读/读写挂载当前工作树到 `/workspace`，在 Revoke/Stop/会话清理时自动销毁），与 `hoxi_computer` 全套 SoM / OCR / 区域放大 / BYOK 视觉定位 / `batch` / 密码框保护无缝复用。

Windows 11 ARM64 虚拟机已运行 x64 兼容层下的窗口枚举、辅助功能树读取和单窗口截图测试，以及 ARM64 的授权/审批回归测试。该验证使用临时测试窗口；Windows 的不同 DPI、多显示器、更多应用与管理员窗口输入仍需进一步验收。Mac 上真实截图与输入也取决于用户在系统设置中授予当前 Hoxi 构建权限。

在已授予辅助功能和屏幕录制权限的 macOS 上，可执行 `HOXI_COMPUTER_NATIVE_TEST=background go test -race ./internal/computer -run '^TestNativeComputerFixture$' -v -count=1`。它通过 `open -g` 启动独立测试应用，核对 `AXValue` 中文输入、`AXPress` 按钮回调以及应用是否曾被激活。权限不足时跳过，不主动申请权限。

在已解锁的 Windows 交互桌面中，可设置 `HOXI_WINDOWS_INTERACTIVE_TEST=1` 后运行 `go test ./internal/computer -run TestWindowsInteractiveWindowInspection -v -timeout 3m`。夹具仅操作它自己创建的窗口，检查读取、SoM 标注、OCR、原生区域裁切、语义批执行、Unicode 文本以及密码框保护；普通 CI 默认跳过此测试。

在带 X11/Xvfb 与 AT-SPI2 的 Linux 桌面或容器中，可设置 `HOXI_LINUX_INTERACTIVE_TEST=1` 后运行 `go test ./internal/computer -run TestLinuxInteractiveWindowInspection -v -timeout 2m`；在安装 Podman 或 Docker 的任意宿主机上，可设置 `HOXI_VIRTUAL_DESKTOP_LIVE_TEST=1` 后运行 `go test -race ./internal/computer -run TestVirtualDesktopLiveContainer -v -timeout 3m` 执行全链路虚拟桌面容器回归验证。

本版本宿主机原生路径尚未提供 Windows 非 UIA 后台键鼠注入、Windows 安全桌面、纯 Wayland 无 XWayland 下的非语义坐标键鼠注入与跨进程应用组授权；部分 Electron/Chromium 或自绘应用在宿主机严格「仅后台」模式下可能忽略非前台事件，可在「智能后台优先」模式下按需礼让降级前台，或启用「独立隔离虚拟桌面」沙箱执行（网页任务请优先使用基于 CDP 的 `hoxi_browser`）。
