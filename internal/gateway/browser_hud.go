package gateway

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/overlay"
)

const (
	browserHUDKey            = "browser.control"
	browserHUDExpandedWidth  = 540
	browserHUDCollapsedWidth = 168
	browserHUDMaxWidth       = 560
	browserHUDHeight         = 52
	browserHUDEdgeSnapPx     = 96
)

type browserHUDHost interface {
	Open(overlay.OpenSpec) (overlay.State, error)
	Update(string, overlay.UpdatePatch) (overlay.State, error)
	Get(string) (overlay.State, bool)
	PrimaryWorkArea() overlay.Rect
	Dispatch(string, any) error
	Close(string) error
	RegisterMessageHandler(string, overlay.MessageHandler) func()
}

type browserHUD struct {
	stop chan struct{}
	done chan struct{}
}

type browserHUDRow struct {
	Handle  string `json:"id"`
	Session string `json:"session"`
	Target  string `json:"target"`
	Status  string `json:"status"`
}

type browserHUDPayload struct {
	Rows      []browserHUDRow `json:"rows"`
	Collapsed bool            `json:"collapsed"`
}

func browserHUDWidth(collapsed bool) int {
	if collapsed {
		return browserHUDCollapsedWidth
	}
	return browserHUDExpandedWidth
}

// browserHUDResizedX keeps the HUD anchored to the nearest screen edge when
// docked near the left or right edge, centered otherwise, and clamped within
// the primary work area when currently on it. Overlays moved to another monitor
// stay centered on their current position instead of jumping back.
func browserHUDResizedX(cur overlay.Rect, targetWidth int, workArea overlay.Rect) int {
	if cur.Width <= 0 {
		return cur.X
	}
	centered := cur.X + (cur.Width-targetWidth)/2
	if workArea.Width <= 0 || workArea.Height <= 0 {
		return centered
	}
	onPrimary := cur.X+cur.Width > workArea.X && cur.X < workArea.X+workArea.Width &&
		(cur.Height <= 0 || (cur.Y+cur.Height > workArea.Y && cur.Y < workArea.Y+workArea.Height))
	if !onPrimary {
		return centered
	}
	leftGap := cur.X - workArea.X
	rightGap := (workArea.X + workArea.Width) - (cur.X + cur.Width)
	nextX := centered
	switch {
	case leftGap <= browserHUDEdgeSnapPx && leftGap <= rightGap:
		nextX = cur.X
	case rightGap <= browserHUDEdgeSnapPx && rightGap < leftGap:
		nextX = cur.X + cur.Width - targetWidth
	}
	minX := workArea.X
	maxX := workArea.X + workArea.Width - targetWidth
	if maxX < minX {
		return minX
	}
	if nextX < minX {
		return minX
	}
	if nextX > maxX {
		return maxX
	}
	return nextX
}

func syncBrowserHUDBounds(host browserHUDHost, fallback overlay.Rect, collapsed bool) (overlay.Rect, error) {
	bounds := fallback
	if st, ok := host.Get(browserHUDKey); ok && st.Bounds.Width > 0 {
		bounds = st.Bounds
	}
	targetW := browserHUDWidth(collapsed)
	if bounds.Width == targetW && bounds.Height == browserHUDHeight {
		return bounds, nil
	}
	width := targetW
	height := browserHUDHeight
	patch := overlay.UpdatePatch{Width: &width, Height: &height}
	if bounds.Width > 0 {
		nextX := browserHUDResizedX(bounds, targetW, host.PrimaryWorkArea())
		if nextX != bounds.X {
			patch.X = &nextX
		}
	}
	st, err := host.Update(browserHUDKey, patch)
	if err != nil {
		return bounds, err
	}
	if st.Bounds.Width > 0 {
		return st.Bounds, nil
	}
	bounds.Width = targetW
	bounds.Height = browserHUDHeight
	if patch.X != nil {
		bounds.X = *patch.X
	}
	return bounds, nil
}

func (g *Gateway) setBrowserOverlayHost(host *overlay.Manager) {
	if g.browser == nil {
		return
	}
	g.overlayMu.Lock()
	defer g.overlayMu.Unlock()
	if prev := g.browserHUD; prev != nil {
		close(prev.stop)
		<-prev.done
		g.browserHUD = nil
	}
	if host != nil && host.Capabilities().Supported {
		h := &browserHUD{stop: make(chan struct{}), done: make(chan struct{})}
		g.browserHUD = h
		go h.run(g, host)
	}
}

func browserLabel(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if b.Len() >= 160 {
			break
		}
		if !unicode.IsControl(r) && !unicode.Is(unicode.Bidi_Control, r) {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func (g *Gateway) browserRow(a browser.Activity) browserHUDRow {
	row := browserHUDRow{Handle: a.Handle, Session: a.SessionID, Status: "idle"}
	if g.runner != nil && g.runner.Store() != nil {
		if meta, ok := g.runner.Store().Meta(a.SessionID); ok && sameCanonPath(firstNonEmptyGateway(meta.WorktreePath, meta.ProjectDir), a.Directory) {
			if title := browserLabel(meta.Title); title != "" {
				row.Session = title
			}
		}
	}
	switch {
	case a.Pending:
		row.Status = "pending"
	case a.Manual:
		row.Status = "manual"
	case a.Waiting:
		row.Status = "waiting"
	case a.Running:
		row.Status = "active"
	case time.Since(a.Updated) < 1200*time.Millisecond:
		row.Status = "recent"
	}
	row.Target = map[string]string{"chrome": "Chrome", "edge": "Edge", "chromium": "Chromium", "link": "Chrome Link", "custom": "CDP"}[a.Engine]
	if host := browserLabel(a.Host); host != "" {
		row.Target += " · " + host
	}
	if tab := browserLabel(a.TabID); tab != "" {
		row.Target += " #" + tab[:min(6, len(tab))]
	}
	return row
}

type browserHUDSource interface {
	ControlChanges() <-chan struct{}
	ControlActivities() []browser.Activity
	ControlFromDesktop(handle, command string) bool
}

// A single native surface serves all windows. Only its isolated WebView can
// send commands. Do not forward commands from web content or accept session
// IDs, executable paths, or URLs as control identifiers.
func (h *browserHUD) run(g *Gateway, host browserHUDHost) {
	h.runLoop(g, g.browser, host)
}

func (h *browserHUD) runLoop(g *Gateway, src browserHUDSource, host browserHUDHost) {
	defer close(h.done)
	ready := make(chan struct{}, 1)
	collapseCh := make(chan bool, 1)
	unregister := host.RegisterMessageHandler(browserHUDKey, func(key, raw string) {
		var msg struct{ ID, Command string }
		if key != browserHUDKey || len(raw) > 256 || json.Unmarshal([]byte(raw), &msg) != nil {
			return
		}
		select {
		case <-h.stop:
			return
		default:
		}
		switch msg.Command {
		case "ready":
			select {
			case ready <- struct{}{}:
			default:
			}
		case "collapse", "expand":
			want := msg.Command == "collapse"
			select {
			case collapseCh <- want:
			default:
				select {
				case <-collapseCh:
				default:
				}
				select {
				case collapseCh <- want:
				default:
				}
			}
		case "take", "resume", "stop":
			go src.ControlFromDesktop(msg.ID, msg.Command)
		}
	})
	defer unregister()
	opened := false
	defer func() {
		if opened {
			_ = host.Close(browserHUDKey)
		}
	}()
	var (
		lastRows      []browserHUDRow
		lastCollapsed bool
		hasDispatched bool
		collapsed     bool
		windowWidth   int
		windowBounds  overlay.Rect
		seenWaiting   map[string]struct{}
	)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-src.ControlChanges():
		case <-timer.C:
		case <-ready:
			hasDispatched = false // WebView may have loaded after the first dispatch.
		case want := <-collapseCh:
			collapsed = want
		}
		var rows []browserHUDRow
		for _, a := range src.ControlActivities() {
			rows = append(rows, g.browserRow(a))
		}
		if len(rows) == 0 {
			if opened {
				_ = host.Close(browserHUDKey)
				opened, hasDispatched, lastRows, windowWidth = false, false, nil, 0
				windowBounds = overlay.Rect{}
			}
			seenWaiting = nil
			continue
		}
		currentWaiting := make(map[string]struct{})
		newWaiting := false
		for _, r := range rows {
			if r.Status == "waiting" {
				currentWaiting[r.Handle] = struct{}{}
				if _, ok := seenWaiting[r.Handle]; !ok {
					newWaiting = true
				}
			}
		}
		seenWaiting = currentWaiting
		if newWaiting && collapsed {
			collapsed = false
		}
		timer.Reset(500 * time.Millisecond)
		targetW := browserHUDWidth(collapsed)
		if !opened {
			st, err := host.Open(overlay.OpenSpec{
				Key: browserHUDKey, Title: "Hoxi Browser", HTML: browserHUDHTML,
				Width: targetW, Height: browserHUDHeight,
				MinWidth: browserHUDCollapsedWidth, MinHeight: browserHUDHeight,
				MaxWidth: browserHUDMaxWidth, MaxHeight: browserHUDHeight,
				Placement: overlay.PlacementTopCenter, AlwaysOnTop: true, ExcludeFromCapture: true,
				Opacity: 1, RememberBounds: true,
			})
			if err != nil {
				continue
			}
			opened, hasDispatched, lastRows = true, false, nil
			windowBounds = st.Bounds
			if st.Bounds.Width > 0 {
				windowWidth = st.Bounds.Width
			} else {
				windowWidth = targetW
			}
		}
		if windowWidth != targetW || (windowBounds.Height > 0 && windowBounds.Height != browserHUDHeight) {
			nextBounds, err := syncBrowserHUDBounds(host, windowBounds, collapsed)
			if err != nil {
				_ = host.Close(browserHUDKey)
				opened, hasDispatched, windowWidth = false, false, 0
				continue
			}
			windowBounds = nextBounds
			windowWidth = targetW
		}
		if !hasDispatched || lastCollapsed != collapsed || !slices.Equal(lastRows, rows) {
			payload := browserHUDPayload{Rows: rows, Collapsed: collapsed}
			if err := host.Dispatch(browserHUDKey, payload); err != nil {
				_ = host.Close(browserHUDKey)
				opened, hasDispatched, windowWidth = false, false, 0
			} else {
				lastRows = rows
				lastCollapsed = collapsed
				hasDispatched = true
			}
		}
	}
}
