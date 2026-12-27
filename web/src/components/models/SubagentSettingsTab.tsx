// web/src/components/models/SubagentSettingsTab.tsx
import { createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import {
  Bot,
  Check,
  LoaderCircle,
  Plus,
  Search,
  ShieldAlert,
  Users,
} from "lucide-solid";
import {
  applyEconomyModelToReadOnlySubagents,
  canDelegateSubagentsInSession,
  closeSettingsModal,
  createSubagent,
  deleteSubagent,
  displaySubagentDescription,
  effectiveAllowedSubagents,
  fetchGlobalConfig,
  getSubagentProviderModelGroups,
  isReservedAgentID,
  legacySubagentModel,
  listSessionDelegatableSubagents,
  loadAgents,
  migrateLegacySubagentModel,
  recommendEconomySubagentModel,
  refreshSubagentCatalog,
  readDelegationPolicy,
  readGlobalTaskPolicy,
  readSubagents,
  selectComposerSubagent,
  setDelegationPolicy,
  setGlobalTaskPolicy,
  updateSubagent,
  workspace,
  type DelegationPolicy,
  type SubagentEntry,
  type TaskPermissionMode,
} from "../../store/workspace";
import { locale, t } from "../../i18n";
import { resolveSurfacePrimaryModes, surfaceExtension } from "../layout/surface-extension";
import { HelpTip } from "../settings/setting-controls";
import ModelRolePicker from "./ModelRolePicker";
import { SubagentRosterCard } from "./SubagentRosterCard";

type SaveState = { id: string; ok: boolean } | null;

const GLOBAL_POLICIES: Array<TaskPermissionMode | "inherit"> = ["inherit", "allow", "ask", "deny"];

function delegationSelectValue(policy: DelegationPolicy): string {
  if (policy.kind === "all") return policy.action;
  return policy.kind;
}

function globalPolicyLabel(policy: TaskPermissionMode | "inherit"): string {
  if (policy === "inherit") return t("models.subagentsPolicyInherit");
  if (policy === "allow") return t("models.subagentsPolicyAllow");
  if (policy === "ask") return t("models.subagentsPolicyAsk");
  return t("models.subagentsPolicyDeny");
}

export default function SubagentSettingsTab() {
  const [savingId, setSavingId] = createSignal<string | null>(null);
  const [feedback, setFeedback] = createSignal<SaveState>(null);
  const [expandedPrompts, setExpandedPrompts] = createSignal<Record<string, boolean>>({});
  const [allowlistOpen, setAllowlistOpen] = createSignal<Record<string, boolean>>({});
  const [legacyDismissed, setLegacyDismissed] = createSignal(false);
  const [editingId, setEditingId] = createSignal<string | null>(null);
  const [editDesc, setEditDesc] = createSignal("");
  const [editPrompt, setEditPrompt] = createSignal("");
  let feedbackTimer: ReturnType<typeof setTimeout> | undefined;

  onCleanup(() => {
    if (feedbackTimer !== undefined) clearTimeout(feedbackTimer);
  });

  const [newId, setNewId] = createSignal("");
  const [newDesc, setNewDesc] = createSignal("");
  const [newPrompt, setNewPrompt] = createSignal("");
  const [newModel, setNewModel] = createSignal("");
  const [newReadOnly, setNewReadOnly] = createSignal(false);
  const [creating, setCreating] = createSignal(false);
  const [rosterQuery, setRosterQuery] = createSignal("");
  const [rosterFilter, setRosterFilter] = createSignal<"all" | "enabled" | "readOnly">("all");

  const connectedGroups = createMemo(getSubagentProviderModelGroups);
  const subagents = createMemo(() => readSubagents(workspace.globalConfig));
  const filteredSubagents = createMemo(() => {
    const q = rosterQuery().trim().toLowerCase().replace(/^@+/, "");
    const filter = rosterFilter();
    return subagents().filter((entry) => {
      if (filter === "enabled" && entry.disabled) return false;
      if (filter === "readOnly" && !entry.readOnly) return false;
      if (!q) return true;
      return (
        entry.id.toLowerCase().includes(q) ||
        displaySubagentDescription(entry).toLowerCase().includes(q) ||
        entry.description.toLowerCase().includes(q) ||
        entry.model.toLowerCase().includes(q)
      );
    });
  });
  const activeChatCanDelegate = createMemo(() =>
    canDelegateSubagentsInSession(workspace.activeSessionID)
  );
  const delegatableInActiveChatIDs = createMemo(() =>
    new Set(
      listSessionDelegatableSubagents(workspace.activeSessionID, {
        includeHidden: true,
      }).map((item) => item.id.toLowerCase())
    )
  );
  const delegateSubagentInChat = (entry: SubagentEntry) => {
    if (!delegatableInActiveChatIDs().has(entry.id.toLowerCase())) return;
    selectComposerSubagent(workspace.activeSessionID, entry.id);
    closeSettingsModal();
    window.dispatchEvent(
      new CustomEvent("hoxi:composer-fill", { detail: { subagent: entry.id } })
    );
  };
  const subagentIDs = createMemo(() => subagents().map((entry) => entry.id));
  const primaryAgents = createMemo(() => resolveSurfacePrimaryModes(workspace.agents));
  const globalPolicy = createMemo(() => readGlobalTaskPolicy(workspace.globalConfig));
  const legacyModel = createMemo(() => legacySubagentModel(workspace.globalConfig));

  onMount(async () => {
    try {
      await fetchGlobalConfig();
      await loadAgents(workspace.rootDir || undefined);
      await refreshSubagentCatalog();
    } catch {
      /* keep whatever the store already holds */
    }
  });

  const markSaved = (id: string, ok: boolean) => {
    if (feedbackTimer !== undefined) clearTimeout(feedbackTimer);
    setFeedback({ id, ok });
    feedbackTimer = setTimeout(() => {
      if (feedback()?.id === id) setFeedback(null);
    }, 2000);
  };

  const saveEntry = async (id: string, patch: Parameters<typeof updateSubagent>[1]) => {
    setSavingId(id);
    try {
      await updateSubagent(id, patch);
      markSaved(id, true);
    } catch {
      markSaved(id, false);
    } finally {
      setSavingId(null);
    }
  };

  const onGlobalPolicy = async (policy: TaskPermissionMode | "inherit") => {
    setSavingId("global");
    try {
      await setGlobalTaskPolicy(policy);
      markSaved("global", true);
    } catch {
      markSaved("global", false);
    } finally {
      setSavingId(null);
    }
  };

  const onDelegation = async (primaryID: string, policy: DelegationPolicy) => {
    setSavingId(primaryID);
    try {
      await setDelegationPolicy(primaryID, policy);
      markSaved(primaryID, true);
    } catch {
      markSaved(primaryID, false);
    } finally {
      setSavingId(null);
    }
  };

  const onToggleAllowlist = async (primaryID: string, subagentID: string) => {
    const policy = readDelegationPolicy(primaryID, workspace.globalConfig);
    const allow = policy.kind === "allowlist" ? [...policy.allow] : [];
    const next = allow.includes(subagentID)
      ? allow.filter((id) => id !== subagentID)
      : [...allow, subagentID];
    setAllowlistOpen((prev) => ({ ...prev, [primaryID]: true }));
    await onDelegation(primaryID, { kind: "allowlist", allow: next });
  };

  const onMigrateLegacy = async () => {
    setSavingId("legacy");
    try {
      await migrateLegacySubagentModel();
      markSaved("legacy", true);
    } catch {
      markSaved("legacy", false);
    } finally {
      setSavingId(null);
    }
  };

  const onAdd = async (event: Event) => {
    event.preventDefault();
    const id = newId()
      .trim()
      .toLowerCase()
      .replace(/[^a-z0-9_-]/g, "-");
    const prompt = newPrompt().trim();
    if (!id || !prompt || creating()) return;
    if (
      isReservedAgentID(id) ||
      subagentIDs().includes(id) ||
      primaryAgents().some((a) => a.name.toLowerCase() === id)
    ) {
      return;
    }
    setCreating(true);
    try {
      await createSubagent({
        id,
        description: newDesc().trim() || id,
        prompt,
        model: newModel() || undefined,
        readOnly: newReadOnly(),
      });
      setNewId("");
      setNewDesc("");
      setNewPrompt("");
      setNewModel("");
      setNewReadOnly(false);
      markSaved("new", true);
    } catch {
      markSaved("new", false);
    } finally {
      setCreating(false);
    }
  };

  const onDelete = async (entry: SubagentEntry) => {
    if (entry.builtin) return;
    setSavingId(entry.id);
    try {
      await deleteSubagent(entry.id);
      markSaved(entry.id, true);
    } catch {
      markSaved(entry.id, false);
    } finally {
      setSavingId(null);
    }
  };

  const togglePrompt = (id: string) =>
    setExpandedPrompts((prev) => ({ ...prev, [id]: !prev[id] }));

  const startEdit = (entry: SubagentEntry) => {
    setEditingId(entry.id);
    setEditDesc(entry.builtin && !entry.descriptionCustomized ? "" : entry.description);
    setEditPrompt(entry.builtin && !entry.promptCustomized ? "" : entry.prompt);
  };

  const saveEdit = async (id: string) => {
    const entry = subagents().find((item) => item.id === id);
    const prompt = editPrompt().trim();
    if (!entry?.builtin && !prompt) return;
    await saveEntry(id, {
      description: editDesc().trim() || null,
      prompt: prompt || null,
    });
    setEditingId(null);
  };

  const saveIcon = (id: string) => (
    <span class="w-4 flex items-center justify-center">
      <Show when={savingId() === id}>
        <LoaderCircle size={13} class="animate-spin text-[var(--accent-primary)]" />
      </Show>
      <Show when={savingId() !== id && feedback()?.id === id}>
        <Show
          when={feedback()?.ok}
          fallback={<ShieldAlert size={13} class="text-rose-400" />}
        >
          <Check size={13} class="text-[var(--ok)]" />
        </Show>
      </Show>
    </span>
  );

  return (
    <div class="flex-1 overflow-y-auto p-6 sm:p-8">
      <div class="mx-auto w-full max-w-4xl space-y-6">
        <div class="flex items-center gap-3 rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/50 px-4 py-3">
          <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-[var(--accent-surface)] text-[var(--accent-primary)]">
            <Users size={16} />
          </div>
          <div class="flex items-center gap-2 min-w-0">
            <h3 class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
              {t("models.subagentsTitle")}
            </h3>
            <HelpTip
              text={`${t("models.subagentsSubtitle")}\n\n• ${t("models.subagentsWorktreeNote")}\n• ${t("models.subagentsIsolatedNote")}\n• ${t("models.subagentsReadOnlyNote")}`}
            />
          </div>
        </div>

        <Show when={!activeChatCanDelegate()}>
          <div class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3.5 py-2.5 text-[12px] text-[var(--text-muted)]">
            {t("models.subagentsRuntimeUnsupportedNotice")}
          </div>
        </Show>

        <Show when={legacyModel() && !legacyDismissed()}>
          <div class="rounded-2xl border border-[var(--warning-border,var(--border-strong))] bg-[var(--bg-inset)] px-4 py-3">
            <div class="flex items-center justify-between gap-3">
              <div class="min-w-0 space-y-0.5">
                <div class="flex items-center gap-2 text-[13px] font-semibold text-[var(--text-primary)]">
                  <span>{t("models.subagentsLegacyTitle")}</span>
                  <HelpTip text={t("models.subagentsLegacyDesc")} />
                </div>
                <p class="font-mono text-[11px] text-[var(--text-faint)]">{legacyModel()}</p>
              </div>
              <div class="flex shrink-0 items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => void onMigrateLegacy()}
                  disabled={savingId() === "legacy"}
                  class="rounded-xl bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-50 cursor-pointer"
                >
                  {t("models.subagentsLegacyMigrate")}
                </button>
                <button
                  type="button"
                  onClick={() => setLegacyDismissed(true)}
                  class="rounded-xl px-2.5 py-1.5 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  {t("models.subagentsLegacyDismiss")}
                </button>
              </div>
            </div>
          </div>
        </Show>

        <div class="space-y-3">
          <div class="flex items-center justify-between gap-3">
            <div class="flex items-center gap-2 min-w-0">
              <h4 class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
                {t("models.subagentsDelegationTitle")}
              </h4>
              <HelpTip text={t("models.subagentsDelegationDesc")} />
            </div>
            {saveIcon("global")}
          </div>

          <div class="rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 px-4 py-3">
            <div class="flex items-center justify-between gap-3">
              <span class="text-[12px] font-medium text-[var(--text-primary)]">
                {t("models.subagentsGlobalPolicy")}
              </span>
              <div class="inline-flex rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] p-0.5">
                <For each={GLOBAL_POLICIES}>
                  {(policy) => (
                    <button
                      type="button"
                      onClick={() => void onGlobalPolicy(policy)}
                      class={`rounded-md px-2.5 py-1 text-[11px] font-medium cursor-pointer ${
                        globalPolicy() === policy
                          ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                          : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                      }`}
                    >
                      {globalPolicyLabel(policy)}
                    </button>
                  )}
                </For>
              </div>
            </div>
          </div>

          <div class="space-y-2">
            <div class="flex items-center gap-2 px-0.5">
              <h5 class="text-[12px] font-semibold text-[var(--text-primary)]">
                {t("models.subagentsPerAgentTitle")}
              </h5>
              <HelpTip text={t("models.subagentsPerAgentDesc")} />
            </div>

            <For each={primaryAgents()}>
              {(agent) => {
                const policy = createMemo(() => readDelegationPolicy(agent.name, workspace.globalConfig));
                const isAllowlist = () =>
                  policy().kind === "allowlist" || Boolean(allowlistOpen()[agent.name]);
                const allowItems = () => {
                  const p = policy();
                  return p.kind === "allowlist" ? p.allow : [];
                };
                const allowed = createMemo(() =>
                  effectiveAllowedSubagents(agent.name, subagentIDs(), workspace.globalConfig)
                );
                return (
                  <div class="rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 px-4 py-3 space-y-2.5">
                    <div class="flex items-center justify-between gap-3">
                      <div class="flex items-center gap-2 min-w-0">
                        <Bot size={14} class="shrink-0 text-[var(--accent-primary)]" />
                        <span class="truncate text-[12px] font-semibold text-[var(--text-primary)]">
                          {(surfaceExtension.enabled &&
                            surfaceExtension.formatModeLabel?.(agent.name, locale())) ||
                            agent.name}
                        </span>
                        <Show when={allowed()}>
                          <span class="shrink-0 rounded-full bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] text-[var(--text-muted)]">
                            {t("models.subagentsAllowlist")}
                          </span>
                        </Show>
                      </div>
                      <div class="flex shrink-0 items-center gap-1.5">
                        <select
                          value={isAllowlist() ? "allowlist" : delegationSelectValue(policy())}
                          onChange={(event) => {
                            const kind = event.currentTarget.value;
                            if (kind === "allowlist") {
                              setAllowlistOpen((prev) => ({ ...prev, [agent.name]: true }));
                              void onDelegation(agent.name, { kind: "allowlist", allow: allowItems() });
                              return;
                            }
                            setAllowlistOpen((prev) => ({ ...prev, [agent.name]: false }));
                            if (kind === "inherit") void onDelegation(agent.name, { kind: "inherit" });
                            else void onDelegation(agent.name, { kind: "all", action: kind as TaskPermissionMode });
                          }}
                          class="rounded-lg border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] text-[var(--text-primary)] outline-none cursor-pointer"
                        >
                          <option value="inherit">{t("models.subagentsFollowGlobal")}</option>
                          <option value="allow">{t("models.subagentsAllowAll")}</option>
                          <option value="ask">{t("models.subagentsPolicyAsk")}</option>
                          <option value="allowlist">{t("models.subagentsAllowlist")}</option>
                          <option value="deny">{t("models.subagentsPolicyDeny")}</option>
                        </select>
                        {saveIcon(agent.name)}
                      </div>
                    </div>

                    <Show when={isAllowlist()}>
                      <div class="space-y-1.5 border-t border-[var(--border-subtle)] pt-2">
                        <div class="flex items-center flex-wrap gap-1.5">
                          <HelpTip text={t("models.subagentsAllowlistHint")} />
                          <For each={subagents()}>
                            {(entry) => {
                              const checked = () => allowItems().includes(entry.id);
                              return (
                                <label class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
                                  <input
                                    type="checkbox"
                                    checked={checked()}
                                    onChange={() => void onToggleAllowlist(agent.name, entry.id)}
                                    class="rounded accent-[var(--accent-primary)] cursor-pointer"
                                  />
                                  <span class="font-mono">{entry.id}</span>
                                </label>
                              );
                            }}
                          </For>
                        </div>
                        <Show when={allowItems().length === 0}>
                          <div class="text-[11px] text-rose-400">
                            {t("models.subagentsNoAllowlist")}
                          </div>
                        </Show>
                      </div>
                    </Show>
                  </div>
                );
              }}
            </For>
          </div>
        </div>

        <div class="border-t border-[var(--border-subtle)] pt-5 space-y-3">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <h4 class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
                {t("models.subagentsRosterTitle")}
              </h4>
              <HelpTip text={t("models.subagentsRosterDesc")} />
            </div>
            <Show when={recommendEconomySubagentModel()}>
              {(recModel) => (
                <div class="flex items-center gap-1.5">
                  <button
                    type="button"
                    disabled={savingId() === "economy"}
                    onClick={() => {
                      setSavingId("economy");
                      void applyEconomyModelToReadOnlySubagents()
                        .then((applied) => markSaved("economy", Boolean(applied)))
                        .catch(() => markSaved("economy", false))
                        .finally(() => setSavingId(null));
                    }}
                    class="inline-flex items-center gap-1.5 rounded-xl border border-[var(--accent-border)] bg-[var(--accent-surface)] px-3 py-1.5 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-50 cursor-pointer"
                  >
                    <span>{t("models.subagentsBindEconomyBtn", { model: recModel() })}</span>
                  </button>
                  {saveIcon("economy")}
                </div>
              )}
            </Show>
          </div>
          <p class="text-[12px] text-[var(--text-muted)]">{t("models.subagentsModelPolicy")}</p>

          <div class="flex flex-wrap items-center gap-2">
            <div class="relative min-w-[180px] flex-1">
              <Search
                size={12.5}
                class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-[var(--text-faint)]"
              />
              <input
                type="text"
                value={rosterQuery()}
                onInput={(event) => setRosterQuery(event.currentTarget.value)}
                placeholder={t("models.subagentsSearchPlaceholder")}
                class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] pl-8 pr-3 py-1.5 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
              />
            </div>
            <div class="inline-flex items-center rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-0.5 text-[11px]">
              {(["all", "enabled", "readOnly"] as const).map((kind) => (
                <button
                  type="button"
                  onClick={() => setRosterFilter(kind)}
                  class={`rounded-lg px-2.5 py-1 font-medium transition-colors cursor-pointer ${
                    rosterFilter() === kind
                      ? "bg-[var(--bg-panel)] text-[var(--text-primary)] shadow-2xs"
                      : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                  }`}
                >
                  {kind === "all"
                    ? t("models.subagentsFilterAll")
                    : kind === "enabled"
                      ? t("models.subagentsFilterEnabled")
                      : t("models.subagentsFilterReadOnly")}
                </button>
              ))}
            </div>
          </div>

          <Show
            when={subagents().length > 0}
            fallback={
              <div class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3.5 py-3 text-[12px] text-[var(--text-muted)]">
                {t("models.subagentsNoAgents")}
              </div>
            }
          >
            <Show
              when={filteredSubagents().length > 0}
              fallback={
                <div class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3.5 py-3 text-[12px] text-[var(--text-muted)]">
                  {t("models.subagentsNoMatches")}
                </div>
              }
            >
              <For each={filteredSubagents()}>
                {(entry) => (
                  <SubagentRosterCard
                    entry={entry}
                    connectedGroups={connectedGroups()}
                    promptOpen={Boolean(expandedPrompts()[entry.id])}
                    editing={editingId() === entry.id}
                    editDesc={editDesc()}
                    editPrompt={editPrompt()}
                    canDelegateInChat={delegatableInActiveChatIDs().has(entry.id.toLowerCase())}
                    saveIndicator={saveIcon(entry.id)}
                    onSaveEntry={(id, patch) => void saveEntry(id, patch)}
                    onStartEdit={startEdit}
                    onCancelEdit={() => setEditingId(null)}
                    onSaveEdit={(id) => void saveEdit(id)}
                    onEditDescChange={setEditDesc}
                    onEditPromptChange={setEditPrompt}
                    onDelete={(item) => void onDelete(item)}
                    onTogglePrompt={togglePrompt}
                    onDelegateInChat={delegateSubagentInChat}
                  />
                )}
              </For>
            </Show>
          </Show>
        </div>

        <div class="rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 p-5 space-y-4">
          <div class="flex items-center gap-2">
            <h4 class="text-[13px] font-semibold text-[var(--text-primary)]">
              {t("models.subagentsAddTitle")}
            </h4>
            <HelpTip text={t("models.subagentsAddSubtitle")} />
          </div>

          <form onSubmit={(event) => void onAdd(event)} class="space-y-3">
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div>
                <label class="mb-1 block text-[11px] font-medium text-[var(--text-secondary)]">
                  {t("models.agentIdPlaceholder")}
                </label>
                <input
                  type="text"
                  required
                  placeholder="e.g. security-review"
                  value={newId()}
                  onInput={(event) => setNewId(event.currentTarget.value)}
                  class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                />
              </div>
              <div>
                <label class="mb-1 block text-[11px] font-medium text-[var(--text-secondary)]">
                  {t("models.subagentsModelLabel")}
                </label>
                <ModelRolePicker
                  value={newModel()}
                  groups={connectedGroups()}
                  allowEmpty
                  emptyLabel={t("models.subagentsFollowPrimary")}
                  triggerClass="w-full"
                  onChange={(value) => setNewModel(value)}
                />
              </div>
            </div>

            <div>
              <label class="mb-1 block text-[11px] font-medium text-[var(--text-secondary)]">
                {t("models.subagentsDescLabel")}
              </label>
              <input
                type="text"
                placeholder={t("models.subagentsDescPlaceholder")}
                value={newDesc()}
                onInput={(event) => setNewDesc(event.currentTarget.value)}
                class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
              />
            </div>

            <div>
              <label class="mb-1 block text-[11px] font-medium text-[var(--text-secondary)]">
                {t("models.subagentsPromptLabel")}
              </label>
              <textarea
                required
                rows={3}
                placeholder={t("models.subagentsPromptPlaceholder")}
                value={newPrompt()}
                onInput={(event) => setNewPrompt(event.currentTarget.value)}
                class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-2 font-mono text-[11px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
              />
            </div>

            <div class="flex items-center justify-between pt-1">
              <label class="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={newReadOnly()}
                  onChange={(event) => setNewReadOnly(event.currentTarget.checked)}
                  class="rounded accent-[var(--accent-primary)] cursor-pointer"
                />
                <span>{t("models.subagentsReadOnlyLabel")}</span>
              </label>

              <button
                type="submit"
                disabled={creating() || !newId().trim() || !newPrompt().trim()}
                class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-4 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
              >
                <Show when={creating()} fallback={<Plus size={13} />}>
                  <LoaderCircle size={13} class="animate-spin" />
                </Show>
                {t("models.subagentsAddButton")}
              </button>
            </div>
          </form>
        </div>
      </div>
    </div>
  );
}
