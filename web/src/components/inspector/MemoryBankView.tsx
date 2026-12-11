import { createEffect, createMemo, createSignal, For, onCleanup, Show, untrack } from "solid-js";
import { ArrowUpRight, Brain, Check, Code2, Edit3, Eye, LoaderCircle, Plus, RefreshCw, Save } from "lucide-solid";
import {
  activeDirectory,
  clearMemoryBankDraft,
  errorMessageOf,
  getMemoryBankDraft,
  loadMemoryBankContent,
  promoteSessionMemoryToProject,
  resolveMemoryBankTarget,
  saveMemoryBankContent,
  sessionMemoryFiles,
  setMemoryBankDraft,
  workspace,
  type MemoryBankTarget,
} from "../../store/workspace";
import { t } from "../../i18n";
import MarkdownView, { slugifyHeading } from "../timeline/MarkdownView";

const PROJECT_MEMORY_FILE = ".hoxi/memory/project.md";
const DEFAULT_PROJECT_MEMORY_TEMPLATE = `# Project Memory

- Keep this file concise: it is injected into every coding turn in this repository.
- Architecture boundaries & conventions:
`;

/** Parse the 8-dimension headings out of the memory markdown for a compact index. */
function dimensions(text: string): string[] {
  return text
    .split("\n")
    .filter((l) => /^##\s+/.test(l.trim()))
    .map((l) => l.replace(/^##\s+/, "").trim());
}

export default function MemoryBankView() {
  const [scope, setScope] = createSignal<"session" | "project">("session");
  const [content, setContent] = createSignal("");
  const [loadedTargetKey, setLoadedTargetKey] = createSignal("");
  const [editingTarget, setEditingTarget] = createSignal<MemoryBankTarget | null>(null);
  const [draftValue, setDraftValue] = createSignal("");
  const [loading, setLoading] = createSignal(false);
  const [saving, setSaving] = createSignal(false);
  const [promoting, setPromoting] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [notice, setNotice] = createSignal<string | null>(null);
  const [viewMode, setViewMode] = createSignal<"preview" | "source" | "edit">("preview");
  let scrollRef: HTMLDivElement | undefined;
  let noticeTimer: ReturnType<typeof setTimeout> | undefined;

  const clearNoticeTimer = () => {
    if (noticeTimer !== undefined) {
      clearTimeout(noticeTimer);
      noticeTimer = undefined;
    }
  };
  onCleanup(() => {
    clearNoticeTimer();
    requestGen++;
  });

  const showNotice = (msg: string, ms: number) => {
    clearNoticeTimer();
    setNotice(msg);
    noticeTimer = setTimeout(() => {
      noticeTimer = undefined;
      setNotice(null);
    }, ms);
  };

  const currentTarget = createMemo(() =>
    resolveMemoryBankTarget(scope(), activeDirectory(), workspace.activeSessionID)
  );

  const activeFile = createMemo(() =>
    scope() === "session" && workspace.activeSessionID
      ? sessionMemoryFiles(workspace.activeSessionID)[0]
      : PROJECT_MEMORY_FILE
  );

  let requestGen = 0;

  const load = async (target: MemoryBankTarget = currentTarget()) => {
    const gen = ++requestGen;
    const rawDir = activeDirectory();
    setLoading(true);
    setError(null);
    if (loadedTargetKey() !== target.key) {
      setContent("");
      clearNoticeTimer();
      setNotice(null);
    }
    const activeEdit = editingTarget();
    if (activeEdit && activeEdit.key !== target.key) {
      setEditingTarget(null);
      setDraftValue("");
      if (viewMode() === "edit") {
        setViewMode("preview");
      }
    }
    try {
      const res = await loadMemoryBankContent({
        scope: target.scope,
        rawDirectory: rawDir,
        sessionID: target.sessionID || null,
      });
      if (gen !== requestGen || currentTarget().key !== target.key) return;
      setLoadedTargetKey(target.key);
      const stillEditingSameTarget =
        viewMode() === "edit" && editingTarget()?.key === target.key;
      if (res.found && res.content.trim()) {
        setContent(res.content);
        if (!stillEditingSameTarget) {
          if (viewMode() === "edit") setViewMode("preview");
          setEditingTarget(null);
        }
        return;
      }
      setContent("");
      if (!stillEditingSameTarget) {
        setError(
          target.scope === "project" ? t("inspector.memory.notFound") : t("inspector.memory.empty")
        );
      }
    } finally {
      if (gen === requestGen) {
        setLoading(false);
      }
    }
  };

  const handleStartEdit = (initialTemplate?: string) => {
    const target = currentTarget();
    if (loading()) return;
    if (target.scope === "session" && !target.sessionID) return;
    const savedDraft = getMemoryBankDraft(target.key);
    const base = initialTemplate ?? savedDraft ?? content();
    setEditingTarget(target);
    setDraftValue(base);
    setMemoryBankDraft(target.key, base);
    setError(null);
    clearNoticeTimer();
    setNotice(null);
    setViewMode("edit");
  };

  const handleUpdateDraft = (next: string) => {
    const edit = editingTarget();
    const active = currentTarget();
    if (!edit || edit.key !== active.key) return;
    setDraftValue(next);
    setMemoryBankDraft(edit.key, next);
  };

  const handleCancelEdit = () => {
    const edit = editingTarget();
    if (edit) {
      clearMemoryBankDraft(edit.key);
    }
    setEditingTarget(null);
    setViewMode("preview");
  };

  const canSave = createMemo(() => {
    const edit = editingTarget();
    const active = currentTarget();
    if (saving() || loading()) return false;
    if (!edit || edit.key !== active.key) return false;
    if (active.scope === "session" && !active.sessionID) return false;
    return true;
  });

  const handleSave = async () => {
    const edit = editingTarget();
    const active = currentTarget();
    if (!canSave() || !edit || edit.key !== active.key) return;
    const saveGen = requestGen;
    const bodyText = draftValue();
    setSaving(true);
    setError(null);
    clearNoticeTimer();
    setNotice(null);
    try {
      const res = await saveMemoryBankContent({
        scope: edit.scope,
        content: bodyText,
        directory: edit.directory,
        sessionID: edit.sessionID || null,
      });
      clearMemoryBankDraft(edit.key);
      if (saveGen !== requestGen || currentTarget().key !== edit.key) return;
      setContent(res.content ?? bodyText);
      setLoadedTargetKey(edit.key);
      setEditingTarget(null);
      setViewMode("preview");
      showNotice(t("inspector.memory.savedNotice"), 3000);
    } catch (err: any) {
      if (saveGen === requestGen && currentTarget().key === edit.key) {
        setError(errorMessageOf(err, t("common.error")));
      }
    } finally {
      setSaving(false);
    }
  };

  const handlePromote = async () => {
    const target = currentTarget();
    if (
      target.scope !== "session" ||
      !target.sessionID ||
      promoting() ||
      loading() ||
      loadedTargetKey() !== target.key
    ) {
      return;
    }
    const promoteGen = requestGen;
    setPromoting(true);
    setError(null);
    clearNoticeTimer();
    setNotice(null);
    try {
      const res = await promoteSessionMemoryToProject({
        sessionID: target.sessionID,
        directory: target.directory,
      });
      if (promoteGen !== requestGen || currentTarget().key !== target.key) return;
      showNotice(t("inspector.memory.promotedNotice", { count: res.addedCount }), 3500);
    } catch (err: any) {
      if (promoteGen === requestGen && currentTarget().key === target.key) {
        setError(errorMessageOf(err, t("common.error")));
      }
    } finally {
      setPromoting(false);
    }
  };

  createEffect(() => {
    if (!workspace.inspectorOpen || workspace.inspectorTab !== "memory") return;
    const target = currentTarget();
    const sid = target.scope === "session" ? target.sessionID : "";
    void (sid ? workspace.sessionFinishedAt[sid] : 0);
    untrack(() => {
      void load(target);
    });
  });

  const dims = createMemo(() => dimensions(content()));
  let scopePhase = false;
  const memoryEnterClass = createMemo(() => {
    void scope();
    void workspace.activeSessionID;
    scopePhase = !scopePhase;
    return scopePhase ? "hoxi-view-enter-a" : "hoxi-view-enter-b";
  });

  const handleJumpDimension = (dim: string) => {
    const slug = slugifyHeading(dim);
    if (viewMode() !== "preview") {
      setViewMode("preview");
    }
    requestAnimationFrame(() => {
      const target = scrollRef?.querySelector<HTMLElement>(
        `[data-heading-slug="${CSS.escape(slug)}"]`
      );
      target?.scrollIntoView({ behavior: "smooth", block: "start" });
    });
  };

  return (
    <div class="flex flex-col h-full">
      <div class="shrink-0 flex items-center justify-between gap-2 px-2.5 pt-1.5 pb-1">
        <div class="flex items-center gap-1.5 min-w-0">
          <Brain size={13} class="text-[var(--accent-primary)] shrink-0" />
          <div class="inline-flex rounded-lg bg-[var(--bg-inset)] p-0.5 text-[12px]">
            <button
              type="button"
              onClick={() => setScope("session")}
              class={`hoxi-press rounded-md px-2 py-0.5 font-medium cursor-pointer ${
                scope() === "session"
                  ? "bg-[var(--bg-panel)] text-[var(--text-primary)] shadow-2xs"
                  : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              }`}
            >
              {t("inspector.memory.sessionMemoryTab")}
            </button>
            <button
              type="button"
              onClick={() => setScope("project")}
              class={`hoxi-press rounded-md px-2 py-0.5 font-medium cursor-pointer ${
                scope() === "project"
                  ? "bg-[var(--bg-panel)] text-[var(--text-primary)] shadow-2xs"
                  : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              }`}
            >
              {t("inspector.memory.projectMemoryTab")}
            </button>
          </div>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <Show when={scope() === "session" && content() && !error() && workspace.activeSessionID}>
            <button
              type="button"
              disabled={promoting()}
              onClick={() => void handlePromote()}
              title={t("inspector.memory.promoteToProjectTooltip")}
              class="hoxi-press inline-flex items-center gap-1 rounded-md border border-[var(--accent-border)] bg-[var(--accent-surface)]/70 px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-45 cursor-pointer"
            >
              <Show
                when={!promoting()}
                fallback={<LoaderCircle size={11} class="animate-spin" />}
              >
                <ArrowUpRight size={11} />
              </Show>
              <span>{t("inspector.memory.promoteToProjectBtn")}</span>
            </button>
          </Show>
          <Show when={(content() && !error()) || viewMode() === "edit"}>
            <div class="inline-flex items-center rounded-md bg-[var(--bg-inset)] p-0.5">
              <button
                type="button"
                onClick={() => setViewMode("preview")}
                class={`hoxi-press inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] cursor-pointer ${
                  viewMode() === "preview"
                    ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                }`}
                title={t("inspector.files.previewMode")}
              >
                <Eye size={11} />
                <span>{t("inspector.files.previewMode")}</span>
              </button>
              <button
                type="button"
                onClick={() => setViewMode("source")}
                class={`hoxi-press inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] cursor-pointer ${
                  viewMode() === "source"
                    ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                }`}
                title={t("inspector.files.sourceMode")}
              >
                <Code2 size={11} />
                <span>{t("inspector.files.sourceMode")}</span>
              </button>
              <button
                type="button"
                onClick={() => handleStartEdit()}
                class={`hoxi-press inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] cursor-pointer ${
                  viewMode() === "edit"
                    ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                }`}
                title={t("inspector.memory.editMode")}
              >
                <Edit3 size={11} />
                <span>{t("inspector.memory.editMode")}</span>
              </button>
            </div>
          </Show>
          <button
            class="hoxi-press shrink-0 rounded-md p-1 text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            onClick={() => void load()}
            title={`${t("inspector.memory.reload")} (${activeFile()})`}
          >
            <RefreshCw size={13} class={loading() ? "animate-spin" : ""} />
          </button>
        </div>
      </div>

      <div
        ref={scrollRef}
        data-markdown-reader-root="true"
        class={`inspector-scroll flex-1 min-h-0 overflow-y-auto px-3 py-2 space-y-2.5 ${memoryEnterClass()}`}
      >
        <Show when={notice()}>
          <div class="flex items-center gap-1.5 rounded-lg border border-[var(--ok)]/30 bg-[var(--ok-surface)] px-2.5 py-1.5 text-[11.5px] text-[var(--ok-text)]">
            <Check size={12} class="shrink-0" />
            <span>{notice()}</span>
          </div>
        </Show>

        <Show when={dims().length > 0 && viewMode() !== "edit"}>
          <div class="flex flex-wrap gap-1">
            <For each={dims()}>
              {(d) => (
                <button
                  type="button"
                  onClick={() => handleJumpDimension(d)}
                  class="hoxi-press rounded-md bg-[var(--bg-inset)] hover:bg-[var(--accent-surface)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-secondary)] hover:text-[var(--accent-primary)] transition-colors cursor-pointer"
                >
                  {d}
                </button>
              )}
            </For>
          </div>
        </Show>

        <Show when={error() && viewMode() !== "edit"}>
          <div class="rounded-xl bg-[var(--bg-inset)]/60 px-3 py-6 text-center text-[12px] text-[var(--text-muted)] space-y-2.5">
            <div>{error()}</div>
            <Show when={scope() === "project"}>
              <div>
                <button
                  type="button"
                  onClick={() => handleStartEdit(DEFAULT_PROJECT_MEMORY_TEMPLATE)}
                  class="hoxi-press inline-flex items-center gap-1 rounded-lg bg-[var(--accent-primary)] px-3 py-1.5 text-[11.5px] font-medium text-[var(--accent-foreground)] hover:opacity-90 cursor-pointer"
                >
                  <Plus size={12} />
                  <span>{t("inspector.memory.createProjectMemoryBtn")}</span>
                </button>
              </div>
            </Show>
          </div>
        </Show>

        <Show when={viewMode() === "edit" && editingTarget()?.key === currentTarget().key}>
          <div class="flex flex-col gap-2">
            <textarea
              value={draftValue()}
              onInput={(e) => handleUpdateDraft(e.currentTarget.value)}
              placeholder={t("inspector.memory.editorPlaceholder")}
              rows={16}
              class="w-full rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)]/70 p-3 font-mono text-[12px] leading-relaxed text-[var(--text-primary)] outline-none focus:border-[var(--accent-border)] resize-y"
            />
            <div class="flex items-center justify-end gap-1.5">
              <button
                type="button"
                disabled={saving()}
                onClick={handleCancelEdit}
                class="hoxi-press rounded-lg border border-[var(--border-subtle)] px-2.5 py-1 text-[11.5px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                {t("inspector.memory.cancelEdit")}
              </button>
              <button
                type="button"
                disabled={!canSave()}
                onClick={() => void handleSave()}
                class="hoxi-press inline-flex items-center gap-1 rounded-lg bg-[var(--accent-primary)] px-3 py-1 text-[11.5px] font-semibold text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-45 cursor-pointer"
              >
                <Show
                  when={!saving()}
                  fallback={<LoaderCircle size={12} class="animate-spin" />}
                >
                  <Save size={12} />
                </Show>
                <span>
                  {saving() ? t("inspector.memory.saving") : t("inspector.memory.save")}
                </span>
              </button>
            </div>
          </div>
        </Show>

        <Show when={content() && !error() && viewMode() !== "edit"}>
          <Show
            when={viewMode() === "preview"}
            fallback={
              <pre
                class="rounded-xl bg-[var(--bg-inset)]/60 p-3 font-mono leading-relaxed text-[var(--text-secondary)] whitespace-pre-wrap break-words selectable-text"
                style={{ "font-size": "var(--app-code-text-size)" }}
              >
                {content()}
              </pre>
            }
          >
            <div class="px-0.5 py-1">
              <MarkdownView
                content={content()}
                density="document"
                baseFilePath={activeFile()}
                readOnly
              />
            </div>
          </Show>
        </Show>

        <Show when={loading() && !content()}>
          <div class="flex items-center justify-center py-8 text-[var(--text-muted)]">
            <LoaderCircle size={16} class="animate-spin" />
          </div>
        </Show>
      </div>
    </div>
  );
}
