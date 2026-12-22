// web/src/components/delegation/DelegationModal.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import {
  AlertCircle,
  ArrowRightLeft,
  ChevronDown,
  ChevronRight,
  Folder,
  GitBranch,
  LoaderCircle,
  ShieldCheck,
  X,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  availableDelegationTargets,
  closeDelegationModal,
  currentDelegationModalDraft,
  delegationBlockReason,
  errorMessageOf,
  jumpToDelegationSession,
  loadSavedWorkspaces,
  submitCrossWorkspaceDelegation,
  workspacePrimaryFolder,
} from "../../store/workspace";
import { Presence } from "../motion/Presence";

function shortenDir(dir: string): string {
  const norm = dir.replace(/\\/g, "/");
  const homeMatch = norm.match(/^\/(?:Users|home)\/[^/]+(\/.*)?$/);
  if (homeMatch) return `~${homeMatch[1] || ""}`;
  return norm;
}

export default function DelegationModal() {
  const draft = () => currentDelegationModalDraft();
  const isOpen = () => draft() !== null;

  const [targetProjectID, setTargetProjectID] = createSignal("");
  const [title, setTitle] = createSignal("");
  const [prompt, setPrompt] = createSignal("");
  const [contextNote, setContextNote] = createSignal("");
  const [contextExpanded, setContextExpanded] = createSignal(false);
  const [sandboxMode, setSandboxMode] = createSignal<"worktree" | "local">("worktree");
  const [openAfterCreate, setOpenAfterCreate] = createSignal(false);
  const [submitting, setSubmitting] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);

  let promptRef: HTMLTextAreaElement | undefined;
  let openGeneration = 0;

  const targets = createMemo(() => {
    const current = draft();
    return current ? availableDelegationTargets(current.sourceSessionID) : [];
  });

  const blockReason = createMemo(() => {
    const current = draft();
    return current ? delegationBlockReason(current.sourceSessionID) : "no-session";
  });

  const blockMessage = createMemo(() => {
    switch (blockReason()) {
      case "unattended":
        return t("delegation.errUnattended");
      case "nested":
        return t("delegation.errNested");
      case "restricted":
        return t("delegation.errRestricted");
      case "no-session":
        return t("delegation.errNeedSession");
      case "no-targets":
        return t("delegation.targetWorkspaceEmpty");
      default:
        return null;
    }
  });

  createEffect(() => {
    const current = draft();
    if (!current) return;
    openGeneration++;
    setError(null);
    setSubmitting(false);
    setTitle(current.initialTitle ?? "");
    setPrompt(current.initialPrompt ?? "");
    const note = current.initialContextNote ?? "";
    setContextNote(note);
    setContextExpanded(Boolean(note.trim()));
    setSandboxMode("worktree");
    void loadSavedWorkspaces();

    const list = availableDelegationTargets(current.sourceSessionID);
    if (
      current.targetProjectID &&
      list.some((w) => w.id === current.targetProjectID)
    ) {
      setTargetProjectID(current.targetProjectID);
    } else {
      setTargetProjectID(list[0]?.id ?? "");
    }

    const focusTimer = setTimeout(() => {
      promptRef?.focus();
    }, 30);
    onCleanup(() => clearTimeout(focusTimer));
  });

  // Auto-pick first target if savedWorkspaces finishes loading while modal is open.
  createEffect(() => {
    if (!isOpen()) return;
    const list = targets();
    const cur = targetProjectID();
    if (list.length > 0 && (!cur || !list.some((item) => item.id === cur))) {
      setTargetProjectID(list[0].id);
    }
  });

  createEffect(() => {
    if (!isOpen()) return;
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !submitting()) {
        ev.preventDefault();
        ev.stopPropagation();
        closeDelegationModal();
      }
    };
    window.addEventListener("keydown", onKeyDown, true);
    onCleanup(() => window.removeEventListener("keydown", onKeyDown, true));
  });

  const selectedTarget = createMemo(() =>
    targets().find((item) => item.id === targetProjectID())
  );

  const canSubmit = createMemo(
    () =>
      !submitting() &&
      !blockMessage() &&
      Boolean(selectedTarget()) &&
      Boolean(prompt().trim())
  );

  const handleSubmit = async () => {
    const current = draft();
    if (!current || submitting()) return;
    const blocked = blockMessage();
    if (blocked) {
      setError(blocked);
      return;
    }
    const target = selectedTarget();
    if (!target) {
      setError(t("delegation.errNeedTarget"));
      return;
    }
    const cleanPrompt = prompt().trim();
    if (!cleanPrompt) {
      setError(t("delegation.errNeedPrompt"));
      return;
    }

    const gen = openGeneration;
    setSubmitting(true);
    setError(null);
    try {
      const created = await submitCrossWorkspaceDelegation({
        sourceSessionID: current.sourceSessionID,
        sourceMessageID: current.sourceMessageID,
        targetProjectID: target.id,
        targetDirectory: workspacePrimaryFolder(target),
        title: title().trim() || undefined,
        prompt: cleanPrompt,
        contextNote: contextNote().trim() || undefined,
        sandboxMode: sandboxMode(),
      });
      if (gen !== openGeneration) return;
      const shouldJump = openAfterCreate() && created.status !== "error";
      closeDelegationModal();
      if (shouldJump) {
        jumpToDelegationSession(
          created.targetSessionID,
          created.targetDirectory,
          undefined,
          created.targetProjectID
        );
      }
    } catch (err) {
      if (gen === openGeneration) {
        setError(errorMessageOf(err, t("common.error")));
      }
    } finally {
      if (gen === openGeneration) {
        setSubmitting(false);
      }
    }
  };

  return (
    <Presence when={isOpen()}>
      {(state) => (
        <div
          data-delegation-modal
          data-state={state()}
          class="hoxi-modal-backdrop fixed inset-0 z-[120] flex items-center justify-center bg-black/45 p-4 backdrop-blur-sm"
          onClick={(ev) => {
            if (ev.target === ev.currentTarget && !submitting()) {
              closeDelegationModal();
            }
          }}
        >
          <div
            role="dialog"
            aria-modal="true"
            aria-label={t("delegation.modalTitle")}
            data-state={state()}
            class="hoxi-modal-panel flex max-h-[88vh] w-full max-w-[560px] flex-col overflow-hidden rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] shadow-2xl"
          >
            {/* Header */}
            <div class="flex items-start justify-between gap-3 border-b border-[var(--border-subtle)] px-5 py-4">
              <div class="flex items-start gap-2.5 min-w-0">
                <div class="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-xl border border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)]">
                  <ArrowRightLeft size={15} />
                </div>
                <div class="min-w-0">
                  <h2 class="text-[14px] font-semibold text-[var(--text-primary)]">
                    {t("delegation.modalTitle")}
                  </h2>
                  <p class="mt-0.5 text-[12px] leading-relaxed text-[var(--text-muted)]">
                    {t("delegation.modalSubtitle")}
                  </p>
                </div>
              </div>
              <button
                type="button"
                disabled={submitting()}
                onClick={() => closeDelegationModal()}
                aria-label={t("common.close")}
                class="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                <X size={15} />
              </button>
            </div>

            {/* Body */}
            <div class="flex-1 overflow-y-auto px-5 py-4 space-y-4">
              <Show when={blockMessage() || error()}>
                {(msg) => (
                  <div
                    role="alert"
                    class="flex items-start gap-2 rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] px-3 py-2 text-[12px] text-[var(--danger-text)]"
                  >
                    <AlertCircle size={14} class="mt-0.5 shrink-0" />
                    <span class="min-w-0 flex-1 break-words">{msg()}</span>
                  </div>
                )}
              </Show>

              {/* Target workspace picker */}
              <div class="space-y-1.5">
                <label class="block text-[12px] font-medium text-[var(--text-secondary)]">
                  {t("delegation.targetWorkspaceLabel")}
                </label>
                <Show
                  when={targets().length > 0}
                  fallback={
                    <div class="rounded-xl border border-dashed border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-3 text-[12px] text-[var(--text-muted)]">
                      {t("delegation.targetWorkspaceEmpty")}
                    </div>
                  }
                >
                  <div class="grid max-h-[152px] grid-cols-1 gap-1.5 overflow-y-auto pr-0.5 sm:grid-cols-2">
                    <For each={targets()}>
                      {(ws) => {
                        const selected = () => targetProjectID() === ws.id;
                        const dir = () => workspacePrimaryFolder(ws);
                        return (
                          <button
                            type="button"
                            data-delegation-target={ws.id}
                            onClick={() => setTargetProjectID(ws.id)}
                            class={`flex items-center gap-2 rounded-xl border px-2.5 py-2 text-left transition-colors cursor-pointer ${
                              selected()
                                ? "border-[var(--accent-border)] bg-[var(--accent-surface)]/70 text-[var(--text-primary)]"
                                : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]"
                            }`}
                          >
                            <span
                              class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-md bg-[var(--bg-inset)]"
                              style={{ color: ws.color || "var(--accent-primary)" }}
                            >
                              <Folder size={12} />
                            </span>
                            <div class="min-w-0 flex-1">
                              <div class="truncate text-[12px] font-medium">{ws.name}</div>
                              <div class="truncate font-mono text-[10.5px] text-[var(--text-faint)]">
                                {shortenDir(dir())}
                              </div>
                            </div>
                          </button>
                        );
                      }}
                    </For>
                  </div>
                </Show>
              </div>

              {/* Prompt */}
              <div class="space-y-1.5">
                <label class="block text-[12px] font-medium text-[var(--text-secondary)]">
                  {t("delegation.promptLabel")}
                </label>
                <textarea
                  ref={promptRef}
                  data-delegation-prompt
                  rows={4}
                  value={prompt()}
                  onInput={(ev) => setPrompt(ev.currentTarget.value)}
                  onKeyDown={(ev) => {
                    if ((ev.metaKey || ev.ctrlKey) && ev.key === "Enter" && canSubmit()) {
                      ev.preventDefault();
                      void handleSubmit();
                    }
                  }}
                  placeholder={t("delegation.promptPlaceholder")}
                  class="w-full resize-y rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-2 text-[12.5px] leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-faint)] focus:border-[var(--accent-border)] focus:outline-none"
                />
              </div>

              {/* Optional short title */}
              <div class="space-y-1.5">
                <label class="block text-[12px] font-medium text-[var(--text-secondary)]">
                  {t("delegation.titleLabel")}
                </label>
                <input
                  type="text"
                  data-delegation-title
                  value={title()}
                  onInput={(ev) => setTitle(ev.currentTarget.value)}
                  placeholder={t("delegation.titlePlaceholder")}
                  class="w-full rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12.5px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] focus:border-[var(--accent-border)] focus:outline-none"
                />
              </div>

              {/* Collapsible context note */}
              <div class="space-y-1.5">
                <button
                  type="button"
                  onClick={() => setContextExpanded((v) => !v)}
                  class="inline-flex items-center gap-1 text-[12px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <Show when={contextExpanded()} fallback={<ChevronRight size={13} />}>
                    <ChevronDown size={13} />
                  </Show>
                  <span>
                    {contextExpanded()
                      ? t("delegation.contextNoteToggleHide")
                      : t("delegation.contextNoteToggleShow")}
                  </span>
                </button>
                <Show when={contextExpanded()}>
                  <textarea
                    rows={3}
                    data-delegation-context
                    value={contextNote()}
                    onInput={(ev) => setContextNote(ev.currentTarget.value)}
                    placeholder={t("delegation.contextNotePlaceholder")}
                    class="w-full resize-y rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-2 font-mono text-[11.5px] leading-relaxed text-[var(--text-secondary)] placeholder:text-[var(--text-faint)] focus:border-[var(--accent-border)] focus:outline-none"
                  />
                </Show>
              </div>

              {/* Sandbox mode & post-action option */}
              <div class="space-y-2.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70 p-3">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <span class="inline-flex items-center gap-1.5 text-[12px] font-medium text-[var(--text-secondary)]">
                    <GitBranch size={13} class="text-[var(--accent-primary)]" />
                    <span>{t("delegation.sandboxLabel")}</span>
                  </span>
                  <div class="inline-flex rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-0.5 text-[11.5px]">
                    <button
                      type="button"
                      onClick={() => setSandboxMode("worktree")}
                      class={`rounded-md px-2 py-1 transition-colors cursor-pointer ${
                        sandboxMode() === "worktree"
                          ? "bg-[var(--bg-elevated)] font-medium text-[var(--text-primary)] shadow-xs"
                          : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                      }`}
                    >
                      {t("delegation.sandboxWorktree")}
                    </button>
                    <button
                      type="button"
                      onClick={() => setSandboxMode("local")}
                      class={`rounded-md px-2 py-1 transition-colors cursor-pointer ${
                        sandboxMode() === "local"
                          ? "bg-[var(--bg-elevated)] font-medium text-[var(--text-primary)] shadow-xs"
                          : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                      }`}
                    >
                      {t("delegation.sandboxLocal")}
                    </button>
                  </div>
                </div>

                <label class="flex items-center gap-2 text-[12px] text-[var(--text-secondary)] cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={openAfterCreate()}
                    onChange={(ev) => setOpenAfterCreate(ev.currentTarget.checked)}
                    class="rounded border-[var(--border-strong)] accent-[var(--accent-primary)]"
                  />
                  <span>{t("delegation.openAfterCreate")}</span>
                </label>

                <div class="flex items-start gap-1.5 text-[11px] leading-relaxed text-[var(--text-faint)]">
                  <ShieldCheck size={12.5} class="mt-0.5 shrink-0 text-[var(--ok-text)]" />
                  <span>{t("delegation.boundaryHint")}</span>
                </div>
              </div>
            </div>

            {/* Footer */}
            <div class="flex items-center justify-end gap-2 border-t border-[var(--border-subtle)] px-5 py-3">
              <button
                type="button"
                disabled={submitting()}
                onClick={() => closeDelegationModal()}
                class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3.5 py-1.5 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                {t("common.cancel")}
              </button>
              <button
                type="button"
                data-delegation-submit
                disabled={!canSubmit()}
                onClick={() => void handleSubmit()}
                class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-4 py-1.5 text-[12px] font-medium text-white hover:opacity-90 disabled:opacity-40 disabled:cursor-not-allowed transition-opacity cursor-pointer"
              >
                <Show when={submitting()} fallback={<ArrowRightLeft size={13} />}>
                  <LoaderCircle size={13} class="animate-spin" />
                </Show>
                <span>
                  {submitting()
                    ? t("delegation.submitting")
                    : openAfterCreate()
                      ? t("delegation.submitJump")
                      : t("delegation.submitStay")}
                </span>
              </button>
            </div>
          </div>
        </div>
      )}
    </Presence>
  );
}
