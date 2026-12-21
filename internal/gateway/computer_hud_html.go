package gateway

import (
	"encoding/json"
	"strings"
)

func marshalSafeInlineJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return strings.ReplaceAll(string(raw), "</", `<\/`)
}

func buildComputerHUDHTML(initial computerHUDPayload) string {
	initJSON := marshalSafeInlineJSON(initial)
	return `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; user-select: none; -webkit-user-select: none; }
  html, body {
    margin: 0; padding: 0; width: 100%; height: 100%;
    background: transparent; overflow: hidden;
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", sans-serif;
  }
  .wrap {
    width: 100%; height: 100%; display: flex; align-items: center; justify-content: center;
    padding: 4px 6px;
  }
  .pill {
    width: 100%; height: 38px;
    display: flex; align-items: center; gap: 7px;
    padding: 0 9px 0 11px;
    border-radius: 999px;
    background: rgba(17, 20, 27, 0.90);
    border: 1px solid rgba(255, 255, 255, 0.14);
    box-shadow: 0 6px 20px rgba(0, 0, 0, 0.34);
    color: #f3f6fb;
    font-size: 12px;
    cursor: grab;
  }
  .pill.emergency {
    border-color: rgba(248, 113, 113, 0.55);
    background: rgba(48, 16, 20, 0.94);
    justify-content: center;
  }
  .dot {
    width: 8px; height: 8px; border-radius: 50%; flex: 0 0 auto;
    background: #34d399;
  }
  .dot.paused, .dot.yielding { background: #fbbf24; }
  .dot.active { background: #60a5fa; animation: pulse 1.1s ease-in-out infinite; }
  .dot.yielding { animation: pulse 0.9s ease-in-out infinite; }
  .dot.emergency { background: #f87171; }
  @keyframes pulse { 0%,100% { opacity: 1; transform: scale(1); } 50% { opacity: 0.45; transform: scale(0.85); } }
  .app {
    font-weight: 600; max-width: 112px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .badge {
    font-size: 11px; color: rgba(226, 232, 240, 0.78);
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1 1 auto; min-width: 0;
  }
  .chip {
    font-size: 10px; font-weight: 600; letter-spacing: 0.02em;
    padding: 2px 5px; border-radius: 5px;
    background: rgba(255, 255, 255, 0.09); color: rgba(226, 232, 240, 0.84);
    flex: 0 0 auto; white-space: nowrap;
  }
  .actions {
    display: flex; align-items: center; gap: 4px;
    border-left: 1px solid rgba(255, 255, 255, 0.12);
    padding-left: 7px; flex: 0 0 auto;
  }
  button {
    appearance: none; border: 0; outline: 0; margin: 0;
    height: 24px; border-radius: 7px; padding: 0 7px;
    font-size: 11px; font-weight: 500; cursor: pointer;
    display: inline-flex; align-items: center; justify-content: center; gap: 4px;
    background: rgba(255, 255, 255, 0.08); color: #e2e8f0;
    transition: background 0.12s ease;
  }
  button:hover { background: rgba(255, 255, 255, 0.18); color: #fff; }
  button.icon { width: 24px; padding: 0; }
  button.stop { background: rgba(239, 68, 68, 0.24); color: #fca5a5; }
  button.stop:hover { background: rgba(239, 68, 68, 0.42); color: #fff; }
  .hidden { display: none !important; }
</style>
</head>
<body>
<div class="wrap">
  <div id="pill" class="pill">
    <span id="dot" class="dot"></span>
    <span id="app" class="app"></span>
    <span id="badge" class="badge"></span>
    <span id="extra" class="chip hidden"></span>
    <span id="ks" class="chip hidden" title="Double-tap Esc">Esc×2</span>
    <div id="actions" class="actions">
      <button id="btnInspect" type="button"></button>
      <button id="btnPause" type="button" class="icon"></button>
      <button id="btnStop" type="button" class="stop"></button>
    </div>
  </div>
</div>
<script>
(function() {
  var pill = document.getElementById("pill");
  var dot = document.getElementById("dot");
  var appEl = document.getElementById("app");
  var badgeEl = document.getElementById("badge");
  var extraEl = document.getElementById("extra");
  var ksEl = document.getElementById("ks");
  var actionsEl = document.getElementById("actions");
  var btnInspect = document.getElementById("btnInspect");
  var btnPause = document.getElementById("btnPause");
  var btnStop = document.getElementById("btnStop");

  function postHost(obj) {
    var raw = JSON.stringify(obj);
    try {
      if (window.webkit && window.webkit.messageHandlers && window.webkit.messageHandlers.hoxiOverlay) {
        window.webkit.messageHandlers.hoxiOverlay.postMessage(raw);
        return;
      }
      if (window.chrome && window.chrome.webview && window.chrome.webview.postMessage) {
        window.chrome.webview.postMessage(raw);
      }
    } catch (_) {}
  }

  pill.addEventListener("mousedown", function(e) {
    if (e.button !== 0) return;
    if (e.target && e.target.closest && e.target.closest("button")) return;
    postHost({ __hoxiNativeDrag: true });
  });
  btnInspect.addEventListener("click", function() { postHost({ action: "inspect" }); });
  btnPause.addEventListener("click", function() { postHost({ action: "pause" }); });
  btnStop.addEventListener("click", function() { postHost({ action: "stop" }); });

  function render(st) {
    if (!st) return;
    var zh = st.locale === "zh-CN";
    if (st.emergencyNotice) {
      pill.className = "pill emergency";
      dot.className = "dot emergency";
      appEl.textContent = zh ? "已通过 Esc×2 急停" : "Stopped via Esc×2";
      badgeEl.textContent = "";
      extraEl.classList.add("hidden");
      ksEl.classList.add("hidden");
      actionsEl.classList.add("hidden");
      return;
    }
    pill.className = "pill";
    actionsEl.classList.remove("hidden");
    appEl.textContent = st.appName || "Hoxi";
    btnInspect.textContent = zh ? "面板" : "Panel";
    btnStop.textContent = zh ? "急停" : "Stop";
    btnPause.textContent = st.paused ? "▶" : "❚❚";
    btnPause.title = st.paused ? (zh ? "恢复" : "Resume") : (zh ? "暂停" : "Pause");

    var dotCls = "dot";
    var badge = "";
    if (st.paused) {
      dotCls += " paused";
      badge = zh ? "已暂停" : "Paused";
    } else if (st.yieldingToUser) {
      dotCls += " yielding";
      badge = zh ? "等你停手中…" : "Yielding…";
    } else if (st.inFlight && st.inFlightAction) {
      dotCls += " active";
      badge = (zh ? "执行 " : "Running ") + st.inFlightAction;
    } else if (st.blockedAction) {
      dotCls += " paused";
      badge = (zh ? "已拦截 " : "Blocked ") + st.blockedAction;
    } else if (st.executionMode === "background") {
      badge = zh ? "仅后台" : "Background";
    } else if (st.executionMode === "foreground") {
      badge = zh ? "前台" : "Foreground";
    } else {
      badge = zh ? "智能后台" : "Smart bg";
    }
    dot.className = dotCls;
    badgeEl.textContent = badge;

    if (st.extraCount > 0) {
      extraEl.textContent = "+" + st.extraCount;
      extraEl.classList.remove("hidden");
    } else {
      extraEl.classList.add("hidden");
    }
    if (st.killSwitchArmed && !st.paused) {
      ksEl.classList.remove("hidden");
      ksEl.title = zh ? "双击 Esc 立即全部停止" : "Double-tap Esc to stop all";
    } else {
      ksEl.classList.add("hidden");
    }
  }

  window.__hoxiOverlayReceive = function(raw) {
    try {
      render(typeof raw === "string" ? JSON.parse(raw) : raw);
    } catch (_) {}
  };
  render(` + initJSON + `);
})();
</script>
</body>
</html>`
}

func buildComputerBeaconHTML(initial computerBeaconPayload) string {
	initJSON := marshalSafeInlineJSON(initial)
	return `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; pointer-events: none; }
  html, body {
    margin: 0; padding: 0; width: 100%; height: 100%;
    background: transparent; overflow: hidden;
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", sans-serif;
  }
  .ring {
    position: fixed;
    border-radius: 10px;
    border: 2.5px solid rgba(59, 130, 246, 0.96);
    background: rgba(59, 130, 246, 0.14);
    box-shadow: 0 0 0 3px rgba(59, 130, 246, 0.28), 0 0 14px rgba(59, 130, 246, 0.45);
    opacity: 0;
  }
  .ring.pulse {
    animation: beacon 0.72s cubic-bezier(0.16, 1, 0.3, 1) forwards;
  }
  .tag {
    position: absolute; top: -18px; left: 0;
    padding: 1px 6px; border-radius: 5px;
    background: rgba(17, 24, 39, 0.88);
    border: 1px solid rgba(96, 165, 250, 0.65);
    color: #dbeafe; font-size: 10px; font-weight: 600;
    line-height: 14px; white-space: nowrap;
  }
  @keyframes beacon {
    0%   { opacity: 0.95; transform: scale(1.12); }
    25%  { opacity: 1;    transform: scale(1.00); }
    75%  { opacity: 0.92; transform: scale(1.00); }
    100% { opacity: 0;    transform: scale(0.98); }
  }
</style>
</head>
<body>
<div id="ring" class="ring"><span id="tag" class="tag"></span></div>
<script>
(function() {
  var ring = document.getElementById("ring");
  var tag = document.getElementById("tag");
  function render(st) {
    if (!st) return;
    ring.style.left = Math.max(2, st.ringX || 0) + "px";
    ring.style.top = Math.max(2, st.ringY || 0) + "px";
    ring.style.width = Math.max(14, st.ringW || 24) + "px";
    ring.style.height = Math.max(14, st.ringH || 24) + "px";
    tag.textContent = st.action || "";
    tag.style.display = st.action ? "block" : "none";
    ring.classList.remove("pulse");
    void ring.offsetWidth;
    ring.classList.add("pulse");
  }
  window.__hoxiOverlayReceive = function(raw) {
    try {
      render(typeof raw === "string" ? JSON.parse(raw) : raw);
    } catch (_) {}
  };
  render(` + initJSON + `);
})();
</script>
</body>
</html>`
}
