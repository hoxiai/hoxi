// web/src/components/settings/DataProfileForm.tsx
import { createEffect, createSignal, Show } from "solid-js";
import { CheckCircle2, Lock, Plus, Save } from "lucide-solid";
import { t } from "../../i18n";
import {
  buildDataProfilePayload,
  errorMessageOf,
  isGoPanelDataProfile,
  parseDataProfileTargetHint,
  runDataProfileTest,
  upsertDataProfile,
  type DataProfileFormKind,
  type DataProfileItem,
  type DataProfileTier,
  type SSHAuthType,
} from "../../store/workspace";
import { DataProfileGoPanelFields } from "./DataProfileGoPanelFields";
import { DataProfileSSHFields } from "./DataProfileSSHFields";

export type DataProfileCategory = "ssh" | "database" | "api";

const fieldClass =
  "rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 font-mono text-[12px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none focus:border-[var(--accent-primary)] disabled:opacity-60";

export function defaultKindForCategory(category: DataProfileCategory): DataProfileFormKind {
  if (category === "ssh") return "ssh";
  if (category === "api") return "gopanel";
  return "postgres";
}

export function categoryForProfile(item: DataProfileItem): DataProfileCategory {
  if (item.kind === "ssh") return "ssh";
  if (item.kind === "http_api") return "api";
  return "database";
}

export interface DataProfileFormProps {
  category: DataProfileCategory;
  editingItem: DataProfileItem | null;
  onSaved: (savedId: string, testedOk?: boolean) => void;
  onSavedTestFailed?: (saved: DataProfileItem, errorText: string) => void;
  onCancel: () => void;
  onError: (text: string) => void;
}

export function DataProfileForm(props: DataProfileFormProps) {
  const [id, setId] = createSignal("");
  const [formKind, setFormKind] = createSignal<DataProfileFormKind>(defaultKindForCategory(props.category));
  const [description, setDescription] = createSignal("");
  const [readOnly, setReadOnly] = createSignal(true);
  const [sshTier, setSSHTier] = createSignal<DataProfileTier>("standard");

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
  const [sshAuthMode, setSSHAuthMode] = createSignal<SSHAuthType>("key_file");
  const [keyPath, setKeyPath] = createSignal("");
  const [privateKey, setPrivateKey] = createSignal("");
  const [certificatePath, setCertificatePath] = createSignal("");
  const [certificate, setCertificate] = createSignal("");
  const [clearCertificate, setClearCertificate] = createSignal(false);
  const [busyMode, setBusyMode] = createSignal<"save" | "test" | null>(null);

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
    setSSHAuthMode("key_file");
    setKeyPath("");
    setPrivateKey("");
    setCertificatePath("");
    setCertificate("");
    setClearCertificate(false);
  };

  createEffect(() => {
    const item = props.editingItem;
    clearKindFields();
    if (!item) {
      setId("");
      setFormKind(defaultKindForCategory(props.category));
      setDescription("");
      setReadOnly(true);
      setSSHTier("standard");
      return;
    }
    setId(item.id);
    setFormKind(isGoPanelDataProfile(item) ? "gopanel" : item.kind);
    setDescription(item.description ?? "");
    setReadOnly(item.readOnly);
    setSSHTier(item.tier === "production" ? "production" : "standard");
    if (item.kind === "ssh") {
      setSSHAuthMode(item.authType ?? (item.hasAuth ? "key_file" : "agent"));
    }

    const prefill = parseDataProfileTargetHint(item);
    if (prefill.host) setHost(prefill.host);
    if (prefill.port) setPort(prefill.port);
    if (prefill.username) setUsername(prefill.username);
    if (prefill.database) setDatabase(prefill.database);
  });

  const isEditing = () => props.editingItem !== null;
  const editingHint = () => props.editingItem?.targetHint ?? "";
  const editingHasAuth = () => Boolean(props.editingItem?.hasAuth);
  const editingAuthType = () => props.editingItem?.authType;
  const editingKeyHint = () => props.editingItem?.keyHint;
  const editingHasCertificate = () => Boolean(props.editingItem?.hasCertificate);
  const editingCertificateHint = () => props.editingItem?.certificateHint;
  const editingHeaderKeys = () => props.editingItem?.headerKeys ?? [];

  const canSubmit = () => {
    if (busyMode() !== null || !id().trim()) return false;
    const k = formKind();
    if (k === "ssh") {
      if (!isEditing() && !host().trim()) return false;
      const mode = sshAuthMode();
      const keepingExistingAuth =
        isEditing() &&
        editingHasAuth() &&
        (editingAuthType() === mode || (editingAuthType() === undefined && mode === "key_file"));
      if (mode === "key_file" && !keyPath().trim() && !keepingExistingAuth) return false;
      if (mode === "private_key" && !privateKey().trim() && !keepingExistingAuth) return false;
      return true;
    }
    if (isEditing()) return true;
    if (k === "gopanel") {
      return Boolean(baseUrl().trim() && (gopanelAuthToken().trim() || gopanelEntranceCode().trim()));
    }
    if (k === "http_api") return Boolean(baseUrl().trim());
    if (k === "sqlite") return Boolean(dbPath().trim());
    return Boolean(host().trim() || dsn().trim());
  };

  const submitForm = async (andTest: boolean) => {
    if (!canSubmit()) return;
    setBusyMode(andTest ? "test" : "save");
    try {
      const k = formKind();
      const payload = buildDataProfilePayload({
        id: id(),
        kind: k === "gopanel" ? "http_api" : k,
        preset: k === "gopanel" ? "gopanel" : undefined,
        description: description(),
        readOnly: readOnly(),
        tier: k === "ssh" ? sshTier() : undefined,
        isEdit: isEditing(),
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
        sshAuthMode: k === "ssh" ? sshAuthMode() : undefined,
        keyPath: keyPath(),
        privateKey: privateKey(),
        certificatePath: k === "ssh" ? certificatePath() : "",
        certificate: k === "ssh" ? certificate() : "",
        clearCertificate: k === "ssh" ? clearCertificate() : false,
      });
      const saved = await upsertDataProfile(payload);
      const savedId = saved.id || payload.id;
      if (andTest) {
        try {
          await runDataProfileTest(savedId);
          props.onSaved(savedId, true);
        } catch (err: unknown) {
          const errorText = t("settings.dataProfileSavedTestFailed", {
            id: savedId,
            error: errorMessageOf(err, t("common.error")),
          });
          if (props.onSavedTestFailed) {
            props.onSavedTestFailed(saved, errorText);
          } else {
            props.onError(errorText);
          }
        }
        return;
      }
      props.onSaved(savedId, false);
    } catch (err: unknown) {
      props.onError(errorMessageOf(err, t("common.error")));
    } finally {
      setBusyMode(null);
    }
  };

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        void submitForm(false);
      }}
      class="p-4 space-y-2.5"
    >
      <Show when={isEditing()}>
        <div class="text-[11.5px] font-medium text-[var(--accent-primary)]">
          {t("settings.dataProfileEditingBanner", { id: props.editingItem?.id ?? "" })}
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
        <Show when={props.category !== "ssh"}>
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
            <Show when={props.category === "database"}>
              <option value="postgres">PostgreSQL</option>
              <option value="mysql">MySQL</option>
              <option value="sqlite">SQLite</option>
            </Show>
            <Show when={props.category === "api"}>
              <option value="gopanel">{t("settings.dataProfileKindGoPanel")}</option>
              <option value="http_api">HTTP API</option>
            </Show>
          </select>
        </Show>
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
        <DataProfileSSHFields
          resetKey={props.editingItem?.id ?? "__new__"}
          isEditing={isEditing()}
          editingHasAuth={editingHasAuth()}
          editingAuthType={editingAuthType()}
          editingKeyHint={editingKeyHint()}
          editingHasCertificate={editingHasCertificate()}
          editingCertificateHint={editingCertificateHint()}
          host={host()}
          onHostInput={setHost}
          port={port()}
          onPortInput={setPort}
          username={username()}
          onUsernameInput={setUsername}
          authMode={sshAuthMode()}
          onAuthModeChange={setSSHAuthMode}
          keyPath={keyPath()}
          onKeyPathInput={setKeyPath}
          privateKey={privateKey()}
          onPrivateKeyInput={setPrivateKey}
          certificatePath={certificatePath()}
          onCertificatePathInput={setCertificatePath}
          certificate={certificate()}
          onCertificateInput={setCertificate}
          clearCertificate={clearCertificate()}
          onClearCertificateChange={setClearCertificate}
          sshTier={sshTier()}
          onSSHTierChange={setSSHTier}
          fieldClass={fieldClass}
          onError={(text) => props.onError(text)}
        />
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
            type="button"
            onClick={() => props.onCancel()}
            class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            {t("common.cancel")}
          </button>
          <button
            type="button"
            disabled={!canSubmit()}
            onClick={() => void submitForm(true)}
            class="inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 transition-colors cursor-pointer"
          >
            <CheckCircle2 size={13} />
            <span>
              {busyMode() === "test"
                ? t("settings.dataProfileTestingBtn")
                : t("settings.dataProfileSaveAndTestBtn")}
            </span>
          </button>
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
  );
}
