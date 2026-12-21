# Hoxi 原生桌面悬浮窗引擎（Desktop Overlay Engine）

本文档说明 Hoxi 桌面端内置的通用原生悬浮窗基础设施（`internal/overlay`）。该子系统完全应用无关，为桌面宿主及进程内可选扩展提供跨应用置顶、透明背景、无边框自由拖动、防录屏隐身与点击穿透锁定的原生 WebView 浮窗能力。

---

## 1. 模块组成与分层职责

| 路径 | 分层 | 职责 |
| --- | --- | --- |
| `internal/overlay/types.go` | 底座/业务契约 | 坐标与尺寸约束（`Rect`、`OpenSpec`、`UpdatePatch`、`State`、`Capabilities`、`Event`）、多锚点定位（`ResolveInitialBounds`）与离屏回退 |
| `internal/overlay/state_store.go` | 持久化 | 用户拖动/缩放位置原子落盘至 `~/.hoxi/overlay-state.json`（`0600` 权限、最多 64 条、损坏自动备份 `.corrupt.<ts>.bak` 后重置） |
| `internal/overlay/manager.go` | 运行时调度 | 线程安全生命周期管理（上限 8 个并发浮窗）、事件广播（`opened` / `updated` / `bounds` / `closed` / `message`）、按前缀批量清理与消息回调 |
| `internal/overlay/driver_darwin.go` + `driver_darwin.m` | macOS 原生驱动 | Objective-C（MRC，无 ARC）`NSPanel` + 透明非持久 `WKWebView` + 屏幕共享隐身 + 点击穿透右上角解锁徽章 |
| `internal/overlay/driver_windows.go` | Windows 原生驱动 | Win32 分层置顶无边框窗口 + `SetWindowDisplayAffinity` 防录屏 + 独立 STA 线程 `WebView2` |
| `internal/overlay/driver_stub.go` | 降级实现 | Linux、无头模式及 `CGO_ENABLED=0` 构建的确定性降级（`Capabilities.Supported = false`） |
| `internal/gateway/desktop_overlay.go` | 网关接入 | 绑定 `Manager` 实例并暴露桌面专属只读探测接口 `GET /api/hoxi/desktop/overlays/capabilities`（远程/隧道请求返回 `403`） |
| `internal/app/overlay.go` | 宿主生命周期 | 桌面启动时按 `hoxipaths.OverlayStatePath()` 挂载引擎，应用退出时统一调用 `CloseAll()` 清理原生窗口 |

---

## 2. 跨平台能力矩阵与原生实现

| 能力项 | macOS (`darwin` + cgo) | Windows (`windows`) | Linux / 无头模式 |
| --- | --- | --- | --- |
| 跨应用置顶（`alwaysOnTop`） | `NSPanel` (`NSFloatingWindowLevel` + 全桌面空间可见) | `WS_EX_TOPMOST` + `HWND_TOPMOST` | 不支持 |
| 透明与无边框（`transparent`） | `opaque = NO` + `backgroundColor = clearColor` + `WKWebView` `drawsBackground = NO` | `WS_EX_LAYERED` + `SetLayeredWindowAttributes` + WebView2 透明合成 | 不支持 |
| 原生丝滑拖动（`nativeDrag`） | JS 发送 `{"__hoxiNativeDrag":true}` 同步触发 `performWindowDragWithEvent:` | `ReleaseCapture()` + `WM_NCLBUTTONDOWN(HTCAPTION)` 交由系统窗口管理器拖动 | 不支持 |
| 不抢前台焦点（`focusable: false`） | `NSWindowStyleMaskNonactivatingPanel` + `orderFrontRegardless` | `WS_EX_NOACTIVATE` + `SW_SHOWNOACTIVATE` | 不支持 |
| 防录屏/防共享（`excludeFromCapture`） | `panel.sharingType = NSWindowSharingNone` | `SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE)`，旧系统自动回退 `WDA_MONITOR` | 不支持 |
| 点击穿透锁定（`clickThrough`） | `panel.ignoresMouseEvents = YES`，默认自动配对 28×28 右上角原生解锁徽章（`HoxiOverlayUnlockPanel`），点击即刻恢复交互并推送状态事件；瞬态指示浮窗可设 `hideUnlockBadge: true` 隐藏解锁徽章 | `WS_EX_TRANSPARENT` 穿透下层窗口，由宿主界面提供一键解锁入口 | 不支持 |

内置电脑控制（`internal/gateway/computer_hud.go`）直接复用本引擎挂载 `computer.hud`（跨应用防录屏状态/急停悬浮条，经 `Manager.RegisterMessageHandler` 独立路由按钮动作，不覆盖扩展的 `SetMessageHandler`）与 `computer.beacon`（`clickThrough` + `hideUnlockBadge` + `allowOffPrimary` 前台操作落点脉冲环，仅桌面本机可用）。

---

## 3. 坐标系与位置记忆规范

- **统一逻辑坐标系**：对外暴露与持久化的 `Rect { x, y, width, height }` 一律采用**屏幕左上角为原点**的逻辑像素（macOS 驱动内部自动在 Cocoa 左下角坐标与统一左上角坐标之间双向换算）。
- **默认锚点（`Placement`）**：支持 `top-center`（默认，贴近电脑摄像头正下方）、`top-left`、`top-right`、`bottom-center`、`bottom-left`、`bottom-right`、`center`。
- **离屏自愈**：从 `~/.hoxi/overlay-state.json` 恢复历史坐标时，若目标矩形与当前主屏可用工作区交集小于最小可视边距（如拔掉外接显示器后），引擎自动丢弃过期坐标并回退至默认锚点。
- **状态文件保护**：`overlay-state.json` 已纳入 `internal/hoxipaths` 受保护状态文件列表，禁止会话文件工具直接读写。

---

## 4. 安全边界与资源限制

1. **零持久存储与防跳转**：浮窗内 `WKWebView` 使用 `nonPersistentDataStore`，拦截全部外链导航（`WKNavigationActionPolicyCancel`）与新窗口弹窗，仅允许加载宿主注入的受控内联 HTML。
2. **仅桌面本机可用**：`/api/hoxi/desktop/overlays/capabilities` 及所有由进程内扩展挂载的控制路由均受远程请求拦截保护；经反向隧道、局域网配对或远程代理访问一律返回 `403`。
3. **硬性资源配额**：
   - 同时开启悬浮窗上限：`MaxActiveOverlays = 8`
   - 单窗口 HTML 上限：`MaxOverlayHTMLBytes = 2 MiB`
   - 单条双向消息上限：`MaxOverlayMessageBytes = 256 KiB`
   - 透明度合法区间：`[0.20, 1.00]`（防止创建完全不可见幽灵窗）
   - 尺寸硬边界：宽度 `[120, 3840]`、高度 `[48, 2160]`
4. **严格退出清理**：桌面宿主在退出流程中通过 `stopDesktopOverlay()` 调用 `Manager.CloseAll()`，释放全部原生窗口与 WebView 资源。
