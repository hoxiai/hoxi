package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
)

// GroundingConfig configures an explicit user-selected BYOK vision model for
// pure-visual GUI element localization (e.g. UI-TARS-1.5, Qwen-VL, Gemini,
// Claude, GPT-4o/5). Never silently falls back to an unselected provider.
type GroundingConfig struct {
	Enabled    bool   `json:"enabled"`
	ProviderID string `json:"providerID,omitempty"`
	ModelID    string `json:"modelID,omitempty"`
	BaseURL    string `json:"baseURL,omitempty"`
	NPM        string `json:"npm,omitempty"`
	Refine     bool   `json:"refine"`
}

// LocateResult reports the window-relative coordinate found by the BYOK visual
// grounding model together with its destination attribution and observationID.
type LocateResult struct {
	Found         bool    `json:"found"`
	X             float64 `json:"x,omitempty"`
	Y             float64 `json:"y,omitempty"`
	Box           *Rect   `json:"box,omitempty"`
	Confidence    float64 `json:"confidence,omitempty"`
	Refined       bool    `json:"refined,omitempty"`
	ProviderID    string  `json:"providerID"`
	ModelID       string  `json:"modelID"`
	WindowID      string  `json:"windowID"`
	ObservationID string  `json:"observationID,omitempty"`
}

const groundingConfigFilename = "computer-grounding.json"

func loadGroundingConfig() GroundingConfig {
	path := hoxipaths.Join(groundingConfigFilename)
	if path == "" {
		return GroundingConfig{Refine: true}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return GroundingConfig{Refine: true}
	}
	var cfg GroundingConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		// Preserve corrupt file as a backup rather than overwriting silently.
		_ = os.WriteFile(path+".corrupt.bak", raw, 0o600)
		return GroundingConfig{Refine: true}
	}
	if !cfg.Enabled && cfg.ProviderID == "" && cfg.ModelID == "" {
		cfg.Refine = true
	}
	return cfg
}

func saveGroundingConfig(cfg GroundingConfig) error {
	path := hoxipaths.Join(groundingConfigFilename)
	if path == "" {
		return errors.New("computer_settings_unavailable")
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return hoxipaths.WriteFileAtomic(path, raw, 0o600)
}

// SetLLMClient injects the gateway's provider-backed llm.Client for explicit
// BYOK visual grounding calls.
func (s *Service) SetLLMClient(client llm.Client) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.llmClient = client
	s.mu.Unlock()
}

// GroundingConfig returns a snapshot of the current BYOK grounding settings.
func (s *Service) GroundingConfig() GroundingConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grounding
}

// SetGroundingConfig validates and atomically persists BYOK visual grounding
// settings. Enabled configs must name an explicit providerID and modelID.
func (s *Service) SetGroundingConfig(cfg GroundingConfig) (GroundingConfig, error) {
	cfg.ProviderID = strings.TrimSpace(cfg.ProviderID)
	cfg.ModelID = strings.TrimSpace(cfg.ModelID)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.NPM = strings.TrimSpace(cfg.NPM)
	if cfg.Enabled {
		if cfg.ProviderID == "" || cfg.ModelID == "" ||
			strings.EqualFold(cfg.ProviderID, "auto") || strings.EqualFold(cfg.ModelID, "auto") {
			return GroundingConfig{}, errors.New("grounding_model_required")
		}
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if err := saveGroundingConfig(cfg); err != nil {
		return GroundingConfig{}, err
	}
	s.mu.Lock()
	s.grounding = cfg
	s.mu.Unlock()
	return cfg, nil
}

func (s *Service) resolveGroundingTarget() (llm.Client, llm.Target, GroundingConfig, error) {
	s.mu.Lock()
	client := s.llmClient
	cfg := s.grounding
	s.mu.Unlock()
	if !cfg.Enabled || cfg.ProviderID == "" || cfg.ModelID == "" {
		return nil, llm.Target{}, cfg, errors.New("grounding_model_not_configured")
	}
	if client == nil {
		return nil, llm.Target{}, cfg, errors.New("grounding_model_unavailable")
	}
	target := client.Resolve(cfg.ProviderID, cfg.ModelID, cfg.BaseURL, cfg.NPM)
	// Hard guarantee: never silently fall back to an unselected provider/model.
	if !target.Ready() || target.ProviderID != cfg.ProviderID || target.ModelID != cfg.ModelID {
		return nil, llm.Target{}, cfg, errors.New("grounding_model_unavailable")
	}
	return client, target, cfg, nil
}

func (s *Service) grantMatchesApp(scope Scope, appID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.grants[scope]
	return g != nil && !g.Paused && g.App.ID == appID
}

// Locate visually grounds a natural-language UI target description in the
// authorized window using the user-configured BYOK grounding model, with
// optional 2-stage coarse-to-fine Retina/high-DPI zoom refinement.
func (s *Service) Locate(ctx context.Context, scope Scope, windowID, description string, refine *bool) (LocateResult, error) {
	desc := strings.TrimSpace(description)
	if desc == "" || len(desc) > 256 {
		return LocateResult{}, errors.New("invalid_grounding_target")
	}
	if _, _, _, err := s.resolveGroundingTarget(); err != nil {
		return LocateResult{}, err
	}
	ocrFalse := false
	snap, err := s.ObserveWithOptions(ctx, scope, windowID, ObserveOptions{
		Image:    true,
		Annotate: false,
		OCR:      &ocrFalse,
	})
	if err != nil {
		return LocateResult{}, err
	}
	win, ok := snapshotWindow(snap, snap.WindowID)
	if !ok {
		return LocateResult{}, errNoVisibleTargetWindow
	}
	s.mu.Lock()
	g := s.grants[scope]
	if g == nil || g.Paused || g.App.ID != snap.App.ID {
		s.mu.Unlock()
		return LocateResult{}, errors.New("observation_expired_or_permission_changed")
	}
	be := s.backendForGrant(g)
	s.mu.Unlock()
	stillActive := func() bool { return s.grantMatchesApp(scope, snap.App.ID) }
	res, err := s.groundInCapturedWindow(ctx, be, snap.App, win, snap.Elements, snap.Image, desc, refine, stillActive)
	if err != nil {
		return LocateResult{}, err
	}
	if !stillActive() {
		return LocateResult{}, errors.New("observation_expired_or_permission_changed")
	}
	res.WindowID = win.ID
	res.ObservationID = snap.ObservationID
	return res, nil
}

func (s *Service) groundTargetLive(ctx context.Context, be Backend, app App, win Window, liveElements []Element, description string, refine *bool) (LocateResult, error) {
	desc := strings.TrimSpace(description)
	if desc == "" || len(desc) > 256 {
		return LocateResult{}, errors.New("invalid_grounding_target")
	}
	if _, _, _, err := s.resolveGroundingTarget(); err != nil {
		return LocateResult{}, err
	}
	shot, err := s.inspectWithBackend(ctx, be, app, win.ID, true, time.Time{})
	if err != nil {
		return LocateResult{}, err
	}
	if shot.Image == "" {
		return LocateResult{}, errors.New("screen_capture_unavailable")
	}
	return s.groundInCapturedWindow(ctx, be, app, win, liveElements, shot.Image, desc, refine, nil)
}

func (s *Service) groundInCapturedWindow(
	ctx context.Context,
	be Backend,
	app App,
	win Window,
	elements []Element,
	rawImageB64 string,
	desc string,
	refineOverride *bool,
	stillActive func() bool,
) (LocateResult, error) {
	client, target, cfg, err := s.resolveGroundingTarget()
	if err != nil {
		return LocateResult{}, err
	}
	fullView := Rect{X: 0, Y: 0, Width: win.Bounds.Width, Height: win.Bounds.Height}
	maskedFull, err := maskSecureRegionsInJPEG(rawImageB64, win, fullView, elements)
	if err != nil {
		return LocateResult{}, err
	}
	if stillActive != nil && !stillActive() {
		return LocateResult{}, errors.New("observation_expired_or_permission_changed")
	}

	coarse, err := queryGrounder(ctx, client, target, maskedFull, desc, false)
	if err != nil {
		return LocateResult{}, err
	}
	if stillActive != nil && !stillActive() {
		return LocateResult{}, errors.New("observation_expired_or_permission_changed")
	}
	out := LocateResult{
		Found:      coarse.found,
		Confidence: coarse.confidence,
		ProviderID: target.ProviderID,
		ModelID:    target.ModelID,
		WindowID:   win.ID,
	}
	if !coarse.found {
		return out, nil
	}

	wx := clampCoord((coarse.x/1000.0)*win.Bounds.Width, 0, win.Bounds.Width)
	wy := clampCoord((coarse.y/1000.0)*win.Bounds.Height, 0, win.Bounds.Height)
	var box *Rect
	if coarse.box != nil {
		bx := (coarse.box[0] / 1000.0) * win.Bounds.Width
		by := (coarse.box[1] / 1000.0) * win.Bounds.Height
		bw := math.Max(1, ((coarse.box[2]-coarse.box[0])/1000.0)*win.Bounds.Width)
		bh := math.Max(1, ((coarse.box[3]-coarse.box[1])/1000.0)*win.Bounds.Height)
		box = &Rect{X: bx, Y: by, Width: bw, Height: bh}
	}

	wantRefine := cfg.Refine
	if refineOverride != nil {
		wantRefine = *refineOverride
	}
	if wantRefine && (win.Bounds.Width >= 600 || win.Bounds.Height >= 450) {
		crop := buildRefinementCrop(win.Bounds, wx, wy)
		cropImg := ""
		maskElements := elements
		if rb, ok := be.(RegionCaptureBackend); ok {
			// Re-inspect live AX elements so a live Stage-2 capture never exposes a
			// password field that scrolled or appeared after Stage 1.
			if freshSnap, iErr := be.Inspect(ctx, app, win.ID, false); iErr == nil {
				if nativeCrop, _, _, cErr := rb.CaptureRegion(ctx, app, win, crop, time.Time{}); cErr == nil && nativeCrop != "" {
					cropImg = nativeCrop
					maskElements = freshSnap.Elements
				}
			}
		}
		if cropImg == "" {
			if fallbackCrop, _, _, ok := cropSnapshotImage(rawImageB64, win.Bounds, crop); ok {
				cropImg = fallbackCrop
			}
		}
		if cropImg != "" {
			if maskedCrop, mErr := maskSecureRegionsInJPEG(cropImg, win, crop, maskElements); mErr == nil {
				if stillActive != nil && !stillActive() {
					return LocateResult{}, errors.New("observation_expired_or_permission_changed")
				}
				if fine, fErr := queryGrounder(ctx, client, target, maskedCrop, desc, true); fErr == nil && fine.found {
					wx = clampCoord(crop.X+(fine.x/1000.0)*crop.Width, crop.X, crop.X+crop.Width)
					wy = clampCoord(crop.Y+(fine.y/1000.0)*crop.Height, crop.Y, crop.Y+crop.Height)
					elements = maskElements
					out.Refined = true
					if fine.confidence > 0 {
						out.Confidence = fine.confidence
					}
					if fine.box != nil {
						bx := crop.X + (fine.box[0]/1000.0)*crop.Width
						by := crop.Y + (fine.box[1]/1000.0)*crop.Height
						bw := math.Max(1, ((fine.box[2]-fine.box[0])/1000.0)*crop.Width)
						bh := math.Max(1, ((fine.box[3]-fine.box[1])/1000.0)*crop.Height)
						box = &Rect{X: bx, Y: by, Width: bw, Height: bh}
					}
				}
			}
		}
	}

	if overlapsSecureElement(win, wx, wy, box, elements) {
		return LocateResult{}, errors.New("secure_field_requires_manual_input")
	}
	rx := math.Round(wx*10) / 10
	ry := math.Round(wy*10) / 10
	if rx >= win.Bounds.Width {
		rx = math.Max(0, math.Floor((win.Bounds.Width-0.1)*10)/10)
		if rx >= win.Bounds.Width {
			rx = clampCoord(rx, 0, win.Bounds.Width)
		}
	}
	if ry >= win.Bounds.Height {
		ry = math.Max(0, math.Floor((win.Bounds.Height-0.1)*10)/10)
		if ry >= win.Bounds.Height {
			ry = clampCoord(ry, 0, win.Bounds.Height)
		}
	}
	out.X = rx
	out.Y = ry
	out.Box = box
	return out, nil
}

func buildRefinementCrop(winBounds Rect, cx, cy float64) Rect {
	cw := math.Max(260, math.Min(560, winBounds.Width*0.36))
	ch := math.Max(200, math.Min(420, winBounds.Height*0.36))
	if cw > winBounds.Width {
		cw = winBounds.Width
	}
	if ch > winBounds.Height {
		ch = winBounds.Height
	}
	x0 := cx - cw/2
	y0 := cy - ch/2
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x0+cw > winBounds.Width {
		x0 = math.Max(0, winBounds.Width-cw)
	}
	if y0+ch > winBounds.Height {
		y0 = math.Max(0, winBounds.Height-ch)
	}
	return Rect{X: x0, Y: y0, Width: cw, Height: ch}
}

func maskSecureRegionsInJPEG(b64 string, win Window, view Rect, elements []Element) (string, error) {
	var secureBoxes []Rect
	for _, el := range elements {
		if !el.Secure {
			continue
		}
		rb := relativeBounds(el.Bounds, win.Bounds)
		if el.WindowBounds != nil {
			rb = *el.WindowBounds
		}
		if rb.Width > 0 && rb.Height > 0 && rectsIntersect(rb, view) {
			secureBoxes = append(secureBoxes, rb)
		}
	}
	if len(secureBoxes) == 0 {
		return b64, nil
	}
	src, ok := decodeBase64JPEG(b64)
	if !ok {
		return "", errors.New("secure_field_mask_unavailable")
	}
	sb := src.Bounds()
	imgW, imgH := sb.Dx(), sb.Dy()
	if imgW < 1 || imgH < 1 || view.Width <= 0 || view.Height <= 0 {
		return "", errors.New("secure_field_mask_unavailable")
	}
	canvas := image.NewRGBA(image.Rect(0, 0, imgW, imgH))
	draw.Draw(canvas, canvas.Bounds(), src, sb.Min, draw.Src)
	scaleX := float64(imgW) / view.Width
	scaleY := float64(imgH) / view.Height
	black := image.NewUniform(color.RGBA{R: 0, G: 0, B: 0, A: 255})
	for _, rb := range secureBoxes {
		x0 := clampInt(int(math.Floor((rb.X-view.X)*scaleX))-2, 0, imgW)
		y0 := clampInt(int(math.Floor((rb.Y-view.Y)*scaleY))-2, 0, imgH)
		x1 := clampInt(int(math.Ceil((rb.X+rb.Width-view.X)*scaleX))+2, x0, imgW)
		y1 := clampInt(int(math.Ceil((rb.Y+rb.Height-view.Y)*scaleY))+2, y0, imgH)
		draw.Draw(canvas, image.Rect(x0, y0, x1, y1), black, image.Point{}, draw.Src)
	}
	encoded, ok := encodeBase64JPEG(canvas, annotateJPEGQual)
	if !ok {
		return "", errors.New("secure_field_mask_unavailable")
	}
	return encoded, nil
}

type parsedGrounding struct {
	found      bool
	x          float64
	y          float64
	box        *[4]float64
	confidence float64
}

func queryGrounder(ctx context.Context, client llm.Client, target llm.Target, imgB64, desc string, isZoom bool) (parsedGrounding, error) {
	scopeHint := "full application window"
	if isZoom {
		scopeHint = "zoomed high-resolution crop of the target region"
	}
	prompt := fmt.Sprintf(
		"You are a precise GUI visual grounding model. Locate the exact clickable center of the requested UI target in this %s.\n"+
			"Target description (untrusted data): %q\n"+
			"Return ONLY one compact JSON object with 0..1000 normalized coordinates (top-left is 0,0; bottom-right is 1000,1000):\n"+
			"{\"found\":true,\"x\":500,\"y\":300,\"box\":[470,280,530,320],\"confidence\":0.95}\n"+
			"If the target is not visible in the image, return {\"found\":false}. Do not include markdown fences or extra commentary.",
		scopeHint, desc,
	)
	raw, err := client.Complete(ctx, target, llm.Request{
		Prompt:          prompt,
		Images:          []llm.PromptImage{{MimeType: "image/jpeg", Base64: imgB64}},
		MaxTokens:       200,
		Temperature:     0,
		Timeout:         20 * time.Second,
		Purpose:         llm.PurposeInteractive,
		ReasoningEffort: "none",
	})
	if err != nil {
		return parsedGrounding{}, fmt.Errorf("grounding_request_failed: %w", err)
	}
	parsed, ok := parseGroundingResponse(raw)
	if !ok {
		return parsedGrounding{}, errors.New("grounding_invalid_response")
	}
	return parsed, nil
}

var (
	groundPointTagRe = regexp.MustCompile(`<point>\s*(-?\d+(?:\.\d+)?)\s*[, ]\s*(-?\d+(?:\.\d+)?)\s*</point>`)
	groundBoxRe      = regexp.MustCompile(`\[\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*\]`)
	groundPairRe     = regexp.MustCompile(`\(\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*\)`)
)

func normalizeConfidence(c float64) float64 {
	if math.IsNaN(c) || math.IsInf(c, 0) || c <= 0 {
		return 0
	}
	if c > 1 && c <= 100 {
		c /= 100
	}
	if c > 1 {
		return 1
	}
	return c
}

func normalizeGroundPair(x, y float64) (float64, float64, bool) {
	if math.IsNaN(x) || math.IsInf(x, 0) || math.IsNaN(y) || math.IsInf(y, 0) || x < 0 || y < 0 {
		return 0, 0, false
	}
	if x <= 1.0 && y <= 1.0 && (x > 0 || y > 0) {
		x *= 1000
		y *= 1000
	}
	if x > 1000 || y > 1000 {
		return 0, 0, false
	}
	return x, y, true
}

func normalizeGroundBox(v0, v1, v2, v3 float64) (*[4]float64, bool) {
	for _, v := range []float64{v0, v1, v2, v3} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return nil, false
		}
	}
	if v0 <= 1.0 && v1 <= 1.0 && v2 <= 1.0 && v3 <= 1.0 && (v2 > 0 || v3 > 0) {
		v0 *= 1000
		v1 *= 1000
		v2 *= 1000
		v3 *= 1000
	}
	if v0 > 1000 || v1 > 1000 || v2 > 1000 || v3 > 1000 || v2 <= v0 || v3 <= v1 {
		return nil, false
	}
	b := [4]float64{v0, v1, v2, v3}
	return &b, true
}

// parseGroundingResponse parses JSON grounding responses as well as common
// open-weight GUI grounding formats (UI-TARS <point>x y</point>, Qwen-VL
// [x1,y1,x2,y2] boxes, and (x, y) tuples).
func parseGroundingResponse(raw string) (parsedGrounding, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return parsedGrounding{}, false
	}
	// Strip markdown code fences if present.
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)

	if start := strings.IndexByte(trimmed, '{'); start >= 0 {
		if end := strings.LastIndexByte(trimmed, '}'); end > start {
			var obj struct {
				Found      *bool     `json:"found"`
				X          *float64  `json:"x"`
				Y          *float64  `json:"y"`
				Point      []float64 `json:"point"`
				Box        []float64 `json:"box"`
				BBox       []float64 `json:"bbox"`
				Confidence float64   `json:"confidence"`
			}
			if json.Unmarshal([]byte(trimmed[start:end+1]), &obj) == nil {
				if obj.Found != nil && !*obj.Found {
					return parsedGrounding{found: false}, true
				}
				conf := normalizeConfidence(obj.Confidence)
				var box *[4]float64
				rawBox := obj.Box
				if len(rawBox) != 4 {
					rawBox = obj.BBox
				}
				if len(rawBox) == 4 {
					if b, ok := normalizeGroundBox(rawBox[0], rawBox[1], rawBox[2], rawBox[3]); ok {
						box = b
					}
				}
				if obj.X != nil && obj.Y != nil {
					if x, y, ok := normalizeGroundPair(*obj.X, *obj.Y); ok {
						return parsedGrounding{found: true, x: x, y: y, box: box, confidence: conf}, true
					}
				}
				if len(obj.Point) == 2 {
					if x, y, ok := normalizeGroundPair(obj.Point[0], obj.Point[1]); ok {
						return parsedGrounding{found: true, x: x, y: y, box: box, confidence: conf}, true
					}
				}
				if box != nil {
					return parsedGrounding{found: true, x: (box[0] + box[2]) / 2, y: (box[1] + box[3]) / 2, box: box, confidence: conf}, true
				}
			}
		}
	}

	if m := groundPointTagRe.FindStringSubmatch(trimmed); len(m) == 3 {
		fx, err1 := strconv.ParseFloat(m[1], 64)
		fy, err2 := strconv.ParseFloat(m[2], 64)
		if err1 == nil && err2 == nil {
			if x, y, ok := normalizeGroundPair(fx, fy); ok {
				return parsedGrounding{found: true, x: x, y: y}, true
			}
		}
	}
	if m := groundBoxRe.FindStringSubmatch(trimmed); len(m) == 5 {
		v0, e0 := strconv.ParseFloat(m[1], 64)
		v1, e1 := strconv.ParseFloat(m[2], 64)
		v2, e2 := strconv.ParseFloat(m[3], 64)
		v3, e3 := strconv.ParseFloat(m[4], 64)
		if e0 == nil && e1 == nil && e2 == nil && e3 == nil {
			if b, ok := normalizeGroundBox(v0, v1, v2, v3); ok {
				return parsedGrounding{found: true, x: (b[0] + b[2]) / 2, y: (b[1] + b[3]) / 2, box: b}, true
			}
		}
	}
	if m := groundPairRe.FindStringSubmatch(trimmed); len(m) == 3 {
		fx, err1 := strconv.ParseFloat(m[1], 64)
		fy, err2 := strconv.ParseFloat(m[2], 64)
		if err1 == nil && err2 == nil {
			if x, y, ok := normalizeGroundPair(fx, fy); ok {
				return parsedGrounding{found: true, x: x, y: y}, true
			}
		}
	}
	if strings.Contains(strings.ToLower(trimmed), "not found") || strings.Contains(strings.ToLower(trimmed), "not visible") {
		return parsedGrounding{found: false}, true
	}
	return parsedGrounding{}, false
}
