package computer

import "errors"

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
	a.X = oldBounds.X + oldBounds.Width/2
	a.Y = oldBounds.Y + oldBounds.Height/2
	return target, nil
}

func sameElement(expected Element, expectedBounds Rect, candidate Element, window Window) bool {
	return candidate.Role == expected.Role && candidate.Name == expected.Name && candidate.NativeID == expected.NativeID &&
		relativeBounds(candidate.Bounds, window.Bounds) == expectedBounds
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
