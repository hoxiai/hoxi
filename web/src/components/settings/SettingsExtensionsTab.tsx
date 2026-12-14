// web/src/components/settings/SettingsExtensionsTab.tsx
import { ExternalLink, Sparkles } from "lucide-solid";
import { t } from "../../i18n";
import { closeSettingsModal, setWorkspace } from "../../store/workspace";
import SkillsInspectorView from "../skills/SkillsInspectorView";
import { DataProfilesSection } from "./DataProfilesSection";
import { MCPGuardAlertPanel } from "./MCPGuardAlertPanel";
import { McpServersSection } from "./McpServersSection";
import { SettingGroup } from "./setting-controls";

export function SettingsExtensionsTab() {
  const openSkillsInWorkspaceInspector = () => {
    closeSettingsModal();
    setWorkspace({ inspectorOpen: true, inspectorTab: "skills" });
  };

  return (
    <div class="space-y-6">
      {/* 1. MCP Servers (Stdio + Streamable HTTP / OAuth 2.1 PKCE) & Rug-Pull Guard */}
      <McpServersSection />
      <MCPGuardAlertPanel />

      {/* 2. Credential-Isolated Data & SSH Profiles */}
      <DataProfilesSection />

      {/* 3. Agent Skills (Local + Marketplace) */}
      <SettingGroup
        title={t("skills.title")}
        tip={t("settings.extensionsSubtitle")}
        action={
          <button
            type="button"
            onClick={openSkillsInWorkspaceInspector}
            class="inline-flex items-center gap-1.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer shrink-0"
          >
            <Sparkles size={12} class="text-[var(--accent-primary)]" />
            <span>{t("settings.openSkillsInInspectorBtn")}</span>
            <ExternalLink size={11} />
          </button>
        }
      >
        <div class="h-[520px] flex flex-col overflow-hidden">
          <SkillsInspectorView alwaysActive />
        </div>
      </SettingGroup>
    </div>
  );
}
