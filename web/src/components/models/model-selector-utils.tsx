// web/src/components/models/model-selector-utils.tsx
import { For, Show } from "solid-js";
import {
  Check,
  ChevronRight,
  Clock,
  Eye,
  KeyRound,
  Pencil,
  Plus,
  Star,
  Zap,
} from "lucide-solid";
import {
  AUTO_PROVIDER_ID,
  type ConcreteReasoningEffort,
  type ConnectedProviderGroup,
  extractFlattenedModels,
  type FlattenedModel,
  formatPricePerMillion,
  formatTokenLimit,
  getConnectedProviderModelGroups,
  getInternalLLMProviderModelGroups,
  getModelSourceInfo,
  isFavoriteModel,
  isModelFree,
  localQuotaTool,
  type ModelSourceInfo,
  OFFICIAL_PROVIDER_ID,
  openProviderModal,
  peekAutoModelTarget,
  rankModelSearch,
  type ReasoningEffort,
  setReasoningEffort,
  toggleFastMode,
  toggleFavoriteModel,
  workspace,
} from "../../store/workspace";
import { ProviderIcon } from "../icons";
import { t } from "../../i18n";
import { LocalQuotaSummary } from "./LocalCliQuotaBadges";
import { ModelProbeBadge, ModelProbeButton } from "./ModelProbeControl";

export {
  type ConnectedProviderGroup,
  extractFlattenedModels,
  type FlattenedModel,
  formatPricePerMillion,
  formatTokenLimit,
  getConnectedProviderModelGroups,
  getInternalLLMProviderModelGroups,
  getModelSourceInfo,
  isModelFree,
  type ModelSourceInfo,
  rankModelSearch,
};

export function effortOptionLabel(level: ConcreteReasoningEffort): string {
  switch (level) {
    case "low":
      return t("models.effortLow");
    case "medium":
      return t("models.effortMedium");
    case "high":
      return t("models.effortHigh");
    case "xhigh":
      return t("models.effortXHigh");
    case "max":
      return t("models.effortMax");
  }
}

export function computeModelPopoverBox(rect: DOMRect) {
  const gap = 8;
  const margin = 12;
  const idealWidth = 520;
  const idealHeight = 410;
  const minHeight = 240;
  const width = Math.min(idealWidth, Math.max(300, window.innerWidth - margin * 2));
  const left = Math.max(margin, Math.min(rect.left, window.innerWidth - width - margin));
  const headerSafeTop = Math.min(56, Math.max(margin, rect.top - minHeight - gap));
  const spaceAbove = rect.top - gap - headerSafeTop;
  const spaceBelow = window.innerHeight - rect.bottom - gap - margin;

  let height = idealHeight;
  let top = rect.top - gap - idealHeight;
  if (spaceAbove >= idealHeight) {
    height = idealHeight;
    top = rect.top - gap - height;
  } else if (spaceBelow >= idealHeight) {
    height = idealHeight;
    top = rect.bottom + gap;
  } else if (spaceAbove >= spaceBelow) {
    height = Math.min(idealHeight, Math.max(minHeight, spaceAbove));
    top = Math.max(margin, rect.top - gap - height);
  } else {
    height = Math.min(idealHeight, Math.max(minHeight, spaceBelow));
    top = Math.min(window.innerHeight - height - margin, rect.bottom + gap);
  }
  return { left, top, width, height };
}

export function sortConnectedModels(list: FlattenedModel[]): FlattenedModel[] {
  return [...list].sort((a, b) => {
    const aOff = a.providerID === OFFICIAL_PROVIDER_ID;
    const bOff = b.providerID === OFFICIAL_PROVIDER_ID;
    if (aOff !== bOff) return aOff ? -1 : 1;
    const aFav = isFavoriteModel(a.providerID, a.modelID);
    const bFav = isFavoriteModel(b.providerID, b.modelID);
    if (aFav !== bFav) return aFav ? -1 : 1;
    const aPrio = a.source === "runner" || a.isCustom;
    const bPrio = b.source === "runner" || b.isCustom;
    if (aPrio !== bPrio) return aPrio ? -1 : 1;
    return a.providerName.localeCompare(b.providerName);
  });
}

export function getMultiplierBadgeClass(multiplier?: string, free?: boolean): string {
  if (!multiplier) return "bg-[var(--bg-inset)] text-[var(--text-secondary)]";
  const num = parseFloat(multiplier.replace(/[^\d.]/g, ""));
  if (free || multiplier === "0x" || num === 0) {
    return "bg-[var(--ok-surface)] text-[var(--ok-text)]";
  }
  if (!Number.isNaN(num) && num <= 0.35) {
    return "bg-emerald-500/12 text-emerald-500";
  }
  if (!Number.isNaN(num) && num > 1.0) {
    return "bg-amber-500/15 text-amber-500";
  }
  return "bg-[var(--bg-inset)] text-[var(--text-secondary)]";
}

export function ModelSelectorRail(props: {
  rail: string;
  hasQuery: boolean;
  quickTotal: number;
  connectedTotal: number;
  favoritesTotal: number;
  autoTotal: number;
  showAutoRail: boolean;
  freeTotal: number;
  providers: Array<{ id: string; name: string; count: number; isCustom: boolean }>;
  onSelectRail: (rail: string) => void;
  onClosePopover: () => void;
}) {
  return (
    <div class="w-[172px] shrink-0 border-r border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 flex flex-col justify-between p-1.5">
      <div class="min-h-0 flex-1 overflow-y-auto space-y-0.5 pr-0.5">
        <button
          type="button"
          data-rail-item="connected"
          onClick={() => props.onSelectRail("connected")}
          class={`w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12px] transition-colors cursor-pointer ${
            props.rail === "connected" && !props.hasQuery
              ? "bg-[var(--accent-surface)] text-[var(--accent-primary)] font-medium"
              : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
          }`}
        >
          <span class="flex items-center gap-2 truncate">
            <Show
              when={props.quickTotal > 0}
              fallback={<span class="h-1.5 w-1.5 rounded-full bg-[var(--ok)] shrink-0" />}
            >
              <Clock size={12} class="shrink-0 text-[var(--text-muted)]" />
            </Show>
            <span class="truncate">
              {props.quickTotal > 0 ? t("models.recent") : t("models.allConnected")}
            </span>
          </span>
          <span class="font-mono text-[11px] opacity-70">
            {props.quickTotal > 0 ? props.quickTotal : props.connectedTotal}
          </span>
        </button>

        <Show when={props.favoritesTotal > 0}>
          <button
            type="button"
            data-rail-item="favorites"
            onClick={() => props.onSelectRail("favorites")}
            class={`w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12px] transition-colors cursor-pointer ${
              props.rail === "favorites" && !props.hasQuery
                ? "bg-[var(--accent-surface)] text-[var(--accent-primary)] font-medium"
                : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            }`}
          >
            <span class="flex items-center gap-2 truncate">
              <Star size={12} class="shrink-0 text-amber-500" />
              <span class="truncate">{t("models.favorites")}</span>
            </span>
            <span class="font-mono text-[11px] opacity-70">{props.favoritesTotal}</span>
          </button>
        </Show>

        <Show when={props.showAutoRail}>
          <div
            data-rail-item={AUTO_PROVIDER_ID}
            onClick={() => props.onSelectRail(AUTO_PROVIDER_ID)}
            class={`group w-full flex items-center justify-between gap-1 rounded-lg px-2.5 py-1.5 text-left text-[12px] transition-colors cursor-pointer ${
              props.rail === AUTO_PROVIDER_ID && !props.hasQuery
                ? "bg-[var(--accent-surface)] text-[var(--accent-primary)] font-medium"
                : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            }`}
          >
            <span class="flex items-center gap-2 truncate">
              <Zap size={12} class="shrink-0 text-[var(--accent-primary)]" />
              <span class="truncate">{t("models.tabAutoPools")}</span>
            </span>
            <span class="flex items-center gap-1 shrink-0">
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  props.onClosePopover();
                  openProviderModal("auto", null);
                }}
                class="opacity-0 group-hover:opacity-100 rounded p-0.5 hover:bg-[var(--bg-panel)] text-[var(--text-muted)] hover:text-[var(--accent-primary)] cursor-pointer"
                title={t("models.tabAutoPools")}
              >
                <Pencil size={10} />
              </button>
              <span class="font-mono text-[11px] opacity-70">{props.autoTotal}</span>
            </span>
          </div>
        </Show>

        <Show when={props.freeTotal > 0}>
          <button
            type="button"
            data-rail-item="free"
            onClick={() => props.onSelectRail("free")}
            class={`w-full flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12px] transition-colors cursor-pointer ${
              props.rail === "free" && !props.hasQuery
                ? "bg-[var(--ok-surface)] text-[var(--ok-text)] font-medium"
                : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            }`}
          >
            <span class="flex items-center gap-1.5 truncate">
              <span class="rounded bg-[var(--ok-surface)] px-1 py-[0.5px] font-mono text-[11px] font-semibold text-[var(--ok-text)] shrink-0">
                0x
              </span>
              <span class="truncate">{t("models.freeModel")}</span>
            </span>
            <span class="font-mono text-[11px] opacity-70">{props.freeTotal}</span>
          </button>
        </Show>

        <Show when={props.providers.length > 0}>
          <div class="my-1 border-t border-[var(--border-subtle)]" />
        </Show>

        <For each={props.providers}>
          {(prov) => (
            <div
              data-rail-item={prov.id}
              class={`group flex items-center justify-between gap-1 rounded-lg px-2 py-1.5 text-[12px] transition-colors cursor-pointer ${
                props.rail === prov.id && !props.hasQuery
                  ? "bg-[var(--accent-surface)] text-[var(--accent-primary)] font-medium"
                  : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              }`}
              onClick={() => props.onSelectRail(prov.id)}
            >
              <span class="flex items-center gap-1.5 min-w-0 truncate">
                <ProviderIcon id={prov.id} class="w-3.5 h-3.5 shrink-0" />
                <span class="truncate">{prov.name}</span>
              </span>
              <span class="flex items-center gap-1 shrink-0">
                <Show when={prov.isCustom}>
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      props.onClosePopover();
                      openProviderModal("custom", prov.id);
                    }}
                    class="opacity-0 group-hover:opacity-100 rounded p-0.5 hover:bg-[var(--bg-panel)] text-[var(--text-muted)] hover:text-[var(--accent-primary)] cursor-pointer"
                    title={t("models.editProvider")}
                  >
                    <Pencil size={10} />
                  </button>
                </Show>
                <span class="font-mono text-[11px] opacity-65">{prov.count}</span>
              </span>
            </div>
          )}
        </For>
      </div>

      <div class="mt-1 shrink-0 space-y-1 pt-1 border-t border-[var(--border-subtle)]">
        <button
          type="button"
          onClick={() => {
            props.onClosePopover();
            openProviderModal("custom", null);
          }}
          class="w-full inline-flex items-center justify-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
        >
          <Plus size={11} />
          {t("models.tabCustom")}
        </button>
        <button
          type="button"
          onClick={() => {
            props.onClosePopover();
            openProviderModal("providers", null);
          }}
          class="w-full inline-flex items-center justify-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2 py-1.5 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 transition-opacity cursor-pointer"
        >
          <KeyRound size={11} />
          {t("models.manageKeys")}
        </button>
      </div>
    </div>
  );
}

export function ModelSelectorFooterBar(props: {
  onRef?: (el: HTMLDivElement) => void;
  defaultEffort?: string;
  availableOptions: Array<{ value: ReasoningEffort; label: string; title?: string }>;
  effectiveEffort: ReasoningEffort;
  supportsFastMode: boolean;
  fastModeActive: boolean;
}) {
  return (
    <Show when={props.availableOptions.length > 0 || props.supportsFastMode}>
      <div
        ref={(el) => props.onRef?.(el)}
        class="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 px-3 py-1.5 text-[11px]"
      >
        <Show when={props.availableOptions.length > 0} fallback={<span />}>
          <span class="text-[var(--text-muted)] truncate">
            {t("models.reasoningEffort")}
            <Show when={!workspace.reasoningEffort && props.defaultEffort}>
              {(def) => (
                <span class="ml-1 font-mono text-[11px] uppercase text-[var(--text-faint)]">
                  ({def()})
                </span>
              )}
            </Show>
          </span>
        </Show>
        <div class="flex items-center gap-1.5 shrink-0">
          <Show when={props.availableOptions.length > 0}>
            <div class="inline-flex items-center gap-0.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-0.5">
              <For each={props.availableOptions}>
                {(opt) => (
                  <button
                    type="button"
                    title={opt.title}
                    aria-pressed={props.effectiveEffort === opt.value}
                    onClick={() => setReasoningEffort(opt.value)}
                    class={`rounded-md px-2 py-0.5 text-[11px] font-medium transition-colors cursor-pointer ${
                      props.effectiveEffort === opt.value
                        ? "bg-[var(--bg-panel)] text-[var(--accent-primary)] shadow-2xs"
                        : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                    }`}
                  >
                    {opt.label}
                  </button>
                )}
              </For>
            </div>
          </Show>

          <Show when={props.supportsFastMode}>
            <button
              type="button"
              aria-pressed={props.fastModeActive}
              title={t("models.fastModeTooltip")}
              onClick={() => toggleFastMode()}
              class={`inline-flex items-center gap-1 rounded-lg border px-2 py-1 text-[11px] font-medium transition-colors cursor-pointer ${
                props.fastModeActive
                  ? "border-amber-500/40 bg-amber-500/15 text-amber-500 shadow-2xs"
                  : "border-[var(--border-subtle)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              }`}
            >
              <Zap size={11} class={props.fastModeActive ? "fill-current" : ""} />
              <span>{t("models.fastModeLabel")}</span>
            </button>
          </Show>
        </div>
      </div>
    </Show>
  );
}

export function ModelSectionHeading(props: {
  label: string;
  count?: number;
  icon?: "clock";
  spaced?: boolean;
  actionLabel?: string;
  onAction?: () => void;
}) {
  return (
    <div
      class={`flex items-center justify-between gap-2 px-2.5 pb-1 text-[11px] font-medium text-[var(--text-muted)] ${
        props.spaced ? "mt-2 border-t border-[var(--border-subtle)] pt-2" : "pt-1"
      }`}
    >
      <span class="flex items-center gap-1.5 truncate">
        <Show when={props.icon === "clock"}>
          <Clock size={11} class="shrink-0 opacity-75" />
        </Show>
        <span class="truncate">{props.label}</span>
      </span>
      <span class="flex items-center gap-2 shrink-0">
        <Show when={props.actionLabel && props.onAction}>
          <button
            type="button"
            onClick={() => props.onAction?.()}
            class="text-[11px] font-medium text-[var(--text-muted)] hover:text-[var(--accent-primary)] transition-colors cursor-pointer"
          >
            {props.actionLabel}
          </button>
        </Show>
        <Show when={props.count !== undefined}>
          <span class="font-mono text-[10px] opacity-65">{props.count}</span>
        </Show>
      </span>
    </div>
  );
}

export function ModelViewAllButton(props: { count: number; onClick: () => void }) {
  return (
    <button
      type="button"
      data-view-all-models=""
      onClick={() => props.onClick()}
      class="mt-1.5 w-full flex items-center justify-between gap-2 rounded-xl border border-dashed border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 px-3 py-2 text-[12px] font-medium text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
    >
      <span class="truncate">{t("models.viewAllModelsCount", { count: props.count })}</span>
      <ChevronRight size={13} class="shrink-0 opacity-70" />
    </button>
  );
}

export function ModelSelectorItemRow(props: {
  item: FlattenedModel;
  isSelected: boolean;
  isDefault: boolean;
  isActive: boolean;
  showProvider: boolean;
  showInlineQuota?: boolean;
  detailsOpen: boolean;
  onHover: () => void;
  onSelect: () => void;
  onToggleDetails: (anchor: HTMLButtonElement) => void;
}) {
  const fav = () => isFavoriteModel(props.item.providerID, props.item.modelID);
  const ctxText = () => formatTokenLimit(props.item.contextLimit);
  const inPrice = () => formatPricePerMillion(props.item.inputCost, props.item.priceCurrency);
  const outPrice = () => formatPricePerMillion(props.item.outputCost, props.item.priceCurrency);
  const isLocalCLI = () =>
    props.item.source === "runner" || Boolean(localQuotaTool(props.item.providerID));
  const subtitleParts = () => {
    const parts: string[] = [];
    if (props.item.providerID === AUTO_PROVIDER_ID && peekAutoModelTarget(props.item.modelID)) {
      const target = peekAutoModelTarget(props.item.modelID)!;
      parts.push(
        `${props.item.providerName} · ${t("models.autoPoolActiveTarget", {
          model: `${target.providerID}/${target.modelID}`,
        })}`
      );
    } else if (props.showProvider) {
      parts.push(props.item.providerName);
    }
    if (ctxText()) parts.push(ctxText()!);
    if (!props.item.free && !isLocalCLI() && (inPrice() || outPrice())) {
      parts.push(`${inPrice() || "-"} / ${outPrice() || "-"}`);
    }
    return parts;
  };

  return (
    <div
      data-model-row={`${props.item.providerID}/${props.item.modelID}`}
      onMouseEnter={() => props.onHover()}
      class={`group flex items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 transition-colors cursor-pointer ${
        props.isSelected
          ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
          : props.isActive
          ? "bg-[var(--bg-hover)] text-[var(--text-primary)]"
          : "hover:bg-[var(--bg-hover)] text-[var(--text-primary)]"
      }`}
    >
      <button
        type="button"
        class="min-w-0 flex-1 text-left cursor-pointer rounded-lg focus-visible:outline focus-visible:outline-[var(--accent-primary)]"
        onClick={() => props.onSelect()}
      >
        <span class="flex items-center gap-1.5">
          <span class="truncate text-[13px] font-medium">
            {props.item.modelName}
          </span>
          <Show when={props.isDefault}>
            <span class="shrink-0 inline-flex items-center rounded bg-[var(--accent-surface)] px-1.5 py-[1px] text-[10px] font-semibold text-[var(--accent-primary)]">
              {t("models.defaultBadge")}
            </span>
          </Show>
          <Show when={props.item.free}>
            <span class="shrink-0 inline-flex items-center rounded bg-[var(--ok-surface)] px-1.5 py-[1px] text-[11px] font-semibold text-[var(--ok-text)]">
              {t("models.freeModel")}
            </span>
          </Show>
          <Show when={props.item.multiplier}>
            <span
              class={`shrink-0 inline-flex items-center rounded px-1.5 py-[1px] font-mono text-[11px] font-semibold ${getMultiplierBadgeClass(
                props.item.multiplier,
                props.item.free
              )}`}
            >
              {props.item.multiplier}
            </span>
          </Show>
          <ModelProbeBadge
            providerID={props.item.providerID}
            modelID={props.item.modelID}
          />
        </span>
        <span class="flex items-center gap-1 min-w-0 text-[11px] text-[var(--text-muted)]">
          <Show when={subtitleParts().length > 0}>
            <span class="truncate" title={subtitleParts().join(" · ")}>{subtitleParts().join(" · ")}</span>
          </Show>
          <Show when={props.showInlineQuota}>
            <LocalQuotaSummary
              providerID={props.item.providerID}
              modelID={props.item.modelID}
              separated={subtitleParts().length > 0}
            />
          </Show>
        </span>
      </button>

      <div class="flex items-center gap-1 shrink-0">
        <ModelProbeButton
          providerID={props.item.providerID}
          modelID={props.item.modelID}
          modelName={props.item.modelName}
          source={props.item.source}
        />
        <button
          type="button"
          aria-haspopup="dialog"
          aria-expanded={props.detailsOpen}
          aria-label={`${t("models.viewDetails")}: ${props.item.modelName}`}
          title={t("models.viewDetails")}
          onClick={(e) => props.onToggleDetails(e.currentTarget)}
          class={`rounded-md p-1 text-[var(--text-muted)] transition-opacity hover:bg-[var(--bg-panel)] hover:text-[var(--accent-primary)] focus-visible:outline focus-visible:outline-[var(--accent-primary)] cursor-pointer group-hover:opacity-100 group-focus-within:opacity-100 [@media(hover:none)]:opacity-100 ${
            props.detailsOpen ? "opacity-100" : "opacity-0"
          }`}
        >
          <Eye size={13} />
        </button>
        <button
          type="button"
          aria-label={t(fav() ? "models.removeFavorite" : "models.addFavorite")}
          aria-pressed={fav()}
          onClick={(e) => {
            e.stopPropagation();
            toggleFavoriteModel(props.item.providerID, props.item.modelID);
          }}
          class={`rounded p-1 transition-opacity cursor-pointer ${
            fav()
              ? "text-amber-500 opacity-100"
              : "text-[var(--text-faint)] opacity-60 hover:opacity-100 hover:text-[var(--text-primary)]"
          }`}
        >
          <Star size={12} class={fav() ? "fill-current" : ""} />
        </button>
        <Show when={props.isSelected}>
          <Check size={13} class="text-[var(--accent-primary)]" />
        </Show>
      </div>
    </div>
  );
}
