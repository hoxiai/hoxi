package handoff

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
)

func (g *Service) readCodexQuota(ctx context.Context) cliQuotaResponse {
	cfg := agentcli.ReadCodexProviderConfig()
	if cfg.BaseURL != "" || (cfg.ProviderID != "" && cfg.ProviderID != "openai") {
		return cliQuotaResponse{}
	}
	data := runQuotaCommand(ctx, agentcli.ResolveCodexBinary(), []string{"app-server", "--listen", "stdio://"}, exchangeCodexQuota)
	quota, accountID := parseCodexQuotaResult(data, time.Now())
	res := cliQuotaResponse{Quota: quota}
	// Only share with an explicitly imported OAuth provider for the same
	// account. A regular OpenAI key or custom endpoint has unrelated billing.
	if quota != nil && accountID != "" {
		provider, _ := g.loadHoxiProvidersMap()["openai"].(map[string]interface{})
		opts, _ := provider["options"].(map[string]interface{})
		if isImportedCodexProvider(provider) && asString(opts["baseURL"]) == "" && asString(opts["apiKey"]) == "" {
			auth := readEngineOpenCodeAuthEntry("openai")
			res.CodexDirect = asString(auth["type"]) == "oauth" && asString(auth["accountId"]) == accountID
		}
	}
	return res
}

// No threads, prompts or tools: initialize stdio and ask only for account limits.
func exchangeCodexQuota(in io.Writer, out io.Reader) []byte {
	if _, err := io.WriteString(in, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"hoxi","version":"1.0"}}}`+"\n"); err != nil {
		return nil
	}
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), maxQuotaOutput)
	want := 1
	for scanner.Scan() {
		var msg struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.ID != want {
			continue
		}
		if len(msg.Error) != 0 || len(msg.Result) == 0 {
			return nil
		}
		if want == 2 {
			return msg.Result
		}
		if _, err := io.WriteString(in, "{\"method\":\"initialized\"}\n{\"id\":2,\"method\":\"account/rateLimits/read\"}\n"); err != nil {
			return nil
		}
		want = 2
	}
	return nil
}

func parseCodexQuotaResult(data []byte, now time.Time) (*LocalCLIQuotaSnapshot, string) {
	type limits struct {
		ID        string         `json:"limitId"`
		Plan      string         `json:"planType"`
		Primary   map[string]any `json:"primary"`
		Secondary map[string]any `json:"secondary"`
	}
	var result struct {
		AccountID string            `json:"accountId"`
		Limits    limits            `json:"rateLimits"`
		ByID      map[string]limits `json:"rateLimitsByLimitId"`
	}
	if json.Unmarshal(data, &result) != nil {
		return nil, ""
	}
	rl := result.Limits
	if codex, ok := result.ByID["codex"]; ok {
		rl = codex
	}
	if rl.ID != "" && rl.ID != "codex" {
		return nil, ""
	}
	ms := now.UnixMilli()
	snap := &LocalCLIQuotaSnapshot{
		Source: "cli", UpdatedAt: ms,
		Primary:   parseCodexRateLimitWindow(rl.Primary, ms, ms, 0),
		Secondary: parseCodexRateLimitWindow(rl.Secondary, ms, ms, 0),
	}
	if snap.Primary == nil && snap.Secondary == nil {
		return nil, ""
	}
	if len(rl.Plan) <= 32 && !strings.ContainsAny(rl.Plan, " \t\r\n@") {
		snap.PlanType = strings.ToLower(rl.Plan)
	}
	return snap, strings.TrimSpace(result.AccountID)
}
