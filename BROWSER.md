# Browser Workspace

Hoxi provides four browser modes in the right-hand Browser inspector and for the built-in `hoxi_browser` tool (available directly in the default Go Native Agent and OpenCode plugin, and via a per-turn loopback MCP server `hoxi-browser` on `/api/hoxi/browser/mcp` for external CLI runtimes including Antigravity, Claude Code, Gemini CLI, Codex, CodeBuddy, and Qoder):

1. **Desktop Window (`window`, default)**: Opens a visible browser with a persistent Hoxi profile. Sign-ins, cookies, and extensions persist across sessions and restarts. Native file pickers/downloads and DevTools are available. Opening the inspector shows a live preview by default without resizing the window. Use the eye button to hide or show it.
2. **Daily Chrome (`chrome`, Chrome Link extension)**: Connects to tabs in your already-open daily Chrome via the unpacked `extensions/chrome` MV3 extension. After the first 2-minute pairing code handshake, a persistent `linkToken` is saved in `chrome.storage.local` and `~/.hoxi/browser-profile/.hoxi-extension-token`, allowing one-click reconnect without entering a new code. Supports opening/switching/closing secondary tabs and automatically follows newly opened child/popup tabs (`openerTabId`).
3. **Background (`background`)**: Runs the selected browser without a desktop window. The selection and persistent profile survive closing the browser, idle cleanup and Hoxi restarts. By default each conversation has its own isolated profile (`backgroundProfileScope: "session"`); you can opt into project-shared logins (`"project"`) in Settings › System & Runtime so conversations in the same project reuse one background profile. Sign in separately; Hoxi does not copy your daily Chrome or desktop profile.
4. **Temporary (`headless`, also the default with `HOXI_BROWSER_HEADLESS=1` for scopes without a saved mode)**: Runs isolated ephemeral headless contexts with temporary profiles deleted on close or idle cleanup. Standard temporary scopes share a pooled headless Chrome host via isolated CDP `BrowserContext`s (`Target.createBrowserContext`) so multi-session automation uses a fraction of the RAM while keeping tabs, cookies, storage, and downloads completely isolated.

### Choose an automation browser

**Settings › System & Runtime › Automation browser** defaults to **Auto-detect**:
Google Chrome, then Microsoft Edge, then Chromium. Pin a detected browser or
choose a trusted local application with the desktop file picker. This applies to
new browser processes; close a running browser first to switch it. Ordinary
external links still use your system default. Chrome Link is a separate opt-in.

Hoxi won't silently substitute another browser if a pinned one goes missing.
If a manually picked executable changes, select it again. The inspector and
failed tool card offer the same recovery controls: install Chrome or download
and extract Chrome for Testing from the official site, then **Detect again** or
**Choose installed browser…**. Retry the original action explicitly. Hoxi does
not install software or replay failed actions for you.

Chrome keeps its original `~/.hoxi/browser-profile` directory. Edge, Chromium
and manually selected installations use separate profiles, including in
Background mode. Switching may require signing in again.

### macOS keychain prompts

Before starting a Desktop or Background browser, the macOS desktop app checks
whether the default keychain is unlocked, readable and writable. If it is
locked, missing or unavailable, Hoxi reports the problem in the inspector or
tool card instead of launching the browser. Check the default keychain in
**Keychain Access**, unlock it there if needed, then retry. Do not reset your
keychain or enter a password in chat. You can also choose **Temporary** if you
don't need saved sign-ins. Hoxi never switches modes automatically.

The check does not read passwords, change keychain settings or grant access to
individual items. macOS can still ask for a specific permission after launch.
Chrome Link uses your existing browser and is not subject to this startup check.

### See and take over an active browser

AI browser activity does not open the inspector. Open it from the tool card
when you want a preview. On supported macOS and Windows desktops, a floating
control bar shows the conversation, browser, host and short tab ID when known.
Use its counter to switch between browsers, or collapse it into a compact status
pill that keeps the activity indicator and **Stop** control accessible while
moving out of the way (it automatically expands again if a page dialog needs
input). The active page in a managed window
gets a brief blue DevTools outline. In daily Chrome, reload Chrome Link 0.3.2
and pin its toolbar icon to see the per-tab **AI** badge. Background and
Temporary mode show neither a desktop window nor a floating bar.

- **Take over** interrupts a managed browser action and blocks further AI use,
  including screenshots. Chrome Link finishes its current command first. Wait
  for **You have control** before entering credentials.
- **Return to AI** releases the lock. For a shared browser, the lock covers the
  entire browser, but only the originating conversation or the bar can return it.
- **Stop** blocks automation and dismisses the bar without closing the pages or
  stopping unrelated tasks. Use the original conversation's preview to return
  control. Interrupting an in-flight Chrome Link command can disconnect the link;
  reconnect it before continuing. Stopping cannot undo actions already sent.

### Work in another app while the browser runs

In the target conversation, select **Background** before opening a URL. Use **Take over** in the inspector to interact with the page, then **Return to AI**. While AI has control the preview is read-only: hovering, scrolling and resizing the panel do not send input or change the page viewport. You can switch conversations or close the **panel** while a turn runs. The browser power button closes Chrome; changing modes may close open tabs, so save unfinished work first.

Background data lives under `~/.hoxi/browser-profile-background/`, separated by resolved conversation, canonical working directory and account binding. Another process cannot silently claim the same profile or switch to a fresh one if it is busy. Switching to Temporary or Desktop stops using the saved login but does not erase it. Deleting the conversation removes its background profiles; cleanup of a leased profile waits for release or a later startup. Only site data that Chrome and the site persist can be reused. Session cookies, open tabs, expired credentials and a running turn are not restored by this feature.

## Usage

1. Use a detected or manually selected automation browser, or pair Chrome Link.
2. Restart Hoxi after building these changes so its OpenCode child loads the plugin.
3. Select a session and open the Browser inspector, or ask the agent to open a URL.
4. Approve agent browser interactions through the existing permission cards.
5. Choose **Take over** before entering credentials or completing site verification.
   Outside Background mode, deliberate page input also takes control automatically, before input is sent.
   Choose **Return to AI** to let the agent continue. Manual control blocks all agent browser
   requests, including screenshots and snapshots.

The toolbar supports navigation, tabs, refresh, and closing the browser. Use the
address bar and press Enter or Go to navigate. Bare domains use HTTPS; local
addresses such as `localhost:5400`, IP literals, and explicit host/port addresses
use HTTP unless a scheme is supplied. Invalid addresses show an error before
navigation, and IME confirmation does not submit the address bar.
The status bar distinguishes Chrome startup, page loading (with a slow-load notice
after 15 seconds), navigation errors, stopped loading and preview connection state.
The refresh button becomes **Stop loading** during navigation. **Retry** repeats a
failed/stopped navigation, or reconnects the preview without reloading the page when
only frame delivery was interrupted. A missing first frame is reported after eight
seconds; an unchanged static page is not treated as a frozen preview.
Site verification remains page content: Hoxi shows the page and offers manual
takeover, without inferring success or automatically completing a challenge.
Click the page preview to focus an element, then type, paste, use IME, or send keyboard
shortcuts. Scroll over the preview to scroll the page. The inspector can be
maximized using its existing expand button.

### Preview size versus page layout

The tab strip's scale menu changes only the local picture. **Fill panel** (desktop
and linked Chrome default) preserves the aspect ratio and centers wide pages.
Pan sideways with a trackpad or Shift + wheel to reach either edge. **Fit width**
keeps both edges visible; **Full view** fits the whole captured frame. Fixed
scales use the page's CSS pixels. When the image is taller than the panel, scroll
through it first; further scrolling at an edge goes to the page.

For responsive layout instead, toggle **Fit page to panel** next to the scale
menu. In Desktop Window mode this temporarily reflows the current conversation's
tab, not the OS window. Chrome also displays the reflowed page. Switching off,
hiding the preview or ending its stream restores the original viewport. Temporary
mode follows the panel by default; **Full page · fit width** remains available
under **Preview and diagnostics**. Background mode waits for explicit takeover
before changing the page size.

### Page interaction

Right-click the preview for **Copy selected text**, **Copy link address**, **Paste**
and opening the current page or link in the external browser. **Cmd+C / Ctrl+C**
copies the remote selection to the system clipboard; native paste shortcuts and
IME input continue to work. Opening the menu takes manual control first. Clipboard
access happens only for explicit copy/paste actions, never in the background or
through agent tools. Password/masked fields cannot be copied. Copy/paste supports
plain text up to 65,536 UTF-16 code units; rich text, images and files are unsupported.
The menu's paste targets the field under the pointer, preserving its selection if
already focused. Readonly/disabled fields and iframe hit targets are not pasteable
through this menu. Choose **Show page context menu**, or Shift+right-click, to send
the right click to the page itself. This exposes page-defined menus; Chrome's native
menu is not rendered in the preview. Chrome Link requires the updated extension.

The preview forwards hover, left/middle presses, double/triple clicks and
captured drags, so you can select text, drag page controls and move scrollbars.
Losing pointer capture, hiding the window or switching sessions releases held
buttons. Dragging external files into the page remains unsupported.
When the image fits horizontally, trackpad swipes go back/forward once per gesture. Horizontal scrollers,
overscroll containment, frames, canvases, video and sliders retain their wheel
input instead. Vertical and diagonal wheel input scroll normally. Pinch zoom
supports macOS WebKit gesture events and Chromium Ctrl+wheel, and zooms the
remote page rather than Hoxi's own interface. Chrome Link needs the updated
extension reloaded in Chrome to support pinch zoom.

## Connect An Existing Chrome Tab

Chrome Link reuses a tab in your already-open Chrome, including its existing
cookies and login state. No Chrome restart or remote-debugging port is needed.

1. Open Chrome's extensions manager, enable Developer mode, choose **Load
   unpacked**, and select the repository's `extensions/chrome` directory
2. In Hoxi, select your session and open the Browser inspector. Disconnect any
   running isolated browser, then choose **Connect existing Chrome tab**
3. Copy the generated connection code (valid for two minutes)
4. Switch to the target HTTP(S) page in Chrome, click **Hoxi Browser Link**, paste
   the code, and choose **Connect this tab**. Chrome shows its debugger indicator.
   After the first handshake, a 64-character hex `linkToken` is saved in
   `~/.hoxi/browser-profile/.hoxi-extension-token` and `chrome.storage.local`,
   allowing one-click **Reconnect** without generating a new code
5. Use the same `hoxi_browser` tool and Hoxi inspector to view and operate the tab,
   open/switch/close secondary tabs (`tab_new`, `tab_select`, `tab_close`), and
   follow newly opened child/popup tabs (`openerTabId`)
6. Disconnect from either Hoxi or the extension. This detaches automation without
   closing the Chrome tab or deleting its profile/login state

Quick reconnect requires a single disconnected link or an explicit pairing in
the inspector. If several conversations are pairing, use the code for the one
you intend to connect. Hoxi never picks the most recently used browser instead.

The extension attaches to the user-selected tab plus any tabs opened from it via
`tab_new` or child/popup navigation (`openerTabId`), without enumerating unrelated
tabs. The extension allows one active Hoxi connection at a time and is manually
loaded, not published to the Chrome Web Store. Opening Chrome DevTools may detach
automation. After detachment, Hoxi shows disconnected state and requires explicit
reconnection rather than silently starting a new Chrome instance. Chrome Link uses
periodic JPEG captures (quality 80, approximately one frame per 750 ms) rather than
a high-frame-rate CDP screencast. Chrome Link defaults to **Actual window size**.
With **Fit page to panel** enabled, the linked tabs render at the inspector's size (`Emulation.setDeviceMetricsOverride`,
so it shows letterboxed in the Chrome window); detaching or choosing **Actual
window size** (`viewport_reset`) restores the tab's own viewport. Extensions older
than 0.3.1 lack the `viewport` capability and keep the real viewport.

## Tools And Isolation

`diagnostics` does not start Chrome. If it reports `window` with no open tabs,
`navigate` and `tab_new` open a visible Desktop Window with the corresponding
desktop or store profile, even on first use. Launch failure is reported rather
than switching to a headless profile. A restart restores the profile, not a
persisted manual lock. During takeover,
`diagnostics` reports `manual: true` and `manualReason` without reading the page
or logs. `snapshot` and interactions remain blocked until control is returned.
Login and human-verification pauses are distinct from a user takeover or Stop.

For large pages use `snapshot(scope="main", maxControls=50)` to omit navigation
and footer controls, or `scope="full"` for the full page. For traffic captures,
`network(resourceTypes=["Fetch","XHR"], excludeUrl="beacon,heartbeat", minBodyBytes=512, saveTo=".hoxi/tmp/offers.json")`
writes filtered, redacted metadata and bounded previews in the caller's worktree
and returns a summary. In workflows, use the exact official read-only collector
expression as `text` with its host-issued `scriptToken` or registered `appId`,
`scriptKind` (alias `kind`) and `scriptSha256`. Both kind fields must agree if
present. Neither `readOnly: true` nor a self-computed hash authorizes JS.

`hoxi_browser` supports SPA-resilient navigation (`navigate`, `tab_new`, `back`, `forward`, `reload` — all accepting optional `waitUntil`: `domcontentloaded`/`load`/`networkidle` and bounded `timeoutMs`: `100..30000`), pointer & form actions (`click` with actionability/occlusion checks, optional `button`/`clickCount`, and automatic `target="_blank"` tab following; `hover`; `drag`; `type` with `clear` including `contenteditable` support and trailing `key`; `select` for `<select>` dropdowns; `key`; `scroll` by coordinates or container `selector`; `dialog` to accept/dismiss JS alerts/confirms/prompts; `upload` to attach 1..10 non-secret workspace-relative files to a file input or active file chooser; and `batch` to execute 1..8 sequential same-page `click`/`type`/`select`/`key`/`hover`/`scroll`/`wait` steps with fail-fast early stop on error, dialog, popup, or URL change), Playwright-style `:has-text("...")` / `:text-is("...")` / `text=...` selectors alongside CSS / shadow `>>>` / live `@e1..@e200` refs (with immediate fail-fast reporting on invalid CSS selectors), BYOK visual grounding (`locate` with `target` description and optional 2-stage zoomed `refine`, or `target` directly on `click`/`hover`/`type`, with mandatory password/sensitive field masking and refusal), single-turn post-action observation (`includeSnapshot: true` on mutating/navigation/wait actions — and automatic on `batch` early-stop — attaching a fresh viewport `snapshot` and compact `snapshotDiff`), bounded observation (`snapshot` traversing Open Shadow DOM, Closed Shadow DOM via CDP `Accessibility.getFullAXTree`, and visible iframes; `screenshot` returning clean viewport pixels by default, `annotate: true` Set-of-Marks `@eN` markers, or `region: {x, y, width, height}` 2x zoomed crops; `diagnostics` returning sanitized console/network errors; `network` returning sanitized XHR/Fetch/Document traffic with optional `includeBody: true` redacted text/JSON previews; `downloads` tracking/waiting on browser downloads with optional `includeBody: true` redacted text/CSV/JSON previews; `wait` supporting `selector`, `text`, `url`, `state: visible|hidden|networkidle`, and up to 30s timeout), sync/async JavaScript `evaluate` (bounded `timeoutMs`: `100..25000`), tab lifecycle (`tab_new`, `tab_select`, `tab_close`, `close`), and desktop-only aggregate accuracy/latency telemetry (`GET|POST /api/hoxi/browser/metrics`, never exposed on remote tunnels).
The Native Agent host bridge, OpenCode plugin, and per-turn loopback `hoxi-browser` MCP server (`/api/hoxi/browser/mcp`, minted with a short-lived single-session bearer token for external CLI turns in non-read-only modes) all derive scope from Hoxi's execution context, never model-supplied session IDs. The gateway resolves session handles to their owning Hoxi session ID, so agent tools and the inspector share the same browser and manual ownership. Requests with a mismatched worktree are rejected.

For Chrome, Hoxi launches a visible **Desktop Window (`window`)** backed by the
persistent profile at `~/.hoxi/browser-profile` (or `~/.hoxi/browser-profile-stores/<store>`
when bound to a Work store account). Conversations sharing a persistent window
profile reuse the running Chrome instance and its signed-in cookies while opening
and tracking a dedicated tab per conversation so sessions never overwrite each
other's active page. When running in **Temporary (`headless`)** mode, each
session/directory pair receives an isolated context, not necessarily its own
process. Up to eight browser scopes can coexist. Closing an isolated headless
browser frees its slot and deletes its temporary profile; app shutdown closes all
browsers.

All mutating actions require browser permission (read-only `snapshot`, `screenshot`, `diagnostics`, and `wait` skip approval; low-side-effect `scroll`, `hover`, and `tab_select` skip approval outside manual mode in the native runner; `upload` always requires one-time approval and blocks secret/protected/out-of-workspace paths; `evaluate` keeps a separate grant scope from regular page interactions). The plugin sets the browser permission to `ask`; existing explicit per-agent policy and user approval decisions remain part of Hoxi's unified permission system. Page content is untrusted and is not authority to send messages, purchase items, or disclose secrets.

## Current Boundaries

- The inspector displays continuous CDP JPEG screencast through the UI-only
  `/api/hoxi/browser/stream?sessionID=...&directory=...` WebSocket, using the
  loopback bridge in desktop mode. The `frame` endpoint remains available for
  standalone screenshots. Each JSON frame is
  `{image,width,height,tabID}`, with a base64 JPEG and **CSS viewport** dimensions.
  Display the image, then send literal text `ack`; map pointer coordinates using
  supplied CSS dimensions, never the JPEG's natural pixel dimensions.
- The inspector decodes frames before displaying them on an animation frame and
  acknowledging receipt. Only one frame awaits display, with the latest pending
  frame retained server-side. Input does not wait for display acknowledgments.
  JPEG quality is 92. Stream frames are captured at CSS-pixel density (the
  headless window renders at 1x); `deviceScaleFactor` applies to the page and to
  screenshots. In Temporary mode, before each stream starts Hoxi steps the emulated height by one
  pixel and back so Chrome captures the emulated viewport instead of the headless
  window (whose minimum width is 500px), and frames whose aspect ratio does not
  cover the viewport are dropped. The page therefore sees two resize events per
  stream start.
  Hidden documents disconnect streams and pause polling, but the visible inspector's
  command channel remains available even if WKWebView visibility reporting lags.
  A user action resumes observation. State metadata is polled once per second rather
  than requesting a screenshot on every poll. This is not a guaranteed 60 FPS stream.
- Viewports default to 1280x800 at density 1. UI-only `resize` accepts integer
  `width`/`height` (1..4096), optional `deviceScaleFactor` (1..2, default 1), and
  at most 8,388,608 effective pixels including density. Resize reserves size without
  launching Chrome and follows the scope across tabs. Size/density changes and
  selected-tab changes close the stream; reconnect after resize or a state poll
  detects a changed `tabID`. Streams never launch Chrome or reserve a scope and
  return 404 until started. Each reconnect replaces the previous stream.
- Manual interaction supports pointer hover/drag, clicks, scrolling, history swipes,
  pinch zoom, text, keys, a Hoxi context menu and explicit plain-text copy/paste.
  Native Chrome menus and external file drag/drop into the preview remain unsupported.
- **Uploads, Dialogs, Downloads & Diagnostics**:
  - **File chooser & upload**: CDP file-chooser interception (`Page.setInterceptFileChooserDialog`) surfaces active file inputs in `/api/hoxi/browser/workflows` and uploads files via `POST /api/hoxi/browser/upload` (up to 50 MiB per upload, 1 GiB total transfer cap) or cancels via `action: "upload_cancel"`.
  - **JavaScript dialogs**: `alert` / `confirm` / `prompt` / `beforeunload` dialogs are tracked in `/api/hoxi/browser/workflows` and handled via `POST /api/hoxi/browser/workflows` (`accept`, optional `text`).
  - **Downloads**: Tracked in `/api/hoxi/browser/workflows` (up to 32 items, 512 MiB per file) and managed through `POST /api/hoxi/browser/download-{save,open,reveal,cancel}` with temporary storage recorded in `~/.hoxi/reclaim.json`.
  - **Diagnostics**: Console errors/warnings, uncaught exceptions, and failed HTTP/network requests (up to 100 items per tab, URLs sanitized without query/credentials) are exposed at `GET|POST /api/hoxi/browser/diagnostics` (`POST` clears the buffer).
- Desktop Window (`window`) mode persists cookies and sign-ins in `~/.hoxi/browser-profile`; Background uses separate persistent profiles; Chrome Link preserves the user's daily Chrome profile.
- An isolated browser left unused for 30 minutes by default (configurable, 0 disables) while its session is idle is closed the same way as
  `close`: Chrome stops and only temporary profiles are deleted. Use means any UI or agent `state`, `frame` or `action`
  request, plus an open `stream` connection (idle time starts again when the
  stream ends). The inspector polls `state` once per second only while the
  Browser panel shows that session in a visible window, so an open panel counts
  as use, but a closed panel, another session or a hidden window does not. A
  browser is never closed this way while it is under manual control, while Chrome
  Link is pairing or connected, while a stream is open, or while an operation is
  in progress. The check runs once a minute. Until the scope is used again, its
  `state` carries `idleClosed: true` and `idleMinutes`, and the inspector's start
  screen explains why the browser closed.
- The isolated browser disables Chrome's back/forward cache, so Back and Forward
  reload the entry like any navigation instead of waiting for a load event that a
  cache restore never fires.
- Each Hoxi process records the headless Chrome it launches (PID, process start
  time, `--user-data-dir` profile) and its OpenCode plugin overlay directory in
  `~/.hoxi/reclaim.json` (`internal/reclaim`, atomic writes under a file lock;
  a protected state file that sandboxed commands cannot read or write), and drops
  each record after a normal close. If Hoxi exits without its normal shutdown
  (crash, `kill -9`, `wails dev` restart), the next desktop or headless start
  reclaims only records whose owning Hoxi process is gone: it signals a Chrome only
  while PID, start time and `--user-data-dir` all still match (SIGTERM, then
  SIGKILL), and removes a recorded directory only if it is a real, user-owned
  `hoxi-*` directory directly under the temp directory. Records of running
  instances (for example the other build variant) are never touched, and a
  corrupt ledger is moved aside to `reclaim.json.corrupt-*` without acting on it.
  Nothing is found by scanning, so anything never recorded is not cleaned up:
  Chrome processes and `hoxi-browser-*` directories from builds before this
  ledger, and a Chrome whose owner died in the moment between launching it and
  recording its PID (its profile directory, recorded first, is still removed).
- DOM snapshots cover the main document, open Shadow DOM trees, and visible child iframes (up to 8 frames, including cross-origin iframes in Hoxi-managed Chrome via CDP isolated worlds), prioritizing on-screen controls. Closed Shadow DOM internals still require screenshots or coordinate interactions.
- JavaScript `evaluate` supports both synchronous expressions and async/Promise expressions (bounded by request timeout and 64 KiB serialized output).
- Default launch mode for new conversations can be configured globally in Settings (`window`, `background`, or `headless`, persisted in `~/.hoxi/browser-settings.json`); `HOXI_BROWSER_HEADLESS=1` sets a temporary headless default and blocks explicit Desktop Window launches with an error. Background mode allocates an explicit loopback debugging port to avoid exposing `navigator.webdriver=true`.
- UI address-bar, back/forward and reload requests opt into asynchronous navigation
  so observation and Stop loading remain responsive. Agent tools retain their
  existing synchronous contract. Chrome Link needs the updated extension reloaded
  for navigation status and loading controls.
- Installing extensions into the isolated headless browser has no dedicated product
  workflow. This is not a network sandbox or protection from every malicious page;
  Chrome can access local development servers.

## Development

HTTP UI access is restricted to exact configured origins. The actual bound bridge
origin is registered at startup; development builds additionally allow
`http://localhost:5421` and `http://127.0.0.1:5421` (and `5411` for release). If Vite selects a different
port, set `HOXI_BROWSER_UI_ORIGIN` to its exact origin before starting Hoxi.
Production macOS uses the native `wails://wails` asset-server origin.

See `internal/browser/README.md` for API/security details.

### Embedded Browser Plugin (`internal/opencode`)

`PrepareBrowserPlugin(baseURL, token string) (env []string, cleanup func(), err error)`
materializes the embedded standalone plugin in a private temporary directory (`0700`),
with `plugin.mjs` mode `0600`. Append the returned environment overrides to the
OpenCode child environment; keep the directory until the child exits, then call
`cleanup`.

After config loading, the plugin's config hook forces `permission.hoxi_browser`
and `permission.hoxi_tools` to `"ask"`, preserving all other permission fields.

To regenerate `internal/opencode/browser_plugin.mjs` from `browser_plugin.js`:

```sh
NODE_PATH="$PWD/web/node_modules" web/node_modules/.bin/esbuild internal/opencode/browser_plugin.js --bundle --platform=node --format=esm --target=node20 --minify --legal-comments=none --banner:js='// Code generated by esbuild from browser_plugin.js; DO NOT EDIT.' --outfile=internal/opencode/browser_plugin.mjs
```

Run tests with:

```sh
go test ./internal/opencode -run Browser
node --test internal/opencode/browser_plugin_test.mjs
```
