import { t } from "../../i18n";
import type { ComputerGrant } from "../../store/workspace";

export function computerModeLabel(g: ComputerGrant): string {
  if (g.executionMode === "background") return t("computer.modeBackground");
  if (g.executionMode === "foreground") return t("computer.modeForeground");
  return t("computer.modeAuto");
}

export function computerStatusLabel(g: ComputerGrant): string {
  if (g.paused) return t("computer.paused");
  if (g.yieldingToUser) return t("computer.statusYielding");
  if (g.inFlight) {
    switch (g.inFlightAction) {
      case "click": return t("computer.actionClick");
      case "type": return t("computer.actionType");
      case "key": return t("computer.actionKey");
      case "scroll": return t("computer.actionScroll");
      case "drag": return t("computer.actionDrag");
      case "move": return t("computer.actionMove");
      case "focus": return t("computer.actionFocus");
      case "menu": return t("computer.actionMenu");
      case "batch": return t("computer.actionBatch");
      default: return t("computer.statusRunningAction", { action: g.inFlightAction || "" });
    }
  }
  if (g.blockedAction) return t("computer.blockedBadge", { action: g.blockedAction });
  return t("computer.standby");
}
