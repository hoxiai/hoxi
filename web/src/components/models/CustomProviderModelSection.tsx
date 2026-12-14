// web/src/components/models/CustomProviderModelSection.tsx
import { createSignal, Index, Show, type Accessor, type Setter } from "solid-js";
import {
  AlertCircle,
  Check,
  FileText,
  Film,
  Image,
  LoaderCircle,
  Play,
  Plus,
  Sparkles,
  Trash2,
  Wrench,
} from "lucide-solid";
import type {
  CustomModelCategory,
  CustomProviderModelDraft,
  FetchedCustomModelItem,
} from "../../store/workspace";
import { t } from "../../i18n";
import { AddCustomModelModal } from "./AddCustomModelModal";
import { FetchedModelsModal } from "./FetchedModelsModal";
import type { ModelAutoSaveState, ModelProbeResult } from "./custom-endpoint-helpers";

export type ModelMutationMode = "immediate" | "debounced-toggle" | "debounced-text";

interface CustomProviderModelSectionProps {
  models: Accessor<CustomProviderModelDraft[]>;
  setModels: Setter<CustomProviderModelDraft[]>;
  fetchedModels: Accessor<FetchedCustomModelItem[]>;
  setFetchedModels: Setter<FetchedCustomModelItem[]>;
  headers: Accessor<Array<{ key: string; value: string }>>;
  setHeaders: Setter<Array<{ key: string; value: string }>>;
  modelProbes?: Accessor<Record<string, ModelProbeResult>>;
  onProbeModel?: (
    modelID: string
  ) => Promise<{ ok: boolean; latencyMs?: number; error?: string }> | void;
  readOnly?: Accessor<boolean>;
  onModelsMutated?: (mode: ModelMutationMode) => void;
  autoSaveStatus?: Accessor<ModelAutoSaveState>;
  onRetryAutoSave?: () => void;
  isDraftProvider?: Accessor<boolean>;
}

export default function CustomProviderModelSection(props: CustomProviderModelSectionProps) {
  const [addModalOpen, setAddModalOpen] = createSignal(false);

  const updateModelRow = (
    idx: number,
    patch: Partial<CustomProviderModelDraft>,
    mode: ModelMutationMode = "debounced-toggle"
  ) => {
    props.setModels((prev) => prev.map((row, i) => (i === idx ? { ...row, ...patch } : row)));
    props.onModelsMutated?.(mode);
  };

  const removeModelRow = (idx: number) => {
    props.setModels((prev) => prev.filter((_, i) => i !== idx));
    props.onModelsMutated?.("immediate");
  };

  const toggleImageTagForRow = (
    row: CustomProviderModelDraft,
    nextImage: boolean
  ): Partial<CustomProviderModelDraft> => {
    if (!Array.isArray(row.capabilityTags)) {
      return { image: nextImage };
    }
    const cat = row.category || "chat";
    const targetTag = cat === "image" ? "image_edit" : "vision";
    const filtered = row.capabilityTags.filter((c) => c !== targetTag);
    return {
      image: nextImage,
      capabilityTags: nextImage ? [...filtered, targetTag] : filtered,
    };
  };

  const toggleAllCapability = (field: "reasoning" | "image") => {
    const allEnabled = props.models().every((m) => m[field]);
    const nextVal = !allEnabled;
    props.setModels((prev) =>
      prev.map((m) =>
        field === "image"
          ? { ...m, ...toggleImageTagForRow(m, nextVal) }
          : { ...m, reasoning: nextVal }
      )
    );
    props.onModelsMutated?.("debounced-toggle");
  };

  return (
    <>
      <FetchedModelsModal
        models={props.models}
        setModels={props.setModels}
        fetchedModels={props.fetchedModels}
        setFetchedModels={props.setFetchedModels}
        modelProbes={props.modelProbes}
        onProbeModel={props.onProbeModel}
        onModelsCommitted={() => props.onModelsMutated?.("immediate")}
        autoSaveStatus={props.autoSaveStatus}
        onRetryAutoSave={props.onRetryAutoSave}
      />

      <div class="space-y-2">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2 min-w-0 flex-wrap">
            <label class="text-[12px] font-semibold text-[var(--text-primary)] shrink-0">
              {t("models.modelsListTitle")} ({props.models().filter((m) => m.id.trim()).length})
            </label>
            <Show when={props.autoSaveStatus?.().state === "saving"}>
              <span class="inline-flex items-center gap-1 rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 text-[11px] text-[var(--text-muted)]">
                <LoaderCircle size={11} class="animate-spin" />
                {t("models.autoSaving")}
              </span>
            </Show>
            <Show when={props.autoSaveStatus?.().state === "saved"}>
              <span class="inline-flex items-center gap-1 rounded-md bg-[var(--ok-surface)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--ok-text)]">
                <Check size={11} />
                {t("models.autoSaved")}
              </span>
            </Show>
            <Show when={props.autoSaveStatus?.().state === "pending-connection"}>
              <span class="inline-flex items-center gap-1 rounded-md border border-[var(--warn-border)] bg-[var(--warn-surface)] px-1.5 py-0.5 text-[11px] text-[var(--warn-text)]">
                {t("models.pendingSaveConnectionChanges")}
              </span>
            </Show>
            <Show when={props.autoSaveStatus?.().state === "pending-empty"}>
              <span class="inline-flex items-center gap-1 rounded-md border border-[var(--warn-border)] bg-[var(--warn-surface)] px-1.5 py-0.5 text-[11px] text-[var(--warn-text)]">
                {t("models.atLeastOneModelRequired")}
              </span>
            </Show>
            <Show when={props.autoSaveStatus?.().state === "error"}>
              <span
                title={
                  props.autoSaveStatus?.().state === "error"
                    ? (props.autoSaveStatus!() as { state: "error"; message: string }).message
                    : undefined
                }
                class="inline-flex items-center gap-1.5 rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-0.5 text-[11px] text-[var(--danger-text)]"
              >
                <AlertCircle size={11} />
                <span>{t("models.autoSaveFailed")}</span>
                <Show when={props.onRetryAutoSave}>
                  <button
                    type="button"
                    onClick={() => props.onRetryAutoSave?.()}
                    class="underline hover:opacity-80 cursor-pointer"
                  >
                    {t("common.retry")}
                  </button>
                </Show>
              </span>
            </Show>
            <Show
              when={
                props.isDraftProvider?.() &&
                props.models().some((m) => m.id.trim().length > 0)
              }
            >
              <span class="inline-flex items-center rounded-md border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-1.5 py-0.5 text-[11px] text-[var(--text-muted)]">
                {t("models.unsavedDraftBadge")}
              </span>
            </Show>
          </div>
          <Show when={!props.readOnly?.()}>
            <div class="flex items-center gap-2">
              <Show when={props.models().length > 0}>
                <button
                  type="button"
                  onClick={() => toggleAllCapability("reasoning")}
                  class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <Sparkles size={11} />
                  {t("models.toggleAllReasoning")}
                </button>
                <button
                  type="button"
                  onClick={() => toggleAllCapability("image")}
                  class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <Image size={11} />
                  {t("models.toggleAllImage")}
                </button>
              </Show>
              <button
                type="button"
                onClick={() => setAddModalOpen(true)}
                class="inline-flex items-center gap-1 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer"
              >
                <Plus size={11} />
                {t("models.addModelRow")}
              </button>
            </div>
          </Show>
        </div>

        <Show
          when={props.models().length > 0}
          fallback={
            <div class="flex flex-col items-center justify-center gap-2.5 rounded-xl border border-dashed border-[var(--border-subtle)] bg-[var(--bg-elevated)]/30 px-4 py-6 text-center">
              <p class="text-[12px] text-[var(--text-muted)]">
                {t("models.noConfiguredModelsEmpty")}
              </p>
              <Show when={!props.readOnly?.()}>
                <button
                  type="button"
                  onClick={() => setAddModalOpen(true)}
                  class="inline-flex items-center gap-1.5 rounded-xl border border-[var(--accent-border)] bg-[var(--accent-surface)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer"
                >
                  <Plus size={12} />
                  {t("models.addModelRow")}
                </button>
              </Show>
            </div>
          }
        >
          <div class="space-y-1.5 max-h-[340px] overflow-y-auto pr-1">
            <Index each={props.models()}>
              {(row, idx) => {
                const probe = () =>
                  props.modelProbes ? props.modelProbes()[row().id.trim()] : undefined;
                const cat = () => row().category || "chat";
                const isChat = () => cat() === "chat";
                return (
                  <div class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/50 px-2.5 py-1.5 space-y-1.5">
                    <div class="flex items-center gap-2">
                      <input
                        type="text"
                        disabled={props.readOnly?.()}
                        autocapitalize="off"
                        autocorrect="off"
                        spellcheck={false}
                        placeholder={`${t("models.modelId")} (${t("models.modelIdPlaceholder")})`}
                        value={row().id}
                        onInput={(e) => {
                          const val = e.currentTarget.value;
                          const cur = row();
                          updateModelRow(
                            idx,
                            {
                              id: val,
                              ...(cur.name === "" || cur.name === cur.id ? { name: val } : {}),
                            },
                            "debounced-text"
                          );
                        }}
                        class="flex-1 min-w-0 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 font-mono text-[12px] text-[var(--text-primary)] disabled:opacity-60 outline-none focus:border-[var(--accent-primary)] selectable-text"
                      />
                      <input
                        type="text"
                        disabled={props.readOnly?.()}
                        autocapitalize="off"
                        autocorrect="off"
                        spellcheck={false}
                        placeholder={t("models.modelName")}
                        value={row().name}
                        onInput={(e) =>
                          updateModelRow(idx, { name: e.currentTarget.value }, "debounced-text")
                        }
                        class="w-[140px] shrink-0 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] text-[var(--text-primary)] disabled:opacity-60 outline-none focus:border-[var(--accent-primary)] selectable-text"
                      />
                      <select
                        disabled={props.readOnly?.()}
                        value={cat()}
                        onChange={(e) => {
                          const nextCat = e.currentTarget.value as CustomModelCategory;
                          updateModelRow(idx, {
                            category: nextCat,
                            modality: undefined,
                            capabilityTags: undefined,
                            ...(nextCat !== "image_translate" ? { imageTranslateOutputModes: undefined } : {}),
                            ...(nextCat !== "chat"
                              ? { reasoning: false, toolCall: false, pdf: false, media: false }
                              : { toolCall: row().toolCall ?? true }),
                          });
                        }}
                        class="shrink-0 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] font-medium text-[var(--text-secondary)] outline-none cursor-pointer disabled:opacity-60"
                      >
                        <option value="chat">{t("models.categoryChat")}</option>
                        <option value="image">{t("models.categoryImageGen")}</option>
                        <option value="image_translate">{t("models.categoryImageTranslate")}</option>
                        <option value="video">{t("models.categoryVideoGen")}</option>
                        <option value="audio">{t("models.categoryAudioAsr")}</option>
                        <option value="music">{t("models.categoryMusic")}</option>
                        <option value="sound">{t("models.categorySound")}</option>
                        <option value="embedding">{t("models.categoryEmbedding")}</option>
                      </select>

                      <button
                        type="button"
                        disabled={!row().id.trim() || probe()?.status === "testing"}
                        onClick={() => void props.onProbeModel?.(row().id.trim())}
                        title={probe()?.error || t("models.testConnection")}
                        class={`shrink-0 inline-flex items-center gap-1 rounded-lg border px-2 py-1 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-50 ${
                          probe()?.status === "ok"
                            ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                            : probe()?.status === "error"
                            ? "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
                            : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
                        }`}
                      >
                        <Show when={probe()?.status === "testing"}>
                          <LoaderCircle size={11} class="animate-spin" />
                          <span>{t("models.testing")}</span>
                        </Show>
                        <Show when={probe()?.status === "ok"}>
                          <Check size={11} />
                          <span class="font-mono">{probe()?.latencyMs ?? 0}ms</span>
                        </Show>
                        <Show when={probe()?.status === "error"}>
                          <AlertCircle size={11} />
                          <span>{t("common.error")}</span>
                        </Show>
                        <Show when={!probe()}>
                          <Play size={10} />
                          <span>{t("models.testConnection")}</span>
                        </Show>
                      </button>

                      <Show when={!props.readOnly?.()}>
                        <button
                          type="button"
                          onClick={() => removeModelRow(idx)}
                          class="shrink-0 rounded-lg p-1 text-[var(--text-faint)] hover:bg-[var(--danger-surface)] hover:text-[var(--danger-text)] cursor-pointer"
                        >
                          <Trash2 size={13} />
                        </button>
                      </Show>
                    </div>

                    <div class="flex flex-wrap items-center gap-1.5 pl-0.5">
                      <Show when={isChat()}>
                        <button
                          type="button"
                          disabled={props.readOnly?.()}
                          onClick={() => updateModelRow(idx, { reasoning: !row().reasoning })}
                          class={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-60 ${
                            row().reasoning
                              ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                              : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-faint)]"
                          }`}
                          title={t("models.supportsReasoning")}
                        >
                          <Sparkles size={10} />
                          {t("models.reasoningCap")}
                        </button>
                        <button
                          type="button"
                          disabled={props.readOnly?.()}
                          onClick={() => updateModelRow(idx, { toolCall: row().toolCall === false })}
                          class={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-60 ${
                            row().toolCall !== false
                              ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                              : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-faint)]"
                          }`}
                        >
                          <Wrench size={10} />
                          {t("models.toolsCap")}
                        </button>
                      </Show>

                      <Show when={isChat() || cat() === "image"}>
                        <button
                          type="button"
                          disabled={props.readOnly?.()}
                          onClick={() => updateModelRow(idx, toggleImageTagForRow(row(), !row().image))}
                          class={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-60 ${
                            row().image
                              ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                              : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-faint)]"
                          }`}
                        >
                          <Image size={10} />
                          {t("models.imageCap")}
                        </button>
                      </Show>

                      <Show when={isChat()}>
                        <button
                          type="button"
                          disabled={props.readOnly?.()}
                          onClick={() => updateModelRow(idx, { pdf: !row().pdf })}
                          class={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-60 ${
                            row().pdf
                              ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                              : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-faint)]"
                          }`}
                        >
                          <FileText size={10} />
                          {t("models.pdfCap")}
                        </button>
                        <button
                          type="button"
                          disabled={props.readOnly?.()}
                          onClick={() => updateModelRow(idx, { media: !row().media })}
                          class={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-60 ${
                            row().media
                              ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                              : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-faint)]"
                          }`}
                        >
                          <Film size={10} />
                          {t("models.mediaCap")}
                        </button>
                      </Show>
                    </div>

                    <Show when={probe()?.status === "error" && probe()?.error}>
                      <div class="text-[11px] text-[var(--danger-text)] font-mono px-1 truncate">
                        {probe()!.error}
                      </div>
                    </Show>
                  </div>
                );
              }}
            </Index>
          </div>
        </Show>
      </div>

      <AddCustomModelModal
        open={addModalOpen}
        onClose={() => setAddModalOpen(false)}
        models={props.models}
        setModels={props.setModels}
        onProbeModel={props.onProbeModel}
        onModelsCommitted={() => props.onModelsMutated?.("immediate")}
        autoSaveStatus={props.autoSaveStatus}
        onRetryAutoSave={props.onRetryAutoSave}
      />

      <Show when={!props.readOnly?.() || props.headers().length > 0}>
        <div class="space-y-1.5">
          <div class="flex items-center justify-between">
            <span class="text-[12px] font-medium text-[var(--text-secondary)]">
              {t("models.headersTitle")}
            </span>
            <Show when={!props.readOnly?.()}>
              <button
                type="button"
                onClick={() => props.setHeaders((prev) => [...prev, { key: "", value: "" }])}
                class="inline-flex items-center gap-1 text-[11px] font-medium text-[var(--accent-primary)] hover:underline cursor-pointer"
              >
                <Plus size={11} />
                {t("models.addHeader")}
              </button>
            </Show>
          </div>
          <Index each={props.headers()}>
            {(hdr, idx) => (
              <div class="flex items-center gap-2">
                <input
                  type="text"
                  disabled={props.readOnly?.()}
                  autocapitalize="off"
                  autocorrect="off"
                  spellcheck={false}
                  placeholder={t("models.headerName")}
                  value={hdr().key}
                  onInput={(e) => {
                    const val = e.currentTarget.value;
                    props.setHeaders((prev) =>
                      prev.map((item, i) => (i === idx ? { ...item, key: val } : item))
                    );
                  }}
                  class="w-1/3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2.5 py-1 font-mono text-[12px] text-[var(--text-primary)] disabled:opacity-60 outline-none selectable-text"
                />
                <input
                  type="text"
                  disabled={props.readOnly?.()}
                  autocapitalize="off"
                  autocorrect="off"
                  spellcheck={false}
                  placeholder={t("models.headerValue")}
                  value={hdr().value}
                  onInput={(e) => {
                    const val = e.currentTarget.value;
                    props.setHeaders((prev) =>
                      prev.map((item, i) => (i === idx ? { ...item, value: val } : item))
                    );
                  }}
                  class="flex-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2.5 py-1 font-mono text-[12px] text-[var(--text-primary)] disabled:opacity-60 outline-none selectable-text"
                />
                <Show when={!props.readOnly?.()}>
                  <button
                    type="button"
                    onClick={() => props.setHeaders((prev) => prev.filter((_, i) => i !== idx))}
                    class="rounded p-1 text-[var(--text-faint)] hover:text-[var(--danger-text)] cursor-pointer"
                  >
                    <Trash2 size={12} />
                  </button>
                </Show>
              </div>
            )}
          </Index>
        </div>
      </Show>
    </>
  );
}
