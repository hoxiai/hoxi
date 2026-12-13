package gateway

import (
	"net/http"
	"strings"

	"github.com/hoxiai/hoxi/internal/auth"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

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
		for _, action := range []string{"discover", "inspect", "run"} {
			mux.Handle("/api/hoxi/tools/"+action, tools)
		}
	}
	g.accountRoutes = mux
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
