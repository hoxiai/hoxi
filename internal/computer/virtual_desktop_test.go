package computer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestVirtualDesktopRunArgsSecurityHardening(t *testing.T) {
	scope := Scope{SessionID: "ses_vd", Directory: "/tmp/worktree"}
	opts, err := normalizeVirtualDesktopOptions(VirtualDesktopOptions{
		MountWorkspace:    true,
		WorkspaceReadOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	args := buildVirtualDesktopRunArgs("hoxi-vd-test", scope, opts)
	for _, must := range []string{
		"--rm",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit=256",
		"--memory=2g",
		"--network=none",
		"--mount",
		"type=bind,source=/tmp/worktree,target=/workspace,readonly=true",
	} {
		if !slices.Contains(args, must) {
			t.Fatalf("missing hardened container flag %q in %v", must, args)
		}
	}
	// Windows drive-letter paths remain unambiguous with --mount.
	winArgs := buildVirtualDesktopRunArgs("hoxi-vd-win", Scope{SessionID: "ses_vd", Directory: `C:\Users\dev\repo`}, opts)
	if !slices.Contains(winArgs, `type=bind,source=C:\Users\dev\repo,target=/workspace,readonly=true`) {
		t.Fatalf("unexpected Windows mount args: %v", winArgs)
	}
	// Bounded driver buffer caps output and flags overflow without exhausting memory.
	lb := &limitedBuffer{max: 8}
	_, _ = lb.Write([]byte("1234567890"))
	if !lb.overflow || lb.buf.String() != "12345678" {
		t.Fatalf("expected limitedBuffer overflow cap at 8 bytes, got overflow=%v data=%q", lb.overflow, lb.buf.String())
	}
	for _, forbidden := range []string{"-p", "--publish", "--privileged", "--net=host", "--network=host"} {
		if slices.Contains(args, forbidden) {
			t.Fatalf("forbidden container flag %q found in %v", forbidden, args)
		}
	}
	if _, err := normalizeVirtualDesktopOptions(VirtualDesktopOptions{Image: "--evil"}); err == nil {
		t.Fatal("expected flag-prefixed image to be rejected")
	}
	if _, err := normalizeVirtualDesktopOptions(VirtualDesktopOptions{Width: 400, Height: 300}); err == nil {
		t.Fatal("expected undersized resolution to be rejected")
	}
}

func TestVirtualDesktopGrantIsolationAndCleanupLifecycle(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	hostBase := &fakeDesktop{app: App{ID: "host-app", PID: 1001, Name: "HostApp", BundleID: "test.host", Started: "one", Path: "/host"}}
	vdBase := &fakeDesktop{app: App{ID: "vdesktop:test", PID: 1, Name: "Virtual Desktop", BundleID: "dev.hoxi.virtual-desktop", Started: "1", Path: "podman://test"}}
	hostDesktop := &tieredDesktop{fakeDesktop: hostBase}
	vdDesktop := &tieredDesktop{fakeDesktop: vdBase}
	s := newService(hostDesktop)
	// Even with global BackgroundOnly enabled, isolated virtual desktop actions
	// (including drag/move/click) run without touching the host foreground.
	if err := s.SetBackgroundOnly(true); err != nil {
		t.Fatal(err)
	}
	scope := Scope{SessionID: "ses_vd_iso", Directory: t.TempDir()}
	var cleaned atomic.Int32
	s.mu.Lock()
	s.generation++
	s.grants[scope] = &sessionGrant{
		Grant: Grant{
			App:            vdBase.app,
			Scope:          scope,
			Active:         true,
			VirtualDesktop: true,
			AutoApprove:    true,
			ExecutionMode:  ExecutionModeBackground,
		},
		generation:   s.generation,
		observations: make(map[string]observation),
		stateCh:      make(chan struct{}),
		backend:      vdDesktop,
		cleanup:      func() { cleaned.Add(1) },
	}
	s.mu.Unlock()

	snap, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatalf("observe virtual desktop failed: %v", err)
	}
	// Drag is refused on host background-only, but permitted in an isolated virtual desktop!
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action: "drag", ObservationID: snap.ObservationID, WindowID: "one",
		X: 20, Y: 20, EndX: 100, EndY: 100,
	}, false, true)
	if err != nil {
		t.Fatalf("isolated virtual desktop drag should succeed even under backgroundOnly: %v", err)
	}
	if receipt.DispatchTier != DispatchTierBackground {
		t.Fatalf("expected background dispatch tier, got %q", receipt.DispatchTier)
	}
	if hostDesktop.inputs != 0 || len(hostDesktop.bgOps) != 0 {
		t.Fatalf("virtual desktop leaked input onto host backend: inputs=%d bg=%d", hostDesktop.inputs, len(hostDesktop.bgOps))
	}
	if len(vdDesktop.bgOps) != 1 {
		t.Fatalf("expected 1 background input on virtual desktop backend, got %d", len(vdDesktop.bgOps))
	}
	if err := s.SetExecutionMode(scope, ExecutionModeForeground); err == nil {
		t.Fatal("expected switching isolated virtual desktop to foreground to be rejected")
	}

	// Image paste is not supported inside isolated virtual desktop containers and must fail honestly.
	imgPath := filepath.Join(scope.Directory, "clip.png")
	writeRealPNG(t, imgPath, 8, 8)
	snap2, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatalf("second observe failed: %v", err)
	}
	err = s.Execute(context.Background(), scope, Action{
		Action: "type", ObservationID: snap2.ObservationID, WindowID: "one",
		X: 20, Y: 20, PointProvided: true, ImagePath: "clip.png",
	})
	if err == nil || err.Error() != "clipboard_image_paste_unsupported_on_platform" {
		t.Fatalf("expected clipboard_image_paste_unsupported_on_platform on virtual desktop Execute, got %v", err)
	}
	vbe := &virtualDesktopBackend{}
	if err := vbe.Input(context.Background(), vdBase.app, Window{ID: "one"}, Action{Action: "type", ImagePath: imgPath}); err == nil || err.Error() != "clipboard_image_paste_unsupported_on_platform" {
		t.Fatalf("expected clipboard_image_paste_unsupported_on_platform on virtualDesktopBackend.Input, got %v", err)
	}
	if err := vbe.SemanticInput(context.Background(), vdBase.app, Window{ID: "one"}, Element{ID: 1}, Action{Action: "type", ImagePath: imgPath}); err == nil || err.Error() != "clipboard_image_paste_unsupported_on_platform" {
		t.Fatalf("expected clipboard_image_paste_unsupported_on_platform on virtualDesktopBackend.SemanticInput, got %v", err)
	}

	s.Revoke(scope)
	if cleaned.Load() != 1 {
		t.Fatalf("expected container cleanup to run once on Revoke, got %d", cleaned.Load())
	}
}

func TestEmergencyStopCleansUpVirtualDesktopGrants(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	s := newService(&fakeDesktop{app: App{ID: "host", PID: 1, Name: "Host", BundleID: "test.host", Started: "1"}})
	scope := Scope{SessionID: "ses_vd_estop", Directory: t.TempDir()}
	done := make(chan struct{}, 1)
	s.mu.Lock()
	s.generation++
	s.grants[scope] = &sessionGrant{
		Grant: Grant{
			App:            App{ID: "vdesktop:estop", PID: 1, Name: "VD"},
			Scope:          scope,
			Active:         true,
			VirtualDesktop: true,
		},
		generation:   s.generation,
		observations: make(map[string]observation),
		stateCh:      make(chan struct{}),
		cleanup: func() {
			done <- struct{}{}
		},
	}
	s.mu.Unlock()

	s.TriggerEmergencyStop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected TriggerEmergencyStop to invoke virtual desktop cleanup callback")
	}
}

const vdLiveGTKFixture = `import json, os, sys
import gi
gi.require_version("Gtk", "3.0")
from gi.repository import Gtk

state_path = sys.argv[1]
state = {"clicks": 0, "text": ""}

def save():
    with open(state_path + ".tmp", "w", encoding="utf-8") as f:
        json.dump(state, f)
    os.replace(state_path + ".tmp", state_path)

win = Gtk.Window(title="Hoxi Virtual Desktop Fixture")
win.set_default_size(560, 340)
win.move(60, 60)
box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12)
box.set_margin_top(20); box.set_margin_bottom(20); box.set_margin_start(20); box.set_margin_end(20)
box.pack_start(Gtk.Label(label="Hoxi Virtual OCR 2026"), False, False, 0)
entry = Gtk.Entry()
entry.get_accessible().set_name("VD Text Field")
entry.connect("changed", lambda w: (state.__setitem__("text", w.get_text()), save()))
box.pack_start(entry, False, False, 0)
btn = Gtk.Button(label="VD Action Button")
def on_click(_w):
    state["clicks"] += 1
    entry.set_text("vd-clicked")
    save()
btn.connect("clicked", on_click)
box.pack_start(btn, False, False, 0)
pwd = Gtk.Entry()
pwd.set_visibility(False)
pwd.set_text("vd-super-secret")
pwd.get_accessible().set_name("VD Secret")
box.pack_start(pwd, False, False, 0)
win.add(box)
win.show_all()
save()
Gtk.main()
`

// Live end-to-end Virtual Desktop container test (opt-in via HOXI_VIRTUAL_DESKTOP_LIVE_TEST=1).
func TestVirtualDesktopLiveContainer(t *testing.T) {
	if os.Getenv("HOXI_VIRTUAL_DESKTOP_LIVE_TEST") != "1" {
		t.Skip("set HOXI_VIRTUAL_DESKTOP_LIVE_TEST=1 to exercise live container virtual desktop")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "fixture.py")
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(scriptPath, []byte(vdLiveGTKFixture), 0o644); err != nil {
		t.Fatal(err)
	}

	s := New()
	defer s.Stop()
	scope := Scope{SessionID: "ses_vd_live", Directory: dir}
	status := s.VirtualDesktopStatus(ctx, scope, "")
	if !status.Available {
		t.Skip("no podman/docker runtime available")
	}
	if !status.ImageReady || os.Getenv("HOXI_VIRTUAL_DESKTOP_REBUILD") == "1" {
		if _, err := s.BuildVirtualDesktopImage(ctx, "", ""); err != nil {
			t.Fatalf("build virtual desktop image: %v", err)
		}
	}

	grant, info, err := s.StartVirtualDesktop(ctx, scope, VirtualDesktopOptions{
		Width:          1280,
		Height:         800,
		MountWorkspace: true,
		AutoApprove:    true,
	})
	if err != nil {
		t.Fatalf("StartVirtualDesktop failed: %v", err)
	}
	if !grant.VirtualDesktop || !info.Active || !info.NetworkDisabled || info.ContainerID == "" {
		t.Fatalf("unexpected virtual desktop start result: grant=%+v info=%+v", grant, info)
	}

	if _, err := s.LaunchVirtualDesktopApp(ctx, scope, []string{"python3", "/workspace/fixture.py", "/workspace/state.json"}); err != nil {
		t.Fatalf("LaunchVirtualDesktopApp failed: %v", err)
	}

	var snap Snapshot
	var btnID, entryID int
	var secureEl *Element
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		ocrTrue := true
		cand, oErr := s.ObserveWithOptions(ctx, scope, "root", ObserveOptions{Image: true, Annotate: true, OCR: &ocrTrue})
		if oErr == nil {
			btnID, entryID, secureEl = 0, 0, nil
			for i := range cand.Elements {
				el := cand.Elements[i]
				if el.Secure {
					if el.Name != "" || el.Value != "" {
						t.Fatalf("virtual desktop leaked password text/value: %+v", el)
					}
					cp := el
					secureEl = &cp
				}
				if strings.Contains(el.Name, "VD Action Button") {
					btnID = el.ID
				}
				if strings.Contains(el.Name, "VD Text Field") {
					entryID = el.ID
				}
			}
			if btnID > 0 && entryID > 0 && secureEl != nil {
				snap = cand
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	if btnID == 0 || entryID == 0 || secureEl == nil {
		t.Fatalf("fixture UI elements never appeared inside virtual desktop: %+v", snap.Elements)
	}
	if !snap.Annotated {
		t.Fatalf("expected Set-of-Mark annotation on Linux virtual desktop snapshot")
	}

	// Native high-res region capture inside container
	zoomSnap, err := s.ObserveWithOptions(ctx, scope, "root", ObserveOptions{
		Image:  true,
		Region: &Rect{X: 40, Y: 40, Width: 400, Height: 260},
	})
	if err != nil || zoomSnap.Width < 1 || zoomSnap.Height < 1 {
		t.Fatalf("virtual desktop region capture failed: %v", err)
	}

	// 1. Batch fail-fast: clicking btn mutates entry to "vd-clicked", so step 2
	// must fail fast with element_changed_requires_observation and return a fresh snapshot.
	fresh, err := s.Observe(ctx, scope, "root", false)
	if err != nil {
		t.Fatal(err)
	}
	findIDs := func(elements []Element) (int, int) {
		var b, e int
		for _, el := range elements {
			if strings.Contains(el.Name, "VD Action Button") {
				b = el.ID
			}
			if strings.Contains(el.Name, "VD Text Field") {
				e = el.ID
			}
		}
		return b, e
	}
	btnID, entryID = findIDs(fresh.Elements)
	divReceipt, err := s.ExecuteBatch(ctx, scope, fresh.ObservationID, "root", []Action{
		{Action: "click", ElementID: btnID},
		{Action: "type", ElementID: entryID, Text: "must-abort-on-drift", Clear: true},
	}, ObserveOptions{}, true)
	if err != nil || divReceipt.FailedStep != 2 || !strings.Contains(divReceipt.FailedError, "element_changed_requires_observation") || divReceipt.Snapshot == nil {
		t.Fatalf("expected batch fail-fast receipt on mutated text field, got err=%v receipt=%+v", err, divReceipt)
	}

	// 2. Semantic AT-SPI2 Unicode write using the fresh post-failure snapshot, then
	// verify a 2-step batch [type, click] completes both steps via semantic AT-SPI2.
	const wantText = "Virtual Desktop 中文"
	btnID, entryID = findIDs(divReceipt.Snapshot.Elements)
	typeReceipt, err := s.ExecuteAndObserve(ctx, scope, Action{
		Action: "type", ObservationID: divReceipt.Snapshot.ObservationID, WindowID: "root",
		ElementID: entryID, Text: wantText, Clear: true,
	}, false, true)
	if err != nil || typeReceipt.DispatchTier != DispatchTierSemantic || typeReceipt.Snapshot == nil {
		t.Fatalf("expected semantic Unicode type on virtual desktop, got err=%v receipt=%+v", err, typeReceipt)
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
		t.Fatalf("virtual desktop fixture state mismatch: clicks=%d text=%q", st.Clicks, st.Text)
	}

	btnID, entryID = findIDs(typeReceipt.Snapshot.Elements)
	batchReceipt, err := s.ExecuteBatch(ctx, scope, typeReceipt.Snapshot.ObservationID, "root", []Action{
		{Action: "type", ElementID: entryID, Text: "Batch Step 1", Clear: true},
		{Action: "click", ElementID: btnID},
	}, ObserveOptions{}, true)
	if err != nil || batchReceipt.CompletedSteps != 2 {
		t.Fatalf("virtual desktop 2-step batch failed: err=%v receipt=%+v", err, batchReceipt)
	}
	if len(batchReceipt.StepTiers) != 2 || batchReceipt.StepTiers[0] != DispatchTierSemantic || batchReceipt.StepTiers[1] != DispatchTierSemantic {
		t.Fatalf("expected both virtual desktop batch steps to run via semantic AT-SPI2, got %v", batchReceipt.StepTiers)
	}

	// Password field click + type must be refused inside the container too!
	obsPwd, err := s.Observe(ctx, scope, "root", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(ctx, scope, Action{
		Action: "click", ObservationID: obsPwd.ObservationID, WindowID: "root",
		X: secureEl.Bounds.X + secureEl.Bounds.Width/2, Y: secureEl.Bounds.Y + secureEl.Bounds.Height/2, PointProvided: true,
	}); err != nil {
		t.Fatalf("click password field in virtual desktop: %v", err)
	}
	obsPwd2, err := s.Observe(ctx, scope, "root", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(ctx, scope, Action{
		Action: "type", ObservationID: obsPwd2.ObservationID, WindowID: "root", Text: "must-reject",
	}); err == nil || !strings.Contains(err.Error(), "secure_field_requires_manual_input") {
		t.Fatalf("expected virtual desktop password field to refuse type, got %v", err)
	}

	// Stop destroys the disposable container cleanly.
	s.Stop()
	after := s.VirtualDesktopStatus(ctx, scope, "")
	if after.Active {
		t.Fatal("expected virtual desktop to be inactive after Stop()")
	}
	t.Logf("Virtual Desktop live container verified: SoM(%v), OCR(%v), region(%dx%d), batch(%v), password refusal, and clean container teardown",
		snap.Annotated, snap.OCRApplied, zoomSnap.Width, zoomSnap.Height, batchReceipt.StepTiers)
}
