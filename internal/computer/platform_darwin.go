//go:build darwin && cgo

package computer

/*
#cgo CFLAGS: -fblocks -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework ApplicationServices -framework ScreenCaptureKit -framework CoreImage -framework CoreMedia -framework CoreVideo -framework ImageIO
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
		req["minCaptureMs"] = freshAfter.UnixMilli()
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
