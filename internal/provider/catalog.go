package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
)

// modelCatalog is the read-only model list served by GET /api/hoxi/provider/models.
// It is built from ids/names and canonical reasoning capabilities only, so API
// keys, base URLs, headers and other provider options can never leak through
// it; this is the only model listing the remote tunnel exposes.
type modelCatalog struct {
	// Source is "engine" when the running OpenCode engine answered, otherwise
	// "config" (Hoxi and OpenCode config files on disk).
	Source       string                 `json:"source"`
	DefaultModel string                 `json:"defaultModel,omitempty"`
	Providers    []modelCatalogProvider `json:"providers"`
}

type modelCatalogProvider struct {
	ID     string              `json:"id"`
	Name   string              `json:"name"`
	Models []modelCatalogModel `json:"models"`
}

type modelCatalogModel struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Efforts *[]string `json:"efforts,omitempty"` // Empty means reasoning is not selectable; absent means unknown.
}

func catalogModelEfforts(primary, fallback map[string]interface{}) *[]string {
	for _, model := range []map[string]interface{}{primary, fallback} {
		if entries, ok := model["efforts"].([]interface{}); ok {
			var raw []string
			for _, entry := range entries {
				if effort, ok := entry.(string); ok {
					raw = append(raw, effort)
				}
			}
			if efforts := agentcli.NormalizeEffortList(raw); len(efforts) > 0 {
				return &efforts
			}
			if len(entries) == 0 {
				return &[]string{}
			}
		}
	}
	for _, model := range []map[string]interface{}{primary, fallback} {
		caps, _ := model["capabilities"].(map[string]interface{})
		reasoning, ok := caps["reasoning"].(bool)
		if !ok {
			reasoning, ok = model["reasoning"].(bool)
		}
		if ok {
			if !reasoning {
				return &[]string{}
			}
			break
		}
	}
	variants := make(map[string]interface{})
	for _, model := range []map[string]interface{}{fallback, primary} {
		if entries, ok := model["variants"].(map[string]interface{}); ok {
			for key, entry := range entries {
				if effort := agentcli.NormalizeEffortName(key); effort != "" {
					variants[effort] = entry
				}
			}
		}
	}
	if len(variants) == 0 {
		return nil
	}
	var enabled []string
	for effort, entry := range variants {
		options, _ := entry.(map[string]interface{})
		if disabled, _ := options["disabled"].(bool); !disabled {
			enabled = append(enabled, effort)
		}
	}
	efforts := agentcli.NormalizeEffortList(enabled)
	if efforts == nil {
		efforts = []string{}
	}
	return &efforts
}

func (g *Service) handleModelCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	hoxiDoc := g.loadHoxiConfigDoc()
	hoxiMap := g.loadHoxiProvidersMap()
	importedMap := g.loadOpenCodeImportedProviderMap()
	disabled := g.disabledProvidersSet()
	if providers, ok := g.engineModelCatalog(r.Context(), hoxiMap, importedMap, disabled); ok {
		writeJSON(w, http.StatusOK, modelCatalog{
			Source:       "engine",
			DefaultModel: resolveCatalogDefaultModel(hoxiDoc, providers),
			Providers:    providers,
		})
		return
	}
	providers := configModelCatalog(hoxiMap, importedMap, g.unrevokedAuthProviderIDs(), disabled)
	writeJSON(w, http.StatusOK, modelCatalog{
		Source:       "config",
		DefaultModel: resolveCatalogDefaultModel(hoxiDoc, providers),
		Providers:    providers,
	})
}

// resolveCatalogDefaultModel returns the configured global default model
// ("<providerID>/<modelID>") only when it matches an entry in the sanitized
// provider list, so unconnected, disabled, or arbitrary config strings never leak.
func resolveCatalogDefaultModel(hoxiDoc map[string]interface{}, providers []modelCatalogProvider) string {
	raw, _ := hoxiDoc["model"].(string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	slash := strings.IndexByte(raw, '/')
	if slash <= 0 || slash >= len(raw)-1 {
		return ""
	}
	pid := strings.TrimSpace(raw[:slash])
	mid := strings.TrimSpace(raw[slash+1:])
	if pid == "" || mid == "" {
		return ""
	}
	for _, prov := range providers {
		if prov.ID != pid {
			continue
		}
		for _, m := range prov.Models {
			if m.ID == mid {
				return pid + "/" + mid
			}
		}
	}
	return ""
}

// engineModelCatalog lists the engine's connected providers plus any locally
// configured/imported providers in .hoxi/models.json or opencode.json, narrowed
// to the models selected in .hoxi/models.json when applicable.
func (g *Service) engineModelCatalog(parent context.Context, hoxiMap, importedMap map[string]interface{}, disabled map[string]bool) ([]modelCatalogProvider, bool) {
	if !g.openCode.Available() {
		return nil, false
	}
	dismissed := g.dismissedExternalProvidersSet()
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	status, body, err := g.openCode.Raw(ctx, http.MethodGet, "/provider", nil, nil)
	if err != nil || status < 200 || status >= 300 {
		return nil, false
	}
	var payload struct {
		All       []map[string]interface{} `json:"all"`
		Connected []string                 `json:"connected"`
	}
	// Without the connected list every models.dev provider would be listed;
	// fall back to the configured providers instead.
	if json.Unmarshal(body, &payload) != nil || payload.All == nil || payload.Connected == nil {
		return nil, false
	}
	connected := make(map[string]bool, len(payload.Connected))
	for _, id := range payload.Connected {
		connected[strings.TrimSpace(id)] = true
	}
	seen := make(map[string]bool, len(payload.Connected)+len(hoxiMap))
	out := make([]modelCatalogProvider, 0, len(payload.Connected)+len(hoxiMap))
	for _, p := range payload.All {
		pid, _ := p["id"].(string)
		pid = strings.TrimSpace(pid)
		if pid == "" || pid == AutoProviderID || disabled[pid] {
			continue
		}
		hProv, inHoxi := hoxiMap[pid].(map[string]interface{})
		iProv, inImported := importedMap[pid].(map[string]interface{})
		if (dismissed[pid] || dismissed[strings.ToLower(pid)]) && !inHoxi && !hasHoxiEngineAuthEntry(pid) {
			continue
		}
		if !connected[pid] && !inHoxi && !inImported {
			continue
		}
		seen[pid] = true
		var (
			prov modelCatalogProvider
			ok   bool
		)
		switch {
		case inHoxi:
			prov, ok = mergeCatalogProvider(pid, hProv, p, hoxiSelectedModels(pid, hoxiMap))
		case inImported:
			var keep map[string]interface{}
			if !connected[pid] {
				keep, _ = iProv["models"].(map[string]interface{})
			}
			prov, ok = mergeCatalogProvider(pid, iProv, p, keep)
		default:
			prov, ok = catalogProvider(pid, p, nil)
		}
		if ok {
			out = append(out, prov)
		}
	}
	for pid, v := range hoxiMap {
		pid = strings.TrimSpace(pid)
		if pid == "" || pid == AutoProviderID || disabled[pid] || seen[pid] {
			continue
		}
		hProv, _ := v.(map[string]interface{})
		if prov, ok := catalogProvider(pid, hProv, nil); ok {
			seen[pid] = true
			out = append(out, prov)
		}
	}
	sortCatalog(out)
	return out, true
}

// configModelCatalog is the fallback when the engine is not running: providers
// from .hoxi/models.json, OpenCode-imported ones it does not override, and
// built-in mainstream templates with active credentials in auth.json.
func configModelCatalog(hoxiMap, importedMap map[string]interface{}, authIDs, disabled map[string]bool) []modelCatalogProvider {
	out := make([]modelCatalogProvider, 0, len(hoxiMap)+len(importedMap)+len(authIDs))
	seen := make(map[string]bool, len(hoxiMap)+len(importedMap)+len(authIDs))
	add := func(pid string, v interface{}) {
		pid = strings.TrimSpace(pid)
		if pid == "" || pid == AutoProviderID || seen[pid] || disabled[pid] || disabled[strings.ToLower(pid)] {
			return
		}
		p, _ := v.(map[string]interface{})
		if prov, ok := catalogProvider(pid, p, nil); ok {
			seen[pid] = true
			out = append(out, prov)
			return
		}
		if tplMap, _, hasTpl := builtinProviderConfigMap(pid); hasTpl {
			if prov, ok := mergeCatalogProvider(pid, p, tplMap, nil); ok {
				seen[pid] = true
				out = append(out, prov)
			}
		}
	}
	for pid, v := range hoxiMap {
		add(pid, v)
	}
	for pid, v := range importedMap {
		if _, overridden := hoxiMap[pid]; !overridden {
			add(pid, v)
		}
	}
	for pid, ok := range authIDs {
		if !ok || seen[pid] {
			continue
		}
		if tplMap, _, hasTpl := builtinProviderConfigMap(pid); hasTpl {
			add(pid, tplMap)
		}
	}
	sortCatalog(out)
	return out
}

// hoxiSelectedModels returns the model ids a Hoxi-managed provider is limited
// to, or nil when every engine model should be listed.
func hoxiSelectedModels(pid string, hoxiMap map[string]interface{}) map[string]interface{} {
	if pid == "opencode" || pid == "opencode-go" {
		return nil
	}
	hProv, _ := hoxiMap[pid].(map[string]interface{})
	models, _ := hProv["models"].(map[string]interface{})
	if len(models) == 0 {
		return nil
	}
	return models
}

func mergeCatalogProvider(pid string, primary, fallback map[string]interface{}, keep map[string]interface{}) (modelCatalogProvider, bool) {
	pid = strings.TrimSpace(pid)
	if pid == "" || (primary == nil && fallback == nil) {
		return modelCatalogProvider{}, false
	}
	primaryModels, _ := primary["models"].(map[string]interface{})
	fallbackModels, _ := fallback["models"].(map[string]interface{})
	prov := modelCatalogProvider{
		ID:     pid,
		Name:   catalogName(primary, catalogName(fallback, pid)),
		Models: make([]modelCatalogModel, 0, len(primaryModels)+len(fallbackModels)),
	}
	seenModels := make(map[string]bool, len(primaryModels)+len(fallbackModels))
	addModel := func(mid string) {
		mid = strings.TrimSpace(mid)
		if mid == "" || seenModels[mid] {
			return
		}
		if keep != nil {
			if _, ok := keep[mid]; !ok {
				return
			}
		}
		seenModels[mid] = true
		mPrimary, _ := primaryModels[mid].(map[string]interface{})
		mFallback, _ := fallbackModels[mid].(map[string]interface{})
		prov.Models = append(prov.Models, modelCatalogModel{
			ID:      mid,
			Name:    catalogName(mPrimary, catalogName(mFallback, mid)),
			Efforts: catalogModelEfforts(mPrimary, mFallback),
		})
	}
	for mid := range primaryModels {
		addModel(mid)
	}
	for mid := range fallbackModels {
		addModel(mid)
	}
	if len(prov.Models) == 0 {
		return modelCatalogProvider{}, false
	}
	sort.Slice(prov.Models, func(i, j int) bool { return prov.Models[i].ID < prov.Models[j].ID })
	return prov, true
}

func catalogProvider(pid string, p map[string]interface{}, keep map[string]interface{}) (modelCatalogProvider, bool) {
	pid = strings.TrimSpace(pid)
	if pid == "" || p == nil {
		return modelCatalogProvider{}, false
	}
	models, _ := p["models"].(map[string]interface{})
	prov := modelCatalogProvider{ID: pid, Name: catalogName(p, pid), Models: make([]modelCatalogModel, 0, len(models))}
	for mid, v := range models {
		mid = strings.TrimSpace(mid)
		if mid == "" {
			continue
		}
		if keep != nil {
			if _, ok := keep[mid]; !ok {
				continue
			}
		}
		m, _ := v.(map[string]interface{})
		prov.Models = append(prov.Models, modelCatalogModel{ID: mid, Name: catalogName(m, mid), Efforts: catalogModelEfforts(m, nil)})
	}
	if len(prov.Models) == 0 {
		return modelCatalogProvider{}, false
	}
	sort.Slice(prov.Models, func(i, j int) bool { return prov.Models[i].ID < prov.Models[j].ID })
	return prov, true
}

func catalogName(obj map[string]interface{}, fallback string) string {
	if name, ok := obj["name"].(string); ok && strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	return fallback
}

func sortCatalog(providers []modelCatalogProvider) {
	sort.Slice(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })
}
