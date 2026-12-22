//go:build linux

package computer

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

const linuxFixtureGTKScript = `import json, os, sys
import gi
gi.require_version("Gtk", "3.0")
from gi.repository import Gtk, GLib

state_path = sys.argv[1]
state = {"clicks": 0, "text": "", "secret": ""}

def save():
    with open(state_path + ".tmp", "w", encoding="utf-8") as f:
        json.dump(state, f)
    os.replace(state_path + ".tmp", state_path)

win = Gtk.Window(title="Hoxi Linux inspection test")
win.set_default_size(520, 320)
win.move(40, 40)

box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12)
box.set_margin_top(20)
box.set_margin_bottom(20)
box.set_margin_start(20)
box.set_margin_end(20)

label = Gtk.Label(label="Hoxi OCR Beacon 2026")
box.pack_start(label, False, False, 0)

entry = Gtk.Entry()
entry.get_accessible().set_name("Hoxi Linux input")
def on_changed(w):
    state["text"] = w.get_text()
    save()
entry.connect("changed", on_changed)
box.pack_start(entry, False, False, 0)

btn = Gtk.Button(label="Hoxi Linux button")
def on_click(_w):
    state["clicks"] += 1
    entry.set_text("clicked")
    save()
btn.connect("clicked", on_click)
box.pack_start(btn, False, False, 0)

pwd = Gtk.Entry()
pwd.set_visibility(False)
pwd.set_text("top-secret-password")
pwd.get_accessible().set_name("Secret Password")
def on_pwd_changed(w):
    state["secret"] = w.get_text()
    save()
pwd.connect("changed", on_pwd_changed)
box.pack_start(pwd, False, False, 0)

win.add(box)
win.connect("destroy", Gtk.main_quit)
win.show_all()
save()
Gtk.main()
`

// Live Linux desktop regression test (X11/Xvfb + AT-SPI2 + GTK3 + import + xdotool + tesseract).
// Launches only its own disposable GTK3 window; opt-in via HOXI_LINUX_INTERACTIVE_TEST=1.
func TestLinuxInteractiveWindowInspection(t *testing.T) {
	if os.Getenv("HOXI_LINUX_INTERACTIVE_TEST") != "1" {
		t.Skip("set HOXI_LINUX_INTERACTIVE_TEST=1 on a graphical Linux/Xvfb session with AT-SPI2")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for GTK3 test fixture")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "fixture.py")
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(scriptPath, []byte(linuxFixtureGTKScript), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := subproc.CommandContext(ctx, "python3", scriptPath, statePath)
	cmd.Env = append(os.Environ(), "GTK_MODULES=gail:atk-bridge", "NO_AT_BRIDGE=0")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start GTK fixture: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	backend := nativeBackend{}
	perms, err := backend.Permissions(ctx, "")
	if err != nil || !perms.Supported || !perms.Accessibility || !perms.ScreenRecording || !perms.SemanticSupported {
		t.Fatalf("Linux permissions not ready: %+v err=%v", perms, err)
	}

	var target App
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		apps, err := backend.Apps(ctx)
		if err == nil {
			for _, app := range apps {
				if app.PID == cmd.Process.Pid {
					target = app
					break
				}
			}
		}
		if target.PID != 0 {
			if snap, err := backend.Inspect(ctx, target, "", false); err == nil && len(snap.Elements) > 0 {
				break
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	if target.PID == 0 {
		t.Fatal("GTK3 fixture did not register with AT-SPI2")
	}

	service := newService(backend)
	defer service.Stop()
	scope := Scope{SessionID: "ses_linux_fixture", Directory: dir}
	if _, err := service.Authorize(ctx, scope, target.ID); err != nil {
		t.Fatalf("authorize Linux fixture: %v", err)
	}

	ocrTrue := true
	snap, err := service.ObserveWithOptions(ctx, scope, "", ObserveOptions{Image: true, Annotate: true, OCR: &ocrTrue})
	if err != nil {
		t.Fatalf("observe Linux fixture: %v", err)
	}
	if snap.Image == "" || snap.Width < 1 || snap.Height < 1 || !snap.Annotated {
		t.Fatalf("incomplete Linux snapshot: w=%d h=%d annotated=%v", snap.Width, snap.Height, snap.Annotated)
	}
	win, ok := snapshotWindow(snap, snap.WindowID)
	if !ok {
		t.Fatalf("window not found in snapshot: %+v", snap.Windows)
	}

	var btnID, entryID int
	var secureEl *Element
	for i := range snap.Elements {
		el := snap.Elements[i]
		if el.Secure {
			if el.Name != "" || el.Value != "" {
				t.Fatalf("password field leaked text/value: %+v", el)
			}
			cp := el
			secureEl = &cp
		}
		if strings.Contains(el.Name, "Hoxi Linux button") {
			btnID = el.ID
		}
		if strings.Contains(el.Name, "Hoxi Linux input") {
			entryID = el.ID
		}
	}
	if btnID == 0 || entryID == 0 || secureEl == nil {
		t.Fatalf("expected button(%d), entry(%d), and redacted password(%v) in elements: %+v", btnID, entryID, secureEl != nil, snap.Elements)
	}

	// Native high-res region capture
	zoomSnap, err := service.ObserveWithOptions(ctx, scope, win.ID, ObserveOptions{
		Image:  true,
		Region: &Rect{X: 0, Y: 0, Width: 260, Height: 160},
	})
	if err != nil || zoomSnap.Region == nil || zoomSnap.Width < 1 || zoomSnap.Height < 1 {
		t.Fatalf("Linux region capture failed: region=%+v w=%d h=%d err=%v", zoomSnap.Region, zoomSnap.Width, zoomSnap.Height, err)
	}

	// Semantic AT-SPI2 background button click
	snap2, err := service.Observe(ctx, scope, win.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	btnID = 0
	for _, el := range snap2.Elements {
		if strings.Contains(el.Name, "Hoxi Linux button") {
			btnID = el.ID
			break
		}
	}
	receipt, err := service.ExecuteAndObserve(ctx, scope, Action{
		Action: "click", ObservationID: snap2.ObservationID, WindowID: win.ID, ElementID: btnID,
	}, false, false)
	if err != nil {
		t.Fatalf("semantic click failed: %v", err)
	}
	if receipt.DispatchTier != DispatchTierSemantic {
		t.Fatalf("expected semantic dispatch tier on Linux GTK button, got %q", receipt.DispatchTier)
	}

	// Semantic AT-SPI2 EditableText Unicode input
	snap3 := receipt.Snapshot
	if snap3 == nil {
		t.Fatal("expected post-click snapshot")
	}
	entryID = 0
	for _, el := range snap3.Elements {
		if strings.Contains(el.Name, "Hoxi Linux input") {
			entryID = el.ID
			break
		}
	}
	const wantText = "Hoxi Linux 中文"
	receipt2, err := service.ExecuteAndObserve(ctx, scope, Action{
		Action: "type", ObservationID: snap3.ObservationID, WindowID: win.ID, ElementID: entryID, Text: wantText, Clear: true,
	}, false, false)
	if err != nil {
		t.Fatalf("semantic Unicode type failed: %v", err)
	}
	if receipt2.DispatchTier != DispatchTierSemantic {
		t.Fatalf("expected semantic type tier on Linux GTK entry, got %q", receipt2.DispatchTier)
	}

	var st struct {
		Clicks int    `json:"clicks"`
		Text   string `json:"text"`
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, rErr := os.ReadFile(statePath); rErr == nil && json.Unmarshal(raw, &st) == nil && st.Clicks >= 1 && st.Text == wantText {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st.Clicks < 1 || st.Text != wantText {
		t.Fatalf("Linux GTK fixture state mismatch: clicks=%d text=%q", st.Clicks, st.Text)
	}

	// Focus the password field via raw click and verify keyboard type is REFUSED!
	pb := relativeBounds(secureEl.Bounds, win.Bounds)
	if err := backend.Input(ctx, target, win, Action{Action: "click", X: pb.X + pb.Width/2, Y: pb.Y + pb.Height/2}); err != nil {
		t.Fatalf("click password field to focus: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := backend.Input(ctx, target, win, Action{Action: "type", Text: "should-be-blocked"}); err == nil || err.Error() != "secure_field_requires_manual_input" {
		t.Fatalf("expected focused Linux password field to reject type, got %v", err)
	}

	t.Logf("Linux live fixture verified: AT-SPI2 tree, SoM(%v), OCR(%v), region(%dx%d), semantic click+Unicode type, and password-field refusal",
		snap.Annotated, snap.OCRApplied, zoomSnap.Width, zoomSnap.Height)
}
