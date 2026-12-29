// web/src/components/timeline/assistant-error-card-state.ts
import { formatMemberPoints, isPolicyRejection } from "../../store/workspace";
import { t } from "../../i18n";

export type ErrorCardKind =
  | "stall"
  | "overflow"
  | "model"
  | "officialBalance"
  | "providerBalance"
  | "api";

export type ErrorCardActionID =
  | "compactRetry"
  | "reloadAndRetry"
  | "reloadCatalog"
  | "claim"
  | "topup"
  | "balanceRetry"
  | "retryModel"
  | "retryStall"
  | "fallback"
  | "configure"
  | "diagnostics";

export interface ErrorCardActionItem {
  id: ErrorCardActionID;
  primary: boolean;
}

export interface ErrorCardViewInput {
  kind: ErrorCardKind;
  superseded: boolean;
  hasSelectedModel: boolean;
  hasFallbackModel: boolean;
  selectedIsFallback?: boolean;
  isAuthError?: boolean;
  isNetworkError?: boolean;
  isUpstreamCanceled?: boolean;
  isProviderDegraded?: boolean;
  configOpened?: boolean;
  faultKind?: string;
  rawErrorName?: string;
  rawErrorMessage?: string;
  points?: number;
  pointsIncreased?: boolean;
  canClaim?: boolean;
  claimError?: boolean;
  topUpInitiated?: boolean;
}

export interface ErrorCardViewState {
  tone: "notice" | "danger";
  title: string;
  message: string;
  rawDetails?: string;
  monoMessage: boolean;
  showStatusCode: boolean;
  showHealthBadge: boolean;
  actions: ErrorCardActionItem[];
}

export interface ErrorCardCopyInput {
  title?: string;
  rawErrorName?: string;
  statusCode?: number;
  providerID?: string;
  modelID?: string;
  rawErrorMessage?: string;
  rawDetails?: string;
  message?: string;
}

/**
 * Formats a concise, paste-ready plain-text error summary for support or debugging.
 * Prefers raw upstream error identifiers/messages over localized notice copy when available.
 */
export function formatErrorCardCopyText(input: ErrorCardCopyInput): string {
  const baseName = (input.rawErrorName || input.title || "").trim();
  const statusSuffix =
    typeof input.statusCode === "number" &&
    Number.isFinite(input.statusCode) &&
    input.statusCode > 0 &&
    baseName &&
    !baseName.includes(`(${input.statusCode})`)
      ? ` (${input.statusCode})`
      : "";
  const modelTag = [input.providerID, input.modelID]
    .map((part) => part?.trim())
    .filter(Boolean)
    .join(" / ");
  const headerParts: string[] = [];
  if (baseName) headerParts.push(`${baseName}${statusSuffix}`);
  if (modelTag) headerParts.push(`[${modelTag}]`);
  const header = headerParts.join(" ");

  const body = (input.rawErrorMessage || input.rawDetails || input.message || "").trim();
  if (!header) return body;
  if (!body || body === baseName || body === header) return header;
  return `${header}\n${body}`;
}

/**
 * Pure presentation state resolver across all 6 assistant error branches:
 * - State/sync conditions (overflow, model not loaded, stall, balance) use a calm
 *   notice surface, human sans-serif copy, and hide raw status codes & irrelevant chrome.
 * - True upstream API failures retain danger styling and monospace raw error text,
 *   while keeping primary recovery leftmost and diagnostics last.
 */
export function resolveErrorCardViewState(input: ErrorCardViewInput): ErrorCardViewState {
  const fault = input.faultKind;
  if (isPolicyRejection(fault, input.rawErrorMessage)) {
    return {
      tone: "notice",
      title: t("timeline.policyRejectionTitle"),
      message: t("timeline.policyRejectionDetail"),
      rawDetails: input.rawErrorMessage,
      monoMessage: false,
      showStatusCode: false,
      showHealthBadge: false,
      actions: [{ id: "diagnostics", primary: false }],
    };
  }
  if (
    fault === "regionUnavailable" ||
    fault === "regionCooldown" ||
    fault === "proxyUnavailable" ||
    fault === "unsupportedEffort" ||
    fault === "modelCatalogUnavailable"
  ) {
    const region = fault === "regionUnavailable" || fault === "regionCooldown";
    const modelCatalog = fault === "modelCatalogUnavailable";
    const actions: ErrorCardActionItem[] = [];
    if (!input.superseded) {
      const useSelectedFallback = region && input.hasSelectedModel && input.selectedIsFallback;
      if (region && !useSelectedFallback) actions.push({ id: input.hasFallbackModel ? "fallback" : "configure", primary: true });
      if (fault === "unsupportedEffort") actions.push({ id: "reloadCatalog", primary: true });
      if (input.hasSelectedModel) {
        actions.push({ id: "retryModel", primary: fault === "proxyUnavailable" || modelCatalog || !!useSelectedFallback });
      }
      if (modelCatalog) {
        actions.push({ id: "reloadCatalog", primary: !input.hasSelectedModel });
        if (input.hasFallbackModel && !input.selectedIsFallback) {
          actions.push({ id: "fallback", primary: false });
        }
      }
    }
    actions.push({ id: "diagnostics", primary: false });
    // Older transcripts include locally blocked turns that never reached Google.
    const [title, message] = fault === "regionCooldown" ? [t("timeline.agyNotSentTitle"), t("timeline.agyNotSentDetail")]
      : fault === "proxyUnavailable" ? [t("timeline.agyProxyTitle"), t("timeline.agyProxyDetail")]
      : fault === "unsupportedEffort" ? [t("timeline.agyEffortTitle"), t("timeline.agyEffortDetail")]
      : modelCatalog ? [t("timeline.agyModelCatalogTitle"), t("timeline.agyModelCatalogDetail")]
      : [t("timeline.agyRegionTitle"), t("timeline.agyRegionDetail")];
    return { tone: "notice", title, message, rawDetails: input.rawErrorMessage, monoMessage: false, showStatusCode: true, showHealthBadge: false, actions };
  }
  switch (input.kind) {
    case "overflow":
      return {
        tone: "notice",
        title: t("timeline.contextOverflowTitle"),
        message: t("timeline.contextOverflowMessage"),
        monoMessage: false,
        showStatusCode: false,
        showHealthBadge: false,
        actions: input.superseded ? [] : [{ id: "compactRetry", primary: true }],
      };

    case "model": {
      const actions: ErrorCardActionItem[] = [
        {
          id: !input.superseded && input.hasSelectedModel ? "reloadAndRetry" : "reloadCatalog",
          primary: true,
        },
      ];
      if (!input.superseded && input.hasFallbackModel) {
        actions.push({ id: "fallback", primary: false });
      } else if (!input.superseded) {
        actions.push({ id: "configure", primary: false });
      }
      return {
        tone: "notice",
        title: t("timeline.modelNotLoadedTitle"),
        message: t("timeline.modelNotLoadedMessage"),
        monoMessage: false,
        showStatusCode: false,
        showHealthBadge: false,
        actions,
      };
    }

    case "stall": {
      const actions: ErrorCardActionItem[] = [];
      if (!input.superseded && input.hasSelectedModel) {
        actions.push({ id: "retryStall", primary: true });
      }
      actions.push({ id: "diagnostics", primary: false });
      return {
        tone: "notice",
        title: t("timeline.stalledErrorTitle"),
        message: t("timeline.stalledErrorMessage"),
        monoMessage: false,
        showStatusCode: false,
        showHealthBadge: false,
        actions,
      };
    }

    case "officialBalance": {
      const message = input.points == null
        ? t("timeline.balanceOfficialMessage")
        : t(input.pointsIncreased ? "timeline.balanceOfficialUpdatedMessage" : "timeline.balanceOfficialPointsMessage", {
            points: formatMemberPoints(input.points),
          });

      const readyToRetry =
        !input.superseded &&
        input.hasSelectedModel &&
        Boolean(input.topUpInitiated || input.pointsIncreased);

      const actions: ErrorCardActionItem[] = [];
      if (readyToRetry) {
        actions.push({ id: "balanceRetry", primary: true });
        actions.push({ id: "topup", primary: false });
      } else if (input.canClaim) {
        actions.push({ id: "claim", primary: true });
        if (input.claimError) {
          actions.push({ id: "topup", primary: false });
        }
      } else {
        actions.push({ id: "topup", primary: true });
      }

      if (!input.superseded) {
        actions.push({
          id: input.hasFallbackModel ? "fallback" : "configure",
          primary: false,
        });
      }

      return {
        tone: "notice",
        title: t("timeline.balanceOfficialTitle"),
        message,
        monoMessage: false,
        showStatusCode: false,
        showHealthBadge: false,
        actions,
      };
    }

    case "providerBalance": {
      const actions: ErrorCardActionItem[] = [];
      if (!input.superseded && input.hasFallbackModel) {
        actions.push({ id: "fallback", primary: true });
        if (input.hasSelectedModel) {
          actions.push({ id: "balanceRetry", primary: false });
        }
        actions.push({ id: "configure", primary: false });
      } else {
        actions.push({ id: "configure", primary: true });
        if (!input.superseded && input.hasSelectedModel) {
          actions.push({ id: "balanceRetry", primary: false });
        }
      }
      return {
        tone: "notice",
        title: t("timeline.balanceTitle"),
        message: t("timeline.balanceMessage"),
        monoMessage: false,
        showStatusCode: false,
        showHealthBadge: false,
        actions,
      };
    }

    case "api": {
      const hasRaw = Boolean(input.rawErrorMessage || input.rawErrorName);
      const message =
        input.rawErrorMessage || input.rawErrorName || t("timeline.modelRequestFailed");
      const actions: ErrorCardActionItem[] = [];

      if (input.isAuthError) {
        if (input.configOpened && !input.superseded && input.hasSelectedModel) {
          actions.push({ id: "retryModel", primary: true });
          actions.push({ id: "configure", primary: false });
        } else {
          actions.push({ id: "configure", primary: !input.superseded });
        }
        if (!input.superseded && input.hasFallbackModel) {
          actions.push({ id: "fallback", primary: false });
        }
        actions.push({ id: "diagnostics", primary: false });
      } else if (!input.superseded) {
        if (input.isProviderDegraded && input.hasFallbackModel) {
          actions.push({ id: "fallback", primary: true });
          if (input.hasSelectedModel) {
            actions.push({ id: "retryModel", primary: false });
          }
        } else {
          if (input.hasSelectedModel) {
            actions.push({ id: "retryModel", primary: true });
          }
          if (input.hasFallbackModel) {
            actions.push({ id: "fallback", primary: !input.hasSelectedModel });
          } else {
            actions.push({ id: "configure", primary: !input.hasSelectedModel });
          }
        }
        actions.push({ id: "diagnostics", primary: false });
      } else {
        actions.push({ id: "diagnostics", primary: false });
      }

      if (input.isUpstreamCanceled || (input.isNetworkError && !input.isAuthError)) {
        return {
          tone: "notice",
          title: input.isUpstreamCanceled ? t("timeline.upstreamCanceledTitle") : t("timeline.networkErrorTitle"),
          message: input.isUpstreamCanceled ? t("timeline.upstreamCanceledMessage") : t("timeline.networkErrorMessage"),
          rawDetails: input.rawErrorMessage || undefined,
          monoMessage: false,
          showStatusCode: true,
          showHealthBadge: true,
          actions,
        };
      }

      return {
        tone: "danger",
        title: input.rawErrorName || t("timeline.apiError"),
        message,
        monoMessage: hasRaw,
        showStatusCode: true,
        showHealthBadge: true,
        actions,
      };
    }
  }
}
