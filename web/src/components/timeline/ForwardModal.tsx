import { createEffect, createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import { Check, ChevronDown, Forward, LoaderCircle, MessageSquare, Search, X } from "lucide-solid";
import { t } from "../../i18n";
import { formatSimpleDateTime } from "../../i18n/format";
import {
  canForwardReply, closeForwardModal, createForwardTargets, deliverForward, errorMessageOf,
  forwardEnvelope, forwardModel, forwardNeedsQueue, forwardReply, isMacDesktopPlatform,
  isSessionBusy, isSessionTaskActive, openForwardDestination, prepareForwardTarget,
  type ForwardReply, type ForwardTarget,
} from "../../store/workspace";

type Notice = { text: string; target?: ForwardTarget };

export default function ForwardModal() {
  const [notice, setNotice] = createSignal<Notice>();
  createEffect(() => {
    if (!notice()) return;
    const timer = setTimeout(() => setNotice(undefined), 5500);
    onCleanup(() => clearTimeout(timer));
  });
  onCleanup(closeForwardModal);
  return <>
    <Show when={forwardReply()} keyed>
      {reply => <ForwardPicker reply={reply} notify={setNotice} />}
    </Show>
    <Show when={notice()}>
      {entry => (
        <div role="status" class="fixed z-[90] bottom-6 left-1/2 -translate-x-1/2 flex items-center gap-3 max-w-[90vw] px-4 py-2.5 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] shadow-lg text-[12px] text-[var(--text-primary)]">
          <span class="truncate">{entry().text}</span>
          <Show when={entry().target}>{target => (
            <button type="button" class="shrink-0 cursor-pointer text-[var(--accent-text)] hover:underline"
              onClick={() => { openForwardDestination(target()); setNotice(undefined); }}>{t("forward.view")}</button>
          )}</Show>
          <button type="button" aria-label={t("common.close")} class="cursor-pointer" onClick={() => setNotice(undefined)}><X size={13} /></button>
        </div>
      )}
    </Show>
  </>;
}

function ForwardPicker(props: { reply: ForwardReply; notify: (notice: Notice) => void }) {
  const picker = createForwardTargets(props.reply.sessionID);
  const [query, setQuery] = createSignal("");
  const [highlight, setHighlight] = createSignal(0);
  const [selected, setSelected] = createSignal<ForwardTarget>();
  const [loading, setLoading] = createSignal(false);
  const [sending, setSending] = createSignal(false);
  const [error, setError] = createSignal("");
  const [note, setNote] = createSignal("");
  const [includeFiles, setIncludeFiles] = createSignal(false);
  let dialog!: HTMLDialogElement;
  let input: HTMLInputElement | undefined;
  let noteInput!: HTMLTextAreaElement;
  let generation = 0;

  const results = createMemo(() => {
    const words = query().toLowerCase().trim().split(/\s+/);
    return picker.targets().filter(row => {
      const label = `${row.title} ${row.projectName} ${row.id}`.toLowerCase();
      return words.every(word => label.includes(word));
    }).slice(0, 80);
  });
  const available = () => !loading() && !sending() && Boolean(selected());
  const destination = createMemo(() => {
    const target = selected();
    return target && !loading() ? forwardModel(target.id) : undefined;
  });
  const queued = () => forwardNeedsQueue(selected()?.id ?? "");
  const shortcut = isMacDesktopPlatform() ? "⌘ Enter" : "Ctrl Enter";
  const cancel = () => { if (!sending()) closeForwardModal(); };
  const choose = async (target?: ForwardTarget) => {
    const token = ++generation;
    setError("");
    setSelected(target);
    setLoading(Boolean(target));
    if (!target) {
      queueMicrotask(() => input?.focus());
      return;
    }
    noteInput.focus();
    try {
      await prepareForwardTarget(target, props.reply);
    } catch (err) {
      if (token !== generation) return;
      setSelected(undefined);
      setError(errorMessageOf(err, t("forward.unavailable")));
      queueMicrotask(() => input?.focus());
    } finally {
      if (token === generation) setLoading(false);
    }
  };
  const submit = async (mode: "draft" | "send") => {
    const target = selected();
    if (!target || !available() || (mode === "send" && !destination())) return;
    setSending(true);
    setError("");
    try {
      const result = await deliverForward(props.reply, target, forwardEnvelope(props.reply, includeFiles()), note(), mode);
      if (result === "draft") return;
      if (result === "failed") { props.notify({ text: t("forward.draftFailed") }); return; }
      if (forwardReply() !== props.reply) return;
      props.notify({ target, text: t(result === "queued" ? "forward.queued" : "forward.sent", { title: target.title }) });
      closeForwardModal();
    } catch (err) {
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setSending(false);
    }
  };
  const keyDown = (ev: KeyboardEvent) => {
    ev.stopPropagation();
    if (ev.isComposing || ev.keyCode === 229) return;
    if (ev.key === "Escape") {
      ev.preventDefault();
      cancel();
    } else if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) {
      ev.preventDefault();
      if (!ev.repeat) void submit("send");
    } else if (ev.target === input && results().length) {
      if (ev.key === "Enter") {
        ev.preventDefault();
        void choose(results()[highlight()]);
      } else if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
        ev.preventDefault();
        const count = results().length;
        const next = (highlight() + (ev.key === "ArrowDown" ? 1 : -1) + count) % count;
        setHighlight(next);
        dialog.querySelector(`#forward-option-${next}`)?.scrollIntoView({ block: "nearest" });
      }
    }
  };
  onMount(() => {
    const trigger = document.activeElement;
    dialog.showModal();
    input?.focus();
    void picker.loadOthers();
    onCleanup(() => {
      dialog.close();
      if (trigger instanceof HTMLElement && trigger.isConnected && canForwardReply(props.reply.sessionID)) {
        trigger.focus({ preventScroll: true });
      }
    });
  });
  let refreshed = false;
  createEffect(() => {
    if (refreshed || !query().trim()) return;
    const timer = setTimeout(() => { refreshed = true; void picker.loadOthers(true); }, 200);
    onCleanup(() => clearTimeout(timer));
  });
  createEffect(() => { if (!canForwardReply(props.reply.sessionID)) closeForwardModal(); });
  onCleanup(() => { generation++; });

  return (
    <dialog ref={dialog} aria-labelledby="forward-title" aria-modal="true" onKeyDown={keyDown}
      on:cancel={ev => { ev.preventDefault(); cancel(); }}
      onMouseDown={ev => { if (ev.target === ev.currentTarget) cancel(); }}
      class="m-auto w-[min(480px,94vw)] max-h-[90vh] overflow-hidden rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] text-[var(--text-primary)] shadow-2xl backdrop:bg-[var(--overlay-backdrop)]">
      <div class="flex max-h-[89vh] flex-col text-[13px]">
        <header class="flex items-center gap-2 px-4 pt-3 pb-2">
          <Forward size={16} class="text-[var(--accent-primary)]" />
          <h2 id="forward-title" class="flex-1 font-semibold">{t("forward.title")}</h2>
          <button type="button" disabled={sending()} onClick={cancel} aria-label={t("common.close")} class="p-1.5 rounded-lg cursor-pointer text-[var(--text-muted)] hover:bg-[var(--bg-hover)]"><X size={15} /></button>
        </header>
        <div class="space-y-3 px-4 pb-3 overflow-y-auto min-h-0">
          <Show when={selected()} fallback={
            <div>
              <div class="flex items-center gap-2 rounded-xl px-3 py-2 border border-[var(--border-subtle)] bg-[var(--bg-panel)] focus-within:border-[var(--accent-primary)]">
                <Search size={14} class="text-[var(--text-muted)]" />
                <input ref={input} type="text" role="combobox" autocomplete="off" aria-autocomplete="list" aria-expanded="true"
                  aria-controls="forward-options" aria-activedescendant={results()[highlight()] ? `forward-option-${highlight()}` : undefined}
                  placeholder={t("forward.search")} aria-label={t("forward.search")} value={query()}
                  onInput={ev => { setQuery(ev.currentTarget.value); setHighlight(0); }}
                  class="min-w-0 flex-1 bg-transparent outline-none" />
                <Show when={picker.loading()}><LoaderCircle size={13} class="animate-spin" /></Show>
              </div>
              <div id="forward-options" role="listbox" aria-label={t("forward.title")} class="mt-2 max-h-[min(32vh,224px)] overflow-y-auto space-y-0.5">
                <For each={results()} fallback={<p class="px-2 py-4 text-[12px] text-[var(--text-muted)]">{picker.loading() ? t("common.loading") : t("forward.empty")}</p>}>
                  {(row, index) => (
                    <button type="button" role="option" tabIndex={-1} id={`forward-option-${index()}`} aria-selected={highlight() === index()}
                      data-forward-target={row.id} onClick={() => void choose(row)} onMouseMove={() => setHighlight(index())}
                      class={`flex w-full items-center gap-2 rounded-lg px-2.5 py-1.5 cursor-pointer text-left ${highlight() === index() ? "bg-[var(--accent-surface)]" : "hover:bg-[var(--bg-hover)]"}`}>
                      <MessageSquare size={14} class="shrink-0 text-[var(--text-muted)]" />
                      <span class="min-w-0 flex-1"><span class="block truncate">{row.title}</span>
                        <span class="block truncate text-[11px] text-[var(--text-muted)]" title={row.directory}>{[row.projectName, formatSimpleDateTime(row.updated)].filter(Boolean).join(" · ")}</span>
                      </span>
                      <Show when={isSessionTaskActive(row.id)}><span class="text-[11px] text-[var(--accent-text)]">{isSessionBusy(row.id) ? t("forward.busy") : t("forward.waiting")}</span></Show>
                    </button>
                  )}
                </For>
              </div>
            </div>
          }>
            {target => <div class="space-y-1.5">
              <button type="button" onClick={() => void choose()} disabled={sending()} aria-label={t("forward.change")}
                class="flex w-full items-center gap-2 cursor-pointer rounded-xl bg-[var(--accent-surface)] px-3 py-2 text-[var(--accent-text)]">
                <Check size={14} /><span class="flex-1 text-left truncate">{target().projectName} · {target().title}</span>
                <span class="text-[11px]">{t("forward.change")}</span>
              </button>
              <p class="text-[11px] text-[var(--text-muted)] break-words" aria-live="polite">
                {loading() ? t("common.loading") : destination() ? t("forward.destination", { model: destination()! }) : t("forward.draftOnly")}
              </p>
              <Show when={target().directory !== props.reply.directory}>
                <p class="text-[11px] text-[var(--warn-text)]">{t("forward.otherDirectory")}</p>
              </Show>
            </div>}
          </Show>
          <details class="group rounded-lg border-l-2 border-[var(--accent-primary)] bg-[var(--bg-panel)] px-3 py-2 text-[12px]">
            <summary class="list-none cursor-pointer">
              <span class="flex items-center gap-1 text-[var(--text-secondary)] font-medium">
                <span class="truncate flex-1">{t("forward.preview", { title: props.reply.title })}</span>
                <ChevronDown size={13} class="group-open:rotate-180" />
              </span>
              <span class="mt-1 line-clamp-2 break-words text-[var(--text-muted)] group-open:hidden">{props.reply.text}</span>
            </summary>
            <div class="mt-1 max-h-44 overflow-auto whitespace-pre-wrap break-words selectable-text">{props.reply.text}</div>
          </details>
          <Show when={props.reply.files.length}>
            <label class="flex items-center gap-2 cursor-pointer text-[12px] text-[var(--text-secondary)]">
              <input type="checkbox" disabled={sending()} checked={includeFiles()} onChange={ev => setIncludeFiles(ev.currentTarget.checked)} />
              {t("forward.files", { count: props.reply.files.length })}
            </label>
            <Show when={includeFiles()}><div class="max-h-24 overflow-auto whitespace-pre-wrap break-all text-[11px] font-mono selectable-text">{props.reply.files.join("\n")}</div></Show>
          </Show>
          <textarea ref={noteInput} rows={2} disabled={sending()} value={note()} placeholder={t("forward.note")} aria-label={t("forward.note")}
            onInput={ev => setNote(ev.currentTarget.value)}
            class="block w-full resize-none rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-2 outline-none focus:border-[var(--accent-primary)]" />
          <Show when={error()}><p role="alert" class="text-[12px] text-[var(--danger-text)] break-words">{error()}</p></Show>
        </div>
        <footer class="flex items-center justify-end gap-2 px-4 py-3 border-t border-[var(--border-subtle)] text-[12px]">
          <button type="button" onClick={cancel} disabled={sending()} class="mr-auto px-1 py-1.5 cursor-pointer text-[var(--text-secondary)]">{t("common.cancel")}</button>
          <button type="button" disabled={!available()} data-forward-draft onClick={() => void submit("draft")}
            class="rounded-lg px-3 py-1.5 border border-[var(--border-strong)] cursor-pointer hover:bg-[var(--bg-hover)] disabled:opacity-50 disabled:cursor-not-allowed">{t("forward.draft")}</button>
          <button type="button" disabled={!available() || !destination()} data-forward-send title={shortcut} onClick={() => void submit("send")}
            class="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 bg-[var(--accent-primary)] text-[var(--accent-foreground)] font-medium cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed">
            <Show when={sending()}><LoaderCircle size={12} class="animate-spin" /></Show>
            {queued() ? t("forward.queue") : t("forward.send")}
          </button>
        </footer>
      </div>
    </dialog>
  );
}
