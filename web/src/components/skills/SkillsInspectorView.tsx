// web/src/components/skills/SkillsInspectorView.tsx
import { createEffect, createMemo, createSignal, For, Show } from "solid-js";
import {
  AlertCircle,
  ArrowLeft,
  Check,
  Code2,
  Eye,
  EyeOff,
  FileCode2,
  Info,
  LoaderCircle,
  RefreshCw,
  Search,
} from "lucide-solid";
import { t } from "../../i18n";
import type { SkillDescriptor, SkillSource } from "../../services/api";
import {
  activeDirectory,
  getComposerSkill,
  hiddenSkillNames,
  isSkillHidden,
  isSkillUnavailable,
  loadSkillDetail,
  loadSkillMarketplace,
  loadSkillsCatalog,
  openFileInInspector,
  selectComposerSkill,
  sessionRuntimeForID,
  setComposerSkillNotice,
  skillExposureReason,
  skillsStore,
  toggleSkillHidden,
  workspace,
} from "../../store/workspace";
import { invalidateComposerSkillsAutocompleteCache } from "../timeline/composer-autocomplete";
import MarkdownView from "../timeline/MarkdownView";
import SkillsMarketplaceView from "./SkillsMarketplaceView";
import SkillExposureBadge from "./SkillExposureBadge";

const SOURCE_ORDER: SkillSource[] = ["project", "user", "builtin", "external"];

function sourceLabel(source: SkillSource): string {
  switch (source) {
    case "project":
      return t("skills.sourceProject");
    case "user":
      return t("skills.sourceUser");
    case "builtin":
      return t("skills.sourceBuiltin");
    case "external":
      return t("skills.sourceExternal");
  }
}

function sourceBadgeClass(source: SkillSource): string {
  switch (source) {
    case "project":
      return "bg-emerald-500/10 text-emerald-500";
    case "user":
      return "bg-sky-500/10 text-sky-500";
    case "builtin":
      return "bg-[var(--accent-surface)] text-[var(--accent-text)]";
    case "external":
      return "bg-amber-500/10 text-amber-500";
  }
}

export default function SkillsInspectorView(props: { alwaysActive?: boolean }) {
  const [query, setQuery] = createSignal("");
  const [showHidden, setShowHidden] = createSignal(false);
  const [showRefreshHint, setShowRefreshHint] = createSignal(false);
  const [tab, setTab] = createSignal<"local" | "marketplace">("local");
  const [skillViewMode, setSkillViewMode] = createSignal<"preview" | "source">("preview");

  const sessionID = () => workspace.activeSessionID;
  const directory = () => activeDirectory() || workspace.rootDir || "";
  const runtime = () => sessionRuntimeForID(sessionID());
  const selectedInComposer = createMemo(() => getComposerSkill(sessionID()));

  createEffect(() => {
    if (!props.alwaysActive && (!workspace.inspectorOpen || workspace.inspectorTab !== "skills")) {
      return;
    }
    const sid = sessionID();
    const dir = directory();
    const rt = runtime();
    void loadSkillsCatalog({ sessionID: sid, directory: dir, runtime: rt });
  });

  const hiddenCount = createMemo(() => {
    const hidden = new Set(hiddenSkillNames());
    return skillsStore.skills.filter(
      (item) => hidden.has(item.key) || hidden.has(item.name)
    ).length;
  });

  const filteredGroups = createMemo(() => {
    const q = query().trim().toLowerCase();
    const includeHidden = showHidden();
    const all = skillsStore.skills.filter((item) => {
      if (!includeHidden && (isSkillHidden(item.key) || isSkillHidden(item.name))) {
        return false;
      }
      if (!q) return true;
      return (
        item.name.toLowerCase().includes(q) ||
        (item.description || "").toLowerCase().includes(q) ||
        (item.sourceLabel || "").toLowerCase().includes(q)
      );
    });
    return SOURCE_ORDER.map((source) => ({
      source,
      items: all.filter((item) => item.source === source),
    })).filter((g) => g.items.length > 0);
  });

  const handleRefresh = async () => {
    if (tab() === "marketplace") {
      await loadSkillMarketplace({ forceRefresh: true });
      return;
    }
    invalidateComposerSkillsAutocompleteCache();
    setShowRefreshHint(true);
    await loadSkillsCatalog({
      sessionID: sessionID(),
      directory: directory(),
      runtime: runtime(),
      forceRefresh: true,
    });
    const activeKey = skillsStore.selectedKey;
    if (activeKey) {
      await loadSkillDetail(activeKey, {
        sessionID: sessionID(),
        directory: directory(),
        runtime: runtime(),
        forceRefresh: true,
      });
    }
  };

  const refreshing = () =>
    tab() === "marketplace" ? skillsStore.marketplaceLoading : skillsStore.loading;

  const handleToggleComposerSkill = (item: SkillDescriptor) => {
    const sid = sessionID();
    const current = selectedInComposer();
    if (current?.key === item.key) {
      selectComposerSkill(sid, null);
    } else if (isSkillUnavailable(item)) {
      setComposerSkillNotice(
        sid,
        t("skills.unavailableSelection", { name: item.name, reason: skillExposureReason(item) })
      );
    } else {
      selectComposerSkill(sid, { key: item.key, name: item.name }, item);
      setComposerSkillNotice(sid, null);
    }
  };

  const handleOpenSkillDetail = (item: SkillDescriptor) => {
    void loadSkillDetail(item.key, {
      sessionID: sessionID(),
      directory: directory(),
      runtime: runtime(),
    });
  };

  return (
    <div class="flex h-full w-full flex-col overflow-hidden">
      {/* Header Bar */}
      <div class="shrink-0 px-2.5 pt-1.5 pb-1 space-y-2">
        <div class="flex items-center justify-between gap-2">
          <div class="inline-flex items-center rounded-lg bg-[var(--bg-inset)] p-0.5 text-[11.5px]">
            <button
              type="button"
              onClick={() => setTab("local")}
              class={`rounded-md px-2 py-0.5 font-medium transition-colors cursor-pointer ${
                tab() === "local"
                  ? "bg-[var(--bg-panel)] text-[var(--text-primary)] shadow-2xs"
                  : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              }`}
            >
              {t("skills.tabLocal")}
            </button>
            <button
              type="button"
              onClick={() => setTab("marketplace")}
              class={`rounded-md px-2 py-0.5 font-medium transition-colors cursor-pointer ${
                tab() === "marketplace"
                  ? "bg-[var(--bg-panel)] text-[var(--text-primary)] shadow-2xs"
                  : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              }`}
            >
              {t("skills.tabMarketplace")}
            </button>
          </div>
          <div class="flex items-center gap-1">
            <Show when={tab() === "local" && hiddenCount() > 0}>
              <button
                type="button"
                onClick={() => setShowHidden((v) => !v)}
                class={`inline-flex items-center gap-1 rounded-md px-2 py-1 text-[11px] transition-colors cursor-pointer ${
                  showHidden()
                    ? "bg-[var(--accent-surface)] text-[var(--accent-text)]"
                    : "text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                }`}
                title={
                  showHidden()
                    ? t("skills.hideHidden")
                    : t("skills.showHidden", { count: hiddenCount() })
                }
              >
                <Show when={showHidden()} fallback={<EyeOff size={12} />}>
                  <Eye size={12} />
                </Show>
                <span>
                  {showHidden()
                    ? t("skills.hideHidden")
                    : t("skills.showHidden", { count: hiddenCount() })}
                </span>
              </button>
            </Show>
            <button
              type="button"
              onClick={() => void handleRefresh()}
              disabled={refreshing()}
              class="inline-flex h-6 w-6 items-center justify-center rounded-md text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-50 transition-colors cursor-pointer"
              title={refreshing() ? t("skills.refreshing") : t("skills.refresh")}
              aria-label={t("skills.refresh")}
            >
              <RefreshCw size={12} class={refreshing() ? "animate-spin" : ""} />
            </button>
          </div>
        </div>

        <Show when={tab() === "local" && skillsStore.supported && !skillsStore.selectedKey}>
          <div class="relative flex items-center">
            <Search size={13} class="absolute left-2.5 text-[var(--text-faint)] pointer-events-none" />
            <input
              type="text"
              value={query()}
              onInput={(e) => setQuery(e.currentTarget.value)}
              placeholder={t("skills.searchPlaceholder")}
              class="w-full rounded-lg border border-transparent bg-[var(--bg-inset)] pl-8 pr-3 py-1.5 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none transition-colors focus:border-[var(--accent-border)] focus:bg-[var(--bg-panel)]"
            />
          </div>
        </Show>

        <Show when={tab() === "local" && showRefreshHint()}>
          <div class="flex items-start justify-between gap-2 rounded-lg bg-[var(--bg-inset)] px-2.5 py-1.5 text-[11px] text-[var(--text-muted)]">
            <div class="flex items-start gap-1.5 min-w-0">
              <Info size={12} class="mt-0.5 shrink-0 text-[var(--accent-primary)]" />
              <span>{t("skills.cacheNotice")}</span>
            </div>
            <button
              type="button"
              onClick={() => setShowRefreshHint(false)}
              class="shrink-0 text-[var(--text-faint)] hover:text-[var(--text-primary)] cursor-pointer"
              aria-label={t("common.close")}
            >
              ×
            </button>
          </div>
        </Show>
      </div>

      {/* Body */}
      <div class="flex-1 min-h-0 overflow-y-auto px-2.5 py-2">
        <Show when={tab() === "marketplace"} fallback={
        <Show
          when={!skillsStore.loading || skillsStore.skills.length > 0}
          fallback={
            <div class="flex flex-col items-center justify-center py-12 text-xs text-[var(--text-muted)] gap-2">
              <LoaderCircle size={18} class="animate-spin text-[var(--accent-primary)]" />
              <span>{t("skills.loadingCatalog")}</span>
            </div>
          }
        >
          <Show
            when={!skillsStore.error}
            fallback={
              <div class="rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] p-3 text-xs text-[var(--danger-text)] flex items-start gap-2">
                <AlertCircle size={15} class="shrink-0 mt-0.5" />
                <span>{skillsStore.error}</span>
              </div>
            }
          >
            <Show
              when={skillsStore.supported}
              fallback={
                <div class="rounded-xl bg-[var(--bg-inset)]/60 p-4 text-center space-y-1.5">
                  <div class="text-xs font-semibold text-[var(--text-primary)]">
                    {t("skills.unsupportedTitle", { runtime: skillsStore.runtime })}
                  </div>
                  <p class="text-[12px] leading-relaxed text-[var(--text-muted)]">
                    {t("skills.unsupportedDesc")}
                  </p>
                </div>
              }
            >
              {/* Detail View */}
              <Show
                when={skillsStore.selectedKey}
                fallback={
                  <Show
                    when={skillsStore.skills.length > 0}
                    fallback={
                      <div class="rounded-xl bg-[var(--bg-inset)]/60 p-4 text-center space-y-1.5">
                        <div class="text-xs font-semibold text-[var(--text-primary)]">
                          {t("skills.emptyCatalog")}
                        </div>
                      </div>
                    }
                  >
                    <Show
                      when={filteredGroups().length > 0}
                      fallback={
                        <div class="py-8 text-center text-xs text-[var(--text-muted)]">
                          {t("skills.emptyFiltered")}
                        </div>
                      }
                    >
                      <div class="space-y-4">
                        <For each={filteredGroups()}>
                          {(group) => (
                            <div class="space-y-1.5">
                              <div class="flex items-center justify-between px-1">
                                <span class="text-[11px] font-semibold uppercase tracking-wider text-[var(--text-faint)]">
                                  {sourceLabel(group.source)}
                                </span>
                                <span class="text-[11px] font-mono text-[var(--text-faint)]">
                                  {group.items.length}
                                </span>
                              </div>
                              <div class="space-y-1.5">
                                <For each={group.items}>
                                  {(item) => {
                                    const isSelected = () => selectedInComposer()?.key === item.key;
                                    const hidden = () => isSkillHidden(item.key);
                                    return (
                                      <div
                                        class={`group rounded-xl p-2.5 transition-colors ${
                                          isSelected()
                                            ? "bg-[var(--accent-surface)]/45 ring-1 ring-[var(--accent-border)]"
                                            : "bg-[var(--bg-inset)]/55 hover:bg-[var(--bg-inset)]"
                                        } ${hidden() ? "opacity-60" : ""}`}
                                      >
                                        <div class="flex items-start justify-between gap-2">
                                          <button
                                            type="button"
                                            onClick={() => handleOpenSkillDetail(item)}
                                            title={item.sourceLabel || undefined}
                                            class="min-w-0 flex-1 text-left cursor-pointer"
                                          >
                                            <div class="flex items-center gap-1.5 flex-wrap">
                                              <span class="font-mono text-xs font-semibold text-[var(--text-primary)] group-hover:text-[var(--accent-primary)] truncate">
                                                /{item.name}
                                              </span>
                                              <SkillExposureBadge item={item} />
                                            </div>
                                            <Show when={item.description}>
                                              <p class="mt-1 line-clamp-2 text-[11.5px] leading-relaxed text-[var(--text-secondary)]">
                                                {item.description}
                                              </p>
                                            </Show>
                                          </button>

                                          <div class="flex items-center gap-1 shrink-0">
                                            <button
                                              type="button"
                                              onClick={() => {
                                                toggleSkillHidden(item.key);
                                                invalidateComposerSkillsAutocompleteCache();
                                              }}
                                              class="rounded-md p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                                              title={
                                                hidden()
                                                  ? t("skills.unhideFromList")
                                                  : t("skills.hideFromList")
                                              }
                                            >
                                              <Show when={hidden()} fallback={<Eye size={13} />}>
                                                <EyeOff size={13} />
                                              </Show>
                                            </button>
                                            <button
                                              type="button"
                                              onClick={() => handleToggleComposerSkill(item)}
                                              title={
                                                isSelected()
                                                  ? t("skills.removeFromComposer")
                                                  : t("skills.selectInComposer")
                                              }
                                              class={`inline-flex items-center gap-1 rounded-lg px-2 py-1 text-[11px] font-medium transition-colors cursor-pointer ${
                                                isSelected()
                                                  ? "bg-[var(--accent-primary)] text-[var(--accent-foreground)]"
                                                  : "bg-[var(--bg-panel)] text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                                              }`}
                                            >
                                              <Show when={isSelected()}>
                                                <Check size={11} />
                                              </Show>
                                              <span>
                                                {isSelected()
                                                  ? t("skills.selectedShort")
                                                  : t("skills.useShort")}
                                              </span>
                                            </button>
                                          </div>
                                        </div>
                                      </div>
                                    );
                                  }}
                                </For>
                              </div>
                            </div>
                          )}
                        </For>
                      </div>
                    </Show>
                  </Show>
                }
              >
                <div class="space-y-3">
                  <button
                    type="button"
                    onClick={() => void loadSkillDetail("")}
                    class="inline-flex items-center gap-1.5 text-xs font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    <ArrowLeft size={13} />
                    <span>{t("skills.title")}</span>
                  </button>

                  <Show
                    when={!skillsStore.detailLoading}
                    fallback={
                      <div class="flex items-center justify-center py-10 text-xs text-[var(--text-muted)] gap-2">
                        <LoaderCircle size={16} class="animate-spin text-[var(--accent-primary)]" />
                        <span>{t("skills.loadingDetail")}</span>
                      </div>
                    }
                  >
                    <Show
                      when={!skillsStore.detailError && skillsStore.detail}
                      fallback={
                        <div class="rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] p-3 text-xs text-[var(--danger-text)]">
                          {skillsStore.detailError}
                        </div>
                      }
                    >
                      {(detail) => {
                        const isSelected = () => selectedInComposer()?.key === detail().key;
                        return (
                          <div class="space-y-3">
                            <div class="rounded-xl bg-[var(--bg-inset)]/60 p-3 space-y-2.5">
                              <div class="flex items-start justify-between gap-2">
                                <div class="min-w-0">
                                  <div class="flex items-center gap-1.5 flex-wrap">
                                    <span class="font-mono text-[13px] font-semibold text-[var(--text-primary)]">
                                      /{detail().name}
                                    </span>
                                    <span
                                      class={`rounded-md px-1.5 py-0.5 text-[11px] font-medium ${sourceBadgeClass(
                                        detail().source
                                      )}`}
                                    >
                                      {sourceLabel(detail().source)}
                                    </span>
                                    <SkillExposureBadge item={detail()} />
                                  </div>
                                  <Show when={skillExposureReason(detail())}>
                                    <p class="mt-1 text-[11px] leading-relaxed text-[var(--text-muted)]">
                                      {skillExposureReason(detail())}
                                    </p>
                                  </Show>
                                  <Show when={detail().description}>
                                    <p class="mt-1 text-xs leading-relaxed text-[var(--text-secondary)]">
                                      {detail().description}
                                    </p>
                                  </Show>
                                </div>
                                <button
                                  type="button"
                                  onClick={() => handleToggleComposerSkill(detail())}
                                  title={
                                    isSelected()
                                      ? t("skills.removeFromComposer")
                                      : t("skills.selectInComposer")
                                  }
                                  class={`shrink-0 inline-flex items-center gap-1 rounded-lg px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                                    isSelected()
                                      ? "bg-[var(--accent-primary)] text-[var(--accent-foreground)]"
                                      : "bg-[var(--bg-panel)] text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                                  }`}
                                >
                                  <Show when={isSelected()}>
                                    <Check size={12} />
                                  </Show>
                                  <span>
                                    {isSelected()
                                      ? t("skills.selectedShort")
                                      : t("skills.useShort")}
                                  </span>
                                </button>
                              </div>

                              <Show when={detail().sourceLabel || (detail().canOpenLocation && detail().location && detail().source === "project")}>
                                <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5 text-[11px] text-[var(--text-muted)]">
                                  <Show when={detail().sourceLabel}>
                                    <span
                                      class="font-mono truncate max-w-full"
                                      title={
                                        detail().contentDigest
                                          ? `${detail().sourceLabel}\n${t("skills.digestLabel")}: ${detail().contentDigest!.slice(0, 8)}`
                                          : detail().sourceLabel
                                      }
                                    >
                                      {detail().sourceLabel}
                                    </span>
                                  </Show>
                                  <Show when={detail().canOpenLocation && detail().location && detail().source === "project"}>
                                    <button
                                      type="button"
                                      onClick={() =>
                                        openFileInInspector(detail().sourceLabel || detail().location!)
                                      }
                                      class="shrink-0 inline-flex items-center gap-1 rounded-md bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                                    >
                                      <FileCode2 size={11} />
                                      <span>{t("skills.openFile")}</span>
                                    </button>
                                  </Show>
                                </div>
                              </Show>
                            </div>

                            <div class="space-y-1.5">
                              <div class="flex items-center justify-between gap-2 px-1">
                                <span
                                  class="inline-flex items-center gap-1 text-[11px] font-semibold uppercase tracking-wider text-[var(--text-faint)]"
                                  title={t("skills.permissionNotice")}
                                >
                                  <span>{t("skills.contentLabel")}</span>
                                  <Info size={11} class="shrink-0 opacity-75" />
                                </span>
                                <div class="inline-flex items-center rounded-md bg-[var(--bg-inset)] p-0.5">
                                  <button
                                    type="button"
                                    onClick={() => setSkillViewMode("preview")}
                                    class={`hoxi-press inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] cursor-pointer ${
                                      skillViewMode() === "preview"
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
                                    onClick={() => setSkillViewMode("source")}
                                    class={`hoxi-press inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] cursor-pointer ${
                                      skillViewMode() === "source"
                                        ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                                        : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                                    }`}
                                    title={t("inspector.files.sourceMode")}
                                  >
                                    <Code2 size={11} />
                                    <span>{t("inspector.files.sourceMode")}</span>
                                  </button>
                                </div>
                              </div>
                              <Show
                                when={skillViewMode() === "preview"}
                                fallback={
                                  <pre class="max-h-[420px] overflow-auto rounded-xl bg-[var(--bg-inset)]/60 p-3 font-mono text-[12px] leading-relaxed text-[var(--text-primary)] whitespace-pre-wrap break-words selectable-text">
                                    {detail().content}
                                  </pre>
                                }
                              >
                                <div
                                  data-markdown-reader-root="true"
                                  class="max-h-[460px] overflow-auto px-1 py-1"
                                >
                                  <MarkdownView
                                    content={detail().content || ""}
                                    density="document"
                                    baseFilePath={detail().sourceLabel || detail().location}
                                    readOnly
                                  />
                                </div>
                              </Show>
                            </div>
                          </div>
                        );
                      }}
                    </Show>
                  </Show>
                </div>
              </Show>
            </Show>
          </Show>
        </Show>
        }>
          <SkillsMarketplaceView />
        </Show>
      </div>
    </div>
  );
}
