//go:build linux

package computer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	atspiBusName       = "org.a11y.Bus"
	atspiBusPath       = dbus.ObjectPath("/org/a11y/bus")
	atspiRegistryName  = "org.a11y.atspi.Registry"
	atspiRootPath      = dbus.ObjectPath("/org/a11y/atspi/accessible/root")
	atspiIfaceAccess   = "org.a11y.atspi.Accessible"
	atspiIfaceComp     = "org.a11y.atspi.Component"
	atspiIfaceAction   = "org.a11y.atspi.Action"
	atspiIfaceText     = "org.a11y.atspi.Text"
	atspiIfaceEditText = "org.a11y.atspi.EditableText"
	atspiIfaceValue    = "org.a11y.atspi.Value"
	atspiCoordScreen   = uint32(0)
)

// AT-SPI2 state bit indices (AtspiStateType from at-spi2-core).
const (
	atspiStateChecked   = 4
	atspiStateEnabled   = 8
	atspiStateExpanded  = 10
	atspiStateFocused   = 12
	atspiStateSelected  = 23
	atspiStateSensitive = 24
	atspiStateShowing   = 25
	atspiStateVisible   = 30
)

type atspiRef struct {
	Bus  string
	Path dbus.ObjectPath
}

func dialATSPI(ctx context.Context) (*dbus.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	addr := strings.TrimSpace(os.Getenv("AT_SPI_BUS_ADDRESS"))
	if addr == "" {
		sess, err := dbus.SessionBusPrivate()
		if err != nil {
			return nil, err
		}
		defer sess.Close()
		if err := sess.Auth(nil); err != nil {
			return nil, err
		}
		if err := sess.Hello(); err != nil {
			return nil, err
		}
		var out string
		if err := sess.Object(atspiBusName, atspiBusPath).CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&out); err != nil {
			return nil, err
		}
		addr = strings.TrimSpace(out)
	}
	if addr == "" {
		return nil, errors.New("atspi_unavailable")
	}
	conn, err := dbus.Dial(addr)
	if err != nil {
		return nil, err
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func atspiHasState(states []uint32, bit int) bool {
	word := bit / 32
	if word < 0 || word >= len(states) {
		return false
	}
	return (states[word] & (1 << uint(bit%32))) != 0
}

func atspiPID(ctx context.Context, conn *dbus.Conn, bus string) int {
	if bus == "" {
		return 0
	}
	var pid uint32
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, bus).Store(&pid); err != nil {
		return 0
	}
	return int(pid)
}

func linuxProcessApp(pid int) (App, error) {
	if pid <= 0 {
		return App{}, errors.New("invalid_pid")
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil || exe == "" {
		return App{}, errors.New("process_unavailable")
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	statRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return App{}, err
	}
	started := parseLinuxProcStatStart(string(statRaw))
	if started == "" {
		return App{}, errors.New("process_start_unavailable")
	}
	name := filepath.Base(exe)
	return App{
		ID:       strconv.Itoa(pid) + ":" + started,
		PID:      pid,
		Name:     name,
		BundleID: strings.ToLower(name),
		Path:     exe,
		Started:  started,
	}, nil
}

func atspiChildren(ctx context.Context, conn *dbus.Conn, ref atspiRef) []atspiRef {
	obj := conn.Object(ref.Bus, ref.Path)
	var raw []atspiRef
	if err := obj.CallWithContext(ctx, atspiIfaceAccess+".GetChildren", 0).Store(&raw); err != nil {
		return nil
	}
	out := make([]atspiRef, 0, len(raw))
	for _, child := range raw {
		if child.Bus != "" && child.Path != "" && child.Path != "/org/a11y/atspi/null" {
			out = append(out, child)
		}
	}
	return out
}

func atspiPropString(ctx context.Context, conn *dbus.Conn, ref atspiRef, prop string) string {
	var v dbus.Variant
	if err := conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, atspiIfaceAccess, prop).Store(&v); err != nil {
		return ""
	}
	s, _ := v.Value().(string)
	return s
}

func atspiRoleName(ctx context.Context, conn *dbus.Conn, ref atspiRef) string {
	var role string
	if err := conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiIfaceAccess+".GetRoleName", 0).Store(&role); err != nil {
		return ""
	}
	return strings.TrimSpace(role)
}

func atspiExtents(ctx context.Context, conn *dbus.Conn, ref atspiRef) (Rect, bool) {
	var box struct {
		X int32
		Y int32
		W int32
		H int32
	}
	if err := conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiIfaceComp+".GetExtents", 0, atspiCoordScreen).Store(&box); err != nil {
		return Rect{}, false
	}
	if box.W <= 0 || box.H <= 0 {
		return Rect{}, false
	}
	return Rect{X: float64(box.X), Y: float64(box.Y), Width: float64(box.W), Height: float64(box.H)}, true
}

func atspiStates(ctx context.Context, conn *dbus.Conn, ref atspiRef) []uint32 {
	var states []uint32
	_ = conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiIfaceAccess+".GetState", 0).Store(&states)
	return states
}

func atspiInterfaces(ctx context.Context, conn *dbus.Conn, ref atspiRef) map[string]bool {
	var ifaces []string
	_ = conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiIfaceAccess+".GetInterfaces", 0).Store(&ifaces)
	set := make(map[string]bool, len(ifaces))
	for _, s := range ifaces {
		set[s] = true
		set[strings.TrimPrefix(s, "org.a11y.atspi.")] = true
	}
	return set
}

func atspiRawText(ctx context.Context, conn *dbus.Conn, ref atspiRef, ifaces map[string]bool) string {
	if !ifaces["Text"] {
		return ""
	}
	var txt string
	if err := conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiIfaceText+".GetText", 0, int32(0), int32(-1)).Store(&txt); err == nil {
		return txt
	}
	return ""
}

func atspiTextValue(ctx context.Context, conn *dbus.Conn, ref atspiRef, ifaces map[string]bool) string {
	if ifaces["Text"] {
		var txt string
		if err := conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiIfaceText+".GetText", 0, int32(0), int32(-1)).Store(&txt); err == nil {
			runes := []rune(txt)
			if len(runes) > 1000 {
				return string(runes[:496]) + " [...] " + string(runes[len(runes)-497:])
			}
			return txt
		}
	}
	if ifaces["Value"] {
		var v dbus.Variant
		if err := conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, atspiIfaceValue, "CurrentValue").Store(&v); err == nil {
			return fmt.Sprint(v.Value())
		}
	}
	return ""
}

func isATSPIInteractiveRole(role string) bool {
	switch strings.ToLower(role) {
	case "push button", "toggle button", "check box", "radio button", "text",
		"password text", "entry", "combo box", "menu item", "check menu item",
		"radio menu item", "page tab", "link", "slider", "spin button",
		"list item", "tree item", "switch", "menu", "tool bar button":
		return true
	default:
		return false
	}
}

func isATSPIContainerRole(role string) bool {
	switch strings.ToLower(role) {
	case "frame", "window", "dialog", "panel", "filler", "scroll pane",
		"split pane", "viewport", "document frame", "document web", "section",
		"list", "table", "tree", "tree table", "page tab list", "tool bar",
		"menu bar", "scroll bar", "application", "grouping", "unknown":
		return true
	default:
		return false
	}
}

func atspiApps(ctx context.Context) ([]App, error) {
	conn, err := dialATSPI(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	children := atspiChildren(ctx, conn, atspiRef{Bus: atspiRegistryName, Path: atspiRootPath})
	seen := make(map[int]bool)
	selfPID := os.Getpid()
	apps := make([]App, 0, len(children))
	for _, ref := range children {
		pid := atspiPID(ctx, conn, ref.Bus)
		if pid <= 0 || pid == selfPID || seen[pid] {
			continue
		}
		seen[pid] = true
		app, err := linuxProcessApp(pid)
		if err != nil {
			continue
		}
		if label := strings.TrimSpace(atspiPropString(ctx, conn, ref, "Name")); label != "" {
			app.Name = label
		}
		apps = append(apps, app)
	}
	return apps, nil
}

type atspiWindowEntry struct {
	Window Window
	Ref    atspiRef
}

func atspiFindAppWindows(ctx context.Context, conn *dbus.Conn, pid int) []atspiWindowEntry {
	children := atspiChildren(ctx, conn, atspiRef{Bus: atspiRegistryName, Path: atspiRootPath})
	var out []atspiWindowEntry
	for _, appRef := range children {
		if atspiPID(ctx, conn, appRef.Bus) != pid {
			continue
		}
		for idx, winRef := range atspiChildren(ctx, conn, appRef) {
			bounds, ok := atspiExtents(ctx, conn, winRef)
			if !ok || bounds.Width < 1 || bounds.Height < 1 {
				continue
			}
			states := atspiStates(ctx, conn, winRef)
			if len(states) > 0 && !atspiHasState(states, atspiStateShowing) && !atspiHasState(states, atspiStateVisible) {
				continue
			}
			title := strings.TrimSpace(atspiPropString(ctx, conn, winRef, "Name"))
			winID := fmt.Sprintf("atspi:%d:%d", pid, idx+1)
			out = append(out, atspiWindowEntry{
				Window: Window{ID: winID, Title: title, Bounds: bounds},
				Ref:    winRef,
			})
			if len(out) >= 64 {
				return out
			}
		}
	}
	return out
}

func atspiWalkWindow(ctx context.Context, conn *dbus.Conn, win atspiWindowEntry) ([]Element, bool) {
	deadline := time.Now().Add(1600 * time.Millisecond)
	visited := 0
	const maxVisited = 3000
	complete := true
	var interactive, content []Element

	var walk func(ref atspiRef, depth int)
	walk = func(ref atspiRef, depth int) {
		if depth > 32 || visited >= maxVisited || time.Now().After(deadline) || ctx.Err() != nil {
			complete = false
			return
		}
		visited++
		role := atspiRoleName(ctx, conn, ref)
		if strings.EqualFold(role, "scroll bar") {
			return
		}
		states := atspiStates(ctx, conn, ref)
		secure := strings.EqualFold(role, "password text")
		visible := len(states) == 0 || (atspiHasState(states, atspiStateShowing) && atspiHasState(states, atspiStateVisible))
		bounds, hasSize := atspiExtents(ctx, conn, ref)
		if hasSize && !rectsIntersect(bounds, win.Window.Bounds) {
			visible = false
		}
		ifaces := atspiInterfaces(ctx, conn, ref)
		isInter := secure || isATSPIInteractiveRole(role) || (ifaces["Action"] && hasSize && !isATSPIContainerRole(role))

		var name, val string
		if !secure {
			name = strings.TrimSpace(atspiPropString(ctx, conn, ref, "Name"))
			if runes := []rune(name); len(runes) > 256 {
				name = string(runes[:256])
			}
			val = atspiTextValue(ctx, conn, ref, ifaces)
			if name != "" && name == val {
				val = ""
			}
		}
		thinNameless := isInter && !secure && name == "" && val == "" && (bounds.Width <= 12 || bounds.Height <= 12)
		shouldEmit := secure || (isInter && visible && hasSize && !thinNameless) ||
			(!isATSPIContainerRole(role) && visible && hasSize && (name != "" || val != ""))
		if shouldEmit {
			el := Element{
				WindowID: win.Window.ID,
				NativeID: ref.Bus + "|" + string(ref.Path),
				Role:     role,
				Name:     name,
				Value:    val,
				Bounds:   bounds,
				Depth:    depth,
				Secure:   secure,
				Focused:  atspiHasState(states, atspiStateFocused),
				Disabled: isInter && len(states) > 0 && (!atspiHasState(states, atspiStateEnabled) || !atspiHasState(states, atspiStateSensitive)),
			}
			if !secure {
				if strings.Contains(strings.ToLower(role), "check") || strings.Contains(strings.ToLower(role), "toggle") || strings.Contains(strings.ToLower(role), "switch") || strings.Contains(strings.ToLower(role), "radio") {
					v := atspiHasState(states, atspiStateChecked)
					el.Checked = &v
				}
				if atspiHasState(states, atspiStateSelected) {
					v := true
					el.Selected = &v
				}
				if atspiHasState(states, atspiStateExpanded) {
					v := true
					el.Expanded = &v
				}
			}
			if isInter {
				interactive = append(interactive, el)
			} else if len(content) < 900 {
				content = append(content, el)
			} else {
				complete = false
			}
		}
		if secure {
			return
		}
		if depth > 0 && hasSize && !visible && !strings.EqualFold(role, "menu") && !strings.EqualFold(role, "dialog") {
			return
		}
		for _, child := range atspiChildren(ctx, conn, ref) {
			if visited >= maxVisited || time.Now().After(deadline) || ctx.Err() != nil {
				complete = false
				break
			}
			walk(child, depth+1)
		}
	}

	walk(win.Ref, 0)

	merged := make([]Element, 0, min(300, len(interactive)+len(content)))
	if len(interactive) <= 300 {
		merged = append(merged, interactive...)
	} else {
		picked := make(map[int]bool, 300)
		for i, el := range interactive {
			if len(picked) >= 32 {
				break
			}
			if el.Focused || el.Secure {
				picked[i] = true
			}
		}
		slots := 300 - len(picked)
		step := float64(len(interactive)) / float64(max(1, slots))
		for k := 0; k < slots; k++ {
			idx := min(len(interactive)-1, int(float64(k)*step))
			for picked[idx] && idx+1 < len(interactive) {
				idx++
			}
			picked[idx] = true
		}
		for i := range interactive {
			if picked[i] {
				merged = append(merged, interactive[i])
			}
		}
	}
	if len(merged) < 300 && len(content) > 0 {
		remain := 300 - len(merged)
		start := max(0, len(content)-remain)
		merged = append(merged, content[start:]...)
	}
	for i := range merged {
		merged[i].ID = i + 1
	}
	return merged, complete && len(interactive)+len(content) <= 300
}

func atspiSemanticAction(ctx context.Context, conn *dbus.Conn, app App, element Element, action Action) error {
	parts := strings.SplitN(element.NativeID, "|", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ErrSemanticUnsupported
	}
	ref := atspiRef{Bus: parts[0], Path: dbus.ObjectPath(parts[1])}
	if atspiPID(ctx, conn, ref.Bus) != app.PID {
		return errors.New("target_app_changed")
	}
	role := atspiRoleName(ctx, conn, ref)
	if strings.EqualFold(role, "password text") {
		return errors.New("secure_field_requires_manual_input")
	}
	states := atspiStates(ctx, conn, ref)
	if len(states) > 0 && (!atspiHasState(states, atspiStateEnabled) || !atspiHasState(states, atspiStateSensitive)) {
		return errors.New("element_disabled")
	}
	bounds, ok := atspiExtents(ctx, conn, ref)
	if !ok || math.Abs(bounds.X-element.Bounds.X) > 3.0 || math.Abs(bounds.Y-element.Bounds.Y) > 3.0 ||
		math.Abs(bounds.Width-element.Bounds.Width) > 3.0 || math.Abs(bounds.Height-element.Bounds.Height) > 3.0 {
		return errors.New("element_changed_requires_observation")
	}
	ifaces := atspiInterfaces(ctx, conn, ref)
	obj := conn.Object(ref.Bus, ref.Path)
	switch action.Action {
	case "click":
		if (action.Button != "" && action.Button != "left") || action.ClickCount > 1 || len(action.Modifiers) > 0 || !ifaces["Action"] {
			return ErrSemanticUnsupported
		}
		var done bool
		if err := obj.CallWithContext(ctx, atspiIfaceAction+".DoAction", 0, int32(0)).Store(&done); err != nil {
			return err
		}
		if !done {
			return ErrSemanticUnsupported
		}
		return nil
	case "type":
		if action.Key != "" || !ifaces["EditableText"] {
			return ErrSemanticUnsupported
		}
		orig := atspiRawText(ctx, conn, ref, ifaces)
		if !action.Clear && orig != "" {
			return ErrSemanticUnsupported
		}
		var okSet bool
		if err := obj.CallWithContext(ctx, atspiIfaceEditText+".SetTextContents", 0, action.Text).Store(&okSet); err != nil {
			return err
		}
		if !okSet {
			return ErrSemanticUnsupported
		}
		after := atspiRawText(ctx, conn, ref, ifaces)
		if after == action.Text {
			return nil
		}
		if after == orig {
			return ErrSemanticUnsupported
		}
		return errors.New("semantic_type_partial_mutation")
	default:
		return ErrSemanticUnsupported
	}
}

// atspiFocusedIsSecure inspects the target app's AT-SPI2 tree to verify the
// currently focused element is not a password field before keyboard dispatch.
func atspiFocusedIsSecure(ctx context.Context, pid int, windowID string) bool {
	conn, err := dialATSPI(ctx)
	if err != nil {
		return false
	}
	defer conn.Close()
	entries := atspiFindAppWindows(ctx, conn, pid)
	deadline := time.Now().Add(400 * time.Millisecond)
	visited := 0
	const maxVisited = 1500
	foundSecure := false
	foundFocused := false

	var walk func(ref atspiRef, depth int)
	walk = func(ref atspiRef, depth int) {
		if foundFocused || depth > 24 || visited >= maxVisited || time.Now().After(deadline) || ctx.Err() != nil {
			return
		}
		visited++
		states := atspiStates(ctx, conn, ref)
		if atspiHasState(states, atspiStateFocused) {
			foundFocused = true
			if strings.EqualFold(atspiRoleName(ctx, conn, ref), "password text") {
				foundSecure = true
			}
			return
		}
		for _, child := range atspiChildren(ctx, conn, ref) {
			if foundFocused || visited >= maxVisited || time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			walk(child, depth+1)
		}
	}

	for _, entry := range entries {
		if windowID == "" || entry.Window.ID == windowID {
			walk(entry.Ref, 0)
			if foundFocused {
				return foundSecure
			}
		}
	}
	return foundSecure
}
