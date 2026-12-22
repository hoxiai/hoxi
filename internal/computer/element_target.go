package computer

import (
	"errors"
	"math"
)

const elementBoundsJitterTolerancePx = 3.0

func pointIn(x, y float64, window Rect) bool {
	return x >= 0 && x < window.Width && y >= 0 && y < window.Height
}

func revalidateElement(a *Action, observed observation, window Window, live []Element) (Element, error) {
	var original *Element
	for i := range observed.elements {
		if observed.elements[i].ID == a.ElementID && observed.elements[i].WindowID == window.ID {
			original = &observed.elements[i]
			break
		}
	}
	if original == nil {
		return Element{}, errors.New("element_not_in_observation")
	}
	if original.Secure {
		return Element{}, errors.New("secure_field_requires_manual_input")
	}
	if original.Disabled {
		return Element{}, errors.New("element_disabled")
	}
	if original.Bounds.Width <= 0 || original.Bounds.Height <= 0 {
		return Element{}, errors.New("element_has_no_bounds")
	}
	oldBounds := relativeBounds(original.Bounds, observed.window.Bounds)
	if original.Source == "ocr" {
		cx := oldBounds.X + oldBounds.Width/2
		cy := oldBounds.Y + oldBounds.Height/2
		if overlapsSecureElement(window, cx, cy, &oldBounds, live) {
			return Element{}, errors.New("secure_field_requires_manual_input")
		}
		a.X = cx
		a.Y = cy
		a.PointProvided = true
		target := *original
		target.Bounds = Rect{
			X:      window.Bounds.X + oldBounds.X,
			Y:      window.Bounds.Y + oldBounds.Y,
			Width:  oldBounds.Width,
			Height: oldBounds.Height,
		}
		return target, nil
	}
	var matches int
	var target Element
	for _, candidate := range live {
		// Snapshot IDs are ranks in the tree, not platform control identities.
		// Confirm text, role, optional native identity, and position together.
		if sameElement(*original, oldBounds, candidate, window) && candidate.Value == original.Value {
			if candidate.Secure || candidate.Disabled {
				return Element{}, errors.New("element_changed_requires_observation")
			}
			matches++
			target = candidate
		}
	}
	if matches != 1 {
		return Element{}, errors.New("element_changed_requires_observation")
	}
	liveRel := relativeBounds(target.Bounds, window.Bounds)
	a.X = liveRel.X + liveRel.Width/2
	a.Y = liveRel.Y + liveRel.Height/2
	return target, nil
}

func sameRectWithin(a, b Rect, tol float64) bool {
	return math.Abs(a.X-b.X) <= tol &&
		math.Abs(a.Y-b.Y) <= tol &&
		math.Abs(a.Width-b.Width) <= tol &&
		math.Abs(a.Height-b.Height) <= tol
}

func sameElement(expected Element, expectedBounds Rect, candidate Element, window Window) bool {
	return candidate.Role == expected.Role && candidate.Name == expected.Name && candidate.NativeID == expected.NativeID &&
		sameRectWithin(relativeBounds(candidate.Bounds, window.Bounds), expectedBounds, elementBoundsJitterTolerancePx)
}

// Keyboard substeps of a targeted type must still operate on the field the
// click was meant to focus. Clear and type can legitimately change its value.
func validateTypeFocus(snapshot Snapshot, window Window, target Element, valueMayChange bool) error {
	actual, ok := snapshotWindow(snapshot, window.ID)
	if !ok || actual.Bounds.Width != window.Bounds.Width || actual.Bounds.Height != window.Bounds.Height {
		return errors.New("window_resized_or_closed")
	}
	var matches int
	for _, elem := range snapshot.Elements {
		if !elem.Focused {
			continue
		}
		if elem.Secure || elem.Disabled || !sameElement(target, relativeBounds(target.Bounds, window.Bounds), elem, actual) ||
			(!valueMayChange && elem.Value != target.Value) {
			return errors.New("type_target_focus_changed")
		}
		matches++
	}
	if matches != 1 {
		return errors.New("type_target_focus_changed")
	}
	return nil
}
