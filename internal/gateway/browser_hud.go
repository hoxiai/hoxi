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

const browserHUDKey = "browser.control"

type browserHUDHost interface {
	Open(overlay.OpenSpec) (overlay.State, error)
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

// A single native surface serves all windows. Only its isolated WebView can
// send commands. Do not forward commands from web content or accept session
// IDs, executable paths, or URLs as control identifiers.
func (h *browserHUD) run(g *Gateway, host browserHUDHost) {
	defer close(h.done)
	ready := make(chan struct{}, 1)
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
		case "take", "resume", "stop":
			go g.browser.ControlFromDesktop(msg.ID, msg.Command)
		}
	})
	defer unregister()
	opened := false
	defer func() {
		if opened {
			_ = host.Close(browserHUDKey)
		}
	}()
	var last []browserHUDRow
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-g.browser.ControlChanges():
		case <-timer.C:
		case <-ready:
			last = nil // WebView may have loaded after the first dispatch.
		}
		var rows []browserHUDRow
		for _, a := range g.browser.ControlActivities() {
			rows = append(rows, g.browserRow(a))
		}
		if len(rows) == 0 {
			if opened {
				_ = host.Close(browserHUDKey)
				opened, last = false, nil
			}
			continue
		}
		timer.Reset(500 * time.Millisecond)
		if !opened {
			_, err := host.Open(overlay.OpenSpec{
				Key: browserHUDKey, Title: "Hoxi Browser", HTML: browserHUDHTML,
				Width: 520, Height: 52, MinWidth: 420, MaxWidth: 560, MaxHeight: 52,
				Placement: overlay.PlacementTopCenter, AlwaysOnTop: true, ExcludeFromCapture: true,
				Opacity: 1, RememberBounds: true,
			})
			if err != nil {
				continue
			}
			opened, last = true, nil
		}
		if !slices.Equal(last, rows) {
			if err := host.Dispatch(browserHUDKey, rows); err != nil {
				_ = host.Close(browserHUDKey)
				opened = false
			} else {
				last = rows
			}
		}
	}
}
