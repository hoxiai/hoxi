//go:build windows

package computer

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type nativeBackend struct{}

var desktopUser = windows.NewLazySystemDLL("user32.dll")
var desktopKernel = windows.NewLazySystemDLL("kernel32.dll")
var desktopDwm = windows.NewLazySystemDLL("dwmapi.dll")
var enumDesktopWindows = desktopUser.NewProc("EnumWindows")
var getWindowPID = desktopUser.NewProc("GetWindowThreadProcessId")
var getWindowText = desktopUser.NewProc("GetWindowTextW")
var visibleWindow = desktopUser.NewProc("IsWindowVisible")
var getWindowRect = desktopUser.NewProc("GetWindowRect")
var foregroundWindow = desktopUser.NewProc("GetForegroundWindow")
var setForegroundWindow = desktopUser.NewProc("SetForegroundWindow")
var bringWindowToTop = desktopUser.NewProc("BringWindowToTop")
var attachThreadInput = desktopUser.NewProc("AttachThreadInput")
var getCurrentThreadID = desktopKernel.NewProc("GetCurrentThreadId")
var dwmGetWindowAttr = desktopDwm.NewProc("DwmGetWindowAttribute")
var sendDesktopInput = desktopUser.NewProc("SendInput")
var setDesktopCursor = desktopUser.NewProc("SetCursorPos")
var getDesktopCursor = desktopUser.NewProc("GetCursorPos")
var windowAtPoint = desktopUser.NewProc("WindowFromPoint")
var ancestorWindow = desktopUser.NewProc("GetAncestor")
var setThreadDPI = desktopUser.NewProc("SetThreadDpiAwarenessContext")
var getLastInputInfo = desktopUser.NewProc("GetLastInputInfo")
var getTickCount = desktopKernel.NewProc("GetTickCount")

type lastInputInfo struct {
	Size uint32
	Time uint32
}

type winRect struct{ Left, Top, Right, Bottom int32 }
type desktopWindow struct {
	Handle uintptr
	PID    uint32
	Title  string
	Bounds Rect
}

func desktopDPI() func() {
	runtime.LockOSThread()
	previous, _, _ := setThreadDPI.Call(^uintptr(3))
	return func() {
		if previous != 0 {
			setThreadDPI.Call(previous)
		}
		runtime.UnlockOSThread()
	}
}

// NewCallback slots are never freed by Go on Windows. Reuse one callback for
// every enumeration rather than allocating one for each observation.
var windowEnumeration struct {
	sync.Mutex
	rows []desktopWindow
}
var windowEnumerationCallback = syscall.NewCallback(collectDesktopWindow)

func collectDesktopWindow(hwnd, unused uintptr) uintptr {
	if len(windowEnumeration.rows) >= 512 {
		return 0
	}
	visible, _, _ := visibleWindow.Call(hwnd)
	if visible == 0 {
		return 1
	}
	var pid uint32
	getWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 || pid == uint32(os.Getpid()) {
		return 1
	}
	var r winRect
	ok, _, _ := getWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if ok == 0 || r.Right <= r.Left || r.Bottom <= r.Top {
		return 1
	}
	var cloaked uint32
	if hr, _, _ := dwmGetWindowAttr.Call(hwnd, 14, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked)); hr == 0 && cloaked != 0 {
		return 1
	}
	var name [257]uint16
	getWindowText.Call(hwnd, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	title := windows.UTF16ToString(name[:])
	w, h := r.Right-r.Left, r.Bottom-r.Top
	// Include visible untitled popup/dialog windows when large enough to be interactive.
	if title == "" && (w < 24 || h < 24) {
		return 1
	}
	windowEnumeration.rows = append(windowEnumeration.rows, desktopWindow{hwnd, pid, title, Rect{float64(r.Left), float64(r.Top), float64(w), float64(h)}})
	return 1
}
func desktopWindows() []desktopWindow {
	windowEnumeration.Lock()
	defer windowEnumeration.Unlock()
	done := desktopDPI()
	defer done()
	windowEnumeration.rows = []desktopWindow{}
	enumDesktopWindows.Call(windowEnumerationCallback, 0)
	titled := make([]desktopWindow, 0, len(windowEnumeration.rows))
	untitled := make([]desktopWindow, 0)
	for _, w := range windowEnumeration.rows {
		if w.Title != "" {
			titled = append(titled, w)
		} else {
			untitled = append(untitled, w)
		}
	}
	windowEnumeration.rows = nil
	return append(titled, untitled...)
}
func processApp(pid uint32) (App, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return App{}, err
	}
	defer windows.CloseHandle(handle)
	var size uint32 = 32768
	path := make([]uint16, size)
	if err = windows.QueryFullProcessImageName(handle, 0, &path[0], &size); err != nil {
		return App{}, err
	}
	var created, exited, kernel, user windows.Filetime
	if err = windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return App{}, err
	}
	file := windows.UTF16ToString(path[:size])
	started := strconv.FormatUint(uint64(created.HighDateTime)<<32|uint64(created.LowDateTime), 10)
	name := filepath.Base(file)
	return App{ID: strconv.FormatUint(uint64(pid), 10) + ":" + started, PID: int(pid), Name: name, BundleID: strings.ToLower(name), Path: file, Started: started}, nil
}
func (nativeBackend) appForPID(ctx context.Context, pid int) (App, error) {
	if err := ctx.Err(); err != nil {
		return App{}, err
	}
	return processApp(uint32(pid))
}

func (nativeBackend) Permissions(ctx context.Context, prompt string) (Permissions, error) {
	open := desktopUser.NewProc("OpenInputDesktop")
	handle, _, _ := open.Call(0, 0, 0x0100)
	interactive := handle != 0
	if handle != 0 {
		desktopUser.NewProc("CloseDesktop").Call(handle)
	}
	return Permissions{
		Supported:         true,
		Platform:          "windows",
		Accessibility:     interactive,
		ScreenRecording:   interactive,
		ForegroundOnly:    false,
		SemanticSupported: interactive,
		BackgroundInput:   false,
	}, ctx.Err()
}
func (nativeBackend) Apps(ctx context.Context) ([]App, error) {
	apps := []App{}
	seen := map[uint32]bool{}
	for _, window := range desktopWindows() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if seen[window.PID] {
			continue
		}
		seen[window.PID] = true
		app, err := processApp(window.PID)
		if err == nil {
			apps = append(apps, app)
		}
	}
	return apps, nil
}

//go:embed windows_accessibility.ps1
var windowsAccessibility string

func windowsAX(ctx context.Context, pid int, hwnd uintptr, operation string, out any) error {
	return windowsAXPayload(ctx, map[string]any{
		"window":    strconv.FormatUint(uint64(hwnd), 10),
		"process":   pid,
		"operation": operation,
	}, out)
}

func windowsAXPayload(ctx context.Context, req map[string]any, out any) error {
	return sharedWinWorker.Call(ctx, req, out)
}

func (nativeBackend) ReleaseCaptureCache(_ string) {
	sharedWinWorker.Close()
}

func (nativeBackend) InspectFresh(ctx context.Context, app App, wanted string, capture bool, _ time.Time) (Snapshot, error) {
	return nativeBackend{}.Inspect(ctx, app, wanted, capture)
}

func (nativeBackend) RecognizeWindowText(ctx context.Context, _ App, window Window, imageB64 string) ([]OCRTextBox, error) {
	var res struct {
		Boxes []OCRTextBox `json:"boxes"`
		Error string       `json:"error"`
	}
	if err := windowsAXPayload(ctx, map[string]any{
		"operation":    "ocr",
		"image":        imageB64,
		"windowWidth":  window.Bounds.Width,
		"windowHeight": window.Bounds.Height,
	}, &res); err != nil {
		return nil, err
	}
	return res.Boxes, nil
}

func (nativeBackend) CaptureRegion(ctx context.Context, app App, window Window, region Rect, _ time.Time) (string, int, int, error) {
	var res struct {
		Image  string `json:"image"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Error  string `json:"error"`
	}
	if err := windowsAXPayload(ctx, map[string]any{
		"window":    window.ID,
		"process":   app.PID,
		"operation": "capture_region",
		"region":    region,
	}, &res); err != nil {
		return "", 0, 0, err
	}
	if res.Error != "" {
		return "", 0, 0, errors.New(res.Error)
	}
	if res.Width < 1 || res.Height < 1 || res.Width > 1600 || res.Height > 1600 || len(res.Image) > 20<<20 {
		return "", 0, 0, errors.New("capture_exceeds_budget")
	}
	return res.Image, res.Width, res.Height, nil
}

func (nativeBackend) SemanticInput(ctx context.Context, app App, window Window, element Element, action Action) error {
	done := desktopDPI()
	defer done()
	number, err := strconv.ParseUint(window.ID, 10, 64)
	if err != nil {
		return err
	}
	hwnd := uintptr(number)
	var owner uint32
	getWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&owner)))
	if int(owner) != app.PID {
		return errors.New("target_app_changed")
	}
	var current winRect
	ok, _, _ := getWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&current)))
	if ok == 0 || float64(current.Right-current.Left) != window.Bounds.Width || float64(current.Bottom-current.Top) != window.Bounds.Height {
		return errors.New("window_resized_or_closed")
	}
	var res struct {
		Error string `json:"error"`
	}
	if err := windowsAXPayload(ctx, map[string]any{
		"window":    strconv.FormatUint(uint64(hwnd), 10),
		"process":   app.PID,
		"operation": "semantic",
		"element":   element,
		"action":    action,
	}, &res); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if res.Error != "" {
		if res.Error == ErrSemanticUnsupported.Error() {
			return ErrSemanticUnsupported
		}
		return errors.New(res.Error)
	}
	return nil
}

func (nativeBackend) UserIdleDuration(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info := lastInputInfo{Size: uint32(unsafe.Sizeof(lastInputInfo{}))}
	ok, _, _ := getLastInputInfo.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return 0, errors.New("user_idle_unavailable")
	}
	nowTick, _, _ := getTickCount.Call()
	elapsedMs := uint32(nowTick) - info.Time
	return time.Duration(elapsedMs) * time.Millisecond, nil
}
func (nativeBackend) Inspect(ctx context.Context, app App, wanted string, capture bool) (Snapshot, error) {
	snapshot := Snapshot{App: app, Windows: []Window{}, Elements: []Element{}}
	var target *desktopWindow
	for _, window := range desktopWindows() {
		if int(window.PID) != app.PID {
			continue
		}
		id := strconv.FormatUint(uint64(window.Handle), 10)
		snapshot.Windows = append(snapshot.Windows, Window{id, window.Title, window.Bounds})
		if target == nil && (wanted == "" || wanted == id) {
			copy := window
			target = &copy
		}
	}
	if target == nil {
		return Snapshot{}, errNoVisibleTargetWindow
	}
	snapshot.WindowID = strconv.FormatUint(uint64(target.Handle), 10)
	var ax struct {
		Elements         []Element `json:"elements"`
		ElementsComplete bool      `json:"elementsComplete"`
		Image            string    `json:"image"`
		Width            int       `json:"width"`
		Height           int       `json:"height"`
		Error            string    `json:"error"`
	}
	if err := windowsAXPayload(ctx, map[string]any{
		"window":    strconv.FormatUint(uint64(target.Handle), 10),
		"process":   app.PID,
		"operation": "inspect",
		"capture":   capture,
	}, &ax); err == nil && ax.Error == "" {
		snapshot.Elements = ax.Elements
		snapshot.ElementsComplete = ax.ElementsComplete
		if capture {
			if ax.Width < 1 || ax.Height < 1 || ax.Width > 1600 || ax.Height > 1600 || len(ax.Image) > 20<<20 {
				return Snapshot{}, errors.New("capture_exceeds_budget")
			}
			snapshot.Image = ax.Image
			snapshot.Width = ax.Width
			snapshot.Height = ax.Height
		}
	} else if capture {
		data, width, height, cErr := captureDesktopWindow(ctx, *target)
		if cErr != nil {
			return Snapshot{}, cErr
		}
		snapshot.Image = base64.StdEncoding.EncodeToString(data)
		snapshot.Width = width
		snapshot.Height = height
	}
	return snapshot, nil
}
func captureDesktopWindow(ctx context.Context, window desktopWindow) ([]byte, int, int, error) {
	var captured struct {
		Image  string `json:"image"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if err := windowsAX(ctx, int(window.PID), window.Handle, "capture", &captured); err != nil {
		return nil, 0, 0, err
	}
	if captured.Width < 1 || captured.Height < 1 || captured.Width > 1600 || captured.Height > 1600 || len(captured.Image) > 20<<20 {
		return nil, 0, 0, errors.New("capture_exceeds_budget")
	}
	data, err := base64.StdEncoding.DecodeString(captured.Image)
	return data, captured.Width, captured.Height, err
}

type desktopInput struct {
	Kind uint32
	_    uint32
	Data [32]byte
}

func sendWindowsKey(code uint16, flags uint32) error {
	var event desktopInput
	event.Kind = 1
	binary.LittleEndian.PutUint16(event.Data[0:], code)
	binary.LittleEndian.PutUint32(event.Data[4:], flags)
	sent, _, _ := sendDesktopInput.Call(1, uintptr(unsafe.Pointer(&event)), unsafe.Sizeof(event))
	if sent != 1 {
		return errors.New("input_blocked_by_windows_permissions")
	}
	return nil
}
func sendWindowsUnicode(char uint16, up bool) error {
	var event desktopInput
	event.Kind = 1
	binary.LittleEndian.PutUint16(event.Data[2:], char)
	flags := uint32(4)
	if up {
		flags |= 2
	}
	binary.LittleEndian.PutUint32(event.Data[4:], flags)
	sent, _, _ := sendDesktopInput.Call(1, uintptr(unsafe.Pointer(&event)), unsafe.Sizeof(event))
	if sent != 1 {
		return errors.New("input_blocked_by_windows_permissions")
	}
	return nil
}
func sendWindowsMouse(flags uint32, data int32) error {
	var event desktopInput
	binary.LittleEndian.PutUint32(event.Data[8:], uint32(data))
	binary.LittleEndian.PutUint32(event.Data[12:], flags)
	sent, _, _ := sendDesktopInput.Call(1, uintptr(unsafe.Pointer(&event)), unsafe.Sizeof(event))
	if sent != 1 {
		return errors.New("input_blocked_by_windows_permissions")
	}
	return nil
}
func windowForeground(hwnd uintptr, pid int) bool {
	front, _, _ := foregroundWindow.Call()
	var owner uint32
	getWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&owner)))
	return front == hwnd && int(owner) == pid
}
func ownedWindowsPoint(x, y int32, hwnd uintptr, pid int) bool {
	packed := uintptr(uint64(uint32(x)) | uint64(uint32(y))<<32)
	window, _, _ := windowAtPoint.Call(packed)
	root, _, _ := ancestorWindow.Call(window, 2) // GA_ROOT, not the owner of a popup
	var owner uint32
	getWindowPID.Call(window, uintptr(unsafe.Pointer(&owner)))
	return root == hwnd && int(owner) == pid
}
func checkWindowsCursor(x, y int32, hwnd uintptr, pid int) error {
	var cursor struct{ X, Y int32 }
	if ok, _, _ := getDesktopCursor.Call(uintptr(unsafe.Pointer(&cursor))); ok == 0 || cursor.X != x || cursor.Y != y {
		return errors.New("desktop_cursor_changed")
	}
	if !ownedWindowsPoint(x, y, hwnd, pid) {
		return errors.New("target_window_occluded")
	}
	return nil
}

func (nativeBackend) Input(ctx context.Context, app App, window Window, action Action) error {
	done := desktopDPI()
	defer done()
	number, err := strconv.ParseUint(window.ID, 10, 64)
	if err != nil {
		return err
	}
	hwnd := uintptr(number)
	if err := ctx.Err(); err != nil {
		return err
	}
	var owner uint32
	getWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&owner)))
	if int(owner) != app.PID {
		return errors.New("target_app_changed")
	}
	setForegroundWindow.Call(hwnd)
	if !windowForeground(hwnd, app.PID) {
		front, _, _ := foregroundWindow.Call()
		if front != 0 {
			var frontPID uint32
			frontTID, _, _ := getWindowPID.Call(front, uintptr(unsafe.Pointer(&frontPID)))
			curTID, _, _ := getCurrentThreadID.Call()
			if frontTID != 0 && curTID != 0 && frontTID != curTID {
				attachThreadInput.Call(curTID, frontTID, 1)
				bringWindowToTop.Call(hwnd)
				setForegroundWindow.Call(hwnd)
				attachThreadInput.Call(curTID, frontTID, 0)
			}
		}
	}
	for i := 0; i < 50 && !windowForeground(hwnd, app.PID); i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !windowForeground(hwnd, app.PID) {
		return errors.New("target_app_not_frontmost")
	}
	var current winRect
	ok, _, _ := getWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&current)))
	if ok == 0 || float64(current.Right-current.Left) != window.Bounds.Width || float64(current.Bottom-current.Top) != window.Bounds.Height {
		return errors.New("window_resized_or_closed")
	}
	window.Bounds.X, window.Bounds.Y = float64(current.Left), float64(current.Top)
	if action.Action == "focus" {
		return nil
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !windowForeground(hwnd, app.PID) {
			return errors.New("target_app_changed")
		}
		return nil
	}
	if action.Action == "type" || action.Action == "key" {
		var focus struct {
			Secure bool   `json:"secure"`
			Error  string `json:"error"`
		}
		if err := windowsAX(ctx, app.PID, hwnd, "focused", &focus); err != nil {
			return err
		}
		if focus.Error != "" {
			return errors.New(focus.Error)
		}
		if focus.Secure {
			return errors.New("secure_field_requires_manual_input")
		}
	}
	if action.Action == "type" {
		if strings.TrimSpace(action.ImagePath) != "" {
			return errors.New("clipboard_image_paste_unsupported_on_platform")
		}
		normalized := strings.ReplaceAll(strings.ReplaceAll(action.Text, "\r\n", "\n"), "\r", "\n")
		lines := strings.Split(normalized, "\n")
		for lineIdx, line := range lines {
			if lineIdx > 0 {
				if err := check(); err != nil {
					return err
				}
				if err := sendWindowsKey(16, 0); err != nil {
					return err
				}
				enterErr := sendWindowsKey(13, 0)
				_ = sendWindowsKey(13, 2)
				_ = sendWindowsKey(16, 2)
				if enterErr != nil {
					return enterErr
				}
				time.Sleep(5 * time.Millisecond)
			}
			for _, char := range utf16.Encode([]rune(line)) {
				if err := check(); err != nil {
					return err
				}
				if err := sendWindowsUnicode(char, false); err != nil {
					return err
				}
				if err := sendWindowsUnicode(char, true); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if action.Action == "key" {
		chord, err := ParseKey(action.Key)
		if chord.Meta {
			return errors.New("system_shortcut_not_allowed")
		}
		if err != nil {
			return err
		}
		codes := map[string]uint16{"Enter": 13, "Tab": 9, "Escape": 27, "Backspace": 8, "Delete": 46, "ArrowLeft": 37, "ArrowRight": 39, "ArrowUp": 38, "ArrowDown": 40, "Home": 36, "End": 35, "PageUp": 33, "PageDown": 34, "Space": 32, "F1": 112, "F2": 113, "F3": 114, "F4": 115, "F5": 116, "F6": 117, "F7": 118, "F8": 119, "F9": 120, "F10": 121, "F11": 122, "F12": 123}
		code := codes[chord.Key]
		if code == 0 && len(chord.Key) == 1 {
			value, _, _ := desktopUser.NewProc("VkKeyScanW").Call(uintptr(chord.Key[0]))
			if uint16(value) == 0xffff {
				return errors.New("unsupported_key")
			}
			code = uint16(value) & 255
			if value&0x100 != 0 {
				chord.Shift = true
			}
		}
		modifiers := []uint16{}
		if chord.Control {
			modifiers = append(modifiers, 17)
		}
		if chord.Alt {
			modifiers = append(modifiers, 18)
		}
		if chord.Shift {
			modifiers = append(modifiers, 16)
		}
		held := []uint16{}
		defer func() {
			for i := len(held) - 1; i >= 0; i-- {
				_ = sendWindowsKey(held[i], 2)
			}
		}()
		for _, modifier := range modifiers {
			if err := sendWindowsKey(modifier, 0); err != nil {
				return err
			}
			held = append(held, modifier)
		}
		if err := check(); err != nil {
			return err
		}
		if code == winVKEscape {
			markWindowsSyntheticEscape()
		}
		if err := sendWindowsKey(code, 0); err != nil {
			return err
		}
		held = append(held, code)
		return nil
	}
	x, y := int32(window.Bounds.X+action.X), int32(window.Bounds.Y+action.Y)
	if !ownedWindowsPoint(x, y, hwnd, app.PID) {
		return errors.New("target_window_occluded")
	}
	if ok, _, _ := setDesktopCursor.Call(uintptr(x), uintptr(y)); ok == 0 {
		return errors.New("cursor_move_failed")
	}
	if err := check(); err != nil {
		return err
	}
	if action.Action == "move" {
		return nil
	}
	if err := checkWindowsCursor(x, y, hwnd, app.PID); err != nil {
		return err
	}
	if action.Action == "scroll" {
		if action.DeltaY != 0 {
			if err := sendWindowsMouse(0x0800, int32(-action.DeltaY)); err != nil {
				return err
			}
		}
		if action.DeltaX != 0 {
			if err := checkWindowsCursor(x, y, hwnd, app.PID); err != nil {
				return err
			}
			return sendWindowsMouse(0x1000, int32(action.DeltaX))
		}
		return nil
	}
	down, up := uint32(2), uint32(4)
	if action.Button == "right" {
		down, up = 8, 16
	} else if action.Button == "middle" {
		down, up = 32, 64
	}
	if action.Action == "drag" {
		if err := sendWindowsMouse(down, 0); err != nil {
			return err
		}
		defer sendWindowsMouse(up, 0)
		for i := 1; i <= 20; i++ {
			if err := check(); err != nil {
				return err
			}
			if err := checkWindowsCursor(x, y, hwnd, app.PID); err != nil {
				return err
			}
			px := int32(window.Bounds.X + action.X + (action.EndX-action.X)*float64(i)/20)
			py := int32(window.Bounds.Y + action.Y + (action.EndY-action.Y)*float64(i)/20)
			if !ownedWindowsPoint(px, py, hwnd, app.PID) {
				return errors.New("target_window_occluded")
			}
			if ok, _, _ := setDesktopCursor.Call(uintptr(px), uintptr(py)); ok == 0 {
				return errors.New("cursor_move_failed")
			}
			x, y = px, py
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	}
	var clickModHeld []uint16
	if len(action.Modifiers) > 0 {
		chord, mErr := ParseModifiers(action.Modifiers)
		if mErr != nil {
			return mErr
		}
		if chord.Meta {
			return errors.New("system_shortcut_not_allowed")
		}
		var mods []uint16
		if chord.Control {
			mods = append(mods, 17)
		}
		if chord.Alt {
			mods = append(mods, 18)
		}
		if chord.Shift {
			mods = append(mods, 16)
		}
		defer func() {
			for i := len(clickModHeld) - 1; i >= 0; i-- {
				_ = sendWindowsKey(clickModHeld[i], 2)
			}
		}()
		for _, mod := range mods {
			if err := sendWindowsKey(mod, 0); err != nil {
				return err
			}
			clickModHeld = append(clickModHeld, mod)
		}
	}
	for i := 0; i < max(1, action.ClickCount); i++ {
		if err := check(); err != nil {
			return err
		}
		if err := checkWindowsCursor(x, y, hwnd, app.PID); err != nil {
			return err
		}
		if err := sendWindowsMouse(down, 0); err != nil {
			return err
		}
		if err := sendWindowsMouse(up, 0); err != nil {
			_ = sendWindowsMouse(up, 0)
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

func (nativeBackend) CursorPosition(_ context.Context) (float64, float64, bool) {
	done := desktopDPI()
	defer done()
	var pt struct{ X, Y int32 }
	ok, _, _ := getDesktopCursor.Call(uintptr(unsafe.Pointer(&pt)))
	if ok == 0 {
		return 0, 0, false
	}
	return float64(pt.X), float64(pt.Y), true
}
