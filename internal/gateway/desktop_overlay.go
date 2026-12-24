package gateway

import (
	"net/http"

	"github.com/hoxiai/hoxi/internal/overlay"
)

// SetDesktopOverlayManager attaches the OS-native floating overlay manager to the gateway.
// Nil in headless or unsupported OS runtimes.
func (g *Gateway) SetDesktopOverlayManager(mgr *overlay.Manager) {
	if g == nil {
		return
	}
	g.overlayMu.Lock()
	g.overlayMgr = mgr
	g.overlayMu.Unlock()
	g.setComputerOverlayHost(mgr)
	g.setBrowserOverlayHost(mgr)
}

// OverlayManager returns the attached desktop floating overlay manager, or nil when unavailable.
func (g *Gateway) OverlayManager() *overlay.Manager {
	if g == nil {
		return nil
	}
	g.overlayMu.RLock()
	mgr := g.overlayMgr
	g.overlayMu.RUnlock()
	return mgr
}

func (g *Gateway) registerDesktopOverlayRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/desktop/overlays/capabilities", func(w http.ResponseWriter, r *http.Request) {
		if isRemoteRequest(r) {
			writeJSONError(w, http.StatusForbidden, "desktop overlays are local only")
			return
		}
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		mgr := g.OverlayManager()
		if mgr == nil {
			writeJSON(w, http.StatusOK, overlay.Capabilities{Supported: false})
			return
		}
		writeJSON(w, http.StatusOK, mgr.Capabilities())
	})
}
