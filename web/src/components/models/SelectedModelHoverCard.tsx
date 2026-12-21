// web/src/components/models/SelectedModelHoverCard.tsx
import { onMount, Show } from "solid-js";
import { ChevronRight, Layers, Sparkles, Zap } from "lucide-solid";
import {
  AUTO_PROVIDER_ID,
  ensureLocalCLIStatusLoaded,
  formatOrchestratorModelLabel,
  getEffectiveOrchestratorPair,
  getEffectivePoolCandidates,
  getLocalCLIStatusForProvider,
  isCandidateCoolingDown,
  localQuotaTool,
  ORCHESTRATOR_PROVIDER_ID,
  peekAutoModelTarget,
  peekOrchestratorConcreteModel,
  resolveEffectiveFastMode,
  workspace,
} from "../../store/workspace";
import { ProviderIcon } from "../icons";
import { t } from "../../i18n";
import { LocalCliQuotaBadges } from "./LocalCliQuotaBadges";
import { ProviderHealthBadge } from "./ProviderQualityCard";
import {
  formatPricePerMillion,
  formatTokenLimit,
  getModelSourceInfo,
  getMultiplierBadgeClass,
  type FlattenedModel,
} from "./model-selector-utils";

export function SelectedModelHoverCard(props: {
  model: FlattenedModel;
  onActivate?: () => void;
  onHoverStart?: () => void;
  onHoverEnd?: () => void;
}) {
  const srcInfo = () => getModelSourceInfo(props.model);
  const cliTool = () => getLocalCLIStatusForProvider(props.model.providerID);
  onMount(() => {
    void ensureLocalCLIStatusLoaded();
  });
  const ctxText = () => formatTokenLimit(props.model.contextLimit);
  const outText = () => formatTokenLimit(props.model.outputLimit);
  const inPrice = () => formatPricePerMillion(props.model.inputCost, props.model.priceCurrency);
  const outPrice = () => formatPricePerMillion(props.model.outputCost, props.model.priceCurrency);
  const isAuto = () => props.model.providerID === AUTO_PROVIDER_ID;
  const isOrch = () => props.model.providerID === ORCHESTRATOR_PROVIDER_ID;
  const isLocalCLI = () =>
    props.model.source === "runner" || Boolean(localQuotaTool(props.model.providerID));
  const showPrice = () =>
    !props.model.free && !isLocalCLI() && Boolean(inPrice() || outPrice());
  const showModelID = () =>
    Boolean(props.model.modelID && props.model.modelID !== props.model.modelName);
  const sourceBadge = () => {
    const info = srcInfo();
    if (!info.label || info.label === props.model.providerName) return null;
    if (
      !info.isImported &&
      !props.model.isCustom &&
      props.model.source !== "env" &&
      props.model.source !== "config"
    ) {
      return null;
    }
    return info;
  };
  const orchPair = () => (isOrch() ? getEffectiveOrchestratorPair(workspace.activeSessionID) : null);
  const autoTarget = () => (isAuto() ? peekAutoModelTarget(props.model.modelID) : null);
  const autoCands = () => (isAuto() ? getEffectivePoolCandidates(props.model.modelID) : []);
  const autoReadyCount = () =>
    autoCands().filter((c) => !isCandidateCoolingDown(c.providerID, c.modelID)).length;
  const hasEffortControl = () =>
    props.model.reasoning || (props.model.efforts?.length ?? 0) > 0;
  const isFastActive = () => {
    const target = isOrch()
      ? peekOrchestratorConcreteModel(workspace.activeSessionID, "orchestrator")
      : { providerID: props.model.providerID, modelID: props.model.modelID };
    return resolveEffectiveFastMode(target, workspace.fastMode);
  };
  const effortText = () => {
    const current = workspace.reasoningEffort || (isOrch() ? orchPair()?.orchestratorEffort || "" : "");
    if (current) return current.toUpperCase();
    const def = props.model.defaultEffort;
    return def
      ? t("models.hoverEffortAutoDefault", { effort: def.toUpperCase() })
      : t("models.effortAuto");
  };

  return (
    <div
      role="button"
      tabIndex={0}
      aria-label={t("models.hoverEffortHint")}
      onClick={() => props.onActivate?.()}
      onKeyDown={(event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          props.onActivate?.();
        }
      }}
      onMouseEnter={() => props.onHoverStart?.()}
      onMouseLeave={() => props.onHoverEnd?.()}
      class="pointer-events-auto cursor-pointer absolute bottom-full left-0 z-30 mb-2 w-[312px] rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] p-3 shadow-2xl text-[12px] space-y-2.5 animate-in fade-in duration-100"
    >
      <div class="space-y-1">
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-1.5 min-w-0">
            <Show
              when={isOrch()}
              fallback={<ProviderIcon id={props.model.providerID} class="w-4 h-4 shrink-0" />}
            >
              <Layers size={15} class="shrink-0 text-[var(--accent-primary)]" />
            </Show>
            <span class="font-semibold text-[var(--text-primary)] truncate text-[13px]">
              {props.model.modelName}
            </span>
            <Show when={props.model.free}>
              <span class="shrink-0 rounded bg-[var(--ok-surface)] px-1.5 py-[1px] text-[10px] font-semibold text-[var(--ok-text)]">
                {t("models.freeModel")}
              </span>
            </Show>
            <Show when={props.model.multiplier}>
              <span
                class={`shrink-0 rounded px-1.5 py-[1px] font-mono text-[10px] font-semibold ${getMultiplierBadgeClass(
                  props.model.multiplier,
                  props.model.free
                )}`}
              >
                {props.model.multiplier}
              </span>
            </Show>
          </div>
          <ProviderHealthBadge
            providerID={props.model.providerID}
            modelID={props.model.modelID}
            compact
          />
        </div>

        <Show when={!isOrch()}>
          <div class="flex items-center gap-1 text-[11px] text-[var(--text-muted)] min-w-0">
            <span class="shrink-0 truncate max-w-[130px]">{props.model.providerName}</span>
            <Show when={showModelID()}>
              <span class="text-[var(--text-faint)]">·</span>
              <span class="font-mono text-[var(--text-faint)] truncate">
                {props.model.modelID}
              </span>
            </Show>
            <Show when={sourceBadge()}>
              {(badge) => (
                <span
                  class={`ml-auto shrink-0 rounded px-1.5 py-[1px] text-[10px] font-medium ${
                    badge().isImported
                      ? "bg-[var(--warn-surface)] text-[var(--warn-text)]"
                      : "bg-[var(--bg-inset)] text-[var(--text-secondary)]"
                  }`}
                >
                  {badge().label}
                </span>
              )}
            </Show>
          </div>
        </Show>

        <Show when={props.model.baseURL}>
          <div
            class="truncate font-mono text-[10.5px] text-[var(--text-faint)]"
            title={props.model.baseURL}
          >
            {props.model.baseURL}
          </div>
        </Show>
      </div>

      <Show when={isOrch() && orchPair()}>
        {(pair) => (
          <div class="space-y-1 border-t border-[var(--border-subtle)] pt-2 text-[11px]">
            <div class="flex items-center justify-between gap-2">
              <span class="text-[var(--text-muted)] shrink-0">
                {t("models.orchestratorHoverBrainLabel")}
              </span>
              <span class="font-medium text-[var(--text-primary)] truncate">
                {formatOrchestratorModelLabel(pair().orchestratorModel) || t("models.orchestratorNotConfiguredHint")}
                <Show when={pair().orchestratorEffort}>
                  <span class="ml-1 font-mono uppercase text-[10px] text-[var(--accent-primary)]">
                    {pair().orchestratorEffort}
                  </span>
                </Show>
              </span>
            </div>
            <div class="flex items-center justify-between gap-2">
              <span class="text-[var(--text-muted)] shrink-0">
                {t("models.orchestratorHoverExecutorLabel")}
              </span>
              <span class="font-medium text-[var(--text-primary)] truncate">
                {formatOrchestratorModelLabel(pair().executorModel) || t("models.orchestratorNotConfiguredHint")}
                <Show when={pair().executorEffort}>
                  <span class="ml-1 font-mono uppercase text-[10px] text-[var(--accent-primary)]">
                    {pair().executorEffort}
                  </span>
                </Show>
              </span>
            </div>
          </div>
        )}
      </Show>

      <Show when={isAuto()}>
        <div class="flex items-center justify-between gap-2 rounded-lg bg-[var(--accent-surface)]/40 px-2 py-1 text-[11px]">
          <span class="font-medium text-[var(--accent-primary)] truncate">
            {autoTarget()
              ? t("models.autoPoolActiveTarget", {
                  model: `${autoTarget()!.providerID}/${autoTarget()!.modelID}`,
                })
              : t("models.autoRailLabel")}
          </span>
          <span class="shrink-0 font-mono text-[11px] text-[var(--text-secondary)]">
            {autoReadyCount()}/{autoCands().length} {t("models.autoPoolReadyStatus")}
          </span>
        </div>
      </Show>

      <LocalCliQuotaBadges
        quota={cliTool()?.quota}
        providerID={props.model.providerID}
        modelID={props.model.modelID}
        compact
      />

      <Show when={ctxText() || outText() || showPrice()}>
        <div class="flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-[var(--border-subtle)] pt-2 text-[11px] text-[var(--text-muted)]">
          <Show when={ctxText()}>
            <span>
              {t("models.contextWindow")}{" "}
              <strong class="font-mono font-medium text-[var(--text-secondary)]">
                {ctxText()}
              </strong>
            </span>
          </Show>
          <Show when={outText()}>
            <span>
              {t("models.maxOutput")}{" "}
              <strong class="font-mono font-medium text-[var(--text-secondary)]">
                {outText()}
              </strong>
            </span>
          </Show>
          <Show when={showPrice()}>
            <span class="font-mono text-[var(--text-secondary)]">
              {inPrice() || "-"} / {outPrice() || "-"}
            </span>
          </Show>
        </div>
      </Show>

      <Show when={hasEffortControl() || isFastActive()}>
        <div class="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-2 text-[11px]">
          <Show
            when={hasEffortControl()}
            fallback={
              <span class="text-[var(--text-faint)] truncate">
                {t("models.hoverFastModeLabel")}
              </span>
            }
          >
            <span class="text-[var(--text-muted)] truncate">
              {t("models.hoverEffortHint")}
            </span>
          </Show>
          <span class="inline-flex shrink-0 items-center gap-1">
            <Show when={isFastActive()}>
              <span
                title={t("models.fastModeTooltip")}
                class="inline-flex items-center gap-0.5 rounded bg-amber-500/15 px-1.5 py-[1px] text-[10px] font-medium text-amber-500"
              >
                <Zap size={9} class="fill-current" />
                {t("models.fastModeActiveBadge")}
              </span>
            </Show>
            <Show when={hasEffortControl()}>
              <span class="inline-flex items-center gap-0.5 rounded bg-[var(--accent-surface)] px-1.5 py-[1px] font-mono text-[10px] font-medium uppercase text-[var(--accent-primary)]">
                <Sparkles size={9} />
                {effortText()}
              </span>
              <ChevronRight size={12} class="text-[var(--text-faint)]" />
            </Show>
          </span>
        </div>
      </Show>
    </div>
  );
}
