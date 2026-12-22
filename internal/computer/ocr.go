package computer

import (
	"context"
	"math"
	"strings"
)

// OCRTextBox represents a locally recognized text bounding box in
// window-relative logical coordinates.
type OCRTextBox struct {
	Text       string  `json:"text"`
	Bounds     Rect    `json:"bounds"`
	Confidence float64 `json:"confidence,omitempty"`
}

// OCRBackend optionally runs native OS local text recognition (Apple Vision on
// macOS, Windows.Media.Ocr on Windows) over a captured window screenshot so
// self-drawn UIs with sparse accessibility trees still expose clickable text.
type OCRBackend interface {
	RecognizeWindowText(ctx context.Context, app App, window Window, imageB64 string) ([]OCRTextBox, error)
}

const (
	ocrSparseInteractiveThreshold = 8
	ocrMinConfidence              = 0.35
)

func shouldAutoRunOCR(elements []Element) bool {
	interactive := 0
	for _, el := range elements {
		if el.Secure || el.Disabled {
			continue
		}
		if el.Source == "ocr" {
			continue
		}
		if isInteractiveElementRole(el.Role) && el.Role != "AXGroup" && el.Role != "AXCell" && el.Role != "AXRow" {
			interactive++
			if interactive >= ocrSparseInteractiveThreshold {
				return false
			}
		}
	}
	return true
}

func rectIoU(a, b Rect) float64 {
	x0 := math.Max(a.X, b.X)
	y0 := math.Max(a.Y, b.Y)
	x1 := math.Min(a.X+a.Width, b.X+b.Width)
	y1 := math.Min(a.Y+a.Height, b.Y+b.Height)
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	inter := (x1 - x0) * (y1 - y0)
	union := a.Width*a.Height + b.Width*b.Height - inter
	if union <= 0 {
		return 0
	}
	return inter / union
}

func rectOverlapFraction(inner, outer Rect) float64 {
	area := inner.Width * inner.Height
	if area <= 0 {
		return 0
	}
	x0 := math.Max(inner.X, outer.X)
	y0 := math.Max(inner.Y, outer.Y)
	x1 := math.Min(inner.X+inner.Width, outer.X+outer.Width)
	y1 := math.Min(inner.Y+inner.Height, outer.Y+outer.Height)
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	return ((x1 - x0) * (y1 - y0)) / area
}

// mergeOCRElements deduplicates local OCR text boxes against existing AX
// elements (UFO2-style IoU fusion) and strictly excludes any box overlapping a
// secure/password AX control.
func mergeOCRElements(axElements []Element, window Window, boxes []OCRTextBox, maxElements int) []Element {
	if len(boxes) == 0 || len(axElements) >= maxElements {
		return axElements
	}
	out := make([]Element, len(axElements), min(maxElements, len(axElements)+len(boxes)))
	copy(out, axElements)

	secureRects := make([]Rect, 0)
	for _, el := range axElements {
		if el.Secure && el.WindowBounds != nil {
			secureRects = append(secureRects, *el.WindowBounds)
		}
	}

	nextID := 1
	for _, el := range out {
		if el.ID >= nextID {
			nextID = el.ID + 1
		}
	}

	for _, box := range boxes {
		if len(out) >= maxElements {
			break
		}
		text := strings.TrimSpace(box.Text)
		if text == "" || (box.Confidence > 0 && box.Confidence < ocrMinConfidence) {
			continue
		}
		if runes := []rune(text); len(runes) > 256 {
			text = string(runes[:256])
		}
		if box.Bounds.Width < 3 || box.Bounds.Height < 3 {
			continue
		}
		// Never expose or target OCR text inside or overlapping a password field.
		overlapsSecure := false
		for _, sr := range secureRects {
			if rectsIntersect(box.Bounds, sr) {
				overlapsSecure = true
				break
			}
		}
		if overlapsSecure {
			continue
		}
		// Skip OCR boxes already represented by an AX element.
		duplicate := false
		lowerText := strings.ToLower(text)
		for _, el := range axElements {
			if el.WindowBounds == nil {
				continue
			}
			wb := *el.WindowBounds
			if rectIoU(box.Bounds, wb) >= 0.35 {
				duplicate = true
				break
			}
			if rectOverlapFraction(box.Bounds, wb) >= 0.65 {
				axLabel := strings.ToLower(strings.TrimSpace(el.Name + " " + el.Value))
				if axLabel != "" && (strings.Contains(axLabel, lowerText) || strings.Contains(lowerText, axLabel)) {
					duplicate = true
					break
				}
			}
		}
		if duplicate {
			continue
		}
		rel := box.Bounds
		abs := Rect{
			X:      window.Bounds.X + rel.X,
			Y:      window.Bounds.Y + rel.Y,
			Width:  rel.Width,
			Height: rel.Height,
		}
		out = append(out, Element{
			ID:           nextID,
			WindowID:     window.ID,
			Role:         "OCRText",
			Name:         text,
			Bounds:       abs,
			WindowBounds: &rel,
			Source:       "ocr",
		})
		nextID++
	}
	return out
}

// overlapsSecureElement reports whether a window-relative point or rect hits
// any live secure (password) element in the window.
func overlapsSecureElement(window Window, ptX, ptY float64, targetRect *Rect, live []Element) bool {
	for _, el := range live {
		if !el.Secure {
			continue
		}
		wb := relativeBounds(el.Bounds, window.Bounds)
		if wb.Width <= 0 || wb.Height <= 0 {
			continue
		}
		if ptX >= wb.X && ptX <= wb.X+wb.Width && ptY >= wb.Y && ptY <= wb.Y+wb.Height {
			return true
		}
		if targetRect != nil && rectsIntersect(*targetRect, wb) {
			return true
		}
	}
	return false
}
