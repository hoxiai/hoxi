package gateway

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/overlay"
)

const (
	computerHUDKey    = "computer.hud"
	computerBeaconKey = "computer.beacon"

	computerHUDWidth          = 436
	computerHUDHeight         = 48
	computerBeaconPadPx       = 14
	computerBeaconMaxWidth    = 640
	computerBeaconMaxHeight   = 360
	computerBeaconHoldTTL     = 750 * time.Millisecond
	computerEmergencyToastTTL = 1400 * time.Millisecond
	computerBeaconHideSettle  = 20 * time.Millisecond
)

type computerOverlayHost interface {
	Capabilities() overlay.Capabilities
	Open(spec overlay.OpenSpec) (overlay.State, error)
	Update(key string, patch overlay.UpdatePatch) (overlay.State, error)
	Close(key string) error
	Dispatch(key string, payload any) error
	RegisterMessageHandler(key string, fn overlay.MessageHandler) func()
}

type computerHUDPayload struct {
	Locale          string `json:"locale"`
	AppName         string `json:"appName"`
	SessionID       string `json:"sessionID,omitempty"`
	Directory       string `json:"directory,omitempty"`
	ExtraCount      int    `json:"extraCount"`
	Paused          bool   `json:"paused"`
	InFlight        bool   `json:"inFlight"`
	InFlightAction  string `json:"inFlightAction,omitempty"`
	YieldingToUser  bool   `json:"yieldingToUser"`
	BlockedAction   string `json:"blockedAction,omitempty"`
	ExecutionMode   string `json:"executionMode"`
	KillSwitchArmed bool   `json:"killSwitchArmed"`
	EmergencyNotice bool   `json:"emergencyNotice,omitempty"`
}

type computerBeaconPayload struct {
	RingX  int    `json:"ringX"`
	RingY  int    `json:"ringY"`
	RingW  int    `json:"ringW"`
	RingH  int    `json:"ringH"`
	Action string `json:"action"`
	Seq    uint64 `json:"seq"`
}

type computerHUDController struct {
	gw *Gateway

	mu                 sync.Mutex
	host               computerOverlayHost
	unsubMsg           func()
	hudOpen            bool
	beaconOpen         bool
	beaconVisible      bool
	beaconSeq          uint64
	beaconTimer        *time.Timer
	emergencyTimer     *time.Timer
	emergencyNotice    bool
	primaryScope       computer.Scope
	primaryPaused      bool
	hasPrimary         bool
	beaconHoldDuration time.Duration
	emergencyDuration  time.Duration
	beaconHideSettle   time.Duration
}

func newComputerHUDController(gw *Gateway) *computerHUDController {
	return &computerHUDController{
		gw:                 gw,
		beaconHoldDuration: computerBeaconHoldTTL,
		emergencyDuration:  computerEmergencyToastTTL,
		beaconHideSettle:   computerBeaconHideSettle,
	}
}

func (g *Gateway) initComputerHUD() {
	if g == nil || g.computer == nil {
		return
	}
	ctrl := newComputerHUDController(g)
	g.overlayMu.Lock()
	g.computerHUD = ctrl
	host := g.overlayMgr
	g.overlayMu.Unlock()
	g.computer.SetStateObserver(ctrl.onGrantsChanged)
	g.computer.SetActionFeedbackObserver(ctrl.onActionFeedback)
	g.computer.SetEmergencyStopObserver(ctrl.onEmergencyStop)
	if host != nil {
		ctrl.SetOverlayHost(host)
	}
}

func (g *Gateway) setComputerOverlayHost(host computerOverlayHost) {
	if g == nil {
		return
	}
	g.overlayMu.RLock()
	ctrl := g.computerHUD
	g.overlayMu.RUnlock()
	if ctrl != nil {
		ctrl.SetOverlayHost(host)
	}
}

func (g *Gateway) closeComputerHUD() {
	if g == nil {
		return
	}
	g.overlayMu.RLock()
	ctrl := g.computerHUD
	g.overlayMu.RUnlock()
	if ctrl != nil {
		ctrl.Close()
	}
}

func (g *Gateway) currentComputerLocale() string {
	if g == nil {
		return "en-US"
	}
	g.originMu.RLock()
	loc := g.computerLocale
	g.originMu.RUnlock()
	if loc == "zh-CN" {
		return "zh-CN"
	}
	return "en-US"
}

func (c *computerHUDController) SetOverlayHost(host computerOverlayHost) {
	if c == nil {
		return
	}
	c.mu.Lock()
	prevUnsub := c.unsubMsg
	prevHost := c.host
	wasHUDOpen := c.hudOpen
	wasBeaconOpen := c.beaconOpen
	c.unsubMsg = nil
	c.host = nil
	c.hudOpen = false
	c.beaconOpen = false
	c.beaconVisible = false
	c.stopTimersLocked()

	if host != nil && host.Capabilities().Supported {
		c.host = host
		c.unsubMsg = host.RegisterMessageHandler(computerHUDKey, c.handleHUDMessage)
	}
	c.mu.Unlock()

	if prevUnsub != nil {
		prevUnsub()
	}
	if prevHost != nil && prevHost != host {
		if wasHUDOpen {
			_ = prevHost.Close(computerHUDKey)
		}
		if wasBeaconOpen {
			_ = prevHost.Close(computerBeaconKey)
		}
	}
	if c.gw != nil && c.gw.computer != nil {
		c.onGrantsChanged(c.gw.computer.ActiveGrants())
	}
}

func (c *computerHUDController) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	host := c.host
	unsub := c.unsubMsg
	wasHUD := c.hudOpen
	wasBeacon := c.beaconOpen
	c.host = nil
	c.unsubMsg = nil
	c.hudOpen = false
	c.beaconOpen = false
	c.beaconVisible = false
	c.emergencyNotice = false
	c.hasPrimary = false
	c.stopTimersLocked()
	c.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	if host != nil {
		if wasBeacon {
			_ = host.Close(computerBeaconKey)
		}
		if wasHUD {
			_ = host.Close(computerHUDKey)
		}
	}
}

func (c *computerHUDController) stopTimersLocked() {
	if c.beaconTimer != nil {
		c.beaconTimer.Stop()
		c.beaconTimer = nil
	}
	if c.emergencyTimer != nil {
		c.emergencyTimer.Stop()
		c.emergencyTimer = nil
	}
}

func selectPrimaryComputerGrant(grants []computer.Grant) (computer.Grant, bool) {
	if len(grants) == 0 {
		return computer.Grant{}, false
	}
	for _, g := range grants {
		if g.YieldingToUser {
			return g, true
		}
	}
	for _, g := range grants {
		if g.InFlight {
			return g, true
		}
	}
	for _, g := range grants {
		if !g.Paused && g.BlockedAction != "" {
			return g, true
		}
	}
	for _, g := range grants {
		if !g.Paused {
			return g, true
		}
	}
	return grants[0], true
}

func (c *computerHUDController) onGrantsChanged(grants []computer.Grant) {
	if c == nil {
		return
	}
	primary, has := selectPrimaryComputerGrant(grants)

	c.mu.Lock()
	host := c.host
	if !has {
		c.hasPrimary = false
		c.primaryScope = computer.Scope{}
		c.primaryPaused = false
		closeBeacon := c.beaconOpen
		c.beaconOpen = false
		c.beaconVisible = false
		if c.beaconTimer != nil {
			c.beaconTimer.Stop()
			c.beaconTimer = nil
		}
		keepEmergencyHUD := c.emergencyNotice && c.hudOpen
		closeHUD := c.hudOpen && !keepEmergencyHUD
		if closeHUD {
			c.hudOpen = false
		}
		c.mu.Unlock()
		if host != nil {
			if closeBeacon {
				_ = host.Close(computerBeaconKey)
			}
			if closeHUD {
				_ = host.Close(computerHUDKey)
			}
		}
		return
	}

	c.hasPrimary = true
	c.primaryScope = primary.Scope
	c.primaryPaused = primary.Paused
	c.emergencyNotice = false
	if c.emergencyTimer != nil {
		c.emergencyTimer.Stop()
		c.emergencyTimer = nil
	}
	if host == nil {
		c.mu.Unlock()
		return
	}
	mode := string(primary.ExecutionMode)
	if mode == "" {
		mode = string(computer.ExecutionModeAuto)
	}
	payload := computerHUDPayload{
		Locale:          c.gw.currentComputerLocale(),
		AppName:         primary.App.Name,
		SessionID:       primary.Scope.SessionID,
		Directory:       primary.Scope.Directory,
		ExtraCount:      max(0, len(grants)-1),
		Paused:          primary.Paused,
		InFlight:        primary.InFlight,
		InFlightAction:  primary.InFlightAction,
		YieldingToUser:  primary.YieldingToUser,
		BlockedAction:   primary.BlockedAction,
		ExecutionMode:   mode,
		KillSwitchArmed: primary.KillSwitchArmed,
	}
	alreadyOpen := c.hudOpen
	c.mu.Unlock()

	if !alreadyOpen {
		_, err := host.Open(overlay.OpenSpec{
			Key:                computerHUDKey,
			Title:              "Hoxi Computer Control",
			HTML:               buildComputerHUDHTML(payload),
			Width:              computerHUDWidth,
			Height:             computerHUDHeight,
			MinWidth:           320,
			MinHeight:          48,
			MaxWidth:           540,
			MaxHeight:          56,
			Placement:          overlay.PlacementTopCenter,
			AlwaysOnTop:        true,
			ClickThrough:       false,
			ExcludeFromCapture: true,
			Focusable:          false,
			Resizable:          false,
			Opacity:            0.96,
			RememberBounds:     true,
		})
		if err == nil {
			c.mu.Lock()
			if c.host == host && c.hasPrimary {
				c.hudOpen = true
			}
			c.mu.Unlock()
		}
		return
	}
	if err := host.Dispatch(computerHUDKey, payload); err != nil {
		c.mu.Lock()
		c.hudOpen = false
		c.mu.Unlock()
	}
}

func (c *computerHUDController) onEmergencyStop() {
	if c == nil {
		return
	}
	if c.gw != nil && c.gw.runner != nil {
		c.gw.runner.CancelComputerApprovals("")
	}
	c.mu.Lock()
	host := c.host
	if host == nil {
		c.mu.Unlock()
		return
	}
	c.emergencyNotice = true
	if c.emergencyTimer != nil {
		c.emergencyTimer.Stop()
	}
	hold := c.emergencyDuration
	if hold <= 0 {
		hold = computerEmergencyToastTTL
	}
	wasOpen := c.hudOpen
	payload := computerHUDPayload{
		Locale:          c.gw.currentComputerLocale(),
		EmergencyNotice: true,
	}
	c.emergencyTimer = time.AfterFunc(hold, c.clearEmergencyNotice)
	c.mu.Unlock()

	if wasOpen {
		_ = host.Dispatch(computerHUDKey, payload)
		return
	}
	if _, err := host.Open(overlay.OpenSpec{
		Key:                computerHUDKey,
		Title:              "Hoxi Computer Control",
		HTML:               buildComputerHUDHTML(payload),
		Width:              320,
		Height:             computerHUDHeight,
		MinWidth:           260,
		MinHeight:          48,
		MaxWidth:           440,
		MaxHeight:          56,
		Placement:          overlay.PlacementTopCenter,
		AlwaysOnTop:        true,
		ClickThrough:       false,
		ExcludeFromCapture: true,
		Focusable:          false,
		Resizable:          false,
		Opacity:            0.96,
		RememberBounds:     true,
	}); err == nil {
		c.mu.Lock()
		if c.host == host && c.emergencyNotice {
			c.hudOpen = true
		}
		c.mu.Unlock()
	}
}

func (c *computerHUDController) clearEmergencyNotice() {
	c.mu.Lock()
	if !c.emergencyNotice {
		c.mu.Unlock()
		return
	}
	c.emergencyNotice = false
	c.emergencyTimer = nil
	host := c.host
	closeHUD := !c.hasPrimary && c.hudOpen
	if closeHUD {
		c.hudOpen = false
	}
	c.mu.Unlock()
	if host != nil && closeHUD {
		_ = host.Close(computerHUDKey)
	}
}

func (c *computerHUDController) onActionFeedback(ev computer.ActionFeedback) {
	if c == nil {
		return
	}
	switch ev.Phase {
	case computer.ActionFeedbackBeforeForeground:
		c.hideBeacon(true)
	case computer.ActionFeedbackDispatched:
		if ev.DispatchTier == computer.DispatchTierForeground && ev.HasTarget {
			c.showBeacon(ev)
		}
	}
}

func (c *computerHUDController) hideBeacon(waitSettle bool) {
	c.mu.Lock()
	host := c.host
	if c.beaconTimer != nil {
		c.beaconTimer.Stop()
		c.beaconTimer = nil
	}
	wasVisible := c.beaconOpen && c.beaconVisible
	c.beaconVisible = false
	settle := c.beaconHideSettle
	c.mu.Unlock()

	if host == nil || !wasVisible {
		return
	}
	visible := false
	_, _ = host.Update(computerBeaconKey, overlay.UpdatePatch{Visible: &visible})
	if waitSettle && settle > 0 {
		time.Sleep(settle)
	}
}

func computeBeaconGeometry(target computer.Rect) (overlay.Rect, computerBeaconPayload) {
	tw := max(16, int(math.Round(target.Width)))
	th := max(16, int(math.Round(target.Height)))
	tx := int(math.Round(target.X))
	ty := int(math.Round(target.Y))

	boxW := min(computerBeaconMaxWidth, max(overlay.MinWidthLimit, tw+2*computerBeaconPadPx))
	boxH := min(computerBeaconMaxHeight, max(overlay.MinHeightLimit, th+2*computerBeaconPadPx))
	boxX := tx + (tw-boxW)/2
	boxY := ty + (th-boxH)/2

	ringW := min(boxW-8, tw)
	ringH := min(boxH-8, th)
	ringX := (boxW - ringW) / 2
	ringY := (boxH - ringH) / 2
	return overlay.Rect{X: boxX, Y: boxY, Width: boxW, Height: boxH}, computerBeaconPayload{
		RingX: ringX,
		RingY: ringY,
		RingW: ringW,
		RingH: ringH,
	}
}

func (c *computerHUDController) showBeacon(ev computer.ActionFeedback) {
	bounds, payload := computeBeaconGeometry(ev.TargetRect)
	payload.Action = ev.Action

	c.mu.Lock()
	host := c.host
	if host == nil || !c.hasPrimary {
		c.mu.Unlock()
		return
	}
	c.beaconSeq++
	seq := c.beaconSeq
	payload.Seq = seq
	open := c.beaconOpen
	hold := c.beaconHoldDuration
	if hold <= 0 {
		hold = computerBeaconHoldTTL
	}
	if c.beaconTimer != nil {
		c.beaconTimer.Stop()
		c.beaconTimer = nil
	}
	c.mu.Unlock()

	if !open {
		x, y := bounds.X, bounds.Y
		_, err := host.Open(overlay.OpenSpec{
			Key:                computerBeaconKey,
			Title:              "Hoxi Action Indicator",
			HTML:               buildComputerBeaconHTML(payload),
			X:                  &x,
			Y:                  &y,
			Width:              bounds.Width,
			Height:             bounds.Height,
			MinWidth:           overlay.MinWidthLimit,
			MinHeight:          overlay.MinHeightLimit,
			MaxWidth:           computerBeaconMaxWidth,
			MaxHeight:          computerBeaconMaxHeight,
			AlwaysOnTop:        true,
			ClickThrough:       true,
			HideUnlockBadge:    true,
			ExcludeFromCapture: true,
			Focusable:          false,
			Resizable:          false,
			Opacity:            1.0,
			RememberBounds:     false,
			AllowOffPrimary:    true,
		})
		if err != nil {
			return
		}
		c.mu.Lock()
		if c.host == host && c.beaconSeq == seq && c.hasPrimary {
			c.beaconOpen = true
			c.beaconVisible = true
			c.beaconTimer = time.AfterFunc(hold, func() { c.hideBeaconIfSeq(seq) })
		}
		c.mu.Unlock()
		return
	}

	x, y, w, h := bounds.X, bounds.Y, bounds.Width, bounds.Height
	visible := true
	if _, err := host.Update(computerBeaconKey, overlay.UpdatePatch{
		X:       &x,
		Y:       &y,
		Width:   &w,
		Height:  &h,
		Visible: &visible,
	}); err != nil {
		c.mu.Lock()
		c.beaconOpen = false
		c.beaconVisible = false
		c.mu.Unlock()
		return
	}
	_ = host.Dispatch(computerBeaconKey, payload)
	c.mu.Lock()
	if c.host == host && c.beaconSeq == seq && c.hasPrimary {
		c.beaconVisible = true
		c.beaconTimer = time.AfterFunc(hold, func() { c.hideBeaconIfSeq(seq) })
	}
	c.mu.Unlock()
}

func (c *computerHUDController) hideBeaconIfSeq(seq uint64) {
	c.mu.Lock()
	if c.beaconSeq != seq {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.hideBeacon(false)
}

func (c *computerHUDController) handleHUDMessage(_ string, rawJSON string) {
	if c == nil || c.gw == nil || c.gw.computer == nil {
		return
	}
	var msg struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &msg); err != nil {
		return
	}
	switch strings.TrimSpace(msg.Action) {
	case "stop":
		c.gw.computer.Stop()
		if c.gw.runner != nil {
			c.gw.runner.CancelComputerApprovals("")
		}
	case "pause":
		c.mu.Lock()
		has := c.hasPrimary
		scope := c.primaryScope
		paused := c.primaryPaused
		c.mu.Unlock()
		if !has {
			return
		}
		nextPaused := !paused
		c.gw.computer.Pause(scope, nextPaused)
		if nextPaused && c.gw.runner != nil {
			c.gw.runner.CancelComputerApprovals(scope.SessionID)
		}
	case "inspect":
		c.mu.Lock()
		has := c.hasPrimary
		scope := c.primaryScope
		c.mu.Unlock()
		c.gw.dialogMu.RLock()
		focusFn := c.gw.onFocusDesktop
		c.gw.dialogMu.RUnlock()
		if focusFn != nil {
			if has {
				focusFn(scope.Directory, scope.SessionID)
			} else {
				focusFn("", "")
			}
		}
		intent := DesktopIntent{Action: DesktopIntentActionOpenComputer}
		if has {
			if validDesktopEntityID(scope.SessionID, desktopSessionIDPrefix) {
				intent.SessionID = scope.SessionID
			}
			intent.Directory = scope.Directory
		}
		c.gw.QueueDesktopIntent(intent)
	}
}
