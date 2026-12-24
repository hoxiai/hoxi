package gateway

import (
	"encoding/json"
	"math"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/overlay"
)

const (
	computerHUDKey    = "computer.hud"
	computerBeaconKey = "computer.beacon"

	computerHUDWidth          = 516
	computerHUDHeight         = 48
	computerHUDMaxHeight      = 284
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
	Locale          string             `json:"locale"`
	Grants          []computerHUDGrant `json:"grants,omitempty"`
	EmergencyNotice bool               `json:"emergencyNotice,omitempty"`
}

type computerHUDGrant struct {
	computerOwner
	computer.GrantTarget
	Primary         bool   `json:"primary,omitempty"`
	AppName         string `json:"appName"`
	SessionID       string `json:"sessionID"`
	Paused          bool   `json:"paused"`
	InFlight        bool   `json:"inFlight"`
	InFlightAction  string `json:"inFlightAction,omitempty"`
	YieldingToUser  bool   `json:"yieldingToUser"`
	BlockedAction   string `json:"blockedAction,omitempty"`
	ExecutionMode   string `json:"executionMode"`
	KillSwitchArmed bool   `json:"killSwitchArmed"`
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

	// Serialize native window operations through completion, including timer
	// callbacks and host replacement. Never mutate grants while holding ops:
	// the service synchronously calls back into onGrantsChanged.
	ops                sync.Mutex
	host               computerOverlayHost
	unsubMsg           func()
	hudOpen            bool
	beaconOpen         bool
	beaconVisible      bool
	beaconSeq          uint64
	beaconTimer        *time.Timer
	emergencyTimer     *time.Timer
	emergencySeq       uint64
	emergencyNotice    bool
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
	c.ops.Lock()
	defer c.ops.Unlock()
	if c.host == host {
		return
	}
	c.detachHost()
	if host != nil && host.Capabilities().Supported {
		c.host = host
		c.unsubMsg = host.RegisterMessageHandler(computerHUDKey, c.handleHUDMessage)
	}
	if c.host != nil && c.gw != nil && c.gw.computer != nil {
		c.renderGrants(c.gw.computer.ActiveGrants())
	}
}

func (c *computerHUDController) Close() {
	if c == nil {
		return
	}
	c.ops.Lock()
	defer c.ops.Unlock()
	c.detachHost()
}

func (c *computerHUDController) detachHost() {
	c.stopTimersLocked()
	if c.unsubMsg != nil {
		c.unsubMsg()
	}
	if c.host != nil {
		if c.beaconOpen {
			_ = c.host.Close(computerBeaconKey)
		}
		if c.hudOpen {
			_ = c.host.Close(computerHUDKey)
		}
	}
	c.host = nil
	c.unsubMsg = nil
	c.hudOpen = false
	c.beaconOpen = false
	c.beaconVisible = false
	c.emergencyNotice = false
	c.hasPrimary = false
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
		if !g.Paused && g.YieldingToUser {
			return g, true
		}
	}
	for _, g := range grants {
		if !g.Paused && g.InFlight {
			return g, true
		}
	}
	for _, g := range grants {
		if !g.Paused && g.BlockedAction != "" {
			return g, true
		}
	}
	// A short input can finish between two UI polls. Keep its owner visible
	// while idle instead of jumping to the first session in lexical order.
	last := grants[0]
	for _, g := range grants[1:] {
		if !g.Paused && (last.Paused || g.LastActionAt > last.LastActionAt) {
			last = g
		}
	}
	return last, true
}

func (c *computerHUDController) onGrantsChanged(grants []computer.Grant) {
	if c == nil {
		return
	}
	c.ops.Lock()
	defer c.ops.Unlock()
	c.renderGrants(grants)
}

func (c *computerHUDController) renderGrants(grants []computer.Grant) {
	host := c.host
	if host == nil {
		return
	}
	if len(grants) == 0 {
		c.hasPrimary = false
		if c.beaconTimer != nil {
			c.beaconTimer.Stop()
			c.beaconTimer = nil
		}
		if c.beaconOpen {
			_ = host.Close(computerBeaconKey)
			c.beaconOpen = false
			c.beaconVisible = false
		}
		if c.hudOpen && !c.emergencyNotice {
			_ = host.Close(computerHUDKey)
			c.hudOpen = false
		}
		return
	}

	c.hasPrimary = true
	c.emergencyNotice = false
	if c.emergencyTimer != nil {
		c.emergencyTimer.Stop()
		c.emergencyTimer = nil
	}

	payload := computerHUDPayload{Locale: c.gw.currentComputerLocale()}
	for _, grant := range c.gw.computerGrantsForUI(grants) {
		payload.Grants = append(payload.Grants, computerHUDGrant{
			computerOwner: grant.computerOwner, Primary: grant.Primary,
			GrantTarget: computer.GrantTarget{AppID: grant.App.ID, ControlID: grant.ControlID},
			AppName:     computerLabel(grant.App.Name), SessionID: grant.Scope.SessionID,
			Paused: grant.Paused, InFlight: grant.InFlight, InFlightAction: grant.InFlightAction,
			YieldingToUser: grant.YieldingToUser, BlockedAction: grant.BlockedAction,
			ExecutionMode: string(grant.ExecutionMode), KillSwitchArmed: grant.KillSwitchArmed,
		})
	}
	c.displayHUD(host, payload)
}

func (c *computerHUDController) onEmergencyStop() {
	if c == nil {
		return
	}
	if c.gw != nil && c.gw.runner != nil {
		c.gw.runner.CancelComputerApprovals("")
	}
	c.ops.Lock()
	defer c.ops.Unlock()
	host := c.host
	if host == nil {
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
	payload := computerHUDPayload{
		Locale:          c.gw.currentComputerLocale(),
		EmergencyNotice: true,
	}
	c.emergencySeq++
	seq := c.emergencySeq
	c.emergencyTimer = time.AfterFunc(hold, func() { c.clearEmergencyNotice(seq) })
	c.displayHUD(host, payload)
}

func (c *computerHUDController) displayHUD(host computerOverlayHost, payload computerHUDPayload) {
	if c.hudOpen {
		if host.Dispatch(computerHUDKey, payload) == nil {
			return
		}
		_ = host.Close(computerHUDKey)
		c.hudOpen = false
	}
	state, err := host.Open(overlay.OpenSpec{
		Key:                computerHUDKey,
		Title:              "Hoxi Computer Control",
		HTML:               buildComputerHUDHTML(payload),
		Width:              computerHUDWidth,
		Height:             computerHUDHeight,
		MinWidth:           480,
		MinHeight:          computerHUDHeight,
		MaxWidth:           540,
		MaxHeight:          computerHUDMaxHeight,
		Placement:          overlay.PlacementTopCenter,
		AlwaysOnTop:        true,
		ClickThrough:       false,
		ExcludeFromCapture: true,
		Focusable:          false,
		Resizable:          false,
		Opacity:            0.96,
		RememberBounds:     true,
	})
	if err != nil {
		return
	}
	// Remember the dragged position, not a previously expanded list.
	if state.Bounds.Height > computerHUDHeight {
		height := computerHUDHeight
		_, _ = host.Update(computerHUDKey, overlay.UpdatePatch{Height: &height})
	}
	c.hudOpen = true
}

func (c *computerHUDController) clearEmergencyNotice(seq uint64) {
	c.ops.Lock()
	defer c.ops.Unlock()
	if !c.emergencyNotice || seq != c.emergencySeq {
		return
	}
	c.emergencyNotice = false
	c.emergencyTimer = nil
	if !c.hasPrimary && c.hudOpen && c.host != nil {
		c.hudOpen = false
		_ = c.host.Close(computerHUDKey)
	}
}

func (c *computerHUDController) onActionFeedback(ev computer.ActionFeedback) {
	if c == nil {
		return
	}
	c.ops.Lock()
	defer c.ops.Unlock()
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
	host := c.host
	if c.beaconTimer != nil {
		c.beaconTimer.Stop()
		c.beaconTimer = nil
	}
	wasVisible := c.beaconOpen && c.beaconVisible
	c.beaconVisible = false
	settle := c.beaconHideSettle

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

	host := c.host
	if host == nil || !c.hasPrimary {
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
		c.beaconOpen = true
		c.beaconVisible = true
		c.beaconTimer = time.AfterFunc(hold, func() { c.hideBeaconIfSeq(seq) })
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
		_ = host.Close(computerBeaconKey)
		c.beaconOpen = false
		c.beaconVisible = false
		return
	}
	_ = host.Dispatch(computerBeaconKey, payload)
	c.beaconVisible = true
	c.beaconTimer = time.AfterFunc(hold, func() { c.hideBeaconIfSeq(seq) })
}

func (c *computerHUDController) hideBeaconIfSeq(seq uint64) {
	c.ops.Lock()
	defer c.ops.Unlock()
	if c.beaconSeq != seq {
		return
	}
	c.hideBeacon(false)
}

func (c *computerHUDController) handleHUDMessage(_ string, rawJSON string) {
	if c == nil || c.gw == nil || c.gw.computer == nil {
		return
	}
	var msg struct {
		computer.GrantTarget
		Action    string `json:"action"`
		SessionID string `json:"sessionID"`
		Paused    *bool  `json:"paused"`
		Expanded  bool   `json:"expanded"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &msg); err != nil {
		return
	}
	switch msg.Action {
	case "stop":
		c.gw.computer.Stop()
		if c.gw.runner != nil {
			c.gw.runner.CancelComputerApprovals("")
		}
	case "ready", "expand":
		c.ops.Lock()
		defer c.ops.Unlock()
		host := c.host
		if host == nil || !c.hudOpen {
			return
		}
		// Native WebViews may drop dispatches while the page is loading.
		if msg.Action == "ready" {
			if c.emergencyNotice {
				c.displayHUD(host, computerHUDPayload{Locale: c.gw.currentComputerLocale(), EmergencyNotice: true})
			} else {
				c.renderGrants(c.gw.computer.ActiveGrants())
			}
			return
		}
		height := computerHUDHeight
		if n := len(c.gw.computer.ActiveGrants()); msg.Expanded && n > 1 {
			height = min(computerHUDMaxHeight, height+6+46*n)
		}
		_, _ = host.Update(computerHUDKey, overlay.UpdatePatch{Height: &height})
	case "inspect", "pause":
		// Resolve the row the user clicked, never the new primary after an
		// intervening update. Only the service supplies the directory.
		if msg.SessionID == "" || msg.AppID == "" || msg.ControlID == "" {
			return
		}
		for _, grant := range c.gw.computer.ActiveGrants() {
			scope := grant.Scope
			if scope.SessionID != msg.SessionID || grant.App.ID != msg.AppID || grant.ControlID != msg.ControlID {
				continue
			}
			if msg.Action == "pause" {
				if msg.Paused == nil || *msg.Paused == grant.Paused || !c.gw.computer.PauseForGrant(scope, msg.GrantTarget, *msg.Paused) {
					return
				}
				if *msg.Paused && c.gw.runner != nil {
					c.gw.runner.CancelComputerApprovals(scope.SessionID)
				}
				return
			}
			c.gw.dialogMu.RLock()
			focusFn := c.gw.onFocusDesktop
			c.gw.dialogMu.RUnlock()
			if focusFn != nil {
				focusFn(scope.Directory, scope.SessionID)
			}
			intent := DesktopIntent{Action: DesktopIntentActionOpenComputer, Directory: scope.Directory}
			if validDesktopEntityID(scope.SessionID, desktopSessionIDPrefix) {
				intent.SessionID = scope.SessionID
			}
			c.gw.QueueDesktopIntent(intent)
			return
		}
	}
}
