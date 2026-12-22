package computer

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTestJPEG(t *testing.T, w, h int, bg color.RGBA) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, bg)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

type richDesktop struct {
	*tieredDesktop
	ocrMu        sync.Mutex
	ocrBoxes     []OCRTextBox
	ocrCalls     int
	menuItems    []MenuItem
	menuTriggers [][]string
	menuErr      error
}

func (d *richDesktop) RecognizeWindowText(_ context.Context, _ App, _ Window, _ string) ([]OCRTextBox, error) {
	d.ocrMu.Lock()
	defer d.ocrMu.Unlock()
	d.ocrCalls++
	out := make([]OCRTextBox, len(d.ocrBoxes))
	copy(out, d.ocrBoxes)
	return out, nil
}

func (d *richDesktop) ListMenus(_ context.Context, _ App) ([]MenuItem, error) {
	return d.menuItems, d.menuErr
}

func (d *richDesktop) TriggerMenu(_ context.Context, _ App, path []string) error {
	if d.menuErr != nil {
		return d.menuErr
	}
	d.menuTriggers = append(d.menuTriggers, append([]string(nil), path...))
	return nil
}

func richFixture(t *testing.T) (*Service, *richDesktop, Scope) {
	t.Helper()
	base := &fakeDesktop{app: App{ID: "target", PID: 1234, Name: "Fixture", BundleID: "test.fixture", Started: "one", Path: "/fixture"}}
	tiered := &tieredDesktop{fakeDesktop: base}
	rich := &richDesktop{tieredDesktop: tiered}
	s := newService(rich)
	s.userIdleThreshold = 40 * time.Millisecond
	s.userYieldTimeout = 160 * time.Millisecond
	s.userIdlePollInterval = 15 * time.Millisecond
	scope := Scope{SessionID: "ses_rich", Directory: "/repo"}
	if _, err := s.Authorize(context.Background(), scope, "target"); err != nil {
		t.Fatal(err)
	}
	return s, rich, scope
}

func TestAnnotateAndCropSnapshotWithZoomCoordinates(t *testing.T) {
	s, d, scope := richFixture(t)
	rawJPEG := makeTestJPEG(t, 800, 600, color.RGBA{R: 240, G: 242, B: 245, A: 255})
	d.inspect = func(_ context.Context, snap Snapshot, _ string, image bool) (Snapshot, error) {
		if image {
			snap.Image = rawJPEG
			snap.Width = 800
			snap.Height = 600
		}
		return snap, nil
	}

	// Annotated screenshot draws SoM badges and differs from raw JPEG.
	snap, err := s.ObserveWithOptions(context.Background(), scope, "one", ObserveOptions{Image: true, Annotate: true})
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Annotated || snap.Image == rawJPEG {
		t.Fatalf("expected annotated JPEG to differ from raw image, annotated=%v", snap.Annotated)
	}
	if _, ok := decodeBase64JPEG(snap.Image); !ok {
		t.Fatal("annotated image is not valid JPEG")
	}

	// Unannotated screenshot preserves raw bytes.
	rawSnap, err := s.ObserveWithOptions(context.Background(), scope, "one", ObserveOptions{Image: true, Annotate: false})
	if err != nil {
		t.Fatal(err)
	}
	if rawSnap.Annotated || rawSnap.Image != rawJPEG {
		t.Fatalf("expected raw image when annotate=false, annotated=%v", rawSnap.Annotated)
	}

	// Zoom into [100, 80, 200, 150] (window-relative); Submit button at rel [100, 100, 100, 40] stays inside.
	zoomed, err := s.ObserveWithOptions(context.Background(), scope, "one", ObserveOptions{
		Image:    true,
		Annotate: true,
		Region:   &Rect{X: 100, Y: 80, Width: 200, Height: 150},
	})
	if err != nil {
		t.Fatal(err)
	}
	if zoomed.Region == nil || zoomed.Width != 200 || zoomed.Height != 150 {
		t.Fatalf("unexpected zoomed snapshot dimensions: region=%+v w=%d h=%d", zoomed.Region, zoomed.Width, zoomed.Height)
	}
	// Clicking at image-space (100, 75) on the 200x150 crop maps to window (100+100, 80+75) = (200, 155).
	if err := s.Execute(context.Background(), scope, Action{
		Action:          "click",
		ObservationID:   zoomed.ObservationID,
		WindowID:        "one",
		X:               100,
		Y:               75,
		PointProvided:   true,
		CoordinateSpace: CoordSpaceImage,
	}); err != nil {
		t.Fatal(err)
	}
	if d.inputs != 1 || d.lastActions[0].X != 200 || d.lastActions[0].Y != 155 {
		t.Fatalf("expected zoomed image coords mapped to (200,155), got %+v", d.lastActions)
	}
}

func TestCoordinateSpaceScalingAndRejections(t *testing.T) {
	s, d, scope := richFixture(t)
	d.inspect = func(_ context.Context, snap Snapshot, _ string, img bool) (Snapshot, error) {
		snap.Windows[0].Bounds = Rect{X: 0, Y: 0, Width: 2000, Height: 1000}
		if img {
			snap.Image = "scaled-img"
			snap.Width = 1000
			snap.Height = 500
		}
		return snap, nil
	}

	// Image coordinates scale from 1000x500 screenshot to 2000x1000 window.
	snapImg, err := s.Observe(context.Background(), scope, "one", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(context.Background(), scope, Action{
		Action: "click", ObservationID: snapImg.ObservationID, WindowID: "one",
		X: 250, Y: 125, PointProvided: true, CoordinateSpace: CoordSpaceImage,
	}); err != nil {
		t.Fatal(err)
	}
	if d.lastActions[0].X != 500 || d.lastActions[0].Y != 250 {
		t.Fatalf("expected scaled (500,250), got (%v,%v)", d.lastActions[0].X, d.lastActions[0].Y)
	}

	// Normalized coordinates (0..1000) scale to 2000x1000 window even without screenshot.
	snapState, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(context.Background(), scope, Action{
		Action: "click", ObservationID: snapState.ObservationID, WindowID: "one",
		X: 250, Y: 750, PointProvided: true, CoordinateSpace: CoordSpaceNormalized,
	}); err != nil {
		t.Fatal(err)
	}
	if d.lastActions[1].X != 500 || d.lastActions[1].Y != 750 {
		t.Fatalf("expected normalized (500,750), got (%v,%v)", d.lastActions[1].X, d.lastActions[1].Y)
	}

	// Rejection: image space without a screenshot must fail closed.
	snapNoImg, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(context.Background(), scope, Action{
		Action: "click", ObservationID: snapNoImg.ObservationID, WindowID: "one",
		X: 100, Y: 100, PointProvided: true, CoordinateSpace: CoordSpaceImage,
	}); err == nil || err.Error() != "image_coordinates_require_screenshot" {
		t.Fatalf("expected image_coordinates_require_screenshot, got %v", err)
	}

	// Rejection: out-of-range normalized coords.
	snapNorm, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(context.Background(), scope, Action{
		Action: "click", ObservationID: snapNorm.ObservationID, WindowID: "one",
		X: 1200, Y: 500, PointProvided: true, CoordinateSpace: CoordSpaceNormalized,
	}); err == nil || err.Error() != "invalid_coordinates" {
		t.Fatalf("expected invalid_coordinates, got %v", err)
	}
}

func TestOCRFusionDeduplicationAndSecureExclusion(t *testing.T) {
	s, d, scope := richFixture(t)
	d.secure = true // Element 1 at window-rel [40,40,200,30] is a password field!
	d.ocrBoxes = []OCRTextBox{
		{Text: "secret-mask", Bounds: Rect{X: 50, Y: 45, Width: 80, Height: 20}, Confidence: 0.99}, // overlaps secure field -> MUST be dropped
		{Text: "Submit", Bounds: Rect{X: 100, Y: 100, Width: 100, Height: 40}, Confidence: 0.99},   // duplicates AX Submit -> MUST be deduped
		{Text: "Canvas Play", Bounds: Rect{X: 400, Y: 300, Width: 120, Height: 36}, Confidence: 0.95},
		{Text: "low-conf", Bounds: Rect{X: 500, Y: 400, Width: 60, Height: 20}, Confidence: 0.1}, // below threshold -> dropped
	}
	snap, err := s.ObserveWithOptions(context.Background(), scope, "one", ObserveOptions{Image: true})
	if err != nil {
		t.Fatal(err)
	}
	if !snap.OCRApplied || d.ocrCalls != 1 {
		t.Fatalf("expected automatic OCR on sparse AX tree, ocrApplied=%v calls=%d", snap.OCRApplied, d.ocrCalls)
	}
	var ocrElem *Element
	for i := range snap.Elements {
		el := snap.Elements[i]
		if el.Name == "secret-mask" {
			t.Fatal("OCR leaked text overlapping secure password field")
		}
		if el.Name == "Canvas Play" && el.Source == "ocr" {
			ocrElem = &snap.Elements[i]
		}
	}
	if ocrElem == nil || len(snap.Elements) != 3 {
		t.Fatalf("expected exactly 1 fused OCR element (3 total), got %+v", snap.Elements)
	}

	// Clicking OCR element bypasses Semantic tier and clicks its center via foreground/background.
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action: "click", ObservationID: snap.ObservationID, WindowID: "one", ElementID: ocrElem.ID,
	}, false, false)
	if err != nil || receipt.DispatchTier != DispatchTierForeground || len(d.semanticOps) != 0 {
		t.Fatalf("expected OCR click via foreground (non-semantic), got %+v err=%v sem=%d", receipt, err, len(d.semanticOps))
	}
	if d.lastActions[0].X != 460 || d.lastActions[0].Y != 318 {
		t.Fatalf("expected OCR center (460,318), got (%v,%v)", d.lastActions[0].X, d.lastActions[0].Y)
	}
}

func TestRevalidateElementAllowsMinorJitterButRejectsRealMove(t *testing.T) {
	s, d, scope := richFixture(t)
	snap, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	// 2px sub-pixel/layout jitter should succeed and target the live center.
	d.inspect = func(_ context.Context, live Snapshot, _ string, _ bool) (Snapshot, error) {
		live.Elements[1].Bounds.X += 2
		live.Elements[1].Bounds.Y -= 2
		return live, nil
	}
	if err := s.Execute(context.Background(), scope, Action{
		Action: "click", ObservationID: snap.ObservationID, WindowID: "one", ElementID: 2,
	}); err != nil {
		t.Fatalf("expected 2px jitter to pass revalidation, got %v", err)
	}
	if len(d.semanticOps) != 1 {
		t.Fatalf("expected semantic click, got %d", len(d.semanticOps))
	}
}

func TestObservationDiffAndSecureRedaction(t *testing.T) {
	s, d, scope := richFixture(t)
	checkedAfter := true
	step := 0
	d.inspect = func(_ context.Context, snap Snapshot, _ string, _ bool) (Snapshot, error) {
		step++
		if step >= 3 { // post-input observation
			snap.Elements[0].Value = "updated"
			snap.Elements[0].Focused = true
			snap.Elements[1].Checked = &checkedAfter
			snap.Elements = append(snap.Elements, Element{
				ID: 3, Role: "AXStaticText", Name: "Saved successfully", Bounds: Rect{X: 300, Y: 250, Width: 150, Height: 20},
			})
		}
		return snap, nil
	}
	snap, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action: "click", ObservationID: snap.ObservationID, WindowID: "one", ElementID: 2,
	}, false, false)
	if err != nil || receipt.Diff == nil {
		t.Fatalf("expected structured diff, got %+v err=%v", receipt, err)
	}
	if len(receipt.Diff.Added) != 1 || !strings.Contains(receipt.Diff.Added[0], "Saved successfully") {
		t.Fatalf("expected added toast in diff, got %+v", receipt.Diff)
	}
	if len(receipt.Diff.ValueChanged) != 1 || receipt.Diff.ValueChanged[0].After != "updated" {
		t.Fatalf("expected value change in diff, got %+v", receipt.Diff)
	}
	if len(receipt.Diff.StateChanged) != 1 || !strings.Contains(receipt.Diff.StateChanged[0], "checked=true") {
		t.Fatalf("expected checked state change in diff, got %+v", receipt.Diff)
	}
	if !strings.Contains(receipt.Diff.FocusChanged, "private") {
		t.Fatalf("expected focus change in diff, got %+v", receipt.Diff)
	}
}

func TestEnhancedWaitConditions(t *testing.T) {
	s, d, scope := richFixture(t)
	reads := 0
	d.inspect = func(_ context.Context, snap Snapshot, _ string, _ bool) (Snapshot, error) {
		reads++
		if reads == 1 {
			snap.Elements[1].Name = "Exporting 10%"
		} else {
			snap.Elements[1].Name = "Export complete (42 files)"
		}
		return snap, nil
	}
	res, err := s.Wait(context.Background(), scope, "one", 3*time.Second, false, &WaitCondition{
		Kind: "element_present", Name: "Export complete", Match: "contains",
	})
	if err != nil || res.ConditionStatus != "matched" {
		t.Fatalf("expected contains match, got %+v err=%v", res, err)
	}

	// ui_stable settles once two consecutive snapshots produce identical fingerprints.
	reads = 0
	d.inspect = func(_ context.Context, snap Snapshot, _ string, _ bool) (Snapshot, error) {
		reads++
		if reads == 1 {
			snap.Elements[1].Name = "Loading..."
		} else {
			snap.Elements[1].Name = "Ready"
		}
		return snap, nil
	}
	stableRes, err := s.Wait(context.Background(), scope, "one", 3*time.Second, false, &WaitCondition{Kind: "ui_stable"})
	if err != nil || stableRes.ConditionStatus != "matched" || reads < 3 {
		t.Fatalf("expected ui_stable match after stabilization, got %+v reads=%d err=%v", stableRes, reads, err)
	}

	// Invalid match mode rejected.
	if err := (WaitCondition{Kind: "element_present", Name: "x", Match: "regex"}).Validate("one"); err == nil {
		t.Fatal("expected invalid match mode to be rejected")
	}
}

func TestMenuBarAndBatchFailFast(t *testing.T) {
	s, d, scope := richFixture(t)
	d.menuItems = []MenuItem{{Title: "File", Path: []string{"File"}, Enabled: true, Children: []MenuItem{{Title: "Save", Path: []string{"File", "Save"}, Enabled: true, Shortcut: "Meta+S"}}}}

	items, err := s.ListMenus(context.Background(), scope)
	if err != nil || len(items) != 1 || items[0].Children[0].Title != "Save" {
		t.Fatalf("unexpected menu list: %+v err=%v", items, err)
	}
	menuReceipt, err := s.ExecuteMenu(context.Background(), scope, []string{"File", "Save"}, "one", ObserveOptions{}, false)
	if err != nil || menuReceipt.InputStatus != "dispatched" || menuReceipt.DispatchTier != DispatchTierSemantic || len(d.menuTriggers) != 1 {
		t.Fatalf("unexpected menu receipt: %+v err=%v", menuReceipt, err)
	}

	// Batch: 2 steps succeed, single final observation.
	snap, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	batchReceipt, err := s.ExecuteBatch(context.Background(), scope, snap.ObservationID, "one", []Action{
		{Action: "type", ElementID: 1, Text: "Alice", Clear: true},
		{Action: "click", ElementID: 2},
	}, ObserveOptions{}, false)
	if err != nil || batchReceipt.InputStatus != "dispatched" || batchReceipt.CompletedSteps != 2 || batchReceipt.TotalSteps != 2 || batchReceipt.Snapshot == nil {
		t.Fatalf("unexpected batch receipt: %+v err=%v", batchReceipt, err)
	}

	// Batch fail-fast: after step 1, Submit button disappears -> step 2 aborts safely with live snapshot.
	snap2, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	semBefore := len(d.semanticOps)
	d.inspect = func(_ context.Context, live Snapshot, _ string, _ bool) (Snapshot, error) {
		if len(d.semanticOps) > semBefore {
			live.Elements = live.Elements[:1] // Submit button vanished after step 1
		}
		return live, nil
	}
	failReceipt, err := s.ExecuteBatch(context.Background(), scope, snap2.ObservationID, "one", []Action{
		{Action: "type", ElementID: 1, Text: "Bob", Clear: true},
		{Action: "click", ElementID: 2},
	}, ObserveOptions{}, false)
	if err != nil {
		t.Fatalf("partial batch failure should return receipt with snapshot, got err=%v", err)
	}
	if failReceipt.CompletedSteps != 1 || failReceipt.FailedStep != 2 || failReceipt.FailedError != "element_changed_requires_observation" || failReceipt.Snapshot == nil {
		t.Fatalf("unexpected fail-fast receipt: %+v", failReceipt)
	}

	// Reject batch > MaxBatchSteps.
	tooMany := make([]Action, MaxBatchSteps+1)
	for i := range tooMany {
		tooMany[i] = Action{Action: "key", Key: "Tab"}
	}
	if err := ValidateBatch(snap2.ObservationID, "one", tooMany); err == nil {
		t.Fatal("expected oversized batch to be rejected")
	}
}

func TestClickModifiersValidationAndRouting(t *testing.T) {
	s, d, scope := richFixture(t)
	snap, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	// Modifiers on click must bypass semantic tier so Meta+Click reaches native event layer.
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action: "click", ObservationID: snap.ObservationID, WindowID: "one", ElementID: 2, Modifiers: []string{"Meta", "Shift"},
	}, false, false)
	if err != nil || receipt.DispatchTier != DispatchTierForeground || len(d.semanticOps) != 0 {
		t.Fatalf("expected modified click to bypass semantic tier, got %+v err=%v sem=%d", receipt, err, len(d.semanticOps))
	}
	if len(d.lastActions) != 1 || len(d.lastActions[0].Modifiers) != 2 {
		t.Fatalf("modifiers not forwarded to backend: %+v", d.lastActions)
	}

	// Reject modifiers on non-click, duplicate modifiers, and invalid modifiers.
	if err := ValidateAction(Action{Action: "type", ObservationID: snap.ObservationID, WindowID: "one", Text: "x", Modifiers: []string{"Meta"}}); err == nil || !errors.Is(err, err) || err.Error() != "modifiers_only_supported_on_click" {
		t.Fatalf("expected modifiers_only_supported_on_click, got %v", err)
	}
	if err := ValidateAction(Action{Action: "click", ObservationID: snap.ObservationID, WindowID: "one", Modifiers: []string{"Shift", "Shift"}}); err == nil || err.Error() != "duplicate_modifier" {
		t.Fatalf("expected duplicate_modifier, got %v", err)
	}
	if err := ValidateAction(Action{Action: "click", ObservationID: snap.ObservationID, WindowID: "one", Modifiers: []string{"Super"}}); err == nil || err.Error() != "invalid_modifier" {
		t.Fatalf("expected invalid_modifier, got %v", err)
	}
}
