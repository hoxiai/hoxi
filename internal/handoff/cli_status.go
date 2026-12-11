package handoff

import (
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/opencode/ocstate"
)

// grokCLIStoredBridgeURL is the process-neutral value kept in the shared
// ~/.hoxi/models.json. Release, dev and headless Hoxi processes all read that
// file, so storing a process's own port made the last one started win and left
// the others pointing at a gateway that may exit. Each process instead points
// its own OpenCode (opencode.PrepareBrowserPlugin) and internal LLM calls
// (provider.Service) at its own gateway at runtime.
const grokCLIStoredBridgeURL = "http://" + hoxipaths.DefaultReleaseBridgeAddr + hoxipaths.GrokCLIBridgePath

// isLoopbackBridgeURL reports whether raw is a Hoxi bridge route on a loopback
// host, i.e. a value Hoxi wrote itself rather than a user-configured endpoint.
func isLoopbackBridgeURL(raw, bridgePath string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	return strings.TrimRight(u.Path, "/") == bridgePath
}

func (g *Service) syncLocalCLIBridgeURLs() {
	var codexSnap *agentcli.CodexCatalogSnapshot
	if isImportedCodexProvider(g.loadHoxiProvidersMap()["openai"]) {
		snap := agentcli.DiscoverCodexCatalog(false)
		codexSnap = &snap
	}
	_ = g.updateHoxiConfigDoc(func(doc map[string]interface{}) error {
		provMap, _ := doc["provider"].(map[string]interface{})
		if provMap == nil {
			return nil
		}
		deprecatedBridges := map[string]string{
			"claude-code": "/api/hoxi/bridge/claude-code/v1",
			"google":      "/api/hoxi/bridge/gemini-antigravity/v1",
		}
		for pid, suffix := range deprecatedBridges {
			pObj, ok := provMap[pid].(map[string]interface{})
			if !ok {
				continue
			}
			opts, _ := pObj["options"].(map[string]interface{})
			curURL, _ := opts["baseURL"].(string)
			curKey, _ := opts["apiKey"].(string)
			if strings.Contains(curURL, suffix) ||
				curKey == "hoxi-local-antigravity-bridge" ||
				curKey == "hoxi-local-claude-code-bridge" ||
				curKey == "antigravity-local-oauth" ||
				curKey == "claude-code-local-oauth" ||
				strings.HasPrefix(curKey, "ya29.") ||
				strings.HasPrefix(curKey, "sk-ant-oat") {
				delete(provMap, pid)
				continue
			}
			if models, ok := pObj["models"].(map[string]interface{}); ok {
				for mid := range models {
					if strings.ContainsAny(mid, " ()") {
						delete(models, mid)
					}
				}
			}
		}

		for _, rawProv := range provMap {
			pObj, ok := rawProv.(map[string]interface{})
			if !ok {
				continue
			}
			opts, _ := pObj["options"].(map[string]interface{})
			curKey, _ := opts["apiKey"].(string)
			if agentcli.IsBlockedConsumerOAuthToken(curKey) {
				delete(opts, "apiKey")
			}
			if hdrs, ok := opts["headers"].(map[string]interface{}); ok {
				agentcli.ScrubBlockedConsumerOAuthHeaders(hdrs)
			}
		}

		// Migrate the per-process port earlier versions stored to the neutral value.
		if pObj, ok := provMap["grok-cli"].(map[string]interface{}); ok {
			if opts, ok := pObj["options"].(map[string]interface{}); ok {
				if cur, _ := opts["baseURL"].(string); cur != grokCLIStoredBridgeURL && isLoopbackBridgeURL(cur, hoxipaths.GrokCLIBridgePath) {
					opts["baseURL"] = grokCLIStoredBridgeURL
				}
			}
		}

		// Keep imported Codex CLI model catalog current when Codex updates.
		if codexSnap != nil && isImportedCodexProvider(provMap["openai"]) {
			existingObj, _ := provMap["openai"].(map[string]interface{})
			existingOpts, _ := existingObj["options"].(map[string]interface{})
			refreshed, _ := buildCodexProviderEntry(*codexSnap, "", existingOpts)
			if existingNPM := strings.TrimSpace(asString(existingObj["npm"])); existingNPM != "" {
				refreshed["npm"] = existingNPM
			}
			provMap["openai"] = refreshed
		}
		doc["provider"] = provMap
		return nil
	})
	g.purgeBlockedConsumerOAuthEngineAuth()
}

// purgeBlockedConsumerOAuthEngineAuth removes any prohibited Google/Antigravity
// or Anthropic/Claude consumer OAuth entries from Hoxi's own engine auth.json
// without ever modifying external CLI auth files.
func (g *Service) purgeBlockedConsumerOAuthEngineAuth() {
	dir := hoxipaths.EngineOpenCodeDir()
	if dir == "" {
		return
	}
	path := filepath.Join(dir, "auth.json")
	var purged []string
	_ = ocstate.UpdateEngineAuthMap(path, false, func(merged map[string]any) (bool, error) {
		modified := false
		for pid, cred := range merged {
			if agentcli.IsBlockedConsumerOAuthMap(pid, cred) {
				delete(merged, pid)
				modified = true
				purged = append(purged, pid)
			}
		}
		return modified, nil
	})
	for _, pid := range purged {
		g.sendEngineAuth(pid, nil, 3*time.Second)
	}
}

func (g *Service) handleLocalCLIStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	g.cacheMu.Lock()
	if call := g.inFlightCLIStatus; call != nil {
		g.cacheMu.Unlock()
		select {
		case <-call.done:
			writeJSON(w, http.StatusOK, LocalCLIStatusResponse{Tools: call.tools})
		case <-r.Context().Done():
			writeJSONError(w, http.StatusRequestTimeout, "request cancelled")
		}
		return
	}
	call := &cliStatusCall{done: make(chan struct{})}
	g.inFlightCLIStatus = call
	g.cacheMu.Unlock()

	defer func() {
		g.cacheMu.Lock()
		if g.inFlightCLIStatus == call {
			g.inFlightCLIStatus = nil
		}
		g.cacheMu.Unlock()
		close(call.done)
	}()

	hoxiMap := g.loadHoxiProvidersMap()
	detections := []func() LocalCLIStatusItem{
		func() LocalCLIStatusItem { return detectGrokCLIStatus(hoxiMap) },
		func() LocalCLIStatusItem { return detectClaudeCLIStatus(g, hoxiMap) },
		detectCodexCLIStatus,
		func() LocalCLIStatusItem { return detectGeminiCLIStatus(g, hoxiMap) },
		func() LocalCLIStatusItem { return detectCodeBuddyCLIStatus(hoxiMap) },
		func() LocalCLIStatusItem { return detectTraeCLIStatus() },
		func() LocalCLIStatusItem { return detectQoderCLIStatus(hoxiMap) },
		func() LocalCLIStatusItem { return detectOpenCodeCLIStatus(g) },
	}
	tools := make([]LocalCLIStatusItem, len(detections))
	var scans sync.WaitGroup
	for i, detect := range detections {
		scans.Add(1)
		go func(i int, detect func() LocalCLIStatusItem) {
			defer scans.Done()
			tools[i] = detect()
		}(i, detect)
	}
	scans.Wait()

	call.tools = tools
	writeJSON(w, http.StatusOK, LocalCLIStatusResponse{Tools: tools})
}
