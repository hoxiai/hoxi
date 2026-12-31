// web/src/components/timeline/composer-mention-helpers.ts
import type { SkillSelection } from "../../services/api";
import type { DataProfileItem, DataProfileKind } from "../../services/host-profiles-api";
import {
  displaySubagentDescription,
  isGoPanelDataProfile,
  type SubagentEntry,
  type SubagentSource,
} from "../../store/workspace";
import { t } from "../../i18n";

export interface AutocompleteItem {
  type: "file" | "command" | "context" | "subagent" | "profile" | "app";
  label: string;
  detail?: string;
  insertText: string;
  source?: "command" | "mcp" | "skill";
  hints?: string[];
  skillSelection?: SkillSelection;
  subagent?: {
    id: string;
    readOnly?: boolean;
    model?: string;
    source?: SubagentSource;
  };
  profile?: {
    id: string;
    kind: DataProfileKind;
    readOnly: boolean;
    isGoPanel?: boolean;
  };
  app?: {
    id: string;
    name: string;
    iconUrl?: string;
    iconBg?: string;
    iconGlyph?: string;
    delegateEnabled?: boolean;
    capabilityCount?: number;
    accountCount?: number;
    requiresAccount?: boolean;
  };
}

export function buildDataProfileMentionItems(
  profiles: readonly DataProfileItem[],
  query: string,
): AutocompleteItem[] {
  if (!profiles || profiles.length === 0) return [];
  const qLower = query.trim().toLowerCase();
  const hasExplicitPrefix = qLower.startsWith("profile:");
  const profileQuery = hasExplicitPrefix ? qLower.slice("profile:".length).trim() : qLower;
  const matchesProfileKeyword = !hasExplicitPrefix && Boolean(qLower) && "profile".startsWith(qLower);

  return profiles
    .filter((entry) => {
      if (!profileQuery || matchesProfileKeyword) return true;
      const isGP = isGoPanelDataProfile(entry);
      return (
        entry.id.toLowerCase().includes(profileQuery) ||
        entry.kind.toLowerCase().includes(profileQuery) ||
        (entry.description ?? "").toLowerCase().includes(profileQuery) ||
        (isGP && "gopanel".includes(profileQuery))
      );
    })
    .sort((a, b) => {
      if (profileQuery) {
        const aId = a.id.toLowerCase();
        const bId = b.id.toLowerCase();
        const aRank = aId === profileQuery ? 2 : aId.startsWith(profileQuery) ? 1 : 0;
        const bRank = bId === profileQuery ? 2 : bId.startsWith(profileQuery) ? 1 : 0;
        if (aRank !== bRank) return bRank - aRank;
      }
      return a.id.localeCompare(b.id);
    })
    .slice(0, 6)
    .map<AutocompleteItem>((entry) => {
      const isGP = isGoPanelDataProfile(entry);
      const kindDisplay = isGP ? "GoPanel" : entry.kind;
      const desc = (entry.description ?? "").trim();
      return {
        type: "profile",
        label: `@profile:${entry.id}`,
        detail: desc || t("timeline.mentionProfileDefaultDetail", { kind: kindDisplay }),
        insertText: `@profile:${entry.id} `,
        profile: {
          id: entry.id,
          kind: entry.kind,
          readOnly: entry.readOnly,
          isGoPanel: isGP,
        },
      };
    });
}

export function buildMentionSuggestions(params: {
  query: string;
  subagents: readonly SubagentEntry[];
  profiles?: readonly DataProfileItem[];
  extraItems?: readonly AutocompleteItem[];
  contextItems: readonly AutocompleteItem[];
  files: readonly string[];
}): AutocompleteItem[] {
  const qLower = params.query.trim().toLowerCase();
  const matchedSubagents = params.subagents
    .filter((entry) => {
      if (!qLower) return true;
      const desc = displaySubagentDescription(entry).toLowerCase();
      return (
        entry.id.toLowerCase().includes(qLower) ||
        desc.includes(qLower) ||
        entry.description.toLowerCase().includes(qLower)
      );
    })
    .sort((a, b) => {
      if (qLower) {
        const aExact = a.id.toLowerCase() === qLower ? 2 : a.id.toLowerCase().startsWith(qLower) ? 1 : 0;
        const bExact = b.id.toLowerCase() === qLower ? 2 : b.id.toLowerCase().startsWith(qLower) ? 1 : 0;
        if (aExact !== bExact) return bExact - aExact;
      }
      return 0;
    })
    .slice(0, 6)
    .map<AutocompleteItem>((entry) => ({
      type: "subagent",
      label: `@${entry.id}`,
      detail: displaySubagentDescription(entry) || t("timeline.mentionSubagentDefaultDetail", { id: entry.id }),
      insertText: "",
      subagent: {
        id: entry.id,
        readOnly: entry.readOnly,
        ...(entry.model ? { model: entry.model } : {}),
        source: entry.source,
      },
    }));

  const matchedProfiles = buildDataProfileMentionItems(params.profiles ?? [], params.query);

  const fileItems: AutocompleteItem[] = (params.files ?? []).slice(0, 6).map((f) => ({
    type: "file",
    label: f,
    detail: t("timeline.mentionWorkspaceFile"),
    insertText: `@${f} `,
  }));

  return [
    ...matchedSubagents,
    ...(params.extraItems ?? []).slice(0, 6),
    ...matchedProfiles,
    ...params.contextItems.slice(0, 5),
    ...fileItems,
  ];
}
