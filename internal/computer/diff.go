package computer

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	CoordSpaceWindow     = "window"
	CoordSpaceImage      = "image"
	CoordSpaceNormalized = "normalized"
)

// NormalizeCoordinateSpace validates and canonicalizes an optional coordinate
// space specifier ("window", "image", or "normalized"). Empty defaults to "window".
func NormalizeCoordinateSpace(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", CoordSpaceWindow:
		return CoordSpaceWindow, nil
	case CoordSpaceImage:
		return CoordSpaceImage, nil
	case CoordSpaceNormalized:
		return CoordSpaceNormalized, nil
	default:
		return "", errors.New("invalid_coordinate_space")
	}
}

func (o observation) viewRect() Rect {
	if o.cropRegion != nil && o.cropRegion.Width > 0 && o.cropRegion.Height > 0 {
		return *o.cropRegion
	}
	return Rect{X: 0, Y: 0, Width: o.window.Bounds.Width, Height: o.window.Bounds.Height}
}

func mapPointToWindow(x, y float64, space string, view Rect, imgW, imgH int) (float64, float64, error) {
	switch space {
	case "", CoordSpaceWindow:
		return x, y, nil
	case CoordSpaceImage:
		if imgW <= 0 || imgH <= 0 {
			return 0, 0, errors.New("image_coordinates_require_screenshot")
		}
		if x < 0 || y < 0 || x > float64(imgW) || y > float64(imgH) {
			return 0, 0, errors.New("invalid_coordinates")
		}
		wx := view.X + (x/float64(imgW))*view.Width
		wy := view.Y + (y/float64(imgH))*view.Height
		return clampCoord(wx, view.X, view.X+view.Width), clampCoord(wy, view.Y, view.Y+view.Height), nil
	case CoordSpaceNormalized:
		if x < 0 || y < 0 || x > 1000 || y > 1000 {
			return 0, 0, errors.New("invalid_coordinates")
		}
		wx := view.X + (x/1000.0)*view.Width
		wy := view.Y + (y/1000.0)*view.Height
		return clampCoord(wx, view.X, view.X+view.Width), clampCoord(wy, view.Y, view.Y+view.Height), nil
	default:
		return 0, 0, errors.New("invalid_coordinate_space")
	}
}

func clampCoord(v, lo, hi float64) float64 {
	if hi <= lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v >= hi {
		return math.Nextafter(hi, lo)
	}
	return v
}

// resolveActionCoordinates translates manual point coordinates from the
// caller's chosen coordinateSpace ("window", "image", or "normalized") into
// original window-relative points. Element-targeted actions ignore manual coords.
func resolveActionCoordinates(a *Action, obs observation) error {
	space, err := NormalizeCoordinateSpace(a.CoordinateSpace)
	if err != nil {
		return err
	}
	if a.ElementID > 0 || strings.TrimSpace(a.Target) != "" || space == CoordSpaceWindow {
		return nil
	}
	view := obs.viewRect()
	needsStart := a.PointProvided || a.Action == "click" || a.Action == "move" || a.Action == "scroll" || a.Action == "drag"
	if needsStart {
		wx, wy, err := mapPointToWindow(a.X, a.Y, space, view, obs.imageWidth, obs.imageHeight)
		if err != nil {
			return err
		}
		a.X, a.Y = wx, wy
	}
	if a.Action == "drag" {
		ex, ey, err := mapPointToWindow(a.EndX, a.EndY, space, view, obs.imageWidth, obs.imageHeight)
		if err != nil {
			return err
		}
		a.EndX, a.EndY = ex, ey
	}
	a.CoordinateSpace = CoordSpaceWindow
	return nil
}

// resolveRegionToWindow converts an optional zoom/crop region into clamped
// window-relative bounds.
func resolveRegionToWindow(region Rect, space string, win Window, ref *observation) (Rect, error) {
	norm, err := NormalizeCoordinateSpace(space)
	if err != nil {
		return Rect{}, err
	}
	for _, n := range []float64{region.X, region.Y, region.Width, region.Height} {
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 16384 {
			return Rect{}, errors.New("invalid_region")
		}
	}
	if region.Width < 1 || region.Height < 1 {
		return Rect{}, errors.New("invalid_region")
	}
	view := Rect{X: 0, Y: 0, Width: win.Bounds.Width, Height: win.Bounds.Height}
	imgW, imgH := 0, 0
	if ref != nil && ref.window.ID == win.ID {
		view = ref.viewRect()
		imgW, imgH = ref.imageWidth, ref.imageHeight
	}
	var x0, y0, x1, y1 float64
	switch norm {
	case CoordSpaceWindow:
		x0, y0 = region.X, region.Y
		x1, y1 = region.X+region.Width, region.Y+region.Height
	case CoordSpaceImage:
		if imgW <= 0 || imgH <= 0 {
			return Rect{}, errors.New("image_coordinates_require_screenshot")
		}
		x0 = view.X + (region.X/float64(imgW))*view.Width
		y0 = view.Y + (region.Y/float64(imgH))*view.Height
		x1 = view.X + ((region.X+region.Width)/float64(imgW))*view.Width
		y1 = view.Y + ((region.Y+region.Height)/float64(imgH))*view.Height
	case CoordSpaceNormalized:
		if region.X > 1000 || region.Y > 1000 || region.X+region.Width > 1000.5 || region.Y+region.Height > 1000.5 {
			return Rect{}, errors.New("invalid_region")
		}
		x0 = view.X + (region.X/1000.0)*view.Width
		y0 = view.Y + (region.Y/1000.0)*view.Height
		x1 = view.X + ((region.X+region.Width)/1000.0)*view.Width
		y1 = view.Y + ((region.Y+region.Height)/1000.0)*view.Height
	}
	x0 = math.Max(0, math.Min(x0, win.Bounds.Width))
	y0 = math.Max(0, math.Min(y0, win.Bounds.Height))
	x1 = math.Max(x0, math.Min(x1, win.Bounds.Width))
	y1 = math.Max(y0, math.Min(y1, win.Bounds.Height))
	if x1-x0 < 4 || y1-y0 < 4 {
		return Rect{}, errors.New("invalid_region")
	}
	return Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}, nil
}

// ElementValueDiff describes a non-secure control whose value changed between
// pre-input and post-input observations.
type ElementValueDiff struct {
	ID     int    `json:"id"`
	Role   string `json:"role"`
	Name   string `json:"name,omitempty"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// ObservationDiff summarizes concrete UI tree changes across an action so the
// model immediately sees what changed without diffing hundreds of elements.
type ObservationDiff struct {
	WindowChanged bool               `json:"windowChanged,omitempty"`
	FocusChanged  string             `json:"focusChanged,omitempty"`
	Added         []string           `json:"added,omitempty"`
	Removed       []string           `json:"removed,omitempty"`
	ValueChanged  []ElementValueDiff `json:"valueChanged,omitempty"`
	StateChanged  []string           `json:"stateChanged,omitempty"`
}

const maxDiffEntries = 12

func elementRelBoundsForDiff(el Element, win Window) Rect {
	if el.WindowBounds != nil {
		return *el.WindowBounds
	}
	if el.Bounds.Width > 0 && el.Bounds.Height > 0 {
		return relativeBounds(el.Bounds, win.Bounds)
	}
	return Rect{}
}

func elementDiffKey(el Element, win Window) string {
	rb := elementRelBoundsForDiff(el, win)
	bx := int(math.Round(rb.X / 8))
	by := int(math.Round(rb.Y / 8))
	return fmt.Sprintf("%s|%s|%d,%d", el.Role, el.Name, bx, by)
}

func formatElementBrief(el Element) string {
	label := el.Name
	if label == "" && !el.Secure {
		label = el.Value
	}
	if runes := []rune(label); len(runes) > 60 {
		label = string(runes[:60]) + "..."
	}
	if el.ID > 0 {
		if label != "" {
			return fmt.Sprintf("[%d] %s %q", el.ID, el.Role, label)
		}
		return fmt.Sprintf("[%d] %s", el.ID, el.Role)
	}
	if label != "" {
		return fmt.Sprintf("%s %q", el.Role, label)
	}
	return el.Role
}

func formatElementState(el Element) string {
	var parts []string
	if el.Disabled {
		parts = append(parts, "disabled")
	}
	if el.Checked != nil {
		parts = append(parts, fmt.Sprintf("checked=%v", *el.Checked))
	}
	if el.Selected != nil {
		parts = append(parts, fmt.Sprintf("selected=%v", *el.Selected))
	}
	if el.Expanded != nil {
		parts = append(parts, fmt.Sprintf("expanded=%v", *el.Expanded))
	}
	return strings.Join(parts, ",")
}

func computeObservationDiff(before, after Snapshot) *ObservationDiff {
	if len(before.Elements) == 0 && len(after.Elements) == 0 && before.WindowID == after.WindowID {
		return nil
	}
	beforeWin, _ := snapshotWindow(before, before.WindowID)
	afterWin, _ := snapshotWindow(after, after.WindowID)
	diff := &ObservationDiff{
		WindowChanged: before.WindowID != "" && after.WindowID != "" && before.WindowID != after.WindowID,
	}
	beforeMap := make(map[string]Element, len(before.Elements))
	var beforeFocus, afterFocus string
	for _, el := range before.Elements {
		if el.Secure {
			continue
		}
		if el.Focused && beforeFocus == "" {
			beforeFocus = formatElementBrief(el)
		}
		k := elementDiffKey(el, beforeWin)
		if _, exists := beforeMap[k]; !exists {
			beforeMap[k] = el
		}
	}
	beforeHasOCR := before.OCRApplied
	if !beforeHasOCR {
		for _, el := range before.Elements {
			if el.Source == "ocr" {
				beforeHasOCR = true
				break
			}
		}
	}
	afterSeen := make(map[string]bool, len(after.Elements))
	for _, el := range after.Elements {
		if el.Secure || (!beforeHasOCR && el.Source == "ocr") {
			continue
		}
		if el.Focused && afterFocus == "" {
			afterFocus = formatElementBrief(el)
		}
		k := elementDiffKey(el, afterWin)
		afterSeen[k] = true
		prev, existed := beforeMap[k]
		if !existed {
			if len(diff.Added) < maxDiffEntries {
				diff.Added = append(diff.Added, formatElementBrief(el))
			}
			continue
		}
		if prev.Value != el.Value && len(diff.ValueChanged) < maxDiffEntries {
			diff.ValueChanged = append(diff.ValueChanged, ElementValueDiff{
				ID:     el.ID,
				Role:   el.Role,
				Name:   el.Name,
				Before: truncateDiffValue(prev.Value),
				After:  truncateDiffValue(el.Value),
			})
		}
		prevState, nextState := formatElementState(prev), formatElementState(el)
		if prevState != nextState && len(diff.StateChanged) < maxDiffEntries {
			diff.StateChanged = append(diff.StateChanged, formatElementBrief(el)+" "+nextState)
		}
	}
	for k, prev := range beforeMap {
		if !afterSeen[k] && len(diff.Removed) < maxDiffEntries {
			diff.Removed = append(diff.Removed, formatElementBrief(prev))
		}
	}
	if afterFocus != beforeFocus && afterFocus != "" {
		diff.FocusChanged = afterFocus
	}
	if !diff.WindowChanged && diff.FocusChanged == "" && len(diff.Added) == 0 && len(diff.Removed) == 0 && len(diff.ValueChanged) == 0 && len(diff.StateChanged) == 0 {
		return nil
	}
	return diff
}

func truncateDiffValue(s string) string {
	runes := []rune(s)
	if len(runes) <= 80 {
		return s
	}
	return string(runes[:77]) + "..."
}
