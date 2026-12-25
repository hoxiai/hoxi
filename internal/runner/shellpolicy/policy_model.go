package shellpolicy

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/sessionstore"
)

type SessionRecord = sessionstore.SessionRecord

const (
	RuntimeOpenCode    = sessionstore.RuntimeOpenCode
	RuntimeCodex       = sessionstore.RuntimeCodex
	RuntimeAntigravity = sessionstore.RuntimeAntigravity
	RuntimeClaudeCode  = sessionstore.RuntimeClaudeCode
	RuntimeGeminiCLI   = sessionstore.RuntimeGeminiCLI
	RuntimeCodeBuddy   = sessionstore.RuntimeCodeBuddy
	RuntimeQoder       = sessionstore.RuntimeQoder
	RuntimeNative      = sessionstore.RuntimeNative
)

const (
	StopMarkerPrefix     = "# hoxi-stop:"
	ToolStoppedNotice    = "[Command stopped by user]"
	OpenCodeStopTrap     = `trap 'printf "\n` + ToolStoppedNotice + `\n"; exit 130' USR1; trap : EXIT`
	OpenCodeStopTrapUSR1 = `trap 'printf "\n` + ToolStoppedNotice + `\n"; exit 130' USR1`

	stopMarkerPrefix     = StopMarkerPrefix
	openCodeStopTrap     = OpenCodeStopTrap
	openCodeStopTrapUSR1 = OpenCodeStopTrapUSR1
)

// ApprovalPolicy is the user's approval mode plus per-tool overrides. It lives
// in ~/.hoxi/approval-policy.json so the decision is the same whether a
// request is answered by the desktop, the CLI, the phone, or nobody is
// watching. An empty override follows the mode's preset.
type ApprovalPolicy struct {
	Mode     string `json:"mode"`
	Edit     string `json:"edit,omitempty"`     // "" | "allow" | "ask"
	Webfetch string `json:"webfetch,omitempty"` // "" | "allow" | "ask"
	Bash     string `json:"bash,omitempty"`     // "" | "allow" | "smart" | "ask"
	// HighRiskExemptions lists high-risk categories the user explicitly opted
	// to auto-allow on this desktop in auto/trusted modes. Never honored in
	// manual, smart, or unattended modes, and never covers structural floors
	// (execution-controlling configs, Hoxi's own state/policy files, doom_loop).
	HighRiskExemptions []string `json:"highRiskExemptions,omitempty"`
	// ApprovalTimeoutSeconds is how long a pending request waits before it is
	// rejected. Zero means the default. A timeout only ever rejects.
	ApprovalTimeoutSeconds int   `json:"approvalTimeoutSeconds,omitempty"`
	UpdatedAt              int64 `json:"updatedAt,omitempty"`
}

// High-risk exemption IDs that the user may individually opt into via desktop
// safety settings. Keep aligned with HIGH_RISK_EXEMPTIONS in
// web/src/policy/high-risk-exemptions.js.
const (
	HighRiskExemptionEnvSecrets        = "env_secrets"
	HighRiskExemptionSystemCredentials = "system_credentials"
	HighRiskExemptionCredentialEgress  = "credential_egress"
	HighRiskExemptionPublishDeploy     = "publish_deploy"
	HighRiskExemptionGitForcePush      = "git_force_push"
	HighRiskExemptionPrivilegeSystem   = "privilege_system"
	HighRiskExemptionProcessControl    = "process_control"
	HighRiskExemptionDestructiveDelete = "destructive_delete"
	HighRiskExemptionDynamicExec       = "dynamic_exec"
)

var canonicalHighRiskExemptions = []string{
	HighRiskExemptionEnvSecrets,
	HighRiskExemptionSystemCredentials,
	HighRiskExemptionCredentialEgress,
	HighRiskExemptionPublishDeploy,
	HighRiskExemptionGitForcePush,
	HighRiskExemptionPrivilegeSystem,
	HighRiskExemptionProcessControl,
	HighRiskExemptionDestructiveDelete,
	HighRiskExemptionDynamicExec,
}

var validHighRiskExemptions = setOf(canonicalHighRiskExemptions...)

// AllHighRiskExemptions returns the canonical ordered list of valid exemption IDs.
func AllHighRiskExemptions() []string {
	out := make([]string, len(canonicalHighRiskExemptions))
	copy(out, canonicalHighRiskExemptions)
	return out
}

// HasHighRiskExemptions reports whether any high-risk exemption is configured.
func (p ApprovalPolicy) HasHighRiskExemptions() bool {
	return len(p.HighRiskExemptions) > 0
}

// ExemptionsActive reports whether high-risk exemptions apply under p.Mode.
// Only desktop auto and trusted modes honor user high-risk exemptions; manual,
// smart and unattended modes ignore them.
func (p ApprovalPolicy) ExemptionsActive() bool {
	return (p.Mode == ApprovalModeAuto || p.Mode == ApprovalModeTrusted) && len(p.HighRiskExemptions) > 0
}

// ExemptsHighRisk reports whether category is actively exempted by p.
func (p ApprovalPolicy) ExemptsHighRisk(category string) bool {
	if !p.ExemptionsActive() || !validHighRiskExemptions[category] {
		return false
	}
	return slices.Contains(p.HighRiskExemptions, category)
}

// ExemptionSet returns the active exemption map, or nil when inactive.
func (p ApprovalPolicy) ExemptionSet() map[string]bool {
	if !p.ExemptionsActive() {
		return nil
	}
	out := make(map[string]bool, len(p.HighRiskExemptions))
	for _, id := range p.HighRiskExemptions {
		if validHighRiskExemptions[id] {
			out[id] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Normalized returns a copy with HighRiskExemptions deduplicated and sorted in
// canonical order (nil when empty so JSON omits the field).
func (p ApprovalPolicy) Normalized() ApprovalPolicy {
	if len(p.HighRiskExemptions) == 0 {
		p.HighRiskExemptions = nil
		return p
	}
	have := make(map[string]bool, len(p.HighRiskExemptions))
	for _, id := range p.HighRiskExemptions {
		have[id] = true
	}
	var ordered []string
	for _, id := range canonicalHighRiskExemptions {
		if have[id] {
			ordered = append(ordered, id)
		}
	}
	p.HighRiskExemptions = ordered
	return p
}

// Equal reports whether p and other have identical fields.
func (p ApprovalPolicy) Equal(other ApprovalPolicy) bool {
	return p.Mode == other.Mode &&
		p.Edit == other.Edit &&
		p.Webfetch == other.Webfetch &&
		p.Bash == other.Bash &&
		p.ApprovalTimeoutSeconds == other.ApprovalTimeoutSeconds &&
		p.UpdatedAt == other.UpdatedAt &&
		slices.Equal(p.HighRiskExemptions, other.HighRiskExemptions)
}

const (
	DefaultApprovalTimeoutSeconds = 600
	MinApprovalTimeoutSeconds     = 60
	MaxApprovalTimeoutSeconds     = 3600
)

func DefaultApprovalPolicy() ApprovalPolicy {
	return ApprovalPolicy{Mode: ApprovalModeAuto}
}

// ApprovalWaitLimit is how long a pending request waits. Zero means default.
func (p ApprovalPolicy) ApprovalWaitLimit() time.Duration {
	seconds := p.ApprovalTimeoutSeconds
	if seconds <= 0 {
		seconds = DefaultApprovalTimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

func (p ApprovalPolicy) approvalWaitLimit() time.Duration {
	return p.ApprovalWaitLimit()
}

func ApprovalTimeoutReason(p ApprovalPolicy) string {
	minutes := int(p.ApprovalWaitLimit() / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("Approval timed out after %d minute(s) with no response and was rejected. Try an approach that does not need this permission, or say so in the summary.", minutes)
}

func UnattendedQuestionTimeoutReason() string {
	return "The user is away. Choose the safest plan that needs no approval, and say what you assumed."
}

func IsQuestionRequest(req map[string]interface{}) bool {
	name := strings.ToLower(strings.TrimSpace(permissionName(req)))
	return name == "question" || name == "ask_question" || strings.HasSuffix(name, ".question")
}

// EffectiveRule resolves a category's rule from its override or the mode preset.
func (p ApprovalPolicy) EffectiveRule(category string) string {
	return p.effectiveRule(category)
}

func (p ApprovalPolicy) effectiveRule(category string) string {
	switch category {
	case permissionCategoryEdit:
		if p.Edit != "" {
			return p.Edit
		}
	case permissionCategoryWebfetch:
		if p.Webfetch != "" {
			return p.Webfetch
		}
	case permissionCategoryBash:
		if p.Bash != "" {
			return p.Bash
		}
	}
	switch p.Mode {
	case ApprovalModeManual:
		return "ask"
	case ApprovalModeSmart:
		if category == permissionCategoryBash {
			return "smart"
		}
	}
	return "allow"
}

// Validate rejects unknown values instead of silently dropping them.
func (p ApprovalPolicy) Validate() error { return p.validate() }

func (p ApprovalPolicy) validate() error {
	switch p.Mode {
	case ApprovalModeAuto, ApprovalModeSmart, ApprovalModeManual, ApprovalModeTrusted, ApprovalModeUnattended:
	default:
		return fmt.Errorf("mode must be auto, smart, manual, trusted or unattended")
	}
	if p.ApprovalTimeoutSeconds != 0 && (p.ApprovalTimeoutSeconds < MinApprovalTimeoutSeconds || p.ApprovalTimeoutSeconds > MaxApprovalTimeoutSeconds) {
		return fmt.Errorf("approvalTimeoutSeconds must be between %d and %d", MinApprovalTimeoutSeconds, MaxApprovalTimeoutSeconds)
	}
	for name, value := range map[string]string{"edit": p.Edit, "webfetch": p.Webfetch} {
		if value != "" && value != "allow" && value != "ask" {
			return fmt.Errorf("%s must be empty, allow or ask", name)
		}
	}
	if p.Bash != "" && p.Bash != "allow" && p.Bash != "smart" && p.Bash != "ask" {
		return fmt.Errorf("bash must be empty, allow, smart or ask")
	}
	for _, id := range p.HighRiskExemptions {
		if !validHighRiskExemptions[id] {
			return fmt.Errorf("unknown highRiskExemption %q", id)
		}
	}
	return nil
}

func firstString(vals ...interface{}) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

var (
	credentialEnvNames = setOf(
		"SSH_AUTH_SOCK", "SSH_AGENT_PID", "GPG_AGENT_INFO",
		"GIT_ASKPASS", "SSH_ASKPASS", "SUDO_ASKPASS",
		"KUBECONFIG", "DOCKER_CONFIG", "NETRC", "AWS_SHARED_CREDENTIALS_FILE", "AWS_CONFIG_FILE",
		"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
	)
	credentialNameFragments = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "APIKEY", "API_KEY", "ACCESS_KEY", "PRIVATE_KEY"}
	credentialNameParts     = setOf("AUTH", "PAT", "AUTHTOKEN")
	nonCredentialEnvNames   = setOf(
		"MAX_TOKENS", "INPUT_TOKENS", "OUTPUT_TOKENS", "PROMPT_TOKENS",
		"COMPLETION_TOKENS", "TOTAL_TOKENS", "CONTEXT_TOKENS", "CACHE_TOKENS",
		"TOKEN_COUNT", "TOKEN_LIMIT", "TOKEN_BUDGET", "MAX_OUTPUT_TOKENS", "MAX_INPUT_TOKENS",
		"CACHE_KEY", "SORT_KEY", "I18N_KEY", "LOCALE_KEY", "PRIMARY_KEY", "FOREIGN_KEY",
		"GROUP_KEY", "PARTITION_KEY", "ROUTE_KEY", "QUERY_KEY", "STATE_KEY", "STORAGE_KEY",
		"FILTER_KEY", "LABEL_KEY", "TITLE_KEY", "ITEM_KEY", "ROW_KEY", "COL_KEY",
		"COLUMN_KEY", "FIELD_KEY", "INDEX_KEY", "MAP_KEY", "HOT_KEY", "SHORTCUT_KEY",
		"FILE_PAT", "GREP_PAT", "SEARCH_PAT", "TEST_PAT", "GLOB_PAT", "REGEX_PAT",
		"MATCH_PAT", "URL_PAT", "LINE_PAT", "PATH_PAT", "NAME_PAT",
	)
)

func IsCredentialEnvName(name string) bool { return isCredentialEnvName(name) }

func isCredentialEnvName(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "" || nonCredentialEnvNames[upper] {
		return false
	}
	if credentialEnvNames[upper] || strings.HasPrefix(upper, "GIT_CONFIG_KEY_") || strings.HasPrefix(upper, "GIT_CONFIG_VALUE_") {
		return true
	}
	for _, fragment := range credentialNameFragments {
		if strings.Contains(upper, fragment) {
			return true
		}
	}
	for _, part := range strings.Split(upper, "_") {
		if credentialNameParts[part] {
			return true
		}
	}
	return strings.HasSuffix(upper, "_KEY")
}
