package gateway

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/hoxiai/hoxi/internal/auth"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// StartAccountVerification starts periodic background verification for a bound
// desktop account so long-lived desktop processes keep device token activity fresh.
func (g *Gateway) StartAccountVerification(ctx context.Context) {
	if g == nil || g.auth == nil {
		return
	}
	g.auth.StartPeriodicVerify(ctx)
}

// BindDesktopAccount is called only by an extension factory during startup.
// Without a factory no account store is loaded or verified, and the provider's
// default block on old account-managed credentials stays in place.
func (g *Gateway) BindDesktopAccount(account *auth.Service, tools http.Handler) {
	if account == nil || g.auth != nil {
		return
	}
	g.auth = account
	mux := http.NewServeMux()
	handler := auth.NewHTTPHandler(account)
	mux.Handle("/api/hoxi/auth", handler)
	mux.Handle("/api/hoxi/auth/", handler)
	if g.providers != nil {
		account.AddOnClear(g.providers.ClearOfficialProvider)
		g.providers.SetAuthSource(account)
		g.providers.RegisterOfficialRoutes(mux)
	}
	if tools != nil {
		g.cloudTools = true
		bridge := g.authenticatedCloudTools(tools)
		for _, action := range []string{"discover", "inspect", "run"} {
			mux.Handle("/api/hoxi/tools/"+action, bridge)
		}
	}
	g.accountRoutes = mux
}

// The gateway's UI token and cookies do not grant access to the agent bridge.
// Use the same per-boot agent credential as browser/computer, never a device
// token. The extension obtains any upstream credentials from its own store.
func (g *Gateway) authenticatedCloudTools(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.originMu.RLock()
		token := g.browserAgentToken
		g.originMu.RUnlock()
		if token == "" || len(r.Header.Values("Authorization")) != 1 ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			writeJSONError(w, http.StatusForbidden, "agent authentication required")
			return
		}
		r.Header.Del("Authorization")
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) cloudToolsAvailable() bool {
	return g.cloudTools && !hoxipaths.AuxiliaryNetworkDisabled()
}

// Reserve absent and adjacent paths locally instead of forwarding account
// requests, browser credentials or tool payloads to the /api/ CLI proxy.
func (g *Gateway) reserveAccountRoutes() {
	h := DesktopOnlyHandler("desktop required", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.accountRoutes == nil {
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/hoxi/auth") && hoxipaths.AuxiliaryNetworkDisabled() {
			writeJSONError(w, http.StatusServiceUnavailable, "offline mode enabled")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		g.accountRoutes.ServeHTTP(w, r)
	}))
	for _, prefix := range []string{"/api/hoxi/auth", "/api/hoxi/provider/official", "/api/hoxi/tools"} {
		g.mux.Handle(prefix, h)
		g.mux.Handle(prefix+"/", h)
	}
}
