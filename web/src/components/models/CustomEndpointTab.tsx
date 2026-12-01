// web/src/components/models/CustomEndpointTab.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, Show, untrack } from "solid-js";
import {
  ArrowLeft,
  Check,
  Eye,
  EyeOff,
  LoaderCircle,
  Lock,
  Plus,
  RefreshCw,
} from "lucide-solid";
import { hoxiAPI } from "../../services/api";
import {
  disconnectProvider,
  errorMessageOf,
  isImportedOpenCodeProvider,
  MASKED_SECRET,
  openProviderModal,
  probeProviderModel,
  registerSettingsNavigationGuard,
  resolveOfficialGatewayBaseURL,
  saveCustomProvider,
  setWorkspace,
  workspace,
  type CustomProviderModelDraft,
  type FetchedCustomModelItem,
  type SaveCustomProviderInput,
} from "../../store/workspace";
import { t } from "../../i18n";
import { HelpTip } from "../settings/setting-controls";
import CustomProviderModelSection, { type ModelMutationMode } from "./CustomProviderModelSection";
import CustomEndpointUnsavedDialog from "./CustomEndpointUnsavedDialog";
import ProviderQualityCard from "./ProviderQualityCard";
import ProviderDisconnectButton from "./provider-disconnect-button";
import {
  buildCustomProviderBaseline,
  buildHeadersMap,
  createModelAutoSaver,
  CUSTOM_PROVIDER_ID_RE,
  CUSTOM_PROVIDER_URL_RE,
  extractCustomProviderFormState,
  inferProviderNpmFromEndpoint,
  listExistingCustomProviders,
  PROVIDER_VARIANTS,
  serializeConnectionFields,
  serializeModelDrafts,
  type CustomProviderBaseline,
  type ModelAutoSaveState,
  type ModelProbeResult,
} from "./custom-endpoint-helpers";

export default function CustomEndpointTab() {
  const [providerID, setProviderID] = createSignal("");
  const [displayName, setDisplayName] = createSignal("");
  const [npmPkg, setNpmPkg] = createSignal<string>("@ai-sdk/openai-compatible");
  const [manualNpmOverride, setManualNpmOverride] = createSignal(false);
  const [baseURL, setBaseURL] = createSignal("");
  const [apiKey, setApiKey] = createSignal("");
  const [showApiKey, setShowApiKey] = createSignal(false);
  const [preserveExistingKey, setPreserveExistingKey] = createSignal(false);
  const [models, setModels] = createSignal<CustomProviderModelDraft[]>([]);
  const [headers, setHeaders] = createSignal<Array<{ key: string; value: string }>>([]);

  // Fetch & probe models state
  const [fetching, setFetching] = createSignal(false);
  const [fetchedModels, setFetchedModels] = createSignal<FetchedCustomModelItem[]>([]);
  const [modelProbes, setModelProbes] = createSignal<Record<string, ModelProbeResult>>({});
  const [saving, setSaving] = createSignal(false);
  const [deleting, setDeleting] = createSignal(false);
  const [feedback, setFeedback] = createSignal<{ ok: boolean; text: string } | null>(null);
  const [savedBaseline, setSavedBaseline] = createSignal<CustomProviderBaseline>(
    buildCustomProviderBaseline(extractCustomProviderFormState(null))
  );
  const [autoSaveStatus, setAutoSaveStatus] = createSignal<ModelAutoSaveState>({ state: "idle" });
  const [pendingLeaveAction, setPendingLeaveAction] = createSignal<(() => void) | null>(null);

  const existingCustomProviders = createMemo(() => listExistingCustomProviders());

  const isEditing = createMemo(() => Boolean(workspace.editingProviderID));
  const isReadOnlyImported = createMemo(() =>
    Boolean(workspace.editingProviderID && isImportedOpenCodeProvider(workspace.editingProviderID))
  );

  const currentConnectionKey = createMemo(() =>
    serializeConnectionFields({
      providerID: providerID(),
      displayName: displayName(),
      npmPkg: npmPkg(),
      baseURL: baseURL(),
      apiKey: apiKey(),
      preserveExistingKey: preserveExistingKey(),
      headers: headers(),
    })
  );

  const currentModelsKey = createMemo(() => serializeModelDrafts(models()));

  const isConnectionDirty = createMemo(
    () => !isReadOnlyImported() && currentConnectionKey() !== savedBaseline().connectionKey
  );

  const isModelsDirty = createMemo(
    () => !isReadOnlyImported() && currentModelsKey() !== savedBaseline().modelsKey
  );

  const hasUnsavedChanges = createMemo(() => isConnectionDirty() || isModelsDirty());

  const canSaveCurrentForm = createMemo(() => {
    const pid = providerID().trim();
    const url = baseURL().trim();
    const validModels = models().filter((m) => m.id.trim().length > 0);
    return (
      CUSTOM_PROVIDER_ID_RE.test(pid) &&
      CUSTOM_PROVIDER_URL_RE.test(url) &&
      validModels.length > 0
    );
  });

  const maybeAutoInferNpm = (nextPid: string, nextUrl: string) => {
    if (isEditing() || manualNpmOverride()) return;
    const inferred = inferProviderNpmFromEndpoint(nextPid, nextUrl);
    if (inferred) setNpmPkg(inferred);
  };

  const autoSaver = createModelAutoSaver<SaveCustomProviderInput>({
    capturePayload: () => {
      if (saving() || !isEditing() || isReadOnlyImported() || isConnectionDirty()) return null;
      const pid = providerID().trim();
      const url = baseURL().trim();
      if (!CUSTOM_PROVIDER_ID_RE.test(pid) || !CUSTOM_PROVIDER_URL_RE.test(url)) return null;
      const list = models();
      if (list.length === 0 || list.some((m) => !m.id.trim())) return null;
      const modelsKey = serializeModelDrafts(list);
      if (modelsKey === savedBaseline().modelsKey) return null;
      return {
        modelsKey,
        data: {
          providerID: pid,
          name: displayName().trim() || pid,
          npm: npmPkg(),
          baseURL: url,
          apiKey: apiKey(),
          preserveExistingKey:
            preserveExistingKey() && (apiKey() === "" || apiKey() === MASKED_SECRET),
          headers: buildHeadersMap(headers()),
          models: list.map((m) => ({ ...m })),
          preserveSelection: true,
        },
      };
    },
    persist: (data) => saveCustomProvider(data),
    onSaved: (modelsKey) => setSavedBaseline((prev) => ({ ...prev, modelsKey })),
    onStatusChange: (status) => setAutoSaveStatus(status),
    onNoPayload: () => {
      if (!isEditing() || isReadOnlyImported()) return;
      if (!isModelsDirty()) {
        const st = autoSaveStatus().state;
        if (st === "pending-connection" || st === "pending-empty" || st === "error") {
          setAutoSaveStatus({ state: "idle" });
        }
      } else if (isConnectionDirty()) {
        setAutoSaveStatus({ state: "pending-connection" });
      } else if (models().filter((m) => m.id.trim()).length === 0) {
        setAutoSaveStatus({ state: "pending-empty" });
      }
    },
    formatError: (err) => errorMessageOf(err, t("models.saveCustomProviderFailed")),
  });

  const scheduleModelAutoSave = (mode: ModelMutationMode) => {
    if (!isEditing() || isReadOnlyImported()) return;
    if (isConnectionDirty()) {
      autoSaver.cancelPending();
      if (isModelsDirty()) setAutoSaveStatus({ state: "pending-connection" });
      return;
    }
    if (models().filter((m) => m.id.trim()).length === 0) {
      autoSaver.cancelPending();
      setAutoSaveStatus({ state: "pending-empty" });
      return;
    }
    autoSaver.schedule(mode);
  };

  const guardNavigation = (proceed: () => void): boolean => {
    if (saving()) return false;
    if (pendingLeaveAction()) {
      setPendingLeaveAction(null);
      return false;
    }
    if (isReadOnlyImported()) return true;
    if (isEditing() && !isConnectionDirty()) {
      if (autoSaver.hasPendingTimer()) {
        autoSaver.flush();
        return true;
      }
      if (!isModelsDirty()) return true;
      if (autoSaver.isInFlight() && autoSaveStatus().state !== "error") return true;
    }
    if (!hasUnsavedChanges()) return true;
    setPendingLeaveAction(() => proceed);
    return false;
  };

  const loadProviderIntoForm = (editID: string | null) => {
    autoSaver.reset();
    setPendingLeaveAction(null);
    setFeedback(null);
    setFetchedModels([]);
    setModelProbes({});
    setManualNpmOverride(Boolean(editID));

    const next = extractCustomProviderFormState(editID);
    setProviderID(next.providerID);
    setDisplayName(next.displayName);
    setNpmPkg(next.npmPkg);
    setBaseURL(next.baseURL);
    setApiKey(next.apiKey);
    setPreserveExistingKey(next.preserveExistingKey);
    setModels(next.models);
    setHeaders(next.headers);
    setSavedBaseline(buildCustomProviderBaseline(next));
  };

  createEffect(() => {
    const editID = workspace.editingProviderID;
    untrack(() => loadProviderIntoForm(editID));
  });

  // If the user reverts temporary connection edits back to saved values while
  // model changes are waiting, resume model auto-save automatically.
  createEffect(() => {
    if (!isConnectionDirty() && autoSaveStatus().state === "pending-connection") {
      untrack(() => scheduleModelAutoSave("debounced-toggle"));
    }
  });

  const unregisterGuard = registerSettingsNavigationGuard(guardNavigation);
  onCleanup(() => {
    autoSaver.dispose();
    unregisterGuard();
  });

  const onFetchModels = async () => {
    const url = baseURL().trim();
    if (!url) {
      setFeedback({ ok: false, text: t("models.fillBaseUrlPrompt") });
      return;
    }
    setFetching(true);
    setFeedback(null);
    try {
      const hdrMap = buildHeadersMap(headers());
      const res = await hoxiAPI.fetchCustomProviderModels({
        baseURL: url,
        apiKey: apiKey().trim() || undefined,
        headers: hdrMap,
        providerID: providerID().trim() || undefined,
        npm: npmPkg(),
        directory: workspace.rootDir || undefined,
      });
      if (res.error || res.ok === false) {
        setFeedback({ ok: false, text: res.error || t("models.fetchModelsFailed") });
        return;
      }
      const remoteList = Array.isArray(res.models) ? res.models : [];
      setFetchedModels(remoteList);
    } catch (err: any) {
      setFeedback({ ok: false, text: err?.message || t("models.fetchModelsFailed") });
    } finally {
      setFetching(false);
    }
  };

  const onProbeModel = async (
    mid: string
  ): Promise<{ ok: boolean; latencyMs?: number; error?: string }> => {
    const cleanId = mid.trim();
    if (!cleanId) return { ok: false, error: t("models.modelId") };
    if (!baseURL().trim()) {
      return { ok: false, error: t("models.fillBaseUrlPrompt") };
    }
    setModelProbes((prev) => ({ ...prev, [cleanId]: { status: "testing" } }));
    const hdrs = buildHeadersMap(headers());
    const pid = providerID().trim();
    try {
      const res = await probeProviderModel({
        providerID: pid || undefined,
        baseURL: baseURL().trim() || undefined,
        apiKey: apiKey().trim() === MASKED_SECRET ? undefined : apiKey().trim() || undefined,
        npm: npmPkg(),
        modelID: cleanId,
        headers: Object.keys(hdrs).length ? hdrs : undefined,
      });
      const errText = res.error || t("models.connectFailed");
      setModelProbes((prev) => ({
        ...prev,
        [cleanId]: res.ok
          ? { status: "ok", latencyMs: res.latencyMs }
          : { status: "error", error: errText },
      }));
      return { ok: res.ok, latencyMs: res.latencyMs, error: res.ok ? undefined : errText };
    } catch (err: any) {
      const errMsg = errorMessageOf(err, t("models.connectFailed"));
      setModelProbes((prev) => ({ ...prev, [cleanId]: { status: "error", error: errMsg } }));
      return { ok: false, error: errMsg };
    }
  };

  const performManualSave = async (updateEditingID = true): Promise<boolean> => {
    if (saving()) return false;

    const pid = providerID().trim();
    const name = displayName().trim() || pid;
    const url = baseURL().trim();
    const validModels = models().filter((m) => m.id.trim().length > 0);

    if (!pid || !CUSTOM_PROVIDER_ID_RE.test(pid)) {
      setFeedback({ ok: false, text: t("models.providerIdRequired") });
      return false;
    }
    if (!url || !CUSTOM_PROVIDER_URL_RE.test(url)) {
      setFeedback({ ok: false, text: t("models.validBaseUrlRequired") });
      return false;
    }
    if (validModels.length === 0) {
      setFeedback({ ok: false, text: t("models.atLeastOneModelRequired") });
      return false;
    }

    autoSaver.cancelPending();
    const hdrMap = buildHeadersMap(headers());
    const wasEditing = isEditing();

    setSaving(true);
    setFeedback(null);
    try {
      await autoSaver.waitForInFlight();
      await saveCustomProvider({
        providerID: pid,
        name,
        npm: npmPkg(),
        baseURL: url,
        apiKey: apiKey(),
        preserveExistingKey:
          preserveExistingKey() && (apiKey() === "" || apiKey() === MASKED_SECRET),
        headers: hdrMap,
        models: validModels,
      });
      const rawKey = apiKey().trim();
      const savedNewSecret =
        rawKey.length > 0 && rawKey !== MASKED_SECRET && !/^\{env:[^}]+\}$/.test(rawKey);
      const nextPreserveKey = savedNewSecret ? true : preserveExistingKey();
      const nextApiKey = savedNewSecret ? MASKED_SECRET : apiKey();
      if (savedNewSecret) {
        setPreserveExistingKey(true);
        setApiKey(MASKED_SECRET);
      }
      setSavedBaseline({
        connectionKey: serializeConnectionFields({
          providerID: pid,
          displayName: displayName(),
          npmPkg: npmPkg(),
          baseURL: url,
          apiKey: nextApiKey,
          preserveExistingKey: nextPreserveKey,
          headers: headers(),
        }),
        modelsKey: serializeModelDrafts(validModels),
      });
      setAutoSaveStatus({ state: "idle" });
      if (!wasEditing && updateEditingID) {
        setWorkspace("editingProviderID", pid);
      }
      setFeedback({ ok: true, text: t("models.providerSaved", { name, count: validModels.length }) });
      return true;
    } catch (err: any) {
      setFeedback({ ok: false, text: err?.message || t("models.saveCustomProviderFailed") });
      return false;
    } finally {
      setSaving(false);
    }
  };

  const onSave = (ev: Event) => {
    ev.preventDefault();
    void performManualSave(true);
  };

  const onConfirmSaveAndLeave = async () => {
    const nextAction = pendingLeaveAction();
    if (!nextAction) return;
    const ok = await performManualSave(false);
    setPendingLeaveAction(null);
    if (ok) nextAction();
  };

  const onConfirmDiscardAndLeave = () => {
    const nextAction = pendingLeaveAction();
    autoSaver.cancelPending();
    setPendingLeaveAction(null);
    if (nextAction) nextAction();
  };

  const onForkToHoxiEdit = async () => {
    const pid = providerID().trim();
    if (!pid || saving()) return;
    const name = displayName().trim() || pid;
    const url = baseURL().trim();
    const validModels = models().filter((m) => m.id.trim().length > 0);
    const hdrMap = buildHeadersMap(headers());

    setSaving(true);
    setFeedback(null);
    try {
      await saveCustomProvider({
        providerID: pid,
        name,
        npm: npmPkg(),
        baseURL: url,
        apiKey: apiKey(),
        preserveExistingKey: true,
        headers: hdrMap,
        models: validModels,
      });
      setSavedBaseline({
        connectionKey: currentConnectionKey(),
        modelsKey: serializeModelDrafts(validModels),
      });
      setAutoSaveStatus({ state: "idle" });
      setFeedback({ ok: true, text: t("models.forkToHoxiSuccess", { name }) });
    } catch (err: any) {
      setFeedback({ ok: false, text: err?.message || t("models.saveCustomProviderFailed") });
    } finally {
      setSaving(false);
    }
  };

  const onDeleteProvider = async () => {
    const pid = providerID().trim();
    if (!pid || saving() || deleting()) return;
    setFeedback(null);
    setDeleting(true);
    try {
      autoSaver.cancelPending();
      await autoSaver.waitForInFlight();
      await disconnectProvider(pid);
      setPendingLeaveAction(null);
      openProviderModal("providers", null);
    } catch (err: any) {
      setFeedback({ ok: false, text: err?.message || t("models.disconnectFailed") });
    } finally {
      setDeleting(false);
    }
  };

  return (
    <form onSubmit={onSave} class="flex-1 flex flex-col min-h-0 overflow-hidden">
      <div class="flex-1 overflow-y-auto p-6 sm:p-8">
        <div class="mx-auto w-full max-w-5xl space-y-4">
        <div class="flex items-center justify-between">
          <button
            type="button"
            onClick={() => {
              if (guardNavigation(() => openProviderModal("providers", null))) {
                openProviderModal("providers", null);
              }
            }}
            class="hoxi-press inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1.5 -ml-2 text-[13px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            <ArrowLeft size={14} />
            <span>{t("models.tabCatalog")}</span>
          </button>
        </div>

        {/* Clean Single-Line Header + Compact Switcher */}
        <div class="flex items-center justify-between gap-3 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/50 px-3.5 py-2.5">
          <div class="flex items-center gap-2 min-w-0">
            <span class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
              {isReadOnlyImported()
                ? t("models.viewImportedEndpoint")
                : isEditing()
                ? t("models.editCustomEndpoint")
                : t("models.addCustomEndpoint")}
            </span>
            <HelpTip text={t("models.customEndpointIntro")} />
          </div>

          <Show when={existingCustomProviders().length > 0}>
            <div class="flex items-center gap-2 shrink-0">
              <select
                value={workspace.editingProviderID || ""}
                onChange={(e) => {
                  const nextID = e.currentTarget.value || null;
                  const selectEl = e.currentTarget;
                  const proceed = () => setWorkspace("editingProviderID", nextID);
                  if (guardNavigation(proceed)) {
                    proceed();
                  } else {
                    selectEl.value = workspace.editingProviderID || "";
                  }
                }}
                class="max-w-[240px] rounded-lg border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
              >
                <option value="">+ {t("models.newCustomProvider")}</option>
                <For each={existingCustomProviders()}>
                  {(item) => (
                    <option value={item.id}>
                      {item.name} ({item.id}) ·{" "}
                      {item.imported ? t("models.sourceOpenCode") : t("models.sourceHoxi")}
                    </option>
                  )}
                </For>
              </select>
              <Show when={isEditing()}>
                <button
                  type="button"
                  onClick={() => {
                    const proceed = () => setWorkspace("editingProviderID", null);
                    if (guardNavigation(proceed)) proceed();
                  }}
                  class="inline-flex items-center gap-1 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[12px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer"
                >
                  <Plus size={12} />
                  {t("models.newCustomProvider")}
                </button>
              </Show>
            </div>
          </Show>
        </div>

        <Show when={isReadOnlyImported()}>
          <div class="flex items-center justify-between gap-3 rounded-xl border border-amber-500/35 bg-amber-500/10 px-3.5 py-2.5 text-[12px] text-amber-600 dark:text-amber-300">
            <div class="flex items-start gap-2.5 min-w-0">
              <Lock size={14} class="shrink-0 mt-0.5" />
              <span>{t("models.importedOpenCodeReadonlyBanner")}</span>
            </div>
            <button
              type="button"
              disabled={saving()}
              onClick={() => void onForkToHoxiEdit()}
              class="shrink-0 inline-flex items-center gap-1.5 rounded-lg bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
            >
              {t("models.forkToHoxiEdit")}
            </button>
          </div>
        </Show>

        <ProviderQualityCard providerID={providerID()} />

        {/* Row 1: Provider ID, Display Name, Provider API */}
        <div class="grid grid-cols-3 gap-3">
          <div>
            <label class="block text-[12px] font-medium text-[var(--text-secondary)] mb-1">
              {t("models.providerId")}
            </label>
            <input
              type="text"
              disabled={isEditing()}
              autocapitalize="off"
              autocorrect="off"
              spellcheck={false}
              placeholder={t("models.providerIdPlaceholder")}
              value={providerID()}
              onInput={(e) => {
                const val = e.currentTarget.value;
                setProviderID(val);
                maybeAutoInferNpm(val, baseURL());
              }}
              class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-3 py-2 font-mono text-[13px] text-[var(--text-primary)] disabled:opacity-60 outline-none focus:border-[var(--accent-primary)] selectable-text"
            />
          </div>
          <div>
            <label class="block text-[12px] font-medium text-[var(--text-secondary)] mb-1">
              {t("models.displayName")}
            </label>
            <input
              type="text"
              disabled={isReadOnlyImported()}
              placeholder={t("models.displayNamePlaceholder")}
              value={displayName()}
              onInput={(e) => setDisplayName(e.currentTarget.value)}
              class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-3 py-2 text-[13px] text-[var(--text-primary)] disabled:opacity-60 outline-none focus:border-[var(--accent-primary)] selectable-text"
            />
          </div>
          <div>
            <label class="block text-[12px] font-medium text-[var(--text-secondary)] mb-1">
              {t("models.providerApi")}
            </label>
            <select
              disabled={isReadOnlyImported()}
              value={npmPkg()}
              onChange={(e) => {
                setManualNpmOverride(true);
                setNpmPkg(e.currentTarget.value);
              }}
              class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-2.5 py-2 text-[12px] text-[var(--text-primary)] disabled:opacity-60 outline-none focus:border-[var(--accent-primary)]"
            >
              <For each={PROVIDER_VARIANTS}>
                {(v) => <option value={v.value}>{v.label}</option>}
              </For>
            </select>
          </div>
        </div>

        {/* Row 2: Base URL + API Key + Fetch Models Button */}
        <div class="grid grid-cols-12 gap-3 items-end">
          <div class="col-span-6">
            <label class="block text-[12px] font-medium text-[var(--text-secondary)] mb-1">
              {t("models.baseUrl")}
            </label>
            <input
              type="text"
              disabled={isReadOnlyImported()}
              autocapitalize="off"
              autocorrect="off"
              spellcheck={false}
              placeholder={
                npmPkg() === "@ai-sdk/google"
                  ? "https://generativelanguage.googleapis.com/v1beta"
                  : npmPkg() === "@ai-sdk/anthropic"
                  ? "https://api.anthropic.com/v1"
                  : resolveOfficialGatewayBaseURL()
              }
              value={baseURL()}
              onInput={(e) => {
                const val = e.currentTarget.value;
                setBaseURL(val);
                maybeAutoInferNpm(providerID(), val);
              }}
              class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-3 py-2 font-mono text-[12px] text-[var(--text-primary)] disabled:opacity-60 outline-none focus:border-[var(--accent-primary)] selectable-text"
            />
          </div>
          <div class="col-span-4">
            <div class="flex items-center gap-1.5 mb-1">
              <label class="text-[12px] font-medium text-[var(--text-secondary)]">
                {t("models.apiKeyOptional")}
              </label>
              <HelpTip text={t("models.multiKeyHint")} size={13} />
            </div>
            <div class="relative">
              <input
                type={showApiKey() ? "text" : "password"}
                disabled={isReadOnlyImported()}
                placeholder={t("models.customApiKeyPlaceholder")}
                value={apiKey()}
                onFocus={() => {
                  if (apiKey() === MASKED_SECRET) setApiKey("");
                }}
                onBlur={() => {
                  if (!apiKey().trim() && preserveExistingKey()) setApiKey(MASKED_SECRET);
                }}
                onInput={(e) => setApiKey(e.currentTarget.value)}
                class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] pl-3 pr-9 py-2 font-mono text-[12px] text-[var(--text-primary)] disabled:opacity-60 outline-none focus:border-[var(--accent-primary)] selectable-text"
              />
              <button
                type="button"
                disabled={isReadOnlyImported()}
                onClick={() => setShowApiKey((v) => !v)}
                title={showApiKey() ? t("models.hideApiKey") : t("models.showApiKey")}
                aria-label={showApiKey() ? t("models.hideApiKey") : t("models.showApiKey")}
                class="absolute right-2 top-1/2 -translate-y-1/2 inline-flex items-center justify-center rounded-md p-1 text-[var(--text-muted)] hover:text-[var(--text-primary)] disabled:opacity-50 cursor-pointer"
              >
                <Show when={showApiKey()} fallback={<Eye size={14} />}>
                  <EyeOff size={14} />
                </Show>
              </button>
            </div>
          </div>
          <div class="col-span-2">
            <button
              type="button"
              disabled={isReadOnlyImported() || fetching() || !baseURL().trim()}
              onClick={() => void onFetchModels()}
              class="w-full inline-flex items-center justify-center gap-1.5 rounded-xl border border-[var(--accent-border)] bg-[var(--accent-surface)] px-3 py-2 text-[12px] font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
            >
              <Show when={!fetching()} fallback={<LoaderCircle size={13} class="animate-spin" />}>
                <RefreshCw size={13} />
              </Show>
              {fetching() ? t("models.fetchingModels") : t("models.fetchModels")}
            </button>
          </div>
        </div>

        <CustomProviderModelSection
          models={models}
          setModels={setModels}
          fetchedModels={fetchedModels}
          setFetchedModels={setFetchedModels}
          headers={headers}
          setHeaders={setHeaders}
          modelProbes={modelProbes}
          onProbeModel={onProbeModel}
          readOnly={isReadOnlyImported}
          onModelsMutated={scheduleModelAutoSave}
          autoSaveStatus={autoSaveStatus}
          onRetryAutoSave={() => autoSaver.runNow()}
          isDraftProvider={() => !isEditing()}
        />

        <Show when={feedback()}>
          <div
            class={`rounded-xl border px-3.5 py-2 text-[12px] ${
              feedback()!.ok
                ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                : "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
            }`}
          >
            {feedback()!.text}
          </div>
        </Show>
        </div>
      </div>

      {/* Footer */}
      <div class="border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/30 px-6 sm:px-8 py-3.5">
        <div class="mx-auto flex w-full max-w-5xl items-center justify-between">
          <div class="flex items-center gap-3">
            <Show when={isEditing()}>
              <ProviderDisconnectButton
                variant="button"
                align="start"
                providerName={displayName().trim() || providerID().trim()}
                label={
                  isReadOnlyImported()
                    ? t("models.removeImportedProvider")
                    : t("models.deleteProvider")
                }
                confirmTitle={
                  isReadOnlyImported()
                    ? t("models.removeImportedConfirmTitle", {
                        name: displayName().trim() || providerID().trim(),
                      })
                    : t("models.deleteProviderConfirmTitle", {
                        name: displayName().trim() || providerID().trim(),
                      })
                }
                confirmBody={
                  isReadOnlyImported()
                    ? t("models.removeImportedConfirmBody")
                    : t("models.deleteProviderConfirmBody")
                }
                disabled={saving()}
                loading={deleting()}
                onConfirm={() => void onDeleteProvider()}
              />
            </Show>
            <span class="font-mono text-[11px] text-[var(--text-faint)]">
              {isReadOnlyImported() ? t("models.openCodeReadonlyNote") : t("models.hoxiConfigNote")}
            </span>
          </div>
          <Show when={!isReadOnlyImported()}>
            <div class="flex items-center gap-3">
              <Show when={isEditing() && !hasUnsavedChanges() && autoSaveStatus().state !== "saving"}>
                <span class="inline-flex items-center gap-1 text-[12px] text-[var(--ok-text)]">
                  <Check size={13} />
                  {t("models.allChangesSaved")}
                </span>
              </Show>
              <button
                type="submit"
                disabled={saving()}
                class={`inline-flex items-center gap-1.5 rounded-xl px-4 py-2 text-[13px] font-medium disabled:opacity-50 transition-opacity cursor-pointer ${
                  !isEditing() || hasUnsavedChanges()
                    ? "bg-[var(--accent-primary)] text-[var(--accent-foreground)] hover:opacity-90"
                    : "border border-[var(--border-strong)] bg-[var(--bg-panel)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                }`}
              >
                <Show when={!saving()} fallback={<LoaderCircle size={14} class="animate-spin" />}>
                  <Check size={14} />
                </Show>
                {isEditing() && hasUnsavedChanges()
                  ? t("models.saveChanges")
                  : t("models.saveAndSelectModel")}
              </button>
            </div>
          </Show>
        </div>
      </div>

      {/* Unsaved Changes Confirm Dialog */}
      <CustomEndpointUnsavedDialog
        open={() => Boolean(pendingLeaveAction())}
        canSave={canSaveCurrentForm}
        saving={saving}
        onStay={() => setPendingLeaveAction(null)}
        onDiscard={onConfirmDiscardAndLeave}
        onSaveAndLeave={() => void onConfirmSaveAndLeave()}
      />
    </form>
  );
}
