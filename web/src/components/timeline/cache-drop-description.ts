import { t } from "../../i18n";

export function cacheDropDescription(cause: string): string {
  const reasons = cause.split("+");
  const labels: string[] = [];
  if (reasons.includes("cache_key_changed")) labels.push(t("timeline.cacheKeyChanged"));
  if (reasons.includes("system_changed")) {
    const before = labels.length;
    if (reasons.includes("system_ancestor_rules")) labels.push(t("timeline.cacheAncestorRulesChanged"));
    if (reasons.includes("system_rules")) labels.push(t("timeline.cacheRulesChanged"));
    if (reasons.includes("system_memory")) labels.push(t("timeline.cacheMemoryChanged"));
    if (reasons.includes("system_skills")) labels.push(t("timeline.cacheSkillsChanged"));
    if (reasons.includes("system_environment")) labels.push(t("timeline.cacheEnvironmentChanged"));
    if (reasons.includes("system_plan")) labels.push(t("timeline.cachePlanChanged"));
    if (labels.length === before) labels.push(t("timeline.cacheSystemChanged"));
  }
  if (reasons.includes("tools_changed")) labels.push(t("timeline.cacheToolsChanged"));
  if (reasons.includes("media_pruned")) labels.push(t("timeline.cacheMediaPruned"));
  else if (reasons.some((r) => r.startsWith("history_mutated_at="))) labels.push(t("timeline.cacheHistoryChanged"));
  if (reasons.includes("local_prefix_unchanged")) labels.push(t("timeline.cacheStablePrefix"));
  if (reasons.includes("cache_telemetry_omitted")) labels.push(t("timeline.cacheTelemetryOmitted"));
  return labels.join(" · ");
}
