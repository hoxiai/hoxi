package computer

import (
	"context"
	"image/color"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

type fakeGroundLLM struct {
	mu           sync.Mutex
	resolveFn    func(providerID, modelID, baseURL, npm string) llm.Target
	onCall       func(callIndex int)
	responses    []string
	calls        []llm.Request
	calledTarget []llm.Target
}

func (f *fakeGroundLLM) Resolve(providerID, modelID, baseURL, npm string) llm.Target {
	if f.resolveFn != nil {
		return f.resolveFn(providerID, modelID, baseURL, npm)
	}
	return llm.Target{ProviderID: providerID, ModelID: modelID, BaseURL: baseURL, NPM: npm, HasEndpoint: true}
}

func (f *fakeGroundLLM) Complete(_ context.Context, target llm.Target, req llm.Request) (string, error) {
	f.mu.Lock()
	idx := len(f.calls)
	f.calledTarget = append(f.calledTarget, target)
	f.calls = append(f.calls, req)
	cb := f.onCall
	var resp string
	if len(f.responses) == 0 {
		resp = `{"found":false}`
	} else {
		resp = f.responses[0]
		f.responses = f.responses[1:]
	}
	f.mu.Unlock()
	if cb != nil {
		cb(idx)
	}
	return resp, nil
}

type regionRichDesktop struct {
	*richDesktop
	regionCalls int
}

func (d *regionRichDesktop) CaptureRegion(_ context.Context, _ App, window Window, region Rect, _ time.Time) (string, int, int, error) {
	d.regionCalls++
	return makeTestJPEG(&testing.T{}, int(region.Width*2), int(region.Height*2), color.RGBA{R: 250, G: 250, B: 250, A: 255}), int(region.Width * 2), int(region.Height * 2), nil
}

func TestParseGroundingResponseFormats(t *testing.T) {
	for _, tc := range []struct {
		name      string
		raw       string
		wantOK    bool
		wantFound bool
		wantX     float64
		wantY     float64
	}{
		{"json normalized", `{"found":true,"x":450,"y":220,"box":[430,200,470,240],"confidence":0.95}`, true, true, 450, 220},
		{"json fenced", "```json\n{\"found\":true,\"x\":0.5,\"y\":0.25}\n```", true, true, 500, 250},
		{"zero-edge 0..1 point", `{"found":true,"x":0.0,"y":0.5}`, true, true, 0, 500},
		{"zero-edge 0..1 box", `{"found":true,"box":[0.0,0.2,0.5,0.8],"confidence":95}`, true, true, 250, 500},
		{"json not found", `{"found":false}`, true, false, 0, 0},
		{"ui-tars point tag", `Thought: click gear <point>820 140</point>`, true, true, 820, 140},
		{"qwen box", `icon at [100, 200, 300, 400]`, true, true, 200, 300},
		{"tuple", `click (640, 320)`, true, true, 640, 320},
		{"out of bounds rejected", `{"found":true,"x":1500,"y":200}`, false, false, 0, 0},
		{"garbage rejected", `hello world`, false, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseGroundingResponse(tc.raw)
			if ok != tc.wantOK || got.found != tc.wantFound {
				t.Fatalf("got ok=%v found=%v (%+v), want ok=%v found=%v", ok, got.found, got, tc.wantOK, tc.wantFound)
			}
			if tc.wantFound && (math.Abs(got.x-tc.wantX) > 0.1 || math.Abs(got.y-tc.wantY) > 0.1) {
				t.Fatalf("got (%v,%v), want (%v,%v)", got.x, got.y, tc.wantX, tc.wantY)
			}
			if got.confidence < 0 || got.confidence > 1 {
				t.Fatalf("confidence out of [0,1]: %v", got.confidence)
			}
		})
	}
	// Verify zero-edge [0.0, 0.2, 0.5, 0.8] scaled all four coordinates consistently and normalized confidence 95 -> 0.95.
	gotBox, ok := parseGroundingResponse(`{"found":true,"box":[0.0,0.2,0.5,0.8],"confidence":95}`)
	if !ok || gotBox.box == nil || math.Abs(gotBox.box[1]-200) > 0.1 || math.Abs(gotBox.confidence-0.95) > 0.001 {
		t.Fatalf("expected scaled box [0,200,500,800] and confidence 0.95, got %+v", gotBox)
	}
}

func TestBYOKTwoStageGroundingPrivacyAndZeroSilentFallback(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	s, rich, scope := richFixture(t)
	desktop := &regionRichDesktop{richDesktop: rich}
	s.backend = desktop
	rawJPEG := makeTestJPEG(t, 800, 600, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	rich.inspect = func(_ context.Context, snap Snapshot, _ string, img bool) (Snapshot, error) {
		if img {
			snap.Image = rawJPEG
			snap.Width = 800
			snap.Height = 600
		}
		return snap, nil
	}

	// 1. Unconfigured grounding fails closed.
	if _, err := s.Locate(context.Background(), scope, "one", "gear icon", nil); err == nil || err.Error() != "grounding_model_not_configured" {
		t.Fatalf("expected grounding_model_not_configured, got %v", err)
	}
	// Rejects "auto" or missing provider/model.
	if _, err := s.SetGroundingConfig(GroundingConfig{Enabled: true, ProviderID: "auto", ModelID: "qwen2.5-vl"}); err == nil || err.Error() != "grounding_model_required" {
		t.Fatalf("expected auto provider rejected, got %v", err)
	}

	// 2. Rejects silent fallback when Resolve returns a different provider/model.
	wrongLLM := &fakeGroundLLM{
		resolveFn: func(_, _, _, _ string) llm.Target {
			return llm.Target{ProviderID: "other", ModelID: "fallback", HasEndpoint: true}
		},
	}
	s.SetLLMClient(wrongLLM)
	if _, err := s.SetGroundingConfig(GroundingConfig{Enabled: true, ProviderID: "dashscope", ModelID: "qwen2.5-vl-72b", Refine: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Locate(context.Background(), scope, "one", "gear icon", nil); err == nil || err.Error() != "grounding_model_unavailable" {
		t.Fatalf("silent fallback was not rejected: %v", err)
	}

	// 3. Successful 2-stage coarse-to-fine grounding + password field pixel masking!
	rich.secure = true // Element 1 at window-rel [40,40,200,30] is a password field!
	goodLLM := &fakeGroundLLM{
		responses: []string{
			`{"found":true,"x":600,"y":500,"confidence":0.88}`, // coarse: (480, 300) on 800x600
			`{"found":true,"x":500,"y":500,"confidence":0.97}`, // fine center of crop -> (480, 300)
		},
	}
	s.SetLLMClient(goodLLM)
	loc, err := s.Locate(context.Background(), scope, "one", "settings gear icon", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !loc.Found || !loc.Refined || loc.ProviderID != "dashscope" || loc.ModelID != "qwen2.5-vl-72b" || loc.ObservationID == "" {
		t.Fatalf("unexpected locate result: %+v", loc)
	}
	if math.Abs(loc.X-480) > 1.0 || math.Abs(loc.Y-300) > 1.0 {
		t.Fatalf("expected refined center near (480,300), got (%v,%v)", loc.X, loc.Y)
	}
	if desktop.regionCalls != 1 || len(goodLLM.calls) != 2 || len(goodLLM.calls[0].Images) != 1 {
		t.Fatalf("expected 2-stage grounding with 1 region capture, calls=%d regions=%d", len(goodLLM.calls), desktop.regionCalls)
	}
	// Verify password region at (40..240, 40..70) was masked to dark black before leaving Hoxi!
	sentImg, ok := decodeBase64JPEG(goodLLM.calls[0].Images[0].Base64)
	if !ok {
		t.Fatal("sent grounding image was not valid JPEG")
	}
	r, g, b, _ := sentImg.At(100, 55).RGBA()
	if r>>8 > 16 || g>>8 > 16 || b>>8 > 16 {
		t.Fatalf("secure password region was NOT masked before sending to grounder: rgb=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}

	// 4. Refuse locating a coordinate inside a Secure password field!
	refineFalse := false
	goodLLM.responses = []string{`{"found":true,"x":125,"y":90,"confidence":0.95}`} // maps to (100, 54) inside secure field [40..240, 40..70]
	if _, err := s.Locate(context.Background(), scope, "one", "password input", &refineFalse); err == nil || err.Error() != "secure_field_requires_manual_input" {
		t.Fatalf("expected secure_field_requires_manual_input, got %v", err)
	}

	// 5. Direct target on click executes at grounded coordinates.
	goodLLM.responses = []string{`{"found":true,"x":750,"y":500,"confidence":0.92}`} // (600, 300)
	snap, err := s.Observe(context.Background(), scope, "one", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(context.Background(), scope, Action{
		Action: "click", ObservationID: snap.ObservationID, WindowID: "one", Target: "play icon", Refine: &refineFalse,
	}); err != nil {
		t.Fatal(err)
	}
	if rich.inputs != 1 || math.Abs(rich.lastActions[0].X-600) > 1.0 || math.Abs(rich.lastActions[0].Y-300) > 1.0 {
		t.Fatalf("expected click at grounded (600,300), got %+v", rich.lastActions)
	}

	// 6. ValidateAction refuses combining target with manual coordinates (no silent drop).
	if err := ValidateAction(Action{
		Action: "click", ObservationID: snap.ObservationID, WindowID: "one",
		Target: "play icon", X: 100, Y: 100, PointProvided: true,
	}); err == nil || err.Error() != "target_cannot_combine_with_coordinates" {
		t.Fatalf("expected target_cannot_combine_with_coordinates, got %v", err)
	}

	// 7. Pausing the grant while Locate's LLM call is in flight aborts cleanly without returning stale coordinates.
	goodLLM.responses = []string{`{"found":true,"x":600,"y":500,"confidence":0.9}`}
	goodLLM.onCall = func(_ int) {
		s.Pause(scope, true)
	}
	if _, err := s.Locate(context.Background(), scope, "one", "gear icon", nil); err == nil || err.Error() != "observation_expired_or_permission_changed" {
		t.Fatalf("expected paused mid-flight Locate to fail closed, got %v", err)
	}
	goodLLM.onCall = nil
}

func TestLinuxHelpersAndBlockedLinuxTerminals(t *testing.T) {
	// Process name containing spaces and parentheses must still parse field 22 accurately.
	stat := "4242 (Web Content (1)) S 100 4242 4242 0 -1 4194304 100 0 0 0 10 2 0 0 20 0 4 0 9876543 123456 100"
	if got := parseLinuxProcStatStart(stat); got != "9876543" {
		t.Fatalf("parseLinuxProcStatStart=%q, want 9876543", got)
	}

	tsv := strings.Join([]string{
		"level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext",
		"5\t1\t1\t1\t1\t1\t100\t200\t50\t20\t92\tExport",
		"5\t1\t1\t1\t1\t2\t160\t200\t40\t20\t95\tPDF",
		"5\t1\t2\t1\t1\t1\t10\t10\t20\t10\t10\tnoise",
	}, "\n")
	boxes := parseTesseractTSV(tsv, 1000, 500, 2000, 1000)
	if len(boxes) != 1 || boxes[0].Text != "Export PDF" || boxes[0].Bounds.X != 200 || boxes[0].Bounds.Width != 200 {
		t.Fatalf("unexpected tesseract TSV boxes: %+v", boxes)
	}

	chord, err := ParseKey("Control+Shift+Enter")
	if err != nil {
		t.Fatal(err)
	}
	if sym, ok := mapDOMKeyToX11(chord); !ok || sym != "ctrl+shift+Return" {
		t.Fatalf("mapDOMKeyToX11=%q ok=%v", sym, ok)
	}

	for _, exe := range []string{"/usr/libexec/gnome-terminal-server", "/usr/bin/konsole", "/usr/bin/foot", "/usr/bin/keepassxc"} {
		if !BlockedApp(App{Path: exe}) {
			t.Fatalf("expected Linux terminal/vault %s to be blocked", exe)
		}
	}
}
