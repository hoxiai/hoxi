//go:build linux

package computer

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

type nativeBackend struct{}

func linuxHasGraphicalSession() bool {
	return strings.TrimSpace(os.Getenv("DISPLAY")) != "" || strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
}

func linuxHasCaptureTool() bool {
	if strings.TrimSpace(os.Getenv("DISPLAY")) != "" {
		if _, err := exec.LookPath("import"); err == nil {
			return true
		}
	}
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		if _, err := exec.LookPath("grim"); err == nil {
			return true
		}
	}
	return false
}

func (nativeBackend) Permissions(ctx context.Context, _ string) (Permissions, error) {
	gui := linuxHasGraphicalSession()
	atspiReady := false
	if gui {
		if conn, err := dialATSPI(ctx); err == nil {
			atspiReady = true
			_ = conn.Close()
		}
	}
	captureReady := gui && linuxHasCaptureTool()
	return Permissions{
		Supported:         gui,
		Platform:          "linux",
		Accessibility:     atspiReady,
		ScreenRecording:   captureReady,
		ForegroundOnly:    false,
		SemanticSupported: atspiReady,
		BackgroundInput:   false,
	}, ctx.Err()
}

func (nativeBackend) Apps(ctx context.Context) ([]App, error) {
	return atspiApps(ctx)
}

func (nativeBackend) appForPID(ctx context.Context, pid int) (App, error) {
	if err := ctx.Err(); err != nil {
		return App{}, err
	}
	return linuxProcessApp(pid)
}

func (nativeBackend) Inspect(ctx context.Context, app App, wanted string, capture bool) (Snapshot, error) {
	conn, err := dialATSPI(ctx)
	if err != nil {
		return Snapshot{}, errors.New("accessibility_inspection_unavailable")
	}
	defer conn.Close()

	entries := atspiFindAppWindows(ctx, conn, app.PID)
	if len(entries) == 0 {
		return Snapshot{}, errNoVisibleTargetWindow
	}
	snap := Snapshot{
		App:      app,
		Windows:  make([]Window, 0, len(entries)),
		Elements: []Element{},
	}
	var selected *atspiWindowEntry
	for i := range entries {
		snap.Windows = append(snap.Windows, entries[i].Window)
		if selected == nil && (wanted == "" || wanted == entries[i].Window.ID) {
			selected = &entries[i]
		}
	}
	if selected == nil {
		return Snapshot{}, errNoVisibleTargetWindow
	}
	snap.WindowID = selected.Window.ID
	elems, complete := atspiWalkWindow(ctx, conn, *selected)
	snap.Elements = elems
	snap.ElementsComplete = complete

	if capture {
		b64, w, h, cErr := captureLinuxWindow(ctx, app.PID, selected.Window)
		if cErr != nil {
			return Snapshot{}, cErr
		}
		snap.Image = b64
		snap.Width = w
		snap.Height = h
	}
	return snap, nil
}

func (nativeBackend) SemanticInput(ctx context.Context, app App, _ Window, element Element, action Action) error {
	conn, err := dialATSPI(ctx)
	if err != nil {
		return ErrSemanticUnsupported
	}
	defer conn.Close()
	return atspiSemanticAction(ctx, conn, app, element, action)
}

func findX11WindowID(ctx context.Context, pid int, win Window) (string, error) {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
		return "", errors.New("x11_display_required")
	}
	xdotool, err := exec.LookPath("xdotool")
	if err != nil {
		return "", errors.New("xdotool_not_installed")
	}
	out, err := subproc.CommandContext(ctx, xdotool, "search", "--onlyvisible", "--pid", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", errNoVisibleTargetWindow
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return "", errNoVisibleTargetWindow
	}
	bestID := ids[0]
	for _, id := range ids {
		geomOut, gErr := subproc.CommandContext(ctx, xdotool, "getwindowgeometry", "--shell", id).Output()
		if gErr != nil {
			continue
		}
		var gx, gy, gw, gh float64
		for _, line := range strings.Split(string(geomOut), "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				n, _ := strconv.ParseFloat(v, 64)
				switch k {
				case "X":
					gx = n
				case "Y":
					gy = n
				case "WIDTH":
					gw = n
				case "HEIGHT":
					gh = n
				}
			}
		}
		if math.Abs(gx-win.Bounds.X) <= 16 && math.Abs(gy-win.Bounds.Y) <= 40 &&
			math.Abs(gw-win.Bounds.Width) <= 16 && math.Abs(gh-win.Bounds.Height) <= 40 {
			return id, nil
		}
	}
	return bestID, nil
}

func scaleAndEncodeLinuxImage(raw []byte) (string, int, int, error) {
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", 0, 0, errors.New("window_capture_unavailable")
	}
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	if w < 1 || h < 1 {
		return "", 0, 0, errors.New("window_capture_unavailable")
	}
	var dst image.Image = src
	if w > 1600 || h > 1600 {
		scale := 1600.0 / float64(max(w, h))
		nw := max(1, int(math.Round(float64(w)*scale)))
		nh := max(1, int(math.Round(float64(h)*scale)))
		scaled := image.NewRGBA(image.Rect(0, 0, nw, nh))
		for y := 0; y < nh; y++ {
			sy := sb.Min.Y + int(float64(y)/scale)
			if sy >= sb.Max.Y {
				sy = sb.Max.Y - 1
			}
			for x := 0; x < nw; x++ {
				sx := sb.Min.X + int(float64(x)/scale)
				if sx >= sb.Max.X {
					sx = sb.Max.X - 1
				}
				scaled.Set(x, y, src.At(sx, sy))
			}
		}
		dst = scaled
		w, h = nw, nh
	} else {
		rgba := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(rgba, rgba.Bounds(), src, sb.Min, draw.Src)
		dst = rgba
	}
	b64, ok := encodeBase64JPEG(dst, annotateJPEGQual)
	if !ok {
		return "", 0, 0, errors.New("window_capture_unavailable")
	}
	return b64, w, h, nil
}

func captureLinuxWindow(ctx context.Context, pid int, win Window) (string, int, int, error) {
	return captureLinuxWindowRegion(ctx, pid, win, nil)
}

func captureLinuxWindowRegion(ctx context.Context, pid int, win Window, region *Rect) (string, int, int, error) {
	if strings.TrimSpace(os.Getenv("DISPLAY")) != "" {
		if imp, err := exec.LookPath("import"); err == nil {
			if xid, xErr := findX11WindowID(ctx, pid, win); xErr == nil && xid != "" {
				args := []string{"-window", xid}
				if region != nil && region.Width >= 4 && region.Height >= 4 {
					crop := fmt.Sprintf("%dx%d+%d+%d",
						max(1, int(math.Round(region.Width))),
						max(1, int(math.Round(region.Height))),
						max(0, int(math.Round(region.X))),
						max(0, int(math.Round(region.Y))),
					)
					args = append(args, "-crop", crop, "+repage")
				}
				args = append(args, "jpeg:-")
				raw, cErr := subproc.CommandContext(ctx, imp, args...).Output()
				if cErr == nil && len(raw) > 0 {
					return scaleAndEncodeLinuxImage(raw)
				}
			}
		}
	}
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		if grim, err := exec.LookPath("grim"); err == nil && win.Bounds.Width >= 1 && win.Bounds.Height >= 1 {
			x, y, w, h := win.Bounds.X, win.Bounds.Y, win.Bounds.Width, win.Bounds.Height
			if region != nil && region.Width >= 4 && region.Height >= 4 {
				x += region.X
				y += region.Y
				w = region.Width
				h = region.Height
			}
			geom := fmt.Sprintf("%d,%d %dx%d",
				int(math.Round(x)), int(math.Round(y)),
				max(1, int(math.Round(w))), max(1, int(math.Round(h))))
			raw, cErr := subproc.CommandContext(ctx, grim, "-g", geom, "-t", "jpeg", "-").Output()
			if cErr == nil && len(raw) > 0 {
				return scaleAndEncodeLinuxImage(raw)
			}
		}
	}
	return "", 0, 0, errors.New("screen_capture_unavailable")
}

func (nativeBackend) CaptureRegion(ctx context.Context, app App, window Window, region Rect, _ time.Time) (string, int, int, error) {
	return captureLinuxWindowRegion(ctx, app.PID, window, &region)
}

func (nativeBackend) UserIdleDuration(ctx context.Context) (time.Duration, error) {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
		return 0, errors.New("idle_probe_unavailable")
	}
	xprintidle, err := exec.LookPath("xprintidle")
	if err != nil {
		return 0, errors.New("idle_probe_unavailable")
	}
	out, err := subproc.CommandContext(ctx, xprintidle).Output()
	if err != nil {
		return 0, err
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || ms < 0 {
		return 0, errors.New("idle_probe_unavailable")
	}
	return time.Duration(ms) * time.Millisecond, nil
}

func (nativeBackend) CursorPosition(ctx context.Context) (float64, float64, bool) {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
		return 0, 0, false
	}
	xdotool, err := exec.LookPath("xdotool")
	if err != nil {
		return 0, 0, false
	}
	out, err := subproc.CommandContext(ctx, xdotool, "getmouselocation", "--shell").Output()
	if err != nil {
		return 0, 0, false
	}
	var x, y float64
	var gotX, gotY bool
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			switch k {
			case "X":
				if n, pErr := strconv.ParseFloat(v, 64); pErr == nil {
					x, gotX = n, true
				}
			case "Y":
				if n, pErr := strconv.ParseFloat(v, 64); pErr == nil {
					y, gotY = n, true
				}
			}
		}
	}
	if !gotX || !gotY {
		return 0, 0, false
	}
	return x, y, true
}

func (nativeBackend) Input(ctx context.Context, app App, window Window, action Action) error {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
		return errors.New("foreground_input_requires_x11")
	}
	xdotool, err := exec.LookPath("xdotool")
	if err != nil {
		return errors.New("xdotool_not_installed")
	}
	xid, err := findX11WindowID(ctx, app.PID, window)
	if err != nil {
		return err
	}
	if err := subproc.CommandContext(ctx, xdotool, "windowactivate", "--sync", xid).Run(); err != nil {
		return errors.New("target_app_not_frontmost")
	}
	pidOut, err := subproc.CommandContext(ctx, xdotool, "getactivewindow", "getwindowpid").Output()
	if err != nil || strings.TrimSpace(string(pidOut)) != strconv.Itoa(app.PID) {
		return errors.New("target_app_not_frontmost")
	}
	if action.Action == "focus" {
		return nil
	}
	absX := strconv.Itoa(int(math.Round(window.Bounds.X + action.X)))
	absY := strconv.Itoa(int(math.Round(window.Bounds.Y + action.Y)))
	switch action.Action {
	case "move":
		return subproc.CommandContext(ctx, xdotool, "mousemove", "--sync", absX, absY).Run()
	case "click":
		btn := "1"
		if action.Button == "right" {
			btn = "3"
		} else if action.Button == "middle" {
			btn = "2"
		}
		var mods []string
		if len(action.Modifiers) > 0 {
			chord, mErr := ParseModifiers(action.Modifiers)
			if mErr != nil {
				return mErr
			}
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
		}
		if err := subproc.CommandContext(ctx, xdotool, "mousemove", "--sync", absX, absY).Run(); err != nil {
			return err
		}
		for _, m := range mods {
			_ = subproc.CommandContext(ctx, xdotool, "keydown", m).Run()
		}
		defer func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cleanCancel()
			for i := len(mods) - 1; i >= 0; i-- {
				_ = subproc.CommandContext(cleanCtx, xdotool, "keyup", mods[i]).Run()
			}
		}()
		count := strconv.Itoa(max(1, action.ClickCount))
		return subproc.CommandContext(ctx, xdotool, "click", "--repeat", count, "--delay", "20", btn).Run()
	case "drag":
		endX := strconv.Itoa(int(math.Round(window.Bounds.X + action.EndX)))
		endY := strconv.Itoa(int(math.Round(window.Bounds.Y + action.EndY)))
		return subproc.CommandContext(ctx, xdotool, "mousemove", "--sync", absX, absY, "mousedown", "1", "mousemove", "--sync", endX, endY, "mouseup", "1").Run()
	case "scroll":
		if err := subproc.CommandContext(ctx, xdotool, "mousemove", "--sync", absX, absY).Run(); err != nil {
			return err
		}
		if action.DeltaY != 0 {
			btn := "5"
			if action.DeltaY < 0 {
				btn = "4"
			}
			ticks := max(1, min(15, int(math.Abs(float64(action.DeltaY))/60)))
			if err := subproc.CommandContext(ctx, xdotool, "click", "--repeat", strconv.Itoa(ticks), btn).Run(); err != nil {
				return err
			}
		}
		if action.DeltaX != 0 {
			btn := "7"
			if action.DeltaX < 0 {
				btn = "6"
			}
			ticks := max(1, min(15, int(math.Abs(float64(action.DeltaX))/60)))
			return subproc.CommandContext(ctx, xdotool, "click", "--repeat", strconv.Itoa(ticks), btn).Run()
		}
		return nil
	case "type":
		if strings.TrimSpace(action.ImagePath) != "" {
			return errors.New("clipboard_image_paste_unsupported_on_platform")
		}
		if atspiFocusedIsSecure(ctx, app.PID, window.ID) {
			return errors.New("secure_field_requires_manual_input")
		}
		lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(action.Text, "\r\n", "\n"), "\r", "\n"), "\n")
		for idx, line := range lines {
			if idx > 0 {
				if err := subproc.CommandContext(ctx, xdotool, "key", "shift+Return").Run(); err != nil {
					return err
				}
			}
			if line != "" {
				if err := subproc.CommandContext(ctx, xdotool, "type", "--clearmodifiers", "--delay", "2", "--", line).Run(); err != nil {
					return err
				}
			}
		}
		return nil
	case "key":
		if atspiFocusedIsSecure(ctx, app.PID, window.ID) {
			return errors.New("secure_field_requires_manual_input")
		}
		chord, err := ParseKey(action.Key)
		if err != nil {
			return err
		}
		sym, ok := mapDOMKeyToX11(chord)
		if !ok {
			return errors.New("unsupported_key")
		}
		return subproc.CommandContext(ctx, xdotool, "key", "--clearmodifiers", sym).Run()
	default:
		return errors.New("unsupported_computer_action")
	}
}

func (nativeBackend) RecognizeWindowText(ctx context.Context, _ App, window Window, imageB64 string) ([]OCRTextBox, error) {
	tesseract, err := exec.LookPath("tesseract")
	if err != nil {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(imageB64)
	if err != nil || len(raw) == 0 {
		return nil, nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return nil, nil
	}
	cmd := subproc.CommandContext(ctx, tesseract, "stdin", "stdout", "tsv")
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.Output()
	if err != nil {
		return nil, nil
	}
	return parseTesseractTSV(string(out), cfg.Width, cfg.Height, window.Bounds.Width, window.Bounds.Height), nil
}
