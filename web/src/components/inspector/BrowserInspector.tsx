import { createEffect, For, onCleanup, Show } from "solid-js";
import { AppWindow, ArrowLeft, ArrowRight, ExternalLink, Eye, EyeOff, Globe, Plus, Power, RefreshCw, Scan, SlidersHorizontal, X } from "lucide-solid";
import { createBrowserController, openExternalURL, normalizeBrowserAddress, isBrowserEngineMissing, type BrowserPreviewScale } from "../../store/workspace";
import { t } from "../../i18n";
import BrowserPreview from "./BrowserPreview";
import BrowserStatusBar, { browserPhaseLabel } from "./BrowserStatusBar";
import BrowserContextMenu from "./BrowserContextMenu";
import BrowserWorkflows from "./BrowserWorkflows";
import BrowserDeveloper from "./BrowserDeveloper";
import BrowserWindowCard from "./BrowserWindowCard";
import BrowserEnginePicker from "./BrowserEnginePicker";

export default function BrowserInspector() {
  const browser = createBrowserController();
  const scope = browser.scope;
  const state = browser.state;
  const frame = browser.frame;
  const url = browser.url;
  const setURL = browser.setURL;
  const error = browser.error;
  const setError = browser.setError;
  const pollError = browser.pollError;
  const busy = browser.busy;
  const running = browser.running;
  const chromeLinked = browser.chromeLinked;
  const pairing = browser.pairing;
  const send = browser.send;
  const typeText = browser.typeText;
  const navigateAddress = browser.navigateAddress;
  const isFrameCurrent = browser.isFrameCurrent;
  const previewToggle = () => t(browser.previewEnabled() ? "inspector.browser.hidePreview" : "inspector.browser.showPreview");
  const followsPanel = () => browser.developer.viewportMode() === "fit";
  const canFitPanel = () => chromeLinked() ? state()?.connected !== false : state()?.canFitPanel === true;
  const viewportHint = () => {
    if (browser.passivePreview()) return t("inspector.browser.backgroundPreview");
    if (chromeLinked()) return t("inspector.browser.chromeViewportHint");
    if (browser.windowMode()) return t(canFitPanel() ? "inspector.browser.windowViewportHint" : "inspector.browser.viewportUnavailable");
  };
  let input: HTMLTextAreaElement | undefined;
  let composing = false;
  let composingURL = false;
  let urlInput: HTMLInputElement | undefined;
  const iconBtn = "shrink-0 rounded p-1 hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer transition-colors";
  createEffect(() => {
    scope();
    composing = composingURL = false;
    if (input) input.value = "";
  });

  function observeViewport(element: HTMLDivElement) {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const observer = new ResizeObserver(([entry]) => {
      clearTimeout(timer);
      const width = Math.min(4096, Math.floor(entry.contentRect.width));
      const height = Math.min(4096, Math.floor(entry.contentRect.height));
      if (width < 1 || height < 1) return;
      // Bound screenshot memory while retaining the panel's aspect ratio.
      const scale = Math.min(1, Math.sqrt(8388608 / (width * height)));
      timer = setTimeout(() => {
        const next = { width: Math.max(1, Math.floor(width * scale)), height: Math.max(1, Math.floor(height * scale)), deviceScaleFactor: 1 };
        next.deviceScaleFactor = Math.max(1, Math.min(2, window.devicePixelRatio || 1,
          Math.sqrt(8388608 / ((next.width + 1) * (next.height + 1)))));
        browser.setViewport(previous => previous?.width === next.width && previous.height === next.height && previous.deviceScaleFactor === next.deviceScaleFactor ? previous : next);
      }, 100);
    });
    observer.observe(element);
    onCleanup(() => { observer.disconnect(); clearTimeout(timer); });
  }

  function keydown(event: KeyboardEvent) {
    // Remote-page keys belong to Chrome, not workspace shortcuts.
    event.stopPropagation();
    if (event.isComposing || composing || event.key === "Process" || event.keyCode === 229) return;
    if ((event.ctrlKey || event.metaKey) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === "c") {
      event.preventDefault(); void browser.clipboard.copySelection(); return;
    }
    // Let the textarea receive text and native paste/IME events.
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "v") return;
    if (["Control", "Meta", "Alt", "Shift", "Dead"].includes(event.key)) return;
    if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey) return;
    event.preventDefault();
    const modifiers = [event.ctrlKey && "Control", event.metaKey && "Meta", event.altKey && "Alt", event.shiftKey && "Shift"].filter(Boolean);
    send({ action: "key", key: [...modifiers, event.key === " " ? "Space" : event.key].join("+") });
  }

  const showStatusBar = () => {
    if (state()?.manual) return true;
    const active = running() || busy() || Boolean(error()) || Boolean(pollError()) || chromeLinked();
    if (!active) return false;
    const nav = state()?.navigation;
    const hasNavIssue = Boolean(nav?.error) || (nav?.httpStatus ?? 0) >= 400;
    return browser.phase() !== "ready" || hasNavIssue;
  };
  return (
    <div class="relative h-full flex flex-col min-w-0 bg-[var(--bg-panel)] text-[var(--text-primary)] text-xs">
      <Show when={browser.clipboard.menu()}>{menu => <BrowserContextMenu menu={menu()}
        onClose={browser.clipboard.closeMenu} onCopy={() => void browser.clipboard.copySelection()}
        onCopyLink={() => void browser.clipboard.copyLink()} onPaste={() => void browser.clipboard.paste()}
        onOpen={browser.clipboard.openExternal} onPageMenu={browser.clipboard.showPageMenu}
        onKeyboardFocus={() => input?.focus({ preventScroll: true })} />}</Show>
      <Show when={browser.clipboard.notice()}><p role="status" class="absolute bottom-8 left-1/2 -translate-x-1/2 z-20 rounded bg-[var(--bg-panel)] border border-[var(--border-subtle)] px-3 py-1.5 shadow-lg pointer-events-none">{browser.clipboard.notice()}</p></Show>
      <Show when={scope()} fallback={<p class="p-4 text-[var(--text-muted)]">{t("inspector.browser.noSession")}</p>}>
        <div class="flex items-center gap-1 px-2 py-1 border-b border-[var(--border-subtle)]">
          <Show when={running() || chromeLinked() || pairing()}>
            <button class={iconBtn} disabled={!running() || busy()} title={t("inspector.browser.back")} aria-label={t("inspector.browser.back")} onClick={() => send({ action: "back" })}><ArrowLeft size={13} /></button>
            <button class={iconBtn} disabled={!running() || busy()} title={t("inspector.browser.forward")} aria-label={t("inspector.browser.forward")} onClick={() => send({ action: "forward" })}><ArrowRight size={13} /></button>
            <Show when={browser.canStop()} fallback={<button class={iconBtn} disabled={!running() || busy()} title={t("inspector.browser.reload")} aria-label={t("inspector.browser.reload")} onClick={() => send({ action: "reload" })}><RefreshCw size={13} class={busy() ? "animate-spin" : ""} /></button>}>
              <button class={iconBtn} disabled={browser.stopping()} title={t("inspector.browser.stopLoading")} aria-label={t("inspector.browser.stopLoading")} onClick={() => void browser.stopLoading()}><X size={13} /></button>
            </Show>
          </Show>
          <form class="flex flex-1 min-w-0 items-center gap-1" onSubmit={(event) => {
            event.preventDefault();
            // An explicit submit (clicking "Go") is never an IME confirmation, so it must not be gated on composition.
            composingURL = false;
            navigateAddress(urlInput?.value ?? url());
            // Blur so the WebView commits any marked IME text and the address bar releases focus.
            urlInput?.blur();
          }} onKeyDown={(event) => event.stopPropagation()}>
            <input ref={urlInput} class="min-w-0 flex-1 rounded border border-[var(--border-subtle)] bg-transparent px-2 py-1 text-xs focus:outline-none focus:border-[var(--accent-primary)]" aria-label={t("inspector.browser.url")} placeholder={t("inspector.browser.url")} value={url()} autocapitalize="off" autocomplete="off" spellcheck={false}
              onFocus={() => { browser.setEditingURL(true); }} onBlur={() => { composingURL = false; browser.setEditingURL(false); }} onInput={(event) => { browser.setEditingURL(true); setURL(event.currentTarget.value); }}
              onCompositionStart={() => { composingURL = true; }} onCompositionEnd={(event) => { composingURL = false; setURL(event.currentTarget.value); }}
              onKeyDown={(event) => {
                event.stopPropagation();
                if (event.key !== "Enter" || event.isComposing || composingURL || event.keyCode === 229) return;
                // Submit explicitly: native WebViews need not perform implicit form submission.
                event.preventDefault();
                if (!composingURL) navigateAddress(event.currentTarget.value);
              }} />
            <button class="shrink-0 rounded px-1.5 py-1 text-[11px] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer" disabled={busy() || pairing() || state()?.connected === false} type="submit">{t("inspector.browser.go")}</button>
          </form>
          <Show when={url().trim() && url().trim() !== "about:blank"}>
            <button
              type="button"
              class={iconBtn}
              title={t("inspector.browser.openInExternal")}
              aria-label={t("inspector.browser.openInExternal")}
              onClick={() => {
                const target = normalizeBrowserAddress(url());
                if (!target) {
                  setError(t("inspector.browser.invalidURL"));
                } else if (target !== "about:blank") {
                  openExternalURL(target);
                }
              }}
            >
              <ExternalLink size={13} />
            </button>
          </Show>
          <Show when={running() || state()?.manual}>
            <button type="button"
              class={`flex shrink-0 items-center gap-1 rounded border px-1.5 py-0.5 text-[11px] cursor-pointer select-none transition-colors ${
                state()?.manual
                  ? "border-[var(--accent-primary)] bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                  : "border-[var(--border-subtle)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              }`}
              title={t(state()?.manual ? "inspector.browser.manualHint" : browser.passivePreview() ? "inspector.browser.backgroundPreview" : "inspector.browser.agentHint")}
              aria-pressed={state()?.manual ?? false}
              disabled={busy() || browser.stopping() || state()?.manualReason === "control_pending"}
              onClick={() => send({ action: "control", manual: !state()?.manual })}
            >
              {t(state()?.manual ? "inspector.browser.giveBackAI" : "inspector.browser.takeOver")}
            </button>
          </Show>
          <Show when={running()}>
            <button
              type="button"
              class={`relative ${iconBtn} ${browser.developer.open() ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]" : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"}`}
              aria-expanded={browser.developer.open()}
              title={t("inspector.browser.developerTools")}
              aria-label={t("inspector.browser.developerTools")}
              onClick={() => browser.developer.setOpen((value) => !value)}
            >
              <SlidersHorizontal size={13} />
              <Show when={browser.developer.diagnostics().length > 0}>
                <span class="absolute right-0.5 top-0.5 h-1.5 w-1.5 rounded-full bg-red-500" />
              </Show>
            </button>
          </Show>
          <Show when={running() || chromeLinked() || pairing()}>
            <button class={`${iconBtn} text-[var(--text-muted)] hover:text-red-400`} disabled={busy()} title={t(chromeLinked() || pairing() ? "inspector.browser.disconnectChrome" : "inspector.browser.close")} aria-label={t(chromeLinked() || pairing() ? "inspector.browser.disconnectChrome" : "inspector.browser.close")} onClick={() => send({ action: "close" })}>
              <Power size={13} />
            </button>
          </Show>
        </div>
        <Show when={showStatusBar()}>
          {/* Connection notices must not change the measured viewport and trigger another resize. */}
          <div classList={{ "absolute inset-x-0 bottom-0 z-10 bg-[var(--bg-panel)]": ["connecting", "reconnecting", "delayed"].includes(browser.phase()) }}>
            <BrowserStatusBar phase={browser.phase()} stream={browser.streamPhase()} navigation={state()?.navigation}
              manual={state()?.manual ?? false} manualReason={state()?.manualReason} disabled={busy() || browser.stopping()} onRetry={browser.retry} />
          </div>
        </Show>
        <BrowserWindowCard browser={browser} />
        <Show when={running()}>
          <div class="flex shrink-0 items-center gap-1 px-2 py-1 border-b border-[var(--border-subtle)]">
            <div class="flex flex-1 min-w-0 overflow-x-auto no-scrollbar gap-1" role="tablist" aria-label={t("inspector.browser.tabs")}>
              <For each={state()?.tabs}>{(tab) => (
                <div class="flex max-w-full shrink-0 items-center rounded border border-[var(--border-subtle)] text-[11px]" classList={{ "bg-[var(--accent-surface)] text-[var(--accent-primary)]": state()?.tabID === tab.id }}>
                  <button role="tab" aria-selected={state()?.tabID === tab.id} class="max-w-48 truncate px-1.5 py-0.5 cursor-pointer" disabled={busy()} title={tab.url === "about:blank" ? t("inspector.browser.untitled") : tab.url} onClick={() => send({ action: "tab_select", tabID: tab.id })}>{(tab.title && tab.title !== "about:blank") ? tab.title : (tab.url && tab.url !== "about:blank") ? tab.url : t("inspector.browser.untitled")}</button>
                  <Show when={!chromeLinked() || (state()?.tabs.length ?? 0) > 1}><button class="shrink-0 rounded p-0.5 hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer" disabled={busy()} aria-label={t("inspector.browser.closeTab")} onClick={() => send({ action: "tab_close", tabID: tab.id })}><X size={11} /></button></Show>
                </div>
              )}</For>
            </div>
            <button class={iconBtn} disabled={busy()} title={t("inspector.browser.newTab")} aria-label={t("inspector.browser.newTab")} onClick={() => send({ action: "tab_new", url: "about:blank" })}><Plus size={13} /></button>
            <Show when={browser.effectivePreview()}>
              <select aria-label={t("inspector.browser.previewScale")} title={t("inspector.browser.previewScale")}
                value={browser.developer.previewScale()} onChange={event => browser.developer.setPreviewScale(event.currentTarget.value as BrowserPreviewScale)}
                class="shrink-0 cursor-pointer rounded border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-1 py-0.5 text-[11px] text-[var(--text-secondary)]">
                <option value="fill">{t("inspector.browser.previewFill")}</option>
                <option value="fit">{t("inspector.browser.previewWidth")}</option>
                <option value="contain">{t("inspector.browser.previewContain")}</option>
                <option value="0.5">50%</option><option value="1">100%</option><option value="1.5">150%</option>
              </select>
              <Show when={browser.windowMode() || chromeLinked()}>
                <button type="button" class={iconBtn} classList={{ "bg-[var(--accent-surface)] text-[var(--accent-primary)]": followsPanel() }}
                  disabled={busy() || !canFitPanel()} aria-pressed={followsPanel()}
                  aria-label={t("inspector.browser.viewportFit")} title={viewportHint()}
                  onClick={() => browser.developer.setViewportMode(followsPanel() ? "actual" : "fit")}><Scan size={14} /></button>
              </Show>
            </Show>
            <Show when={browser.windowMode() || chromeLinked()}>
              <button type="button" class={iconBtn} disabled={busy()} title={t("inspector.browser.focusWindow")} aria-label={t("inspector.browser.focusWindow")} onClick={browser.focusWindow}>
                <AppWindow size={14} />
              </button>
              <button type="button" class={iconBtn} title={previewToggle()} aria-label={previewToggle()} aria-pressed={browser.previewEnabled()} onClick={browser.togglePreview}>
                <Show when={browser.previewEnabled()} fallback={<Eye size={14} />}><EyeOff size={14} /></Show>
              </button>
            </Show>
          </div>
        </Show>
        <Show when={error() || pollError()}>
          <Show when={isBrowserEngineMissing(error() || pollError())} fallback={<p role="alert" class="px-2 py-1 text-[11px] text-red-500 break-words border-b border-[var(--border-subtle)]">{t("inspector.browser.error", { error: error() || pollError() })}</p>}>
            <BrowserEnginePicker recovery />
          </Show>
        </Show>
        <BrowserWorkflows workflows={browser.workflows} url={state()?.url || ""} />
        <Show when={running()}>
          <BrowserDeveloper developer={browser.developer} chrome={chromeLinked()} window={browser.windowMode()}
            viewportHint={viewportHint()} canFitPanel={canFitPanel()} passive={browser.passivePreview()}
            resetZoom={() => send({ action: "zoom_reset" })} />
        </Show>
        <div ref={observeViewport} class="relative min-h-0 flex-1 overflow-auto bg-[var(--bg-canvas)]">
          <Show when={browser.effectivePreview() && frame()} fallback={
            <Show when={!running() || browser.effectivePreview()}>
              <div class="flex min-h-full flex-col items-center justify-center gap-4 px-6 py-10 text-center text-[var(--text-muted)]">
                <Show when={!busy() && !running() && !pairing() && !chromeLinked()} fallback={
                  <p role="status">{browserPhaseLabel(browser.phase())}</p>
                }>
                  <div class="flex h-16 w-16 items-center justify-center rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-hover)]">
                    <Globe size={32} strokeWidth={1.5} aria-hidden="true" />
                  </div>
                  <Show when={state()?.idleClosed && state()?.idleMinutes}>
                    <p role="status" class="max-w-64 text-xs leading-relaxed text-[var(--text-secondary)]">
                      {t(
                        browser.windowMode()
                          ? "inspector.browser.idleClosedWindow"
                          : browser.backgroundMode() ? "inspector.browser.idleClosedBackground"
                          : "inspector.browser.idleClosed",
                        { minutes: state()!.idleMinutes! }
                      )}
                    </p>
                  </Show>
                  <button
                    class="inline-flex items-center gap-2 rounded-lg bg-[var(--accent-primary)] px-4 py-2 text-xs font-medium text-white hover:opacity-90 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] cursor-pointer transition-opacity"
                    onClick={() => navigateAddress()}
                  >
                    <Power size={14} aria-hidden="true" />
                    {t(browser.windowMode() ? "inspector.browser.startWindow" : "inspector.browser.start")}
                  </button>
                  <p class="max-w-64 text-xs leading-relaxed">{t("inspector.browser.empty")}</p>
                </Show>
              </div>
            </Show>
          }>
            <div class="absolute inset-0">
              <BrowserPreview image={frame()!} width={browser.frameSize().width} height={browser.frameSize().height}
                identity={`${scope()?.sessionID}:${scope()?.directory}:${state()?.tabID}`}
                isCurrent={isFrameCurrent()} scale={browser.developer.previewScale()} passive={browser.passivePreview()}
                onContextMenu={point => void browser.clipboard.openMenu(point)}
                onAction={send} onKeyboardFocus={() => input?.focus({ preventScroll: true })} />
              <textarea ref={input} inert={browser.passivePreview()} class="pointer-events-none absolute left-0 top-0 w-px h-px opacity-0" aria-label={t("inspector.browser.keyboard")} autocapitalize="off" autocomplete="off" spellcheck={false}
                onKeyDown={keydown}
                onCompositionStart={() => { composing = true; }}
                onCompositionEnd={(event) => { composing = false; typeText(event.currentTarget.value); event.currentTarget.value = ""; }}
                onInput={(event) => { if (!composing && !(event as InputEvent).isComposing) { typeText(event.currentTarget.value); event.currentTarget.value = ""; } }}
                onPaste={(event) => { event.preventDefault(); typeText(event.clipboardData?.getData("text/plain") || ""); }} />
            </div>
          </Show>
        </div>
      </Show>
    </div>
  );
}
