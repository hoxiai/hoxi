// web/src/components/settings/DataProfilesSection.tsx
import { createSignal, For, onCleanup, onMount, Show } from "solid-js";
import { CheckCircle2, Database, Download, Globe, KeyRound, Lock, Pencil, Plus, Save, ShieldAlert, Square, Terminal, Trash2 } from "lucide-solid";
import { t } from "../../i18n";
import {
  buildDataProfilePayload,
  dataProfiles,
  errorMessageOf,
  isGoPanelDataProfile,
  loadDataProfiles,
  loadSSHForwards,
  parseDataProfileTargetHint,
  removeDataProfile,
  runDataProfileTest,
  sshForwards,
  stopSSHForward,
  upsertDataProfile,
  type DataProfileFormKind,
  type DataProfileItem,
  type DataProfileTier,
} from "../../store/workspace";
import { DataProfileGoPanelFields } from "./DataProfileGoPanelFields";
import { DataProfileSSHImportPanel } from "./DataProfileSSHImportPanel";
import { SettingGroup } from "./setting-controls";

const fieldClass =
  "rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 font-mono text-[12px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none focus:border-[var(--accent-primary)] disabled:opacity-60";

export function DataProfilesSection() {
  const [showForm, setShowForm] = createSignal(false);
  const [showSSHImport, setShowSSHImport] = createSignal(false);
  const [editingId, setEditingId] = createSignal<string | null>(null);
  const [editingHint, setEditingHint] = createSignal("");
  const [editingHasAuth, setEditingHasAuth] = createSignal(false);
  const [editingHeaderKeys, setEditingHeaderKeys] = createSignal<string[]>([]);

  const [id, setId] = createSignal("");
  const [formKind, setFormKind] = createSignal<DataProfileFormKind>("postgres");
  const [description, setDescription] = createSignal("");
  const [readOnly, setReadOnly] = createSignal(true);
  const [sshTier, setSSHTier] = createSignal<DataProfileTier>("standard");

  // Kind-specific inputs
  const [baseUrl, setBaseUrl] = createSignal("");
  const [bearerToken, setBearerToken] = createSignal("");
  const [gopanelAuthToken, setGopanelAuthToken] = createSignal("");
  const [gopanelEntranceCode, setGopanelEntranceCode] = createSignal("");
  const [dbPath, setDbPath] = createSignal("");
  const [dsn, setDsn] = createSignal("");
  const [host, setHost] = createSignal("");
  const [port, setPort] = createSignal("");
  const [username, setUsername] = createSignal("");
  const [password, setPassword] = createSignal("");
  const [database, setDatabase] = createSignal("");
  const [sslMode, setSslMode] = createSignal("");
  const [keyPath, setKeyPath] = createSignal("");
  const [privateKey, setPrivateKey] = createSignal("");

  const [busy, setBusy] = createSignal(false);
  const [testingId, setTestingId] = createSignal<string | null>(null);
  const [status, setStatus] = createSignal<{ ok: boolean; text: string } | null>(null);
  let statusTimer: ReturnType<typeof setTimeout> | undefined;

  const setTimedStatus = (next: { ok: boolean; text: string }) => {
    if (statusTimer !== undefined) clearTimeout(statusTimer);
    setStatus(next);
    if (next.ok) {
      statusTimer = setTimeout(() => {
        statusTimer = undefined;
        setStatus(null);
      }, 3000);
    }
  };
  onCleanup(() => {
    if (statusTimer !== undefined) clearTimeout(statusTimer);
  });

  onMount(() => {
    void loadDataProfiles().catch(() => {});
    void loadSSHForwards().catch(() => {});
  });

  const clearKindFields = () => {
    setBaseUrl("");
    setBearerToken("");
    setGopanelAuthToken("");
    setGopanelEntranceCode("");
    setDbPath("");
    setDsn("");
    setHost("");
    setPort("");
    setUsername("");
    setPassword("");
    setDatabase("");
    setSslMode("");
    setKeyPath("");
    setPrivateKey("");
  };

  const resetForm = (close = true) => {
    setEditingId(null);
    setEditingHint("");
    setEditingHasAuth(false);
    setEditingHeaderKeys([]);
    setId("");
    setFormKind("postgres");
    setDescription("");
    setReadOnly(true);
    setSSHTier("standard");
    clearKindFields();
    if (close) setShowForm(false);
  };

  const toggleAddForm = () => {
    setShowSSHImport(false);
    if (showForm()) {
      resetForm(true);
    } else {
      resetForm(false);
      setShowForm(true);
    }
  };

  const toggleSSHImport = () => {
    if (showSSHImport()) {
      setShowSSHImport(false);
    } else {
      resetForm(true);
      setShowSSHImport(true);
    }
  };

  const startEdit = (item: DataProfileItem) => {
    setShowSSHImport(false);
    clearKindFields();
    setEditingId(item.id);
    setEditingHint(item.targetHint ?? "");
    setEditingHasAuth(Boolean(item.hasAuth));
    setEditingHeaderKeys(item.headerKeys ?? []);
    setId(item.id);
    setFormKind(isGoPanelDataProfile(item) ? "gopanel" : item.kind);
    setDescription(item.description ?? "");
    setReadOnly(item.readOnly);
    setSSHTier(item.tier === "production" ? "production" : "standard");

    const prefill = parseDataProfileTargetHint(item);
    if (prefill.host) setHost(prefill.host);
    if (prefill.port) setPort(prefill.port);
    if (prefill.username) setUsername(prefill.username);
    if (prefill.database) setDatabase(prefill.database);

    setStatus(null);
    setShowForm(true);
  };

  const canSubmit = () => {
    if (busy() || !id().trim()) return false;
    if (editingId() !== null) return true;
    const k = formKind();
    if (k === "gopanel") {
      return Boolean(baseUrl().trim() && (gopanelAuthToken().trim() || gopanelEntranceCode().trim()));
    }
    if (k === "http_api") return Boolean(baseUrl().trim());
    if (k === "sqlite") return Boolean(dbPath().trim());
    if (k === "postgres" || k === "mysql") return Boolean(host().trim() || dsn().trim());
    return Boolean(host().trim());
  };

  const onSave = async (ev: Event) => {
    ev.preventDefault();
    if (!canSubmit()) return;
    setBusy(true);
    setStatus(null);
    try {
      const k = formKind();
      const payload = buildDataProfilePayload({
        id: id(),
        kind: k === "gopanel" ? "http_api" : k,
        preset: k === "gopanel" ? "gopanel" : undefined,
        description: description(),
        readOnly: readOnly(),
        tier: k === "ssh" ? sshTier() : undefined,
        isEdit: editingId() !== null,
        baseUrl: baseUrl(),
        bearerToken: k === "gopanel" ? "" : bearerToken(),
        gopanelAuthToken: k === "gopanel" ? gopanelAuthToken() : "",
        gopanelEntranceCode: k === "gopanel" ? gopanelEntranceCode() : "",
        dbPath: dbPath(),
        dsn: dsn(),
        host: host(),
        port: port(),
        username: username(),
        password: password(),
        database: database(),
        sslMode: sslMode(),
        keyPath: keyPath(),
        privateKey: privateKey(),
      });
      const saved = await upsertDataProfile(payload);
      resetForm(true);
      setTimedStatus({ ok: true, text: t("settings.dataProfileSaved", { id: saved.id || payload.id }) });
    } catch (err: unknown) {
      setTimedStatus({ ok: false, text: errorMessageOf(err, t("common.error")) });
    } finally {
      setBusy(false);
    }
  };

  const onTest = async (profileId: string) => {
    if (testingId()) return;
    setTestingId(profileId);
    setStatus(null);
    try {
      await runDataProfileTest(profileId);
      setTimedStatus({ ok: true, text: t("settings.dataProfileTestOk", { id: profileId }) });
    } catch (err: unknown) {
      setTimedStatus({ ok: false, text: errorMessageOf(err, t("common.error")) });
    } finally {
      setTestingId(null);
    }
  };

  const onDelete = async (profileId: string) => {
    setStatus(null);
    try {
      await removeDataProfile(profileId);
      if (editingId() === profileId) resetForm(true);
      void loadSSHForwards().catch(() => {});
      setTimedStatus({ ok: true, text: t("settings.dataProfileDeleted", { id: profileId }) });
    } catch (err: unknown) {
      setTimedStatus({ ok: false, text: errorMessageOf(err, t("common.error")) });
    }
  };

  const onStopForward = async (forwardId: string) => {
    setStatus(null);
    try {
      await stopSSHForward(forwardId);
      setTimedStatus({ ok: true, text: t("settings.dataProfileForwardStopped", { id: forwardId }) });
    } catch (err: unknown) {
      setTimedStatus({ ok: false, text: errorMessageOf(err, t("common.error")) });
    }
  };

  const isEditing = () => editingId() !== null;

  return (
    <>
      <SettingGroup
      title={t("settings.dataProfilesTitle")}
      tip={t("settings.dataProfilesSubtitle")}
      action={
        <div class="flex items-center gap-1.5">
          <button
            type="button"
            onClick={toggleSSHImport}
            class="hoxi-press inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            <Download size={12} />
            <span>{t("settings.dataProfileSshImportBtn")}</span>
          </button>
          <button
            type="button"
            onClick={toggleAddForm}
            class="hoxi-press inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            <Show when={!showForm()}>
              <Plus size={12} />
            </Show>
            <span>{showForm() ? t("common.cancel") : t("models.add")}</span>
          </button>
        </div>
      }
    >
      <Show when={showSSHImport()}>
        <DataProfileSSHImportPanel
          onClose={() => setShowSSHImport(false)}
          onImported={(count) =>
            setTimedStatus({ ok: true, text: t("settings.dataProfileSshImported", { count }) })
          }
          onError={(text) => setTimedStatus({ ok: false, text })}
        />
      </Show>

      <Show when={showForm()}>
        <form onSubmit={(e) => void onSave(e)} class="p-4 space-y-2.5">
          <Show when={isEditing()}>
            <div class="text-[11.5px] font-medium text-[var(--accent-primary)]">
              {t("settings.dataProfileEditingBanner", { id: editingId() ?? "" })}
            </div>
          </Show>

          <div class="flex flex-wrap items-center gap-2">
            <input
              type="text"
              disabled={isEditing()}
              placeholder={t("settings.dataProfileIdPlaceholder")}
              value={id()}
              onInput={(e) => setId(e.currentTarget.value)}
              class={`w-44 ${fieldClass}`}
            />
            <select
              disabled={isEditing()}
              value={formKind()}
              onChange={(e) => {
                const next = e.currentTarget.value as DataProfileFormKind;
                setFormKind(next);
                if (next === "gopanel") setReadOnly(true);
                clearKindFields();
              }}
              class="rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-primary)] outline-none disabled:opacity-60"
            >
              <option value="postgres">PostgreSQL</option>
              <option value="mysql">MySQL</option>
              <option value="sqlite">SQLite</option>
              <option value="ssh">SSH Host</option>
              <option value="gopanel">{t("settings.dataProfileKindGoPanel")}</option>
              <option value="http_api">HTTP API</option>
            </select>
            <input
              type="text"
              placeholder={t("settings.dataProfileDescriptionPlaceholder")}
              value={description()}
              onInput={(e) => setDescription(e.currentTarget.value)}
              class={`min-w-[180px] flex-1 ${fieldClass}`}
            />
          </div>

          <Show when={formKind() === "gopanel"}>
            <DataProfileGoPanelFields
              isEditing={isEditing()}
              editingHint={editingHint()}
              editingHasAuth={editingHasAuth()}
              editingHeaderKeys={editingHeaderKeys()}
              baseUrl={baseUrl()}
              onBaseUrlInput={setBaseUrl}
              authToken={gopanelAuthToken()}
              onAuthTokenInput={setGopanelAuthToken}
              entranceCode={gopanelEntranceCode()}
              onEntranceCodeInput={setGopanelEntranceCode}
              fieldClass={fieldClass}
            />
          </Show>

          <Show when={formKind() === "http_api"}>
            <div class="grid gap-2 sm:grid-cols-2">
              <input
                type="text"
                placeholder={
                  isEditing() && editingHint()
                    ? t("settings.dataProfileKeepCurrentPlaceholder", { hint: editingHint() })
                    : t("settings.dataProfileBaseUrlPlaceholder")
                }
                value={baseUrl()}
                onInput={(e) => setBaseUrl(e.currentTarget.value)}
                class={`w-full ${fieldClass}`}
              />
              <input
                type="password"
                autocomplete="off"
                placeholder={
                  isEditing() && editingHasAuth()
                    ? t("settings.dataProfileKeepSecretPlaceholder")
                    : t("settings.dataProfileBearerPlaceholder")
                }
                value={bearerToken()}
                onInput={(e) => setBearerToken(e.currentTarget.value)}
                class={`w-full ${fieldClass}`}
              />
            </div>
          </Show>

          <Show when={formKind() === "sqlite"}>
            <div>
              <input
                type="text"
                placeholder={
                  isEditing() && editingHint()
                    ? t("settings.dataProfileKeepCurrentPlaceholder", { hint: editingHint() })
                    : t("settings.dataProfileDbPathPlaceholder")
                }
                value={dbPath()}
                onInput={(e) => setDbPath(e.currentTarget.value)}
                class={`w-full ${fieldClass}`}
              />
            </div>
          </Show>

          <Show when={formKind() === "postgres" || formKind() === "mysql"}>
            <div class="space-y-2">
              <input
                type="password"
                autocomplete="off"
                placeholder={t("settings.dataProfileDsnPlaceholder")}
                value={dsn()}
                onInput={(e) => setDsn(e.currentTarget.value)}
                class={`w-full ${fieldClass}`}
              />
              <div class="grid gap-2 sm:grid-cols-3">
                <input
                  type="text"
                  placeholder={t("settings.dataProfileHostPlaceholder")}
                  value={host()}
                  onInput={(e) => setHost(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
                <input
                  type="text"
                  inputMode="numeric"
                  placeholder={t("settings.dataProfilePortPlaceholder", {
                    port: formKind() === "postgres" ? 5432 : 3306,
                  })}
                  value={port()}
                  onInput={(e) => setPort(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
                <input
                  type="text"
                  placeholder={t("settings.dataProfileDatabasePlaceholder")}
                  value={database()}
                  onInput={(e) => setDatabase(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
                <input
                  type="text"
                  placeholder={t("settings.dataProfileUsernamePlaceholder")}
                  value={username()}
                  onInput={(e) => setUsername(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
                <input
                  type="password"
                  autocomplete="off"
                  placeholder={
                    isEditing() && editingHasAuth()
                      ? t("settings.dataProfileKeepSecretPlaceholder")
                      : t("settings.dataProfilePasswordPlaceholder")
                  }
                  value={password()}
                  onInput={(e) => setPassword(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
                <input
                  type="text"
                  placeholder={t("settings.dataProfileSslModePlaceholder")}
                  value={sslMode()}
                  onInput={(e) => setSslMode(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
              </div>
            </div>
          </Show>

          <Show when={formKind() === "ssh"}>
            <div class="space-y-2">
              <div class="grid gap-2 sm:grid-cols-3">
                <input
                  type="text"
                  placeholder={t("settings.dataProfileSshHostPlaceholder")}
                  value={host()}
                  onInput={(e) => setHost(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
                <input
                  type="text"
                  inputMode="numeric"
                  placeholder={t("settings.dataProfilePortPlaceholder", { port: 22 })}
                  value={port()}
                  onInput={(e) => setPort(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
                <input
                  type="text"
                  placeholder={t("settings.dataProfileUsernamePlaceholder")}
                  value={username()}
                  onInput={(e) => setUsername(e.currentTarget.value)}
                  class={`w-full ${fieldClass}`}
                />
              </div>
              <input
                type="text"
                placeholder={
                  isEditing() && editingHasAuth()
                    ? t("settings.dataProfileKeepSecretPlaceholder")
                    : t("settings.dataProfileKeyPathPlaceholder")
                }
                value={keyPath()}
                onInput={(e) => setKeyPath(e.currentTarget.value)}
                class={`w-full ${fieldClass}`}
              />
              <textarea
                rows={2}
                spellcheck={false}
                placeholder={
                  isEditing() && editingHasAuth()
                    ? t("settings.dataProfileKeepSecretPlaceholder")
                    : t("settings.dataProfilePrivateKeyPlaceholder")
                }
                value={privateKey()}
                onInput={(e) => setPrivateKey(e.currentTarget.value)}
                class={`w-full resize-y ${fieldClass}`}
              />
              <div class="flex flex-wrap items-center gap-2 pt-0.5">
                <label class="text-[11.5px] font-medium text-[var(--text-secondary)]">
                  {t("settings.dataProfileSshTierLabel")}
                </label>
                <select
                  value={sshTier()}
                  onChange={(e) => setSSHTier(e.currentTarget.value === "production" ? "production" : "standard")}
                  class="rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] text-[var(--text-primary)] outline-none"
                >
                  <option value="standard">{t("settings.dataProfileSshTierStandard")}</option>
                  <option value="production">{t("settings.dataProfileSshTierProduction")}</option>
                </select>
                <Show when={sshTier() === "production"}>
                  <span class="text-[11px] text-[var(--danger-text)]">
                    {t("settings.dataProfileSshTierProductionHint")}
                  </span>
                </Show>
              </div>
            </div>
          </Show>

          <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
            <label class="inline-flex items-center gap-1.5 px-1 text-[12px] text-[var(--text-secondary)] cursor-pointer select-none">
              <input
                type="checkbox"
                checked={readOnly()}
                onChange={(e) => setReadOnly(e.currentTarget.checked)}
                class="accent-[var(--accent-primary)]"
              />
              <Lock size={12} class="text-[var(--accent-primary)]" />
              <span>{t("settings.dataProfileReadOnlyLabel")}</span>
            </label>
            <div class="flex items-center gap-2">
              <button
                type="submit"
                disabled={!canSubmit()}
                class="inline-flex items-center gap-1 rounded-xl bg-[var(--accent-primary)] px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] disabled:opacity-40 cursor-pointer"
              >
                <Show when={isEditing()} fallback={<Plus size={13} />}>
                  <Save size={13} />
                </Show>
                <span>{isEditing() ? t("common.save") : t("models.add")}</span>
              </button>
            </div>
          </div>
        </form>
      </Show>

      <Show
        when={dataProfiles().length > 0}
        fallback={
          <Show when={!showForm() && !showSSHImport()}>
            <p class="px-5 py-3.5 text-[12.5px] text-[var(--text-muted)]">
              {t("settings.dataProfilesEmpty")}
            </p>
          </Show>
        }
      >
        <div class="p-4 space-y-1.5">
          <For each={dataProfiles()}>
            {(item) => (
              <div class="flex items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70 px-3.5 py-2">
                <div class="flex items-center gap-2 min-w-0">
                  <Show
                    when={item.kind === "ssh"}
                    fallback={
                      <Show
                        when={item.kind === "http_api"}
                        fallback={<Database size={14} class="text-[var(--accent-primary)] shrink-0" />}
                      >
                        <Globe size={14} class="text-[var(--accent-primary)] shrink-0" />
                      </Show>
                    }
                  >
                    <Terminal size={14} class="text-[var(--accent-primary)] shrink-0" />
                  </Show>
                  <span class="font-mono text-[12px] font-semibold text-[var(--text-primary)] shrink-0">
                    {item.id}
                  </span>
                  <span class="rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] uppercase text-[var(--text-secondary)] shrink-0">
                    {isGoPanelDataProfile(item) ? "gopanel" : item.kind}
                  </span>
                  <Show when={item.readOnly}>
                    <span class="rounded-md bg-[var(--ok-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--ok-text)] shrink-0">
                      RO
                    </span>
                  </Show>
                  <Show when={item.kind === "ssh" && item.tier === "production"}>
                    <span class="inline-flex items-center gap-0.5 rounded-md bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10px] font-semibold text-[var(--danger-text)] shrink-0">
                      <ShieldAlert size={10} />
                      <span>{t("settings.dataProfileProdBadge")}</span>
                    </span>
                  </Show>
                  <Show when={item.hasAuth}>
                    <span class="inline-flex items-center gap-0.5 rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--accent-primary)] shrink-0">
                      <KeyRound size={10} />
                      <span>{t("settings.dataProfileAuthBadge")}</span>
                    </span>
                  </Show>
                  <Show when={item.targetHint}>
                    <span
                      title={item.description || item.targetHint}
                      class="truncate font-mono text-[11px] text-[var(--text-muted)]"
                    >
                      {item.targetHint}
                    </span>
                  </Show>
                </div>
                <div class="flex items-center gap-1.5 shrink-0">
                  <button
                    type="button"
                    onClick={() => startEdit(item)}
                    title={t("settings.dataProfileEditBtn")}
                    aria-label={t("settings.dataProfileEditBtn")}
                    class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    <Pencil size={12} />
                    <span>{t("settings.dataProfileEditBtn")}</span>
                  </button>
                  <button
                    type="button"
                    disabled={testingId() === item.id}
                    onClick={() => void onTest(item.id)}
                    class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    <CheckCircle2 size={12} />
                    {testingId() === item.id ? t("settings.dataProfileTestingBtn") : t("settings.dataProfileTestBtn")}
                  </button>
                  <button
                    type="button"
                    onClick={() => void onDelete(item.id)}
                    title={t("common.delete")}
                    aria-label={t("common.delete")}
                    class="text-[var(--text-muted)] hover:text-[var(--danger-text)] p-1 cursor-pointer"
                  >
                    <Trash2 size={13} />
                  </button>
                </div>
              </div>
            )}
          </For>
        </div>
      </Show>

      <Show when={sshForwards().length > 0}>
        <div class="border-t border-[var(--border-subtle)] px-4 py-3 space-y-1.5">
          <div class="text-[11.5px] font-medium text-[var(--text-secondary)]">
            {t("settings.dataProfileForwardsTitle")}
          </div>
          <For each={sshForwards()}>
            {(fwd) => (
              <div class="flex items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)]/60 px-3 py-1.5 text-[11.5px]">
                <div class="flex items-center gap-2 min-w-0 font-mono">
                  <span class="font-semibold text-[var(--text-primary)] shrink-0">{fwd.profileID}</span>
                  <span class="truncate text-[var(--accent-primary)]">{fwd.previewUrl}</span>
                  <span class="text-[var(--text-muted)] shrink-0">
                    → {fwd.remoteHost}:{fwd.remotePort}
                  </span>
                </div>
                <button
                  type="button"
                  onClick={() => void onStopForward(fwd.id)}
                  class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] text-[var(--danger-text)] hover:bg-[var(--danger-surface)] cursor-pointer shrink-0"
                >
                  <Square size={10} />
                  <span>{t("settings.dataProfileForwardsStopBtn")}</span>
                </button>
              </div>
            )}
          </For>
        </div>
      </Show>

      <Show when={status()}>
        <div class="px-4 py-2.5">
          <div
            class={`rounded-xl border px-3.5 py-2 text-[12px] ${
              status()!.ok
                ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                : "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
            }`}
          >
            {status()!.text}
          </div>
        </div>
      </Show>
    </SettingGroup>
    </>
  );
}
