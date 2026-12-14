package app

import (
	"github.com/hoxiai/hoxi/internal/gateway"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/overlay"
)

func (a *DesktopApp) configureDesktopOverlay(gw *gateway.Gateway) {
	if a == nil || gw == nil {
		return
	}
	mgr := overlay.NewManager(hoxipaths.OverlayStatePath())
	a.overlayMgr = mgr
	gw.SetDesktopOverlayManager(mgr)
}

func (a *DesktopApp) stopDesktopOverlay() {
	if a == nil || a.overlayMgr == nil {
		return
	}
	a.overlayMgr.CloseAll()
}
