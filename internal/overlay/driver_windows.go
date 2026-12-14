//go:build windows

package overlay

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

const (
	winWMDestroy      = 0x0002
	winWMMove         = 0x0003
	winWMSize         = 0x0005
	winWMClose        = 0x0010
	winWMNCCalcSize   = 0x0083
	winWMNCHitTest    = 0x0084
	winWMNCLBtnDown   = 0x00A1
	winWMAppDispatch  = 0x8000 + 41
	winWMAppStartDrag = 0x8000 + 42

	winHTClient      = 1
	winHTCaption     = 2
	winHTLeft        = 10
	winHTRight       = 11
	winHTTop         = 12
	winHTTopLeft     = 13
	winHTTopRight    = 14
	winHTBottom      = 15
	winHTBottomLeft  = 16
	winHTBottomRight = 17

	winWSPopup      = 0x80000000
	winWSVisible    = 0x10000000
	winWSThickFrame = 0x00040000
	winWSClipChild  = 0x02000000

	winWSExTopmost     = 0x00000008
	winWSExTransparent = 0x00000020
	winWSExToolWindow  = 0x00000080
	winWSExLayered     = 0x00080000
	winWSExNoActivate  = 0x08000000

	winGWLStyle   = ^uintptr(15) // -16
	winGWLExStyle = ^uintptr(19) // -20

	winSWHide       = 0
	winSWShow       = 5
	winSWShowNoAct  = 4
	winLWAAlpha     = 0x00000002
	winWDANone      = 0x00000000
	winWDAMonitor   = 0x00000001
	winWDAExclude   = 0x00000011
	winSPIWorkArea  = 0x0030
	winSWPNoSize    = 0x0001
	winSWPNoMove    = 0x0002
	winSWPNoZOrder  = 0x0004
	winSWPNoAct     = 0x0010
	winSWPFrameChg  = 0x0020
	winHwndTopmost  = ^uintptr(0)
	winHwndNoTop    = ^uintptr(1)
	winResizeBorder = 6
	coinitSTA       = 0x2
)

var (
	ovUser32   = windows.NewLazySystemDLL("user32.dll")
	ovKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	ovOle32    = windows.NewLazySystemDLL("ole32.dll")

	ovRegisterClassExW      = ovUser32.NewProc("RegisterClassExW")
	ovCreateWindowExW       = ovUser32.NewProc("CreateWindowExW")
	ovDefWindowProcW        = ovUser32.NewProc("DefWindowProcW")
	ovDestroyWindow         = ovUser32.NewProc("DestroyWindow")
	ovShowWindow            = ovUser32.NewProc("ShowWindow")
	ovSetWindowPos          = ovUser32.NewProc("SetWindowPos")
	ovGetWindowRect         = ovUser32.NewProc("GetWindowRect")
	ovSetWindowTextW        = ovUser32.NewProc("SetWindowTextW")
	ovSetWindowLongPtrW     = ovUser32.NewProc("SetWindowLongPtrW")
	ovGetWindowLongPtrW     = ovUser32.NewProc("GetWindowLongPtrW")
	ovSetLayeredWindowAttr  = ovUser32.NewProc("SetLayeredWindowAttributes")
	ovSetWindowDisplayAff   = ovUser32.NewProc("SetWindowDisplayAffinity")
	ovSystemParametersInfoW = ovUser32.NewProc("SystemParametersInfoW")
	ovGetMessageW           = ovUser32.NewProc("GetMessageW")
	ovTranslateMessage      = ovUser32.NewProc("TranslateMessage")
	ovDispatchMessageW      = ovUser32.NewProc("DispatchMessageW")
	ovPostMessageW          = ovUser32.NewProc("PostMessageW")
	ovSendMessageW          = ovUser32.NewProc("SendMessageW")
	ovReleaseCapture        = ovUser32.NewProc("ReleaseCapture")
	ovGetModuleHandleW      = ovKernel32.NewProc("GetModuleHandleW")
	ovCoInitializeEx        = ovOle32.NewProc("CoInitializeEx")
	ovCoUninitialize        = ovOle32.NewProc("CoUninitialize")
)

type ovWinRect struct{ Left, Top, Right, Bottom int32 }
type ovWinPoint struct{ X, Y int32 }
type ovWinMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      ovWinPoint
}
type ovWndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winOverlayInstance struct {
	key        string
	hwnd       uintptr
	chromium   *edge.Chromium
	dataDir    string
	minW, minH int
	maxW, maxH int
	resizable  bool
	locked     bool
	visible    bool
	applying   bool
	closing    bool
}

type windowsDriver struct {
	mu       sync.RWMutex
	cb       driverCallbacks
	cbCh     chan func()
	startMu  sync.Mutex
	started  bool
	msgHwnd  atomic.Uintptr
	queueMu  sync.Mutex
	queue    []func()
	draining bool
	byKey    map[string]*winOverlayInstance
	byHwnd   map[uintptr]*winOverlayInstance
}

var (
	activeWinDriverMu sync.RWMutex
	activeWinDriver   *windowsDriver
	winOverlayWndProc = syscall.NewCallback(handleOverlayWndProc)
)

func newPlatformDriver() platformDriver {
	d := &windowsDriver{
		cbCh:   make(chan func(), 256),
		byKey:  make(map[string]*winOverlayInstance),
		byHwnd: make(map[uintptr]*winOverlayInstance),
	}
	go func(ch <-chan func()) {
		for fn := range ch {
			fn()
		}
	}(d.cbCh)
	activeWinDriverMu.Lock()
	activeWinDriver = d
	activeWinDriverMu.Unlock()
	return d
}

func (d *windowsDriver) enqueueCallback(fn func()) {
	if d == nil || fn == nil {
		return
	}
	select {
	case d.cbCh <- fn:
	default:
		go fn()
	}
}

func (d *windowsDriver) Capabilities() Capabilities {
	return Capabilities{
		Supported:          true,
		Platform:           "windows",
		Transparent:        true,
		ClickThrough:       true,
		ExcludeFromCapture: true,
		AlwaysOnTop:        true,
		NativeDrag:         true,
	}
}

func (d *windowsDriver) SetCallbacks(cb driverCallbacks) {
	d.mu.Lock()
	d.cb = cb
	d.mu.Unlock()
}

func (d *windowsDriver) PrimaryWorkArea() Rect {
	var r ovWinRect
	ok, _, _ := ovSystemParametersInfoW.Call(winSPIWorkArea, 0, uintptr(unsafe.Pointer(&r)), 0)
	if ok != 0 && r.Right > r.Left && r.Bottom > r.Top {
		return Rect{X: int(r.Left), Y: int(r.Top), Width: int(r.Right - r.Left), Height: int(r.Bottom - r.Top)}
	}
	return Rect{X: 0, Y: 0, Width: 1440, Height: 900}
}

func (d *windowsDriver) ensurePump() bool {
	d.startMu.Lock()
	defer d.startMu.Unlock()
	if d.started {
		return d.msgHwnd.Load() != 0
	}
	d.started = true
	ready := make(chan uintptr, 1)
	go d.runMessageLoop(ready)
	hwnd := <-ready
	d.msgHwnd.Store(hwnd)
	return hwnd != 0
}

func (d *windowsDriver) runMessageLoop(ready chan<- uintptr) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_, _, _ = ovCoInitializeEx.Call(0, coinitSTA)
	defer ovCoUninitialize.Call()

	hInst, _, _ := ovGetModuleHandleW.Call(0)
	clsName, _ := windows.UTF16PtrFromString("HoxiOverlayWindowClass")
	wc := ovWndClassExW{
		CbSize:        uint32(unsafe.Sizeof(ovWndClassExW{})),
		LpfnWndProc:   winOverlayWndProc,
		HInstance:     hInst,
		LpszClassName: clsName,
	}
	_, _, _ = ovRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ := ovCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		0,
		0,
		0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	d.msgHwnd.Store(hwnd)
	ready <- hwnd
	if hwnd == 0 {
		return
	}

	var msg ovWinMsg
	for {
		ret, _, _ := ovGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		ovTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		ovDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (d *windowsDriver) runOnUI(fn func()) {
	if !d.ensurePump() {
		return
	}
	d.queueMu.Lock()
	d.queue = append(d.queue, fn)
	d.queueMu.Unlock()
	_, _, _ = ovPostMessageW.Call(d.msgHwnd.Load(), winWMAppDispatch, 0, 0)
}

func (d *windowsDriver) drainQueue() {
	// Prevent re-entrant draining while WebView2's chromium.Embed pumps nested messages.
	if d.draining {
		return
	}
	d.draining = true
	defer func() {
		d.draining = false
		d.queueMu.Lock()
		pending := len(d.queue) > 0
		d.queueMu.Unlock()
		if pending {
			_, _, _ = ovPostMessageW.Call(d.msgHwnd.Load(), winWMAppDispatch, 0, 0)
		}
	}()
	for {
		d.queueMu.Lock()
		if len(d.queue) == 0 {
			d.queueMu.Unlock()
			return
		}
		batch := d.queue
		d.queue = nil
		d.queueMu.Unlock()
		for _, fn := range batch {
			fn()
		}
	}
}

func (d *windowsDriver) OpenOrUpdate(params driverOpenParams) error {
	if !d.ensurePump() {
		return ErrUnsupportedPlatform
	}
	done := make(chan error, 1)
	d.runOnUI(func() {
		done <- d.openOrUpdateOnUI(params)
	})
	return <-done
}

func (d *windowsDriver) Update(params driverOpenParams, reloadHTML bool) error {
	if !d.ensurePump() {
		return ErrUnsupportedPlatform
	}
	done := make(chan error, 1)
	d.runOnUI(func() {
		inst := d.byKey[params.Key]
		if inst == nil || inst.closing {
			done <- ErrOverlayNotFound
			return
		}
		d.applyParamsOnUI(inst, params, reloadHTML)
		done <- nil
	})
	return <-done
}

func (d *windowsDriver) Close(key string) error {
	if !d.ensurePump() {
		return nil
	}
	done := make(chan struct{}, 1)
	d.runOnUI(func() {
		if inst := d.byKey[key]; inst != nil {
			d.teardownOnUI(inst)
		}
		done <- struct{}{}
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

func (d *windowsDriver) StartDrag(key string) error {
	d.runOnUI(func() {
		inst := d.byKey[key]
		if inst == nil || inst.closing || inst.locked {
			return
		}
		ovReleaseCapture.Call()
		ovSendMessageW.Call(inst.hwnd, winWMNCLBtnDown, winHTCaption, 0)
	})
	return nil
}

func (d *windowsDriver) DispatchJSON(key string, rawJSON string) error {
	d.runOnUI(func() {
		inst := d.byKey[key]
		if inst == nil || inst.closing || inst.chromium == nil {
			return
		}
		encoded, err := json.Marshal([]string{rawJSON})
		if err != nil {
			return
		}
		script := "try{if(window.__hoxiOverlayReceive){window.__hoxiOverlayReceive((" + string(encoded) + ")[0]);}}catch(_){}"
		inst.chromium.Eval(script)
	})
	return nil
}

func (d *windowsDriver) openOrUpdateOnUI(params driverOpenParams) error {
	inst := d.byKey[params.Key]
	if inst == nil {
		hInst, _, _ := ovGetModuleHandleW.Call(0)
		clsName, _ := windows.UTF16PtrFromString("HoxiOverlayWindowClass")
		titlePtr, _ := windows.UTF16PtrFromString(params.Title)
		style := uintptr(winWSPopup | winWSClipChild)
		if params.Resizable {
			style |= winWSThickFrame
		}
		exStyle := uintptr(winWSExToolWindow | winWSExLayered)
		if params.AlwaysOnTop {
			exStyle |= winWSExTopmost
		}
		if !params.Focusable {
			exStyle |= winWSExNoActivate
		}
		if params.ClickThrough {
			exStyle |= winWSExTransparent
		}
		hwnd, _, _ := ovCreateWindowExW.Call(
			exStyle,
			uintptr(unsafe.Pointer(clsName)),
			uintptr(unsafe.Pointer(titlePtr)),
			style,
			uintptr(int32(params.Bounds.X)),
			uintptr(int32(params.Bounds.Y)),
			uintptr(int32(params.Bounds.Width)),
			uintptr(int32(params.Bounds.Height)),
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			return ErrUnsupportedPlatform
		}
		dataDir, _ := os.MkdirTemp("", "hoxi-overlay-*")
		chromium := edge.NewChromium()
		chromium.DataPath = dataDir
		chromium.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
		keyCopy := params.Key
		chromium.MessageCallback = func(msg string, _ *edge.ICoreWebView2, _ *edge.ICoreWebView2WebMessageReceivedEventArgs) {
			trimmed := strings.TrimSpace(msg)
			if trimmed == `{"__hoxiNativeDrag":true}` {
				if cur := d.byKey[keyCopy]; cur != nil && !cur.closing && !cur.locked {
					// Defer modal drag loop outside WebView2's COM callback to avoid re-entrancy.
					_, _, _ = ovPostMessageW.Call(cur.hwnd, winWMAppStartDrag, 0, 0)
				}
				return
			}
			d.mu.RLock()
			fn := d.cb.onMessage
			d.mu.RUnlock()
			if fn != nil {
				d.enqueueCallback(func() { fn(keyCopy, trimmed) })
			}
		}
		if !chromium.Embed(hwnd) {
			ovDestroyWindow.Call(hwnd)
			if dataDir != "" {
				_ = os.RemoveAll(dataDir)
			}
			return ErrUnsupportedPlatform
		}
		chromium.SetBackgroundColour(0, 0, 0, 0)
		_ = chromium.AllowExternalDrag(false)
		_ = chromium.PutIsSwipeNavigationEnabled(false)
		// Block popup windows and external top-level link navigation inside the overlay WebView2.
		chromium.Init(`(function(){try{window.open=function(){return null};document.addEventListener("click",function(e){var a=e.target&&e.target.closest?e.target.closest("a[href]"):null;if(a){var h=(a.getAttribute("href")||"").trim();if(h&&!h.startsWith("#")&&!h.startsWith("about:blank")){e.preventDefault();e.stopPropagation();}}},true);}catch(_){}})();`)
		inst = &winOverlayInstance{
			key:      params.Key,
			hwnd:     hwnd,
			chromium: chromium,
			dataDir:  dataDir,
		}
		d.byKey[params.Key] = inst
		d.byHwnd[hwnd] = inst
	}
	d.applyParamsOnUI(inst, params, true)
	return nil
}

func (d *windowsDriver) applyParamsOnUI(inst *winOverlayInstance, params driverOpenParams, reloadHTML bool) {
	inst.minW, inst.minH = params.MinWidth, params.MinHeight
	inst.maxW, inst.maxH = params.MaxWidth, params.MaxHeight
	inst.resizable = params.Resizable
	inst.locked = params.ClickThrough

	titlePtr, _ := windows.UTF16PtrFromString(params.Title)
	ovSetWindowTextW.Call(inst.hwnd, uintptr(unsafe.Pointer(titlePtr)))

	style := uintptr(winWSPopup | winWSClipChild)
	if params.Resizable {
		style |= winWSThickFrame
	}
	if inst.visible && params.Visible {
		style |= winWSVisible
	}
	ovSetWindowLongPtrW.Call(inst.hwnd, winGWLStyle, style)

	exStyle := uintptr(winWSExToolWindow | winWSExLayered)
	if params.AlwaysOnTop {
		exStyle |= winWSExTopmost
	}
	if !params.Focusable {
		exStyle |= winWSExNoActivate
	}
	if params.ClickThrough {
		exStyle |= winWSExTransparent
	}
	ovSetWindowLongPtrW.Call(inst.hwnd, winGWLExStyle, exStyle)

	alpha := byte(ClampOpacity(params.Opacity) * 255)
	ovSetLayeredWindowAttr.Call(inst.hwnd, 0, uintptr(alpha), winLWAAlpha)

	if params.ExcludeFromCapture {
		ok, _, _ := ovSetWindowDisplayAff.Call(inst.hwnd, winWDAExclude)
		if ok == 0 {
			ovSetWindowDisplayAff.Call(inst.hwnd, winWDAMonitor)
		}
	} else {
		ovSetWindowDisplayAff.Call(inst.hwnd, winWDANone)
	}

	zOrder := winHwndNoTop
	if params.AlwaysOnTop {
		zOrder = winHwndTopmost
	}
	inst.applying = true
	ovSetWindowPos.Call(
		inst.hwnd,
		zOrder,
		uintptr(int32(params.Bounds.X)),
		uintptr(int32(params.Bounds.Y)),
		uintptr(int32(params.Bounds.Width)),
		uintptr(int32(params.Bounds.Height)),
		winSWPNoAct|winSWPFrameChg,
	)
	inst.applying = false

	if inst.chromium != nil {
		inst.chromium.Resize()
		if reloadHTML && params.HTML != "" {
			inst.chromium.NavigateToString(params.HTML)
		}
	}
	if params.Visible {
		wasVisible := inst.visible
		inst.visible = true
		if inst.chromium != nil {
			_ = inst.chromium.Show()
		}
		if !wasVisible {
			if params.Focusable {
				ovShowWindow.Call(inst.hwnd, winSWShow)
			} else {
				ovShowWindow.Call(inst.hwnd, winSWShowNoAct)
			}
		}
	} else {
		inst.visible = false
		if inst.chromium != nil {
			_ = inst.chromium.Hide()
		}
		ovShowWindow.Call(inst.hwnd, winSWHide)
	}
}

func (d *windowsDriver) teardownOnUI(inst *winOverlayInstance) {
	if inst.closing {
		return
	}
	inst.closing = true
	delete(d.byKey, inst.key)
	delete(d.byHwnd, inst.hwnd)
	if inst.chromium != nil {
		inst.chromium.ShuttingDown()
		inst.chromium.Release()
		inst.chromium = nil
	}
	if inst.hwnd != 0 {
		ovDestroyWindow.Call(inst.hwnd)
		inst.hwnd = 0
	}
	if inst.dataDir != "" {
		_ = os.RemoveAll(inst.dataDir)
		inst.dataDir = ""
	}
}

func handleOverlayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeWinDriverMu.RLock()
	d := activeWinDriver
	activeWinDriverMu.RUnlock()

	if d != nil && hwnd == d.msgHwnd.Load() && msg == winWMAppDispatch {
		d.drainQueue()
		return 0
	}
	if d != nil {
		if inst := d.byHwnd[hwnd]; inst != nil {
			switch msg {
			case winWMAppStartDrag:
				if !inst.closing && !inst.locked {
					ovReleaseCapture.Call()
					ovSendMessageW.Call(inst.hwnd, winWMNCLBtnDown, winHTCaption, 0)
				}
				return 0
			case winWMNCCalcSize:
				if wParam != 0 {
					return 0
				}
			case winWMNCHitTest:
				if inst.resizable && !inst.locked {
					var rc ovWinRect
					ovGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
					px := int32(int16(lParam & 0xFFFF))
					py := int32(int16((lParam >> 16) & 0xFFFF))
					left := px < rc.Left+winResizeBorder
					right := px >= rc.Right-winResizeBorder
					top := py < rc.Top+winResizeBorder
					bottom := py >= rc.Bottom-winResizeBorder
					switch {
					case top && left:
						return winHTTopLeft
					case top && right:
						return winHTTopRight
					case bottom && left:
						return winHTBottomLeft
					case bottom && right:
						return winHTBottomRight
					case left:
						return winHTLeft
					case right:
						return winHTRight
					case top:
						return winHTTop
					case bottom:
						return winHTBottom
					}
				}
				return winHTClient
			case winWMSize, winWMMove:
				if inst.chromium != nil && msg == winWMSize {
					inst.chromium.Resize()
				}
				if !inst.applying && !inst.closing {
					var rc ovWinRect
					ok, _, _ := ovGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
					if ok != 0 && rc.Right > rc.Left && rc.Bottom > rc.Top {
						w := int(rc.Right - rc.Left)
						h := int(rc.Bottom - rc.Top)
						clampedW := clampInt(w, max(MinWidthLimit, inst.minW), max(MinWidthLimit, inst.maxW))
						clampedH := clampInt(h, max(MinHeightLimit, inst.minH), max(MinHeightLimit, inst.maxH))
						if msg == winWMSize && (clampedW != w || clampedH != h) {
							inst.applying = true
							ovSetWindowPos.Call(hwnd, 0, uintptr(rc.Left), uintptr(rc.Top), uintptr(clampedW), uintptr(clampedH), winSWPNoAct|winSWPNoMove|winSWPNoZOrder)
							inst.applying = false
							w, h = clampedW, clampedH
						}
						d.mu.RLock()
						fn := d.cb.onBoundsChanged
						d.mu.RUnlock()
						if fn != nil {
							rect := Rect{
								X:      int(rc.Left),
								Y:      int(rc.Top),
								Width:  w,
								Height: h,
							}
							keyCopy := inst.key
							d.enqueueCallback(func() { fn(keyCopy, rect) })
						}
					}
				}
			case winWMClose:
				keyCopy := inst.key
				d.teardownOnUI(inst)
				d.mu.RLock()
				fn := d.cb.onClosed
				d.mu.RUnlock()
				if fn != nil {
					d.enqueueCallback(func() { fn(keyCopy) })
				}
				return 0
			case winWMDestroy:
				delete(d.byHwnd, hwnd)
				return 0
			}
		}
	}
	ret, _, _ := ovDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}
