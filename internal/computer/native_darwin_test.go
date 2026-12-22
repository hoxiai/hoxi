//go:build darwin && cgo

package computer

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/fixture_darwin.m
var desktopFixtureSource string

// Opt in because this test creates and controls its own test app. The
// background variant uses open -g and never requests foreground activation.
// It never requests OS permissions and never targets an existing user app.
func TestNativeComputerFixture(t *testing.T) {
	background := os.Getenv("HOXI_COMPUTER_NATIVE_TEST") == "background"
	if !background && os.Getenv("HOXI_COMPUTER_NATIVE_TEST") != "1" {
		t.Skip("set HOXI_COMPUTER_NATIVE_TEST=1 to control the test fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	backend := nativeBackend{}
	permission, err := backend.Permissions(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !permission.Accessibility || !permission.ScreenRecording {
		t.Skip("system permissions not granted; never prompt from tests")
	}
	root := t.TempDir()
	bundle := filepath.Join(root, "Computer Fixture.app")
	contents := filepath.Join(bundle, "Contents")
	bin := filepath.Join(contents, "MacOS", "ComputerFixture")
	if err = os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(contents, "Info.plist"), []byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>dev.hoxi.computer.fixture</string><key>CFBundleExecutable</key><string>ComputerFixture</string><key>CFBundleName</key><string>Computer Fixture</string><key>CFBundlePackageType</key><string>APPL</string><key>NSPrincipalClass</key><string>NSApplication</string></dict></plist>`), 0600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "fixture.m")
	if err = os.WriteFile(source, []byte(desktopFixtureSource), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, "clang", "-fobjc-arc", "-framework", "Cocoa", source, "-o", bin).CombinedOutput(); err != nil {
		t.Fatalf("fixture compile: %v: %s", err, output)
	}
	statePath := filepath.Join(root, "state.json")
	// Launch the bundle through LaunchServices so NSWorkspace reports its
	// launch identity; executing Contents/MacOS directly can omit that identity.
	args := []string{"-n", "-a", bundle, "--args", statePath}
	if background {
		args = []string{"-g", "-n", "-a", bundle, "--args", statePath, "background"}
	}
	if output, err := exec.CommandContext(ctx, "/usr/bin/open", args...).CombinedOutput(); err != nil {
		t.Fatalf("fixture launch: %v: %s", err, output)
	}
	t.Cleanup(func() {
		// The fixture checks this file in its own unique test directory. No
		// process-name match or external process signal is needed for teardown.
		if err := os.WriteFile(statePath+".stop", nil, 0600); err != nil {
			t.Error(err)
			return
		}
		for i := 0; i < 20; i++ {
			if _, err := os.Stat(statePath + ".stopped"); err == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Error("owned fixture did not acknowledge teardown")
	})
	fixturePath, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	service := newService(backend)
	defer service.Stop()
	if background {
		t.Setenv("HOXI_HOME", filepath.Join(root, "test-home"))
		if err := service.SetBackgroundOnly(true); err != nil {
			t.Fatal(err)
		}
	}
	var target App
	ready := false
	var previous Window
	for i := 0; i < 160; i++ {
		apps, err := backend.Apps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, app := range apps {
			if app.BundleID != "dev.hoxi.computer.fixture" {
				continue
			}
			if path, err := filepath.EvalSymlinks(app.Path); err == nil && path == fixturePath {
				target = app
				break
			}
		}
		if target.ID != "" {
			if _, err := os.Stat(statePath); err == nil {
				// NSWorkspace registration and the app's own initialization can
				// finish before WindowServer reports the new window.
				state, err := backend.Inspect(ctx, target, "", false)
				if err == nil {
					window, found := snapshotWindow(state, "")
					if found && previous == window && len(state.Elements) > 0 {
						ready = true
						break
					}
					previous = window
					time.Sleep(250 * time.Millisecond)
				} else if !errors.Is(err, errNoVisibleTargetWindow) {
					t.Fatal(err)
				} else {
					previous = Window{}
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		_, stateErr := os.Stat(statePath)
		t.Fatalf("owned fixture app or window not ready (registered: %t, state file: %v)", target.ID != "", stateErr)
	}
	scope := Scope{SessionID: "ses_native_fixture", Directory: root}
	if _, err := service.Authorize(ctx, scope, target.ID); err != nil {
		t.Fatal(err)
	}
	observe := func() Snapshot {
		t.Helper()
		snapshot, err := service.Observe(ctx, scope, previous.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		data, err := base64.StdEncoding.DecodeString(snapshot.Image)
		if err != nil {
			t.Fatal(err)
		}
		image, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || image.Width != snapshot.Width || image.Height != snapshot.Height {
			t.Fatal("native capture is not the declared JPEG", err)
		}
		return snapshot
	}
	run := func(snapshot Snapshot, action Action) {
		t.Helper()
		action.ObservationID, action.WindowID = snapshot.ObservationID, snapshot.WindowID
		if err := service.Execute(ctx, scope, action); err != nil {
			t.Fatalf("fixture %s: %v", action.Action, err)
		}
		if background && service.Current(scope).LastDispatchTier != DispatchTierSemantic {
			t.Fatalf("expected semantic %s, got %s", action.Action, service.Current(scope).LastDispatchTier)
		}
		time.Sleep(100 * time.Millisecond)
	}
	fixtureElement := func(snapshot Snapshot, role, name string) int {
		t.Helper()
		for _, row := range snapshot.Elements {
			if row.Role == role && (name == "" || strings.Contains(row.Name, name)) {
				return row.ID
			}
		}
		t.Fatal("fixture element not found", role)
		return 0
	}
	text := "Hoxi fixture \u4e2d\u6587"
	click := func() {
		button := observe()
		run(button, Action{Action: "click", ElementID: fixtureElement(button, "AXButton", "Fixture click")})
	}
	fill := func(key string) {
		field := observe()
		run(field, Action{Action: "type", ElementID: fixtureElement(field, "AXTextField", ""), Text: text, Clear: true, Key: key})
	}
	if background {
		fill("")
		click() // The click handler records the field even without a focus change.
	} else {
		click()
		fill("Tab")
	}
	var state struct {
		Clicks    int    `json:"clicks"`
		Text      string `json:"text"`
		Activated bool   `json:"activated"`
	}
	for i := 0; i < 30; i++ {
		raw, err := os.ReadFile(statePath)
		if err == nil {
			_ = json.Unmarshal(raw, &state)
		}
		if state.Clicks == 1 && state.Text == text {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if state.Clicks != 1 || state.Text != text {
		t.Fatalf("fixture input did not complete: clicks=%d text=%q", state.Clicks, state.Text)
	}
	if background {
		if state.Activated {
			t.Fatal("fixture activated during background input")
		}
		// Exercise SoM annotation, Vision OCR, native Retina region zoom, and menu bar inspection in background.
		ocrTrue := true
		richSnap, err := service.ObserveWithOptions(ctx, scope, previous.ID, ObserveOptions{
			Image: true, Annotate: true, OCR: &ocrTrue,
		})
		if err != nil || !richSnap.Annotated || len(richSnap.Elements) == 0 {
			t.Fatalf("background annotated+OCR observe failed: annotated=%v elems=%d err=%v", richSnap.Annotated, len(richSnap.Elements), err)
		}
		zoomSnap, err := service.ObserveWithOptions(ctx, scope, previous.ID, ObserveOptions{
			Image: true, Annotate: true, Region: &Rect{X: 0, Y: 0, Width: min(240, previous.Bounds.Width), Height: min(160, previous.Bounds.Height)},
		})
		if err != nil || zoomSnap.Region == nil || zoomSnap.Width < 1 || zoomSnap.Height < 1 {
			t.Fatalf("background native region capture failed: region=%+v w=%d h=%d err=%v", zoomSnap.Region, zoomSnap.Width, zoomSnap.Height, err)
		}
		if _, rw, rh, rErr := backend.CaptureRegion(ctx, target, previous, *zoomSnap.Region, time.Time{}); rErr != nil {
			t.Logf("direct CaptureRegion error (fell back to Go crop): %v", rErr)
		} else {
			t.Logf("direct CaptureRegion succeeded: %dx%d", rw, rh)
		}
		menus, err := service.ListMenus(ctx, scope)
		if err != nil || len(menus) == 0 {
			t.Fatalf("background menu list failed: menus=%+v err=%v", menus, err)
		}
		t.Logf("owned fixture: AXValue Unicode, AXPress, SoM(%v), OCR(%v), zoom(%dx%d), and MenuBar(%d top menus) verified without activating the app",
			richSnap.Annotated, richSnap.OCRApplied, zoomSnap.Width, zoomSnap.Height, len(menus))
	} else {
		t.Log("owned fixture: single-window JPEG, accessibility tree, click and targeted clear+Unicode+Tab verified")
	}
}
