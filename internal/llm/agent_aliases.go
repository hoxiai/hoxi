package llm

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	agentllm "github.com/hoxiai/hoxi-agent/llm"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func init() {
	agentllm.SetGlobalHomeDirFunc(hoxipaths.Home)
}

// Type aliases preserve zero-overhead type identity between internal/llm and
// github.com/hoxiai/hoxi-agent/llm across all Hoxi packages.
type (
	AgentSpec               = agentllm.AgentSpec
	CompactionModelSource   = agentllm.CompactionModelSource
	FaultDetails            = agentllm.FaultDetails
	FaultKind               = agentllm.FaultKind
	ModelPricing            = agentllm.ModelPricing
	PromptCacheDrop         = agentllm.PromptCacheDrop
	StreamClient            = agentllm.StreamClient
	StreamHTTPError         = agentllm.StreamHTTPError
	StreamHTTPRequest       = agentllm.StreamHTTPRequest
	StreamOutcomeReporter   = agentllm.StreamOutcomeReporter
	StreamProtocol          = agentllm.StreamProtocol
	StreamTarget            = agentllm.StreamTarget
	SubagentEconomyResolver = agentllm.SubagentEconomyResolver
	TokenUsage              = agentllm.TokenUsage
	UpstreamResponseDetails = agentllm.UpstreamResponseDetails
)

const (
	DefaultCodexInstructions = agentllm.DefaultCodexInstructions
	MaxResetWait             = agentllm.MaxResetWait
	QuotaResetPromoteAfter   = agentllm.QuotaResetPromoteAfter

	ProtocolAnthropic       = agentllm.ProtocolAnthropic
	ProtocolOpenAI          = agentllm.ProtocolOpenAI
	ProtocolOpenAIResponses = agentllm.ProtocolOpenAIResponses
	ProtocolGoogle          = agentllm.ProtocolGoogle

	FaultKindNone      = agentllm.FaultKindNone
	FaultKindAborted   = agentllm.FaultKindAborted
	FaultKindStalled   = agentllm.FaultKindStalled
	FaultKindContext   = agentllm.FaultKindContext
	FaultKindPolicy    = agentllm.FaultKindPolicy
	FaultKindModel     = agentllm.FaultKindModel
	FaultKindQuota     = agentllm.FaultKindQuota
	FaultKindRateLimit = agentllm.FaultKindRateLimit
	FaultKindAuth      = agentllm.FaultKindAuth
	FaultKindServer    = agentllm.FaultKindServer
	FaultKindNetwork   = agentllm.FaultKindNetwork
	FaultKindBadReq    = agentllm.FaultKindBadReq
)

var ErrForegroundCommandTimeout = agentllm.ErrForegroundCommandTimeout

func RegisterBuiltinAgent(spec AgentSpec) { agentllm.RegisterBuiltinAgent(spec) }
func UnregisterBuiltinAgent(name string)  { agentllm.UnregisterBuiltinAgent(name) }
func ExtraBuiltinAgents() []AgentSpec     { return agentllm.ExtraBuiltinAgents() }
func BuiltinAgents() []AgentSpec          { return agentllm.BuiltinAgents() }
func SplitModelRef(raw string) (string, string) {
	return agentllm.SplitModelRef(raw)
}
func LoadAgents(worktreeDir string, extraCfg map[string]any) ([]AgentSpec, map[string]AgentSpec) {
	return agentllm.LoadAgents(worktreeDir, extraCfg)
}
func IsSubagentAllowed(primaryMode, targetSubagent string, byKey map[string]AgentSpec, cfgDoc map[string]any) bool {
	return agentllm.IsSubagentAllowed(primaryMode, targetSubagent, byKey, cfgDoc)
}
func HasAnyAllowedSubagent(primaryMode string, byKey map[string]AgentSpec, cfgDoc map[string]any) bool {
	return agentllm.HasAnyAllowedSubagent(primaryMode, byKey, cfgDoc)
}
func EvalTaskPolicyDecision(primaryMode, targetSubagent string, byKey map[string]AgentSpec, cfgDoc map[string]any) string {
	return agentllm.EvalTaskPolicyDecision(primaryMode, targetSubagent, byKey, cfgDoc)
}
func EvalWildcardPolicy(raw any, name string) string {
	return agentllm.EvalWildcardPolicy(raw, name)
}

func IsCodexBackendURL(rawURL string) bool { return agentllm.IsCodexBackendURL(rawURL) }
func BuildCodexTextMessage(role, text string) map[string]any {
	return agentllm.BuildCodexTextMessage(role, text)
}
func NormalizeCodexResponsesMap(payload map[string]any) {
	agentllm.NormalizeCodexResponsesMap(payload)
}
func NormalizeCodexResponsesPayload(raw []byte) []byte {
	return agentllm.NormalizeCodexResponsesPayload(raw)
}

var cyberPolicyMessage = regexp.MustCompile(`(?i)\bcyber_policy\b|this content was flagged for possible cybersecurity risk`)
var needsPolicyMarker = agentllm.ClassifyFault("", "cyber_policy", 502, time.Time{}).Kind != FaultKindPolicy

// NormalizePolicyMessage keeps standalone builds using hoxi-agent v0.1.23
// from retrying a gateway-wrapped policy rejection as a transient 5xx.
func NormalizePolicyMessage(msg string) string {
	if needsPolicyMarker && cyberPolicyMessage.MatchString(msg) && !strings.Contains(msg, "[content policy]") {
		return "[content policy] " + msg
	}
	return msg
}

func IsStreamDisconnectMessage(msg string) bool {
	return agentllm.IsStreamDisconnectMessage(NormalizePolicyMessage(msg))
}
func IsHTTP2ProtocolError(err error) bool { return agentllm.IsHTTP2ProtocolError(err) }
func ClassifyFault(name, message string, statusCode int, now time.Time) FaultDetails {
	return agentllm.ClassifyFault(name, NormalizePolicyMessage(message), statusCode, now)
}
func ClassifyError(err error, now time.Time) FaultDetails {
	if needsPolicyMarker && err != nil && cyberPolicyMessage.MatchString(err.Error()) {
		return FaultDetails{Kind: FaultKindPolicy}
	}
	return agentllm.ClassifyError(err, now)
}

func ParseResetTime(reason string, now time.Time) (time.Time, bool) {
	return agentllm.ParseResetTime(reason, now)
}
func ParseRetryDelay(reason string, now time.Time, maxWait time.Duration) time.Duration {
	return agentllm.ParseRetryDelay(reason, now, maxWait)
}
func IsQuotaExhausted(text string) bool { return agentllm.IsQuotaExhausted(text) }
func IsPermanentTurnError(msg string) bool {
	return agentllm.IsPermanentTurnError(NormalizePolicyMessage(msg))
}
func IsTransientTurnError(msg string) bool {
	return agentllm.IsTransientTurnError(NormalizePolicyMessage(msg))
}

func SanitizeEndpointForDiagnostics(rawURL string) string {
	return agentllm.SanitizeEndpointForDiagnostics(rawURL)
}
func ScrubDiagnosticText(s string, secrets ...string) string {
	return agentllm.ScrubDiagnosticText(s, secrets...)
}
func BuildRedactedUpstreamDetails(
	statusCode int,
	proto StreamProtocol,
	endpointURL string,
	hdr http.Header,
	rawBody []byte,
	latencyMs int64,
	secrets ...string,
) *UpstreamResponseDetails {
	return agentllm.BuildRedactedUpstreamDetails(statusCode, proto, endpointURL, hdr, rawBody, latencyMs, secrets...)
}
