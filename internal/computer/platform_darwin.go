//go:build darwin && cgo

package computer

/*
#cgo CFLAGS: -fblocks -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework ApplicationServices -framework ScreenCaptureKit -framework CoreImage -framework CoreMedia -framework CoreVideo -framework ImageIO -framework Vision
#include <stdlib.h>
char* hoxi_computer_call(const char* operation, const char* payload);
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unsafe"
)

type nativeBackend struct{}

func nativeCall(ctx context.Context, operation string, payload any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	op := C.CString(operation)
	data := C.CString(string(raw))
	defer C.free(unsafe.Pointer(op))
	defer C.free(unsafe.Pointer(data))
	response := C.hoxi_computer_call(op, data)
	if response == nil {
		return errors.New("native_computer_unavailable")
	}
	defer C.free(unsafe.Pointer(response))
	bytes := []byte(C.GoString(response))
	var status struct {
		Error string `json:"error"`
	}
	if err = json.Unmarshal(bytes, &status); err != nil {
		return err
	}
	if status.Error != "" {
		switch status.Error {
		case errNoVisibleTargetWindow.Error():
			return errNoVisibleTargetWindow
		case ErrSemanticUnsupported.Error():
			return ErrSemanticUnsupported
		case ErrBackgroundUnsupported.Error():
			return ErrBackgroundUnsupported
		}
		return errors.New(status.Error)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(bytes, out)
	}
	return nil
}
func (nativeBackend) Permissions(ctx context.Context, prompt string) (Permissions, error) {
	var p Permissions
	err := nativeCall(ctx, "permissions", map[string]string{"prompt": prompt}, &p)
	return p, err
}
func (nativeBackend) Apps(ctx context.Context) ([]App, error) {
	var result struct {
		Apps []App `json:"apps"`
	}
	err := nativeCall(ctx, "apps", nil, &result)
	return result.Apps, err
}
func (nativeBackend) Inspect(ctx context.Context, app App, window string, image bool) (Snapshot, error) {
	return nativeBackend{}.InspectFresh(ctx, app, window, image, time.Time{})
}
func (nativeBackend) InspectFresh(ctx context.Context, app App, window string, image bool, freshAfter time.Time) (Snapshot, error) {
	var snapshot Snapshot
	req := map[string]any{"pid": app.PID, "windowID": window, "image": image}
	if !freshAfter.IsZero() {
		req["minCaptureMs"] = float64(freshAfter.UnixMicro()) / 1000
	}
	err := nativeCall(ctx, "inspect", req, &snapshot)
	return snapshot, err
}
func (nativeBackend) ReleaseCaptureCache(windowID string) {
	_ = nativeCall(context.Background(), "release_capture_cache", map[string]any{"windowID": windowID}, nil)
}
func (nativeBackend) Input(ctx context.Context, app App, window Window, action Action) error {
	key, _ := ParseKey(action.Key)
	return nativeCall(ctx, "input", map[string]any{"pid": app.PID, "windowID": window.ID, "action": action, "key": key, "expectedBounds": window.Bounds}, nil)
}
func (nativeBackend) SemanticInput(ctx context.Context, app App, window Window, element Element, action Action) error {
	return nativeCall(ctx, "semantic_input", map[string]any{"pid": app.PID, "windowID": window.ID, "action": action, "element": element, "expectedBounds": window.Bounds}, nil)
}
func (nativeBackend) BackgroundInput(ctx context.Context, app App, window Window, element Element, action Action) error {
	key, _ := ParseKey(action.Key)
	return nativeCall(ctx, "background_input", map[string]any{"pid": app.PID, "windowID": window.ID, "action": action, "element": element, "key": key, "expectedBounds": window.Bounds}, nil)
}
func (nativeBackend) UserIdleDuration(ctx context.Context) (time.Duration, error) {
	var res struct {
		IdleMs int64 `json:"idleMs"`
	}
	if err := nativeCall(ctx, "user_idle", nil, &res); err != nil {
		return 0, err
	}
	if res.IdleMs < 0 {
		res.IdleMs = 0
	}
	return time.Duration(res.IdleMs) * time.Millisecond, nil
}
func (nativeBackend) CursorPosition(ctx context.Context) (float64, float64, bool) {
	var res struct {
		OK bool    `json:"ok"`
		X  float64 `json:"x"`
		Y  float64 `json:"y"`
	}
	if err := nativeCall(ctx, "cursor_pos", nil, &res); err != nil || !res.OK {
		return 0, 0, false
	}
	return res.X, res.Y, true
}

func (nativeBackend) RecognizeWindowText(ctx context.Context, _ App, window Window, imageB64 string) ([]OCRTextBox, error) {
	var res struct {
		Boxes []OCRTextBox `json:"boxes"`
	}
	err := nativeCall(ctx, "ocr", map[string]any{
		"image":        imageB64,
		"windowWidth":  window.Bounds.Width,
		"windowHeight": window.Bounds.Height,
	}, &res)
	return res.Boxes, err
}

func (nativeBackend) CaptureRegion(ctx context.Context, _ App, window Window, region Rect, _ time.Time) (string, int, int, error) {
	var res struct {
		Image  string `json:"image"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	err := nativeCall(ctx, "capture_region", map[string]any{
		"windowID": window.ID,
		"region":   region,
	}, &res)
	return res.Image, res.Width, res.Height, err
}

func (nativeBackend) ListMenus(ctx context.Context, app App) ([]MenuItem, error) {
	var res struct {
		Items []MenuItem `json:"items"`
	}
	err := nativeCall(ctx, "menu_list", map[string]any{"pid": app.PID}, &res)
	return res.Items, err
}

func (nativeBackend) TriggerMenu(ctx context.Context, app App, path []string) error {
	return nativeCall(ctx, "menu_trigger", map[string]any{"pid": app.PID, "path": path}, nil)
}

func (nativeBackend) AppBadge(ctx context.Context, app App) string {
	var res struct {
		Badge string `json:"badge"`
	}
	if err := nativeCall(ctx, "app_badge", map[string]any{"path": app.Path, "name": app.Name}, &res); err != nil {
		return ""
	}
	return res.Badge
}
