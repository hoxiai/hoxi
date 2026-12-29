package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
)

// ScreenshotRegion defines a viewport-CSS-coordinate sub-rectangle for a
// zoomed high-resolution crop on action='screenshot'.
type ScreenshotRegion struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// GroundingConfig mirrors Hoxi's user-selected BYOK vision grounding config
// (~/.hoxi/computer-grounding.json). Never silently falls back to an unselected
// provider/model.
type GroundingConfig struct {
	Enabled    bool   `json:"enabled"`
	ProviderID string `json:"providerID,omitempty"`
	ModelID    string `json:"modelID,omitempty"`
	BaseURL    string `json:"baseURL,omitempty"`
	NPM        string `json:"npm,omitempty"`
	Refine     bool   `json:"refine"`
}

type BrowserLocateResult struct {
	Found      bool              `json:"found"`
	X          float64           `json:"x,omitempty"`
	Y          float64           `json:"y,omitempty"`
	Box        *ScreenshotRegion `json:"box,omitempty"`
	Confidence float64           `json:"confidence,omitempty"`
	Refined    bool              `json:"refined,omitempty"`
	ProviderID string            `json:"providerID"`
	ModelID    string            `json:"modelID"`
}

const browserGroundingConfigFilename = "computer-grounding.json"

// SetLLMClient injects the gateway's provider-backed llm.Client for explicit
// BYOK visual grounding in hoxi_browser (locate / target).
func (s *Service) SetLLMClient(client llm.Client) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.llmClient = client
	s.mu.Unlock()
}

// SetGroundingConfigOverride overrides disk-backed grounding config (used by
// tests and callers with an explicit runtime config).
func (s *Service) SetGroundingConfigOverride(cfg *GroundingConfig) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if cfg == nil {
		s.groundingOverride = nil
	} else {
		cp := *cfg
		s.groundingOverride = &cp
	}
	s.mu.Unlock()
}

func (s *Service) loadGroundingConfig() GroundingConfig {
	if s != nil {
		s.mu.Lock()
		ov := s.groundingOverride
		s.mu.Unlock()
		if ov != nil {
			return *ov
		}
	}
	path := hoxipaths.Join(browserGroundingConfigFilename)
	if path == "" {
		return GroundingConfig{Refine: true}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return GroundingConfig{Refine: true}
	}
	var cfg GroundingConfig
	if json.Unmarshal(raw, &cfg) != nil {
		return GroundingConfig{Refine: true}
	}
	return cfg
}

func (s *Service) resolveBrowserGrounding() (llm.Client, llm.Target, GroundingConfig, error) {
	if s == nil {
		return nil, llm.Target{}, GroundingConfig{}, errors.New("grounding_model_unavailable")
	}
	s.mu.Lock()
	client := s.llmClient
	s.mu.Unlock()
	cfg := s.loadGroundingConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.ProviderID) == "" || strings.TrimSpace(cfg.ModelID) == "" ||
		strings.EqualFold(strings.TrimSpace(cfg.ProviderID), "auto") || strings.EqualFold(strings.TrimSpace(cfg.ModelID), "auto") {
		return nil, llm.Target{}, cfg, errors.New("grounding_model_not_configured: configure a BYOK vision grounding model in Settings before using locate/target")
	}
	if client == nil {
		return nil, llm.Target{}, cfg, errors.New("grounding_model_unavailable")
	}
	target := client.Resolve(cfg.ProviderID, cfg.ModelID, cfg.BaseURL, cfg.NPM)
	if !target.Ready() || target.ProviderID != cfg.ProviderID || target.ModelID != cfg.ModelID {
		return nil, llm.Target{}, cfg, errors.New("grounding_model_unavailable")
	}
	return client, target, cfg, nil
}

func validateRegion(r *ScreenshotRegion) error {
	if r == nil {
		return nil
	}
	for _, v := range []float64{r.X, r.Y, r.Width, r.Height} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("region coordinates must be finite numbers")
		}
	}
	if r.X < 0 || r.Y < 0 || r.Width < 16 || r.Height < 16 || r.Width > 4096 || r.Height > 4096 ||
		r.X+r.Width > 16384 || r.Y+r.Height > 16384 {
		return errors.New("region must have x,y >= 0 and width,height between 16 and 4096")
	}
	return nil
}

type pageViewportMetrics struct {
	Width   float64 `json:"w"`
	Height  float64 `json:"h"`
	ScrollX float64 `json:"sx"`
	ScrollY float64 `json:"sy"`
}

func (sc *scope) viewportMetrics(ctx context.Context) (pageViewportMetrics, error) {
	var m pageViewportMetrics
	err := sc.withTab(ctx, chromedp.Evaluate(`({w:window.innerWidth||1280,h:window.innerHeight||800,sx:window.scrollX||0,sy:window.scrollY||0})`, &m))
	if err != nil {
		return pageViewportMetrics{Width: float64(max(sc.width, 1)), Height: float64(max(sc.height, 1))}, err
	}
	if m.Width < 1 {
		m.Width = float64(max(sc.width, 1))
	}
	if m.Height < 1 {
		m.Height = float64(max(sc.height, 1))
	}
	return m, nil
}

// captureRegion captures a crisp high-resolution zoomed crop of a viewport
// sub-rectangle using CDP Page.captureScreenshot clip with 2x scale when within
// a 4MP pixel budget.
func (sc *scope) captureRegion(ctx context.Context, r ScreenshotRegion) ([]byte, ScreenshotRegion, error) {
	sc.clearOutline()
	vp, _ := sc.viewportMetrics(ctx)
	clamped := clampRegionToViewport(r, vp.Width, vp.Height)
	if clamped.Width < 4 || clamped.Height < 4 {
		return nil, clamped, actionConflictError{msg: "screenshot region lies outside the visible viewport"}
	}
	scale := 2.0
	if clamped.Width*scale*clamped.Height*scale > 4194304 {
		scale = 1.0
	}
	var img []byte
	err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		var cErr error
		img, cErr = page.CaptureScreenshot().
			WithFormat(page.CaptureScreenshotFormatJpeg).
			WithQuality(85).
			WithCaptureBeyondViewport(true).
			WithClip(&page.Viewport{
				X:      vp.ScrollX + clamped.X,
				Y:      vp.ScrollY + clamped.Y,
				Width:  clamped.Width,
				Height: clamped.Height,
				Scale:  scale,
			}).Do(tctx)
		return cErr
	}))
	return img, clamped, err
}

func clampRegionToViewport(r ScreenshotRegion, vw, vh float64) ScreenshotRegion {
	x0 := math.Max(0, math.Min(vw, r.X))
	y0 := math.Max(0, math.Min(vh, r.Y))
	x1 := math.Max(x0, math.Min(vw, r.X+r.Width))
	y1 := math.Max(y0, math.Min(vh, r.Y+r.Height))
	return ScreenshotRegion{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}
}

func cropJPEGBytes(raw []byte, vw, vh float64, region ScreenshotRegion) ([]byte, ScreenshotRegion, error) {
	src, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, region, err
	}
	b := src.Bounds()
	imgW, imgH := b.Dx(), b.Dy()
	if imgW < 1 || imgH < 1 {
		return nil, region, errors.New("empty screenshot image")
	}
	if vw <= 0 {
		vw = float64(imgW)
	}
	if vh <= 0 {
		vh = float64(imgH)
	}
	clamped := clampRegionToViewport(region, vw, vh)
	if clamped.Width < 4 || clamped.Height < 4 {
		return nil, clamped, actionConflictError{msg: "screenshot region lies outside the visible viewport"}
	}
	sx := float64(imgW) / vw
	sy := float64(imgH) / vh
	x0 := max(0, min(imgW-1, int(math.Floor(clamped.X*sx))))
	y0 := max(0, min(imgH-1, int(math.Floor(clamped.Y*sy))))
	x1 := max(x0+1, min(imgW, int(math.Ceil((clamped.X+clamped.Width)*sx))))
	y1 := max(y0+1, min(imgH, int(math.Ceil((clamped.Y+clamped.Height)*sy))))
	dst := image.NewRGBA(image.Rect(0, 0, x1-x0, y1-y0))
	draw.Draw(dst, dst.Bounds(), src, image.Point{X: b.Min.X + x0, Y: b.Min.Y + y0}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, clamped, err
	}
	return buf.Bytes(), clamped, nil
}

// collectSensitiveFieldBoxesJS finds visible password/secret/OTP/card input
// bounding boxes across the main document and open Shadow DOM so visual
// grounding masks them out before calling any vision model and refuses to
// target them automatically.
const collectSensitiveFieldBoxesJS = `(()=>{
 const RE = /(passw|pwd|secret|token|apikey|api_key|private.?key|access.?key|auth.?token|bearer|otp|totp|cvv|cvc|ssn|\bpin\b|credit.?card|card.?number)/i;
 const boxes = [];
 const walk = (root, depth) => {
  if (!root || depth > 5) return;
  const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
  for (let i = 0; i < all.length; i++) {
   const el = all[i];
   if (el.shadowRoot) walk(el.shadowRoot, depth + 1);
   if (el.localName !== "input" && el.localName !== "textarea") continue;
   const tp = (el.type || "").toLowerCase();
   const ac = (el.getAttribute?.("autocomplete") || "").toLowerCase();
   const hint = [el.name, el.id, el.getAttribute?.("aria-label"), el.getAttribute?.("placeholder")].filter(Boolean).join(" ");
   const sensitive = tp === "password" || ac.includes("password") || ac.includes("one-time-code") || ac.includes("cc-") || RE.test(hint);
   if (!sensitive) continue;
   const r = el.getBoundingClientRect();
   if (r.width >= 1 && r.height >= 1) {
    boxes.push({ x: r.left, y: r.top, width: r.width, height: r.height });
   }
  }
 };
 walk(document, 0);
 return boxes;
})()`

const maxSensitiveFrames = 24

func shiftAndClipFrameBox(b ScreenshotRegion, frameBox ScreenshotRegion) (ScreenshotRegion, bool) {
	if b.Width < 1 || b.Height < 1 {
		return ScreenshotRegion{}, false
	}
	shifted := ScreenshotRegion{
		X:      frameBox.X + b.X,
		Y:      frameBox.Y + b.Y,
		Width:  b.Width,
		Height: b.Height,
	}
	if frameBox.Width <= 0 || frameBox.Height <= 0 {
		return shifted, true
	}
	x0 := math.Max(frameBox.X, shifted.X)
	y0 := math.Max(frameBox.Y, shifted.Y)
	x1 := math.Min(frameBox.X+frameBox.Width, shifted.X+shifted.Width)
	y1 := math.Min(frameBox.Y+frameBox.Height, shifted.Y+shifted.Height)
	if x1-x0 < 1 || y1-y0 < 1 {
		return ScreenshotRegion{}, false
	}
	return ScreenshotRegion{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}, true
}

func collectChildFrameSensitiveBoxes(ctx context.Context) ([]ScreenshotRegion, error) {
	tree, err := page.GetFrameTree().Do(ctx)
	if err != nil {
		return nil, err
	}
	if tree == nil || len(tree.ChildFrames) == 0 {
		return nil, nil
	}
	var boxes []ScreenshotRegion
	inspected := 0
	var walk func(nodes []*page.FrameTree, parentBox ScreenshotRegion)
	walk = func(nodes []*page.FrameTree, parentBox ScreenshotRegion) {
		for _, node := range nodes {
			if node == nil || node.Frame == nil {
				continue
			}
			owner, _, oErr := dom.GetFrameOwner(node.Frame.ID).Do(ctx)
			if oErr != nil || owner == 0 {
				continue
			}
			relBox, visible, _ := frameOwnerViewportBox(ctx, owner)
			if !visible {
				continue
			}
			absBox, keep := shiftAndClipFrameBox(relBox, parentBox)
			if !keep {
				continue
			}
			if inspected >= maxSensitiveFrames {
				boxes = append(boxes, absBox)
				continue
			}
			inspected++
			worldID, wErr := page.CreateIsolatedWorld(node.Frame.ID).WithWorldName(hoxiRefWorldName).Do(ctx)
			if wErr != nil || worldID == 0 {
				// Fail closed for uninspectable visible child frames (e.g., cross-origin OOPIFs).
				boxes = append(boxes, absBox)
				continue
			}
			rem, exp, eErr := cdpruntime.Evaluate(collectSensitiveFieldBoxesJS).
				WithContextID(worldID).
				WithReturnByValue(true).
				Do(ctx)
			var frameBoxes []ScreenshotRegion
			if eErr != nil || exp != nil || rem == nil || len(rem.Value) == 0 || json.Unmarshal(rem.Value, &frameBoxes) != nil {
				boxes = append(boxes, absBox)
				continue
			}
			for _, fb := range frameBoxes {
				if clipped, ok := shiftAndClipFrameBox(fb, absBox); ok {
					boxes = append(boxes, clipped)
				}
			}
			if axBoxes, axErr := collectAXSensitiveFieldBoxes(ctx, node.Frame.ID, &absBox); axErr != nil {
				boxes = append(boxes, absBox)
				continue
			} else {
				boxes = append(boxes, axBoxes...)
			}
			if len(node.ChildFrames) > 0 {
				walk(node.ChildFrames, absBox)
			}
		}
	}
	walk(tree.ChildFrames, ScreenshotRegion{})
	return boxes, nil
}

func (sc *scope) sensitiveFieldBoxes(ctx context.Context) ([]ScreenshotRegion, error) {
	var boxes []ScreenshotRegion
	err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		var mainBoxes []ScreenshotRegion
		if err := chromedp.Evaluate(collectSensitiveFieldBoxesJS, &mainBoxes).Do(tctx); err != nil {
			return err
		}
		boxes = append(boxes, mainBoxes...)
		frameBoxes, err := collectChildFrameSensitiveBoxes(tctx)
		if err != nil {
			return err
		}
		boxes = append(boxes, frameBoxes...)
		axBoxes, err := collectAXSensitiveFieldBoxes(tctx, "", nil)
		if err != nil {
			return err
		}
		boxes = append(boxes, axBoxes...)
		return nil
	}))
	if err != nil {
		return nil, errors.New("secure_field_mask_unavailable")
	}
	return boxes, nil
}

func maskBoxesInJPEG(raw []byte, view ScreenshotRegion, boxes []ScreenshotRegion) ([]byte, error) {
	var hit []ScreenshotRegion
	for _, bx := range boxes {
		if bx.Width > 0 && bx.Height > 0 &&
			bx.X < view.X+view.Width && bx.X+bx.Width > view.X &&
			bx.Y < view.Y+view.Height && bx.Y+bx.Height > view.Y {
			hit = append(hit, bx)
		}
	}
	if len(hit) == 0 {
		return raw, nil
	}
	src, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("secure_field_mask_unavailable")
	}
	sb := src.Bounds()
	imgW, imgH := sb.Dx(), sb.Dy()
	if imgW < 1 || imgH < 1 || view.Width <= 0 || view.Height <= 0 {
		return nil, errors.New("secure_field_mask_unavailable")
	}
	canvas := image.NewRGBA(image.Rect(0, 0, imgW, imgH))
	draw.Draw(canvas, canvas.Bounds(), src, sb.Min, draw.Src)
	sx := float64(imgW) / view.Width
	sy := float64(imgH) / view.Height
	black := image.NewUniform(color.RGBA{R: 0, G: 0, B: 0, A: 255})
	for _, bx := range hit {
		x0 := max(0, min(imgW, int(math.Floor((bx.X-view.X)*sx))-2))
		y0 := max(0, min(imgH, int(math.Floor((bx.Y-view.Y)*sy))-2))
		x1 := max(x0, min(imgW, int(math.Ceil((bx.X+bx.Width-view.X)*sx))+2))
		y1 := max(y0, min(imgH, int(math.Ceil((bx.Y+bx.Height-view.Y)*sy))+2))
		draw.Draw(canvas, image.Rect(x0, y0, x1, y1), black, image.Point{}, draw.Src)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 85}); err != nil {
		return nil, errors.New("secure_field_mask_unavailable")
	}
	return buf.Bytes(), nil
}

func pointHitsSensitiveBox(x, y float64, boxes []ScreenshotRegion) bool {
	for _, bx := range boxes {
		if x >= bx.X-2 && x <= bx.X+bx.Width+2 && y >= bx.Y-2 && y <= bx.Y+bx.Height+2 {
			return true
		}
	}
	return false
}

type groundingPageOps struct {
	viewportMetrics func(context.Context) (pageViewportMetrics, error)
	capture         func(context.Context) ([]byte, error)
	captureRegion   func(context.Context, ScreenshotRegion) ([]byte, ScreenshotRegion, error)
	sensitiveBoxes  func(context.Context) ([]ScreenshotRegion, error)
}

func (sc *scope) performLocate(ctx context.Context, description string, refineOverride *bool) (BrowserLocateResult, error) {
	return sc.performLocateWithOps(ctx, description, refineOverride, groundingPageOps{
		viewportMetrics: sc.viewportMetrics,
		capture:         sc.capture,
		captureRegion:   sc.captureRegion,
		sensitiveBoxes:  sc.sensitiveFieldBoxes,
	})
}

func (sc *scope) performLocateWithOps(ctx context.Context, description string, refineOverride *bool, ops groundingPageOps) (BrowserLocateResult, error) {
	desc := strings.TrimSpace(description)
	if desc == "" || len(desc) > 256 {
		return BrowserLocateResult{}, actionConflictError{msg: "target visual description must be 1..256 characters"}
	}
	client, target, cfg, err := sc.service.resolveBrowserGrounding()
	if err != nil {
		return BrowserLocateResult{}, actionConflictError{msg: err.Error()}
	}
	vp, err := ops.viewportMetrics(ctx)
	if err != nil {
		return BrowserLocateResult{}, err
	}
	rawShot, err := ops.capture(ctx)
	if err != nil {
		return BrowserLocateResult{}, err
	}
	sensBoxes, err := ops.sensitiveBoxes(ctx)
	if err != nil {
		return BrowserLocateResult{}, actionConflictError{msg: "secure_field_mask_unavailable"}
	}
	fullView := ScreenshotRegion{X: 0, Y: 0, Width: vp.Width, Height: vp.Height}
	maskedFull, err := maskBoxesInJPEG(rawShot, fullView, sensBoxes)
	if err != nil {
		return BrowserLocateResult{}, actionConflictError{msg: err.Error()}
	}

	coarse, err := queryBrowserGrounder(ctx, client, target, base64.StdEncoding.EncodeToString(maskedFull), desc, false)
	if err != nil {
		return BrowserLocateResult{}, actionConflictError{msg: err.Error()}
	}
	out := BrowserLocateResult{
		Found:      coarse.found,
		Confidence: coarse.confidence,
		ProviderID: target.ProviderID,
		ModelID:    target.ModelID,
	}
	if !coarse.found {
		return out, nil
	}

	vx := clampFloat(coarse.x/1000.0*vp.Width, 0, vp.Width)
	vy := clampFloat(coarse.y/1000.0*vp.Height, 0, vp.Height)
	var box *ScreenshotRegion
	if coarse.box != nil {
		box = &ScreenshotRegion{
			X:      coarse.box[0] / 1000.0 * vp.Width,
			Y:      coarse.box[1] / 1000.0 * vp.Height,
			Width:  math.Max(1, (coarse.box[2]-coarse.box[0])/1000.0*vp.Width),
			Height: math.Max(1, (coarse.box[3]-coarse.box[1])/1000.0*vp.Height),
		}
	}

	wantRefine := cfg.Refine
	if refineOverride != nil {
		wantRefine = *refineOverride
	}
	if wantRefine && (vp.Width >= 600 || vp.Height >= 450) {
		crop := buildBrowserRefineCrop(vp.Width, vp.Height, vx, vy)
		cropBytes, actualCrop, cErr := ops.captureRegion(ctx, crop)
		if cErr == nil && len(cropBytes) > 0 {
			liveSens, sErr := ops.sensitiveBoxes(ctx)
			if sErr != nil {
				return BrowserLocateResult{}, actionConflictError{msg: "secure_field_mask_unavailable"}
			}
			maskedCrop, mErr := maskBoxesInJPEG(cropBytes, actualCrop, liveSens)
			if mErr != nil {
				return BrowserLocateResult{}, actionConflictError{msg: "secure_field_mask_unavailable"}
			}
			sensBoxes = append(sensBoxes, liveSens...)
			if fine, fErr := queryBrowserGrounder(ctx, client, target, base64.StdEncoding.EncodeToString(maskedCrop), desc, true); fErr == nil && fine.found {
				vx = clampFloat(actualCrop.X+fine.x/1000.0*actualCrop.Width, actualCrop.X, actualCrop.X+actualCrop.Width)
				vy = clampFloat(actualCrop.Y+fine.y/1000.0*actualCrop.Height, actualCrop.Y, actualCrop.Y+actualCrop.Height)
				out.Refined = true
				if fine.confidence > 0 {
					out.Confidence = fine.confidence
				}
				if fine.box != nil {
					box = &ScreenshotRegion{
						X:      actualCrop.X + fine.box[0]/1000.0*actualCrop.Width,
						Y:      actualCrop.Y + fine.box[1]/1000.0*actualCrop.Height,
						Width:  math.Max(1, (fine.box[2]-fine.box[0])/1000.0*actualCrop.Width),
						Height: math.Max(1, (fine.box[3]-fine.box[1])/1000.0*actualCrop.Height),
					}
				}
			}
		}
	}

	if pointHitsSensitiveBox(vx, vy, sensBoxes) {
		return BrowserLocateResult{}, actionConflictError{msg: "secure_field_requires_manual_input: located target overlaps a password or sensitive field"}
	}
	out.X = math.Round(vx*10) / 10
	out.Y = math.Round(vy*10) / 10
	out.Box = box
	return out, nil
}

func buildBrowserRefineCrop(vw, vh, cx, cy float64) ScreenshotRegion {
	cw := math.Min(vw, math.Max(260, math.Min(560, vw*0.36)))
	ch := math.Min(vh, math.Max(200, math.Min(420, vh*0.36)))
	x0 := clampFloat(cx-cw/2, 0, math.Max(0, vw-cw))
	y0 := clampFloat(cy-ch/2, 0, math.Max(0, vh-ch))
	return ScreenshotRegion{X: x0, Y: y0, Width: cw, Height: ch}
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type parsedBrowserGround struct {
	found      bool
	x, y       float64
	box        *[4]float64
	confidence float64
}

var (
	browserGroundPointRe = regexp.MustCompile(`<point>\s*(-?\d+(?:\.\d+)?)\s*[, ]\s*(-?\d+(?:\.\d+)?)\s*</point>`)
	browserGroundBoxRe   = regexp.MustCompile(`\[\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*\]`)
	browserGroundPairRe  = regexp.MustCompile(`\(\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*\)`)
)

func queryBrowserGrounder(ctx context.Context, client llm.Client, target llm.Target, imgB64, desc string, isZoom bool) (parsedBrowserGround, error) {
	scopeHint := "browser viewport"
	if isZoom {
		scopeHint = "zoomed high-resolution crop of the target browser region"
	}
	prompt := fmt.Sprintf(
		"You are a precise web UI visual grounding model. Locate the exact clickable center of the requested target in this %s.\n"+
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
		return parsedBrowserGround{}, fmt.Errorf("grounding_request_failed: %w", err)
	}
	parsed, ok := parseBrowserGroundResponse(raw)
	if !ok {
		return parsedBrowserGround{}, errors.New("grounding_invalid_response")
	}
	return parsed, nil
}

func normGroundPair(x, y float64) (float64, float64, bool) {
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

func normGroundBox(v0, v1, v2, v3 float64) (*[4]float64, bool) {
	for _, v := range []float64{v0, v1, v2, v3} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return nil, false
		}
	}
	if v0 <= 1 && v1 <= 1 && v2 <= 1 && v3 <= 1 && (v2 > 0 || v3 > 0) {
		v0, v1, v2, v3 = v0*1000, v1*1000, v2*1000, v3*1000
	}
	if v0 > 1000 || v1 > 1000 || v2 > 1000 || v3 > 1000 || v2 <= v0 || v3 <= v1 {
		return nil, false
	}
	b := [4]float64{v0, v1, v2, v3}
	return &b, true
}

func parseBrowserGroundResponse(raw string) (parsedBrowserGround, bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)
	if trimmed == "" {
		return parsedBrowserGround{}, false
	}
	if s := strings.IndexByte(trimmed, '{'); s >= 0 {
		if e := strings.LastIndexByte(trimmed, '}'); e > s {
			var obj struct {
				Found      *bool     `json:"found"`
				X          *float64  `json:"x"`
				Y          *float64  `json:"y"`
				Point      []float64 `json:"point"`
				Box        []float64 `json:"box"`
				BBox       []float64 `json:"bbox"`
				Confidence float64   `json:"confidence"`
			}
			if json.Unmarshal([]byte(trimmed[s:e+1]), &obj) == nil {
				if obj.Found != nil && !*obj.Found {
					return parsedBrowserGround{found: false}, true
				}
				conf := obj.Confidence
				if conf > 1 && conf <= 100 {
					conf /= 100
				}
				conf = clampFloat(conf, 0, 1)
				var box *[4]float64
				rb := obj.Box
				if len(rb) != 4 {
					rb = obj.BBox
				}
				if len(rb) == 4 {
					if b, ok := normGroundBox(rb[0], rb[1], rb[2], rb[3]); ok {
						box = b
					}
				}
				if obj.X != nil && obj.Y != nil {
					if x, y, ok := normGroundPair(*obj.X, *obj.Y); ok {
						return parsedBrowserGround{found: true, x: x, y: y, box: box, confidence: conf}, true
					}
				}
				if len(obj.Point) == 2 {
					if x, y, ok := normGroundPair(obj.Point[0], obj.Point[1]); ok {
						return parsedBrowserGround{found: true, x: x, y: y, box: box, confidence: conf}, true
					}
				}
				if box != nil {
					return parsedBrowserGround{found: true, x: (box[0] + box[2]) / 2, y: (box[1] + box[3]) / 2, box: box, confidence: conf}, true
				}
			}
		}
	}
	for _, re := range []*regexp.Regexp{browserGroundPointRe, browserGroundPairRe} {
		if m := re.FindStringSubmatch(trimmed); len(m) == 3 {
			fx, e1 := strconv.ParseFloat(m[1], 64)
			fy, e2 := strconv.ParseFloat(m[2], 64)
			if e1 == nil && e2 == nil {
				if x, y, ok := normGroundPair(fx, fy); ok {
					return parsedBrowserGround{found: true, x: x, y: y}, true
				}
			}
		}
	}
	if m := browserGroundBoxRe.FindStringSubmatch(trimmed); len(m) == 5 {
		v0, e0 := strconv.ParseFloat(m[1], 64)
		v1, e1 := strconv.ParseFloat(m[2], 64)
		v2, e2 := strconv.ParseFloat(m[3], 64)
		v3, e3 := strconv.ParseFloat(m[4], 64)
		if e0 == nil && e1 == nil && e2 == nil && e3 == nil {
			if b, ok := normGroundBox(v0, v1, v2, v3); ok {
				return parsedBrowserGround{found: true, x: (b[0] + b[2]) / 2, y: (b[1] + b[3]) / 2, box: b}, true
			}
		}
	}
	if strings.Contains(strings.ToLower(trimmed), "not found") || strings.Contains(strings.ToLower(trimmed), "not visible") {
		return parsedBrowserGround{found: false}, true
	}
	return parsedBrowserGround{}, false
}
