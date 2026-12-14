// web/src/components/settings/DataProfileGoPanelFields.tsx
import { createMemo, onMount, Show } from "solid-js";
import { Link2 } from "lucide-solid";
import { t } from "../../i18n";
import { loadRemoteTunnelStatus, remoteTunnel } from "../../store/workspace";

export interface DataProfileGoPanelFieldsProps {
  isEditing: boolean;
  editingHint: string;
  editingHasAuth: boolean;
  editingHeaderKeys: readonly string[];
  baseUrl: string;
  onBaseUrlInput: (value: string) => void;
  authToken: string;
  onAuthTokenInput: (value: string) => void;
  entranceCode: string;
  onEntranceCodeInput: (value: string) => void;
  fieldClass: string;
}

export function DataProfileGoPanelFields(props: DataProfileGoPanelFieldsProps) {
  onMount(() => {
    if (!remoteTunnel.loaded) {
      void loadRemoteTunnelStatus().catch(() => {});
    }
  });

  const pairedControllerUrl = createMemo(() =>
    (remoteTunnel.status.controllerUrl ?? "").trim().replace(/\/+$/, ""),
  );

  const hasStoredEntranceCode = createMemo(() =>
    props.editingHeaderKeys.some((k) => k.trim().toLowerCase() === "entrancecode"),
  );

  return (
    <div class="space-y-2">
      <div class="flex flex-wrap items-center gap-2">
        <input
          type="text"
          placeholder={
            props.isEditing && props.editingHint
              ? t("settings.dataProfileKeepCurrentPlaceholder", { hint: props.editingHint })
              : t("settings.dataProfileGoPanelUrlPlaceholder")
          }
          value={props.baseUrl}
          onInput={(e) => props.onBaseUrlInput(e.currentTarget.value)}
          class={`min-w-[220px] flex-1 ${props.fieldClass}`}
        />
        <Show when={pairedControllerUrl()}>
          <button
            type="button"
            onClick={() => props.onBaseUrlInput(pairedControllerUrl())}
            title={pairedControllerUrl()}
            class="inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[11.5px] font-medium text-[var(--accent-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer shrink-0"
          >
            <Link2 size={12} />
            <span>{t("settings.dataProfileGoPanelUsePairedBtn")}</span>
          </button>
        </Show>
      </div>
      <div class="grid gap-2 sm:grid-cols-2">
        <input
          type="password"
          autocomplete="off"
          placeholder={
            props.isEditing && props.editingHasAuth
              ? t("settings.dataProfileKeepSecretPlaceholder")
              : t("settings.dataProfileGoPanelTokenPlaceholder")
          }
          value={props.authToken}
          onInput={(e) => props.onAuthTokenInput(e.currentTarget.value)}
          class={`w-full ${props.fieldClass}`}
        />
        <input
          type="password"
          autocomplete="off"
          placeholder={
            props.isEditing && hasStoredEntranceCode()
              ? t("settings.dataProfileKeepSecretPlaceholder")
              : t("settings.dataProfileGoPanelEntrancePlaceholder")
          }
          value={props.entranceCode}
          onInput={(e) => props.onEntranceCodeInput(e.currentTarget.value)}
          class={`w-full ${props.fieldClass}`}
        />
      </div>
      <p class="px-0.5 text-[11px] text-[var(--text-muted)]">
        {t("settings.dataProfileGoPanelHint")}
      </p>
    </div>
  );
}
