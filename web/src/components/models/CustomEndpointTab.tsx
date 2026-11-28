// web/src/components/models/CustomEndpointTab.tsx
import { createEffect, createMemo, createSignal, For, Show, untrack } from "solid-js";
import { ArrowLeft, Check, Eye, EyeOff, LoaderCircle, Lock, Plus, RefreshCw } from "lucide-solid";
import { hoxiAPI } from "../../services/api";
import {
  disconnectProvider,
  errorMessageOf,
  isImportedOpenCodeProvider,
  MASKED_SECRET,
  openProviderModal,
  probeProviderModel,
  resolveOfficialGatewayBaseURL,
  saveCustomProvider,
  setWorkspace,
  workspace,
  type CustomProviderModelDraft,
  type FetchedCustomModelItem,
} from "../../store/workspace";
import { t } from "../../i18n";
import { HelpTip } from "../settings/setting-controls";
import CustomProviderModelSection from "./CustomProviderModelSection";
import ProviderQualityCard from "./ProviderQualityCard";
import ProviderDisconnectButton from "./provider-disconnect-button";
import {
  extractCustomProviderFormState,
  inferProviderNpmFromEndpoint,
  listExistingCustomProviders,
  PROVIDER_VARIANTS,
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

  const existingCustomProviders = createMemo(() => listExistingCustomProviders());

  const isEditing = createMemo(() => Boolean(workspace.editingProviderID));
  const isReadOnlyImported = createMemo(() =>
    Boolean(workspace.editingProviderID && isImportedOpenCodeProvider(workspace.editingProviderID))
  );

  const maybeAutoInferNpm = (nextPid: string, nextUrl: string) => {
    if (isEditing() || manualNpmOverride()) return;
    const inferred = inferProviderNpmFromEndpoint(nextPid, nextUrl);
    if (inferred) setNpmPkg(inferred);
  };

  const loadProviderIntoForm = (editID: string | null) => {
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
  };

  createEffect(() => {
    const editID = workspace.editingProviderID;
    untrack(() => loadProviderIntoForm(editID));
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
      const hdrMap: Record<string, string> = {};
      for (const h of headers()) {
        if (h.key.trim() && h.value.trim()) {
          hdrMap[h.key.trim()] = h.value.trim();
        }
      }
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
    const hdrs: Record<string, string> = {};
    for (const h of headers()) if (h.key.trim() && h.value.trim()) hdrs[h.key.trim()] = h.value.trim();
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

  const onSave = async (ev: Event) => {
    ev.preventDefault();
    if (saving()) return;

    const pid = providerID().trim();
    const name = displayName().trim() || pid;
    const url = baseURL().trim();
    const validModels = models().filter((m) => m.id.trim().length > 0);

    if (!pid || !/^[a-zA-Z0-9._-]+$/.test(pid)) {
      setFeedback({ ok: false, text: t("models.providerIdRequired") });
      return;
    }
    if (!url || !/^https?:\/\/.+/.test(url)) {
      setFeedback({ ok: false, text: t("models.validBaseUrlRequired") });
      return;
    }
    if (validModels.length === 0) {
      setFeedback({ ok: false, text: t("models.atLeastOneModelRequired") });
      return;
    }

    const hdrMap: Record<string, string> = {};
    for (const h of headers()) if (h.key.trim() && h.value.trim()) hdrMap[h.key.trim()] = h.value.trim();

    setSaving(true);
    setFeedback(null);
    try {
      await saveCustomProvider({
        providerID: pid,
        name,
        npm: npmPkg(),
        baseURL: url,
        apiKey: apiKey(),
        preserveExistingKey: preserveExistingKey() && apiKey() === MASKED_SECRET,
        headers: hdrMap,
        models: validModels,
      });
      setWorkspace("editingProviderID", pid);
      setFeedback({ ok: true, text: t("models.providerSaved", { name, count: validModels.length }) });
    } catch (err: any) {
      setFeedback({ ok: false, text: err?.message || t("models.saveCustomProviderFailed") });
    } finally {
      setSaving(false);
    }
  };

  const onForkToHoxiEdit = async () => {
    const pid = providerID().trim();
    if (!pid || saving()) return;
    const name = displayName().trim() || pid;
    const url = baseURL().trim();
    const validModels = models().filter((m) => m.id.trim().length > 0);
    const hdrMap: Record<string, string> = {};
    for (const h of headers()) if (h.key.trim() && h.value.trim()) hdrMap[h.key.trim()] = h.value.trim();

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
      await disconnectProvider(pid);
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
            onClick={() => openProviderModal("providers", null)}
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
                onChange={(e) => setWorkspace("editingProviderID", e.currentTarget.value || null)}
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
                  onClick={() => setWorkspace("editingProviderID", null)}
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
            <button
              type="submit"
              disabled={saving()}
              class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-4 py-2 text-[13px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
            >
              <Show when={!saving()} fallback={<LoaderCircle size={14} class="animate-spin" />}>
                <Check size={14} />
              </Show>
              {t("models.saveAndSelectModel")}
            </button>
          </Show>
        </div>
      </div>
    </form>
  );
}
