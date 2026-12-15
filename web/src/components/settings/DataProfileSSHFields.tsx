// web/src/components/settings/DataProfileSSHFields.tsx
import { createEffect, createSignal, Show } from "solid-js";
import { ChevronDown, ChevronRight, FileKey2, FolderOpen, KeyRound, ShieldCheck, Upload, X } from "lucide-solid";
import { t } from "../../i18n";
import {
  errorMessageOf,
  pickSSHKeyOrCertFile,
  type DataProfileTier,
  type SSHAuthType,
} from "../../store/workspace";

const MAX_SSH_TEXT_FILE_BYTES = 64 * 1024;

export interface DataProfileSSHFieldsProps {
  resetKey: string;
  isEditing: boolean;
  editingHasAuth: boolean;
  editingAuthType?: SSHAuthType;
  editingKeyHint?: string;
  editingHasCertificate: boolean;
  editingCertificateHint?: string;
  host: string;
  onHostInput: (value: string) => void;
  port: string;
  onPortInput: (value: string) => void;
  username: string;
  onUsernameInput: (value: string) => void;
  authMode: SSHAuthType;
  onAuthModeChange: (mode: SSHAuthType) => void;
  keyPath: string;
  onKeyPathInput: (value: string) => void;
  privateKey: string;
  onPrivateKeyInput: (value: string) => void;
  certificatePath: string;
  onCertificatePathInput: (value: string) => void;
  certificate: string;
  onCertificateInput: (value: string) => void;
  clearCertificate: boolean;
  onClearCertificateChange: (next: boolean) => void;
  sshTier: DataProfileTier;
  onSSHTierChange: (tier: DataProfileTier) => void;
  fieldClass: string;
  onError: (text: string) => void;
}

async function readBoundedSSHTextFile(file: File): Promise<string> {
  if (file.size > MAX_SSH_TEXT_FILE_BYTES) {
    throw new Error(t("settings.dataProfileSshFileTooLarge"));
  }
  const text = await file.text();
  if (text.includes("\0")) {
    throw new Error(t("settings.dataProfileSshFileBinaryError"));
  }
  const trimmed = text.trim();
  if (!trimmed) {
    throw new Error(t("settings.dataProfileSshFileEmptyError"));
  }
  return trimmed;
}

export function DataProfileSSHFields(props: DataProfileSSHFieldsProps) {
  const [pickingKey, setPickingKey] = createSignal(false);
  const [pickingCert, setPickingCert] = createSignal(false);
  const [loadedKeyName, setLoadedKeyName] = createSignal("");
  const [loadedCertName, setLoadedCertName] = createSignal("");
  const [certExpanded, setCertExpanded] = createSignal(false);

  createEffect(() => {
    void props.resetKey;
    setLoadedKeyName("");
    setLoadedCertName("");
    setCertExpanded(false);
  });

  let keyFileInputRef: HTMLInputElement | undefined;
  let certFileInputRef: HTMLInputElement | undefined;

  const showCertSection = () =>
    certExpanded() ||
    Boolean(props.certificatePath.trim()) ||
    Boolean(props.certificate.trim()) ||
    (props.editingHasCertificate && !props.clearCertificate);

  const onBrowseKeyFile = async () => {
    if (pickingKey()) return;
    setPickingKey(true);
    try {
      const res = await pickSSHKeyOrCertFile("ssh-key", t("settings.dataProfileSshPickKeyTitle"));
      if (res.unavailable) {
        keyFileInputRef?.click();
        return;
      }
      if (res.error) {
        props.onError(res.error);
        return;
      }
      if (!res.canceled && res.path) {
        props.onKeyPathInput(res.path);
      }
    } catch {
      keyFileInputRef?.click();
    } finally {
      setPickingKey(false);
    }
  };

  const onKeyFilePickedFromBrowser = async (ev: Event) => {
    const input = ev.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    input.value = "";
    if (!file) return;
    try {
      const content = await readBoundedSSHTextFile(file);
      props.onAuthModeChange("private_key");
      props.onPrivateKeyInput(content);
      setLoadedKeyName(file.name);
    } catch (err: unknown) {
      props.onError(errorMessageOf(err, t("common.error")));
    }
  };

  const onBrowseCertFile = async () => {
    if (pickingCert()) return;
    setPickingCert(true);
    try {
      const res = await pickSSHKeyOrCertFile("ssh-cert", t("settings.dataProfileSshPickCertTitle"));
      if (res.unavailable) {
        certFileInputRef?.click();
        return;
      }
      if (res.error) {
        props.onError(res.error);
        return;
      }
      if (!res.canceled && res.path) {
        props.onClearCertificateChange(false);
        props.onCertificateInput("");
        setLoadedCertName("");
        props.onCertificatePathInput(res.path);
      }
    } catch {
      certFileInputRef?.click();
    } finally {
      setPickingCert(false);
    }
  };

  const onCertFilePickedFromBrowser = async (ev: Event) => {
    const input = ev.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    input.value = "";
    if (!file) return;
    try {
      const content = await readBoundedSSHTextFile(file);
      props.onClearCertificateChange(false);
      props.onCertificatePathInput("");
      props.onCertificateInput(content);
      setLoadedCertName(file.name);
    } catch (err: unknown) {
      props.onError(errorMessageOf(err, t("common.error")));
    }
  };

  const keyPathPlaceholder = () => {
    if (props.isEditing && props.editingAuthType === "key_file") {
      return props.editingKeyHint
        ? t("settings.dataProfileKeepCurrentPlaceholder", { hint: props.editingKeyHint })
        : t("settings.dataProfileKeepSecretPlaceholder");
    }
    return t("settings.dataProfileKeyPathPlaceholder");
  };

  const privateKeyPlaceholder = () => {
    if (props.isEditing && props.editingAuthType === "private_key") {
      return t("settings.dataProfileKeepSecretPlaceholder");
    }
    return t("settings.dataProfilePrivateKeyPlaceholder");
  };

  const certPathPlaceholder = () => {
    if (props.isEditing && props.editingHasCertificate && !props.clearCertificate) {
      return props.editingCertificateHint
        ? t("settings.dataProfileKeepCurrentPlaceholder", { hint: props.editingCertificateHint })
        : t("settings.dataProfileKeepSecretPlaceholder");
    }
    return t("settings.dataProfileSshCertPathPlaceholder");
  };

  const authBtnClass = (active: boolean) =>
    `hoxi-press inline-flex items-center gap-1 rounded-lg px-2.5 py-1 text-[11.5px] font-medium transition-colors cursor-pointer ${
      active
        ? "bg-[var(--bg-panel)] text-[var(--accent-primary)] shadow-2xs"
        : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
    }`;

  return (
    <div class="space-y-2.5">
      <input
        ref={keyFileInputRef}
        type="file"
        class="hidden"
        onChange={(e) => void onKeyFilePickedFromBrowser(e)}
      />
      <input
        ref={certFileInputRef}
        type="file"
        class="hidden"
        onChange={(e) => void onCertFilePickedFromBrowser(e)}
      />

      {/* Host / IP, Port, Username */}
      <div class="grid gap-2 sm:grid-cols-3">
        <input
          type="text"
          placeholder={t("settings.dataProfileSshHostPlaceholder")}
          value={props.host}
          onInput={(e) => props.onHostInput(e.currentTarget.value)}
          class={`w-full ${props.fieldClass}`}
        />
        <input
          type="text"
          inputMode="numeric"
          placeholder={t("settings.dataProfilePortPlaceholder", { port: 22 })}
          value={props.port}
          onInput={(e) => props.onPortInput(e.currentTarget.value)}
          class={`w-full ${props.fieldClass}`}
        />
        <input
          type="text"
          placeholder={t("settings.dataProfileSshUsernamePlaceholder")}
          value={props.username}
          onInput={(e) => props.onUsernameInput(e.currentTarget.value)}
          class={`w-full ${props.fieldClass}`}
        />
      </div>

      {/* Authentication Mode Selector */}
      <div class="space-y-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)]/45 p-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-[11.5px] font-medium text-[var(--text-secondary)]">
            {t("settings.dataProfileSshAuthLabel")}
          </span>
          <div class="inline-flex items-center gap-0.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-0.5">
            <button
              type="button"
              onClick={() => props.onAuthModeChange("key_file")}
              class={authBtnClass(props.authMode === "key_file")}
            >
              <FileKey2 size={12} />
              <span>{t("settings.dataProfileSshAuthKeyFile")}</span>
            </button>
            <button
              type="button"
              onClick={() => props.onAuthModeChange("private_key")}
              class={authBtnClass(props.authMode === "private_key")}
            >
              <KeyRound size={12} />
              <span>{t("settings.dataProfileSshAuthPastePem")}</span>
            </button>
            <button
              type="button"
              onClick={() => props.onAuthModeChange("agent")}
              class={authBtnClass(props.authMode === "agent")}
            >
              <ShieldCheck size={12} />
              <span>{t("settings.dataProfileSshAuthAgent")}</span>
            </button>
          </div>
        </div>

        <Show when={props.authMode === "key_file"}>
          <div class="flex items-center gap-2">
            <input
              type="text"
              placeholder={keyPathPlaceholder()}
              value={props.keyPath}
              onInput={(e) => props.onKeyPathInput(e.currentTarget.value)}
              class={`min-w-0 flex-1 ${props.fieldClass}`}
            />
            <button
              type="button"
              disabled={pickingKey()}
              onClick={() => void onBrowseKeyFile()}
              class="hoxi-press inline-flex shrink-0 items-center gap-1.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-50 transition-colors cursor-pointer"
            >
              <FolderOpen size={12} />
              <span>{t("settings.dataProfileSshChooseFileBtn")}</span>
            </button>
          </div>
        </Show>

        <Show when={props.authMode === "private_key"}>
          <div class="space-y-1.5">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-1.5">
                <Show when={loadedKeyName()}>
                  <span class="inline-flex items-center gap-1 rounded-md bg-[var(--ok-surface)] px-2 py-0.5 font-mono text-[11px] text-[var(--ok-text)]">
                    <span>{t("settings.dataProfileSshFileLoadedBadge", { name: loadedKeyName() })}</span>
                  </span>
                </Show>
              </div>
              <button
                type="button"
                onClick={() => keyFileInputRef?.click()}
                class="hoxi-press inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11.5px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                <Upload size={11} />
                <span>{t("settings.dataProfileSshLoadFromFileBtn")}</span>
              </button>
            </div>
            <textarea
              rows={3}
              spellcheck={false}
              placeholder={privateKeyPlaceholder()}
              value={props.privateKey}
              onInput={(e) => {
                setLoadedKeyName("");
                props.onPrivateKeyInput(e.currentTarget.value);
              }}
              class={`w-full resize-y ${props.fieldClass}`}
            />
          </div>
        </Show>

        <Show when={props.authMode === "agent"}>
          <p class="text-[11.5px] text-[var(--text-muted)]">
            {t("settings.dataProfileSshAgentHint")}
          </p>
        </Show>

        {/* Optional OpenSSH Certificate (*-cert.pub) */}
        <div class="border-t border-[var(--border-subtle)]/70 pt-2">
          <div class="flex items-center justify-between gap-2">
            <button
              type="button"
              onClick={() => setCertExpanded((v) => !v)}
              class="inline-flex items-center gap-1 text-[11.5px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            >
              <Show when={showCertSection()} fallback={<ChevronRight size={13} />}>
                <ChevronDown size={13} />
              </Show>
              <span>{t("settings.dataProfileSshCertToggle")}</span>
              <Show when={props.editingHasCertificate && !props.clearCertificate}>
                <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-mono text-[var(--accent-primary)]">
                  CERT
                </span>
              </Show>
            </button>
            <Show when={props.editingHasCertificate && !props.clearCertificate}>
              <button
                type="button"
                onClick={() => {
                  props.onClearCertificateChange(true);
                  props.onCertificatePathInput("");
                  props.onCertificateInput("");
                  setLoadedCertName("");
                }}
                class="inline-flex items-center gap-0.5 text-[11px] text-[var(--text-muted)] hover:text-[var(--danger-text)] cursor-pointer"
              >
                <X size={11} />
                <span>{t("settings.dataProfileSshCertClearBtn")}</span>
              </button>
            </Show>
          </div>

          <Show when={showCertSection()}>
            <div class="mt-2 space-y-2">
              <div class="flex items-center gap-2">
                <input
                  type="text"
                  placeholder={certPathPlaceholder()}
                  value={props.certificatePath}
                  onInput={(e) => {
                    props.onClearCertificateChange(false);
                    props.onCertificateInput("");
                    setLoadedCertName("");
                    props.onCertificatePathInput(e.currentTarget.value);
                  }}
                  class={`min-w-0 flex-1 ${props.fieldClass}`}
                />
                <button
                  type="button"
                  disabled={pickingCert()}
                  onClick={() => void onBrowseCertFile()}
                  class="hoxi-press inline-flex shrink-0 items-center gap-1.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-50 transition-colors cursor-pointer"
                >
                  <FolderOpen size={12} />
                  <span>{t("settings.dataProfileSshChooseCertBtn")}</span>
                </button>
                <button
                  type="button"
                  onClick={() => certFileInputRef?.click()}
                  title={t("settings.dataProfileSshLoadFromFileBtn")}
                  class="hoxi-press inline-flex shrink-0 items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <Upload size={12} />
                  <span>{t("settings.dataProfileSshLoadFromFileBtn")}</span>
                </button>
              </div>
              <Show when={loadedCertName()}>
                <div class="flex items-center gap-1.5">
                  <span class="inline-flex items-center gap-1 rounded-md bg-[var(--ok-surface)] px-2 py-0.5 font-mono text-[11px] text-[var(--ok-text)]">
                    <span>{t("settings.dataProfileSshFileLoadedBadge", { name: loadedCertName() })}</span>
                  </span>
                </div>
              </Show>
              <textarea
                rows={2}
                spellcheck={false}
                placeholder={t("settings.dataProfileSshCertPastePlaceholder")}
                value={props.certificate}
                onInput={(e) => {
                  props.onClearCertificateChange(false);
                  props.onCertificatePathInput("");
                  setLoadedCertName("");
                  props.onCertificateInput(e.currentTarget.value);
                }}
                class={`w-full resize-y ${props.fieldClass}`}
              />
            </div>
          </Show>
        </div>
      </div>

      {/* Environment Tier & Key Note */}
      <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
        <div class="flex flex-wrap items-center gap-2">
          <label class="text-[11.5px] font-medium text-[var(--text-secondary)]">
            {t("settings.dataProfileSshTierLabel")}
          </label>
          <select
            value={props.sshTier}
            onChange={(e) => props.onSSHTierChange(e.currentTarget.value === "production" ? "production" : "standard")}
            class="rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] text-[var(--text-primary)] outline-none"
          >
            <option value="standard">{t("settings.dataProfileSshTierStandard")}</option>
            <option value="production">{t("settings.dataProfileSshTierProduction")}</option>
          </select>
          <Show when={props.sshTier === "production"}>
            <span class="text-[11px] text-[var(--danger-text)]">
              {t("settings.dataProfileSshTierProductionHint")}
            </span>
          </Show>
        </div>
        <span class="text-[11px] text-[var(--text-muted)]">
          {t("settings.dataProfileSshNoPasswordHint")}
        </span>
      </div>
    </div>
  );
}
