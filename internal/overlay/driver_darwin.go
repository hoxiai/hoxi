//go:build darwin && cgo

package overlay

/*
#cgo CFLAGS: -fblocks
#cgo LDFLAGS: -framework Cocoa -framework WebKit -framework CoreGraphics

#include <stdlib.h>

typedef struct {
	const char *key;
	const char *title;
	const char *html;
	int x;
	int y;
	int width;
	int height;
	int minWidth;
	int minHeight;
	int maxWidth;
	int maxHeight;
	int alwaysOnTop;
	int clickThrough;
	int hideUnlockBadge;
	int excludeFromCapture;
	int focusable;
	int resizable;
	double opacity;
	int visible;
	int reloadHTML;
} HoxiOverlayParams;

void hoxi_overlay_primary_work_area(int *outX, int *outY, int *outW, int *outH);
int  hoxi_overlay_open_or_update(const HoxiOverlayParams *params);
int  hoxi_overlay_update(const HoxiOverlayParams *params);
void hoxi_overlay_close(const char *key);
void hoxi_overlay_start_drag(const char *key);
void hoxi_overlay_dispatch_json(const char *key, const char *rawJSON);
*/
import "C"

import (
	"sync"
	"unsafe"
)

type darwinDriver struct {
	mu   sync.RWMutex
	cb   driverCallbacks
	cbCh chan func()
}

var (
	activeDarwinDriverMu sync.RWMutex
	activeDarwinDriver   *darwinDriver
)

func newPlatformDriver() platformDriver {
	d := &darwinDriver{cbCh: make(chan func(), 256)}
	go func(ch <-chan func()) {
		for fn := range ch {
			fn()
		}
	}(d.cbCh)
	activeDarwinDriverMu.Lock()
	activeDarwinDriver = d
	activeDarwinDriverMu.Unlock()
	return d
}

func enqueueDarwinCallback(fn func()) {
	activeDarwinDriverMu.RLock()
	d := activeDarwinDriver
	activeDarwinDriverMu.RUnlock()
	if d == nil || fn == nil {
		return
	}
	select {
	case d.cbCh <- fn:
	default:
		// Never block the Cocoa main thread if Go subscribers stall; run async fallback.
		go fn()
	}
}

func (d *darwinDriver) Capabilities() Capabilities {
	return Capabilities{
		Supported:          true,
		Platform:           "darwin",
		Transparent:        true,
		ClickThrough:       true,
		ExcludeFromCapture: true,
		AlwaysOnTop:        true,
		NativeDrag:         true,
	}
}

func (d *darwinDriver) SetCallbacks(cb driverCallbacks) {
	d.mu.Lock()
	d.cb = cb
	d.mu.Unlock()
}

func (d *darwinDriver) PrimaryWorkArea() Rect {
	var x, y, w, h C.int
	C.hoxi_overlay_primary_work_area(&x, &y, &w, &h)
	if w <= 0 || h <= 0 {
		return Rect{X: 0, Y: 0, Width: 1440, Height: 900}
	}
	return Rect{X: int(x), Y: int(y), Width: int(w), Height: int(h)}
}

func (d *darwinDriver) OpenOrUpdate(params driverOpenParams) error {
	return callDarwinOverlayParams(params, true, true)
}

func (d *darwinDriver) Update(params driverOpenParams, reloadHTML bool) error {
	return callDarwinOverlayParams(params, reloadHTML, false)
}

func callDarwinOverlayParams(params driverOpenParams, reloadHTML bool, openMode bool) error {
	cKey := C.CString(params.Key)
	defer C.free(unsafe.Pointer(cKey))
	cTitle := C.CString(params.Title)
	defer C.free(unsafe.Pointer(cTitle))
	var cHTML *C.char
	if openMode || reloadHTML {
		cHTML = C.CString(params.HTML)
		defer C.free(unsafe.Pointer(cHTML))
	}

	cp := C.HoxiOverlayParams{
		key:                cKey,
		title:              cTitle,
		html:               cHTML,
		x:                  C.int(params.Bounds.X),
		y:                  C.int(params.Bounds.Y),
		width:              C.int(params.Bounds.Width),
		height:             C.int(params.Bounds.Height),
		minWidth:           C.int(params.MinWidth),
		minHeight:          C.int(params.MinHeight),
		maxWidth:           C.int(params.MaxWidth),
		maxHeight:          C.int(params.MaxHeight),
		alwaysOnTop:        boolToCInt(params.AlwaysOnTop),
		clickThrough:       boolToCInt(params.ClickThrough),
		hideUnlockBadge:    boolToCInt(params.HideUnlockBadge),
		excludeFromCapture: boolToCInt(params.ExcludeFromCapture),
		focusable:          boolToCInt(params.Focusable),
		resizable:          boolToCInt(params.Resizable),
		opacity:            C.double(params.Opacity),
		visible:            boolToCInt(params.Visible),
		reloadHTML:         boolToCInt(reloadHTML),
	}
	if openMode {
		if C.hoxi_overlay_open_or_update(&cp) == 0 {
			return ErrInvalidOverlaySpec
		}
		return nil
	}
	if C.hoxi_overlay_update(&cp) == 0 {
		return ErrOverlayNotFound
	}
	return nil
}

func (d *darwinDriver) Close(key string) error {
	cKey := C.CString(key)
	defer C.free(unsafe.Pointer(cKey))
	C.hoxi_overlay_close(cKey)
	return nil
}

func (d *darwinDriver) StartDrag(key string) error {
	cKey := C.CString(key)
	defer C.free(unsafe.Pointer(cKey))
	C.hoxi_overlay_start_drag(cKey)
	return nil
}

func (d *darwinDriver) DispatchJSON(key string, rawJSON string) error {
	cKey := C.CString(key)
	defer C.free(unsafe.Pointer(cKey))
	cJSON := C.CString(rawJSON)
	defer C.free(unsafe.Pointer(cJSON))
	C.hoxi_overlay_dispatch_json(cKey, cJSON)
	return nil
}

func boolToCInt(v bool) C.int {
	if v {
		return 1
	}
	return 0
}

func currentDarwinCallbacks() driverCallbacks {
	activeDarwinDriverMu.RLock()
	d := activeDarwinDriver
	activeDarwinDriverMu.RUnlock()
	if d == nil {
		return driverCallbacks{}
	}
	d.mu.RLock()
	cb := d.cb
	d.mu.RUnlock()
	return cb
}

//export hoxiGoOverlayBoundsChanged
func hoxiGoOverlayBoundsChanged(cKey *C.char, x, y, w, h C.int) {
	if cKey == nil {
		return
	}
	key := C.GoString(cKey)
	cb := currentDarwinCallbacks()
	if cb.onBoundsChanged != nil {
		rect := Rect{X: int(x), Y: int(y), Width: int(w), Height: int(h)}
		enqueueDarwinCallback(func() { cb.onBoundsChanged(key, rect) })
	}
}

//export hoxiGoOverlayClickThroughChanged
func hoxiGoOverlayClickThroughChanged(cKey *C.char, locked C.int) {
	if cKey == nil {
		return
	}
	key := C.GoString(cKey)
	cb := currentDarwinCallbacks()
	if cb.onClickThroughChanged != nil {
		isLocked := locked != 0
		enqueueDarwinCallback(func() { cb.onClickThroughChanged(key, isLocked) })
	}
}

//export hoxiGoOverlayClosed
func hoxiGoOverlayClosed(cKey *C.char) {
	if cKey == nil {
		return
	}
	key := C.GoString(cKey)
	cb := currentDarwinCallbacks()
	if cb.onClosed != nil {
		enqueueDarwinCallback(func() { cb.onClosed(key) })
	}
}

//export hoxiGoOverlayMessage
func hoxiGoOverlayMessage(cKey *C.char, cJSON *C.char) {
	if cKey == nil || cJSON == nil {
		return
	}
	key := C.GoString(cKey)
	raw := C.GoString(cJSON)
	cb := currentDarwinCallbacks()
	if cb.onMessage != nil {
		enqueueDarwinCallback(func() { cb.onMessage(key, raw) })
	}
}
