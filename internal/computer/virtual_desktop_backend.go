package computer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

type virtualDesktopBackend struct {
	runtimeName       string
	runtimePath       string
	containerID       string
	image             string
	width             int
	height            int
	workspaceMounted  bool
	workspaceReadOnly bool
	networkDisabled   bool
}

const (
	vdMaxDriverStdout = 24 << 20
	vdMaxDriverStderr = 64 << 10
)

type limitedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	remain := l.max - l.buf.Len()
	if remain <= 0 {
		l.overflow = true
		return len(p), nil
	}
	if len(p) > remain {
		l.overflow = true
		_, _ = l.buf.Write(p[:remain])
		return len(p), nil
	}
	return l.buf.Write(p)
}

func (v *virtualDesktopBackend) callDriver(ctx context.Context, req map[string]any, out any) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	cmd := subproc.CommandContext(ctx, v.runtimePath, "exec", "-i", v.containerID, "python3", "/opt/hoxi/vdesktop_driver.py")
	cmd.Stdin = bytes.NewReader(payload)
	stdout := &limitedBuffer{max: vdMaxDriverStdout}
	stderr := &limitedBuffer{max: vdMaxDriverStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("virtual_desktop_driver_unavailable")
	}
	if stdout.overflow {
		return errors.New("capture_exceeds_budget")
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.buf.Bytes()), out); err != nil {
		return errors.New("virtual_desktop_driver_invalid_response")
	}
	return nil
}

func (v *virtualDesktopBackend) Permissions(ctx context.Context, _ string) (Permissions, error) {
	return Permissions{
		Supported:         true,
		Platform:          "linux",
		Accessibility:     true,
		ScreenRecording:   true,
		ForegroundOnly:    false,
		SemanticSupported: true,
		BackgroundInput:   true,
	}, ctx.Err()
}

func (v *virtualDesktopBackend) Apps(_ context.Context) ([]App, error) {
	return nil, nil
}

func (v *virtualDesktopBackend) Alive(ctx context.Context, _ App) error {
	out, err := subproc.CommandContext(ctx, v.runtimePath, "inspect", "-f", "{{.State.Running}}", v.containerID).Output()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return errors.New("target_app_changed")
	}
	return nil
}

func scaleVirtualDesktopJPEG(b64 string) (string, int, int, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) == 0 {
		return "", 0, 0, errors.New("screen_capture_unavailable")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", 0, 0, errors.New("screen_capture_unavailable")
	}
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	if w < 1 || h < 1 {
		return "", 0, 0, errors.New("screen_capture_unavailable")
	}
	if w <= 1600 && h <= 1600 {
		return b64, w, h, nil
	}
	scale := 1600.0 / float64(max(w, h))
	nw := max(1, int(math.Round(float64(w)*scale)))
	nh := max(1, int(math.Round(float64(h)*scale)))
	scaled := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := sb.Min.Y + min(h-1, int(float64(y)/scale))
		for x := 0; x < nw; x++ {
			sx := sb.Min.X + min(w-1, int(float64(x)/scale))
			scaled.Set(x, y, src.At(sx, sy))
		}
	}
	encoded, ok := encodeBase64JPEG(scaled, annotateJPEGQual)
	if !ok {
		return "", 0, 0, errors.New("screen_capture_unavailable")
	}
	return encoded, nw, nh, nil
}

func (v *virtualDesktopBackend) Inspect(ctx context.Context, app App, wanted string, capture bool) (Snapshot, error) {
	var resp struct {
		Windows          []Window  `json:"windows"`
		WindowID         string    `json:"windowID"`
		Elements         []Element `json:"elements"`
		ElementsComplete bool      `json:"elementsComplete"`
		Image            string    `json:"image"`
		Error            string    `json:"error"`
	}
	if err := v.callDriver(ctx, map[string]any{
		"operation": "inspect",
		"windowID":  wanted,
		"capture":   capture,
	}, &resp); err != nil {
		return Snapshot{}, err
	}
	if resp.Error != "" {
		if resp.Error == "no_visible_target_window" {
			return Snapshot{}, errNoVisibleTargetWindow
		}
		return Snapshot{}, errors.New(resp.Error)
	}
	snap := Snapshot{
		App:              app,
		Windows:          resp.Windows,
		WindowID:         resp.WindowID,
		Elements:         resp.Elements,
		ElementsComplete: resp.ElementsComplete,
	}
	if snap.Elements == nil {
		snap.Elements = []Element{}
	}
	if capture && resp.Image != "" {
		img, w, h, err := scaleVirtualDesktopJPEG(resp.Image)
		if err != nil {
			return Snapshot{}, err
		}
		snap.Image = img
		snap.Width = w
		snap.Height = h
	}
	return snap, nil
}

func (v *virtualDesktopBackend) CaptureRegion(ctx context.Context, _ App, window Window, region Rect, _ time.Time) (string, int, int, error) {
	var resp struct {
		Image string `json:"image"`
		Error string `json:"error"`
	}
	if err := v.callDriver(ctx, map[string]any{
		"operation":    "capture_region",
		"windowBounds": window.Bounds,
		"region":       region,
	}, &resp); err != nil {
		return "", 0, 0, err
	}
	if resp.Error != "" {
		return "", 0, 0, errors.New(resp.Error)
	}
	return scaleVirtualDesktopJPEG(resp.Image)
}

func (v *virtualDesktopBackend) SemanticInput(ctx context.Context, _ App, _ Window, element Element, action Action) error {
	if strings.TrimSpace(action.ImagePath) != "" {
		return errors.New("clipboard_image_paste_unsupported_on_platform")
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := v.callDriver(ctx, map[string]any{
		"operation": "semantic_input",
		"element":   element,
		"action":    action,
	}, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		if resp.Error == "semantic_action_unsupported" {
			return ErrSemanticUnsupported
		}
		return errors.New(resp.Error)
	}
	return nil
}

func (v *virtualDesktopBackend) BackgroundInput(ctx context.Context, app App, window Window, _ Element, action Action) error {
	return v.Input(ctx, app, window, action)
}

func (v *virtualDesktopBackend) Input(ctx context.Context, _ App, window Window, action Action) error {
	if strings.TrimSpace(action.ImagePath) != "" {
		return errors.New("clipboard_image_paste_unsupported_on_platform")
	}
	payload := map[string]any{
		"operation":    "input",
		"windowID":     window.ID,
		"windowBounds": window.Bounds,
		"action":       action,
	}
	if len(action.Modifiers) > 0 {
		chord, err := ParseModifiers(action.Modifiers)
		if err != nil {
			return err
		}
		var mods []string
		if chord.Control {
			mods = append(mods, "Control_L")
		}
		if chord.Alt {
			mods = append(mods, "Alt_L")
		}
		if chord.Shift {
			mods = append(mods, "Shift_L")
		}
		if chord.Meta {
			mods = append(mods, "Super_L")
		}
		payload["x11Modifiers"] = mods
	}
	if action.Action == "key" {
		chord, err := ParseKey(action.Key)
		if err != nil {
			return err
		}
		sym, ok := mapDOMKeyToX11(chord)
		if !ok {
			return errors.New("unsupported_key")
		}
		payload["x11Key"] = sym
	}
	if action.Action == "type" && action.Key != "" {
		chord, err := ParseKey(action.Key)
		if err != nil {
			return err
		}
		sym, ok := mapDOMKeyToX11(chord)
		if !ok {
			return errors.New("unsupported_key")
		}
		payload["x11TrailingKey"] = sym
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := v.callDriver(ctx, payload, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

func (v *virtualDesktopBackend) RecognizeWindowText(ctx context.Context, _ App, window Window, imageB64 string) ([]OCRTextBox, error) {
	raw, err := base64.StdEncoding.DecodeString(imageB64)
	if err != nil || len(raw) == 0 {
		return nil, nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return nil, nil
	}
	var resp struct {
		TSV   string `json:"tsv"`
		Error string `json:"error"`
	}
	if err := v.callDriver(ctx, map[string]any{
		"operation": "ocr",
		"image":     imageB64,
	}, &resp); err != nil || resp.Error != "" || resp.TSV == "" {
		return nil, nil
	}
	return parseTesseractTSV(resp.TSV, cfg.Width, cfg.Height, window.Bounds.Width, window.Bounds.Height), nil
}

func (v *virtualDesktopBackend) LaunchApp(ctx context.Context, argv []string) (int, error) {
	var resp struct {
		PID   int    `json:"pid"`
		Error string `json:"error"`
	}
	if err := v.callDriver(ctx, map[string]any{
		"operation": "launch_app",
		"argv":      argv,
	}, &resp); err != nil {
		return 0, err
	}
	if resp.Error != "" {
		return 0, errors.New(resp.Error)
	}
	return resp.PID, nil
}
