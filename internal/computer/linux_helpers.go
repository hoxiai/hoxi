package computer

import (
	"strconv"
	"strings"
)

// parseLinuxProcStatStart extracts field 22 (starttime in clock ticks) from
// /proc/<pid>/stat safely even when the process comm name contains spaces or ')'.
func parseLinuxProcStatStart(statLine string) string {
	closeIdx := strings.LastIndexByte(statLine, ')')
	if closeIdx < 0 || closeIdx+2 >= len(statLine) {
		return ""
	}
	fields := strings.Fields(statLine[closeIdx+2:])
	// After ") ", field 3 (state) is index 0, so field 22 (starttime) is index 19.
	if len(fields) <= 19 {
		return ""
	}
	return fields[19]
}

// parseTesseractTSV converts tesseract TSV stdout into line-grouped OCRTextBox
// entries scaled from source image dimensions to window-relative coordinates.
func parseTesseractTSV(tsv string, imgW, imgH int, winW, winH float64) []OCRTextBox {
	if imgW <= 0 || imgH <= 0 || winW <= 0 || winH <= 0 {
		return nil
	}
	sx := winW / float64(imgW)
	sy := winH / float64(imgH)
	type lineAcc struct {
		words      []string
		minX, minY float64
		maxX, maxY float64
		confSum    float64
		confCount  int
	}
	lines := make(map[string]*lineAcc)
	var order []string
	for idx, row := range strings.Split(tsv, "\n") {
		if idx == 0 {
			continue // header
		}
		cols := strings.Split(row, "\t")
		if len(cols) < 12 {
			continue
		}
		text := strings.TrimSpace(cols[11])
		if text == "" {
			continue
		}
		conf, err := strconv.ParseFloat(strings.TrimSpace(cols[10]), 64)
		if err != nil || conf < 35 {
			continue
		}
		left, e1 := strconv.ParseFloat(strings.TrimSpace(cols[6]), 64)
		top, e2 := strconv.ParseFloat(strings.TrimSpace(cols[7]), 64)
		width, e3 := strconv.ParseFloat(strings.TrimSpace(cols[8]), 64)
		height, e4 := strconv.ParseFloat(strings.TrimSpace(cols[9]), 64)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || width < 2 || height < 2 {
			continue
		}
		key := cols[1] + ":" + cols[2] + ":" + cols[3] + ":" + cols[4]
		acc, ok := lines[key]
		if !ok {
			acc = &lineAcc{minX: left, minY: top, maxX: left + width, maxY: top + height}
			lines[key] = acc
			order = append(order, key)
		} else {
			if left < acc.minX {
				acc.minX = left
			}
			if top < acc.minY {
				acc.minY = top
			}
			if left+width > acc.maxX {
				acc.maxX = left + width
			}
			if top+height > acc.maxY {
				acc.maxY = top + height
			}
		}
		acc.words = append(acc.words, text)
		acc.confSum += conf / 100.0
		acc.confCount++
	}
	out := make([]OCRTextBox, 0, min(150, len(order)))
	for _, key := range order {
		if len(out) >= 150 {
			break
		}
		acc := lines[key]
		joined := strings.TrimSpace(strings.Join(acc.words, " "))
		if joined == "" || acc.maxX <= acc.minX || acc.maxY <= acc.minY {
			continue
		}
		if runes := []rune(joined); len(runes) > 256 {
			joined = string(runes[:256])
		}
		out = append(out, OCRTextBox{
			Text:       joined,
			Confidence: acc.confSum / float64(max(1, acc.confCount)),
			Bounds: Rect{
				X:      acc.minX * sx,
				Y:      acc.minY * sy,
				Width:  (acc.maxX - acc.minX) * sx,
				Height: (acc.maxY - acc.minY) * sy,
			},
		})
	}
	return out
}

// mapDOMKeyToX11 converts a Hoxi DOM-style KeyChord into an xdotool key string.
func mapDOMKeyToX11(chord KeyChord) (string, bool) {
	keyMap := map[string]string{
		"Enter":      "Return",
		"Tab":        "Tab",
		"Escape":     "Escape",
		"Backspace":  "BackSpace",
		"Delete":     "Delete",
		"ArrowLeft":  "Left",
		"ArrowRight": "Right",
		"ArrowUp":    "Up",
		"ArrowDown":  "Down",
		"Home":       "Home",
		"End":        "End",
		"PageUp":     "Page_Up",
		"PageDown":   "Page_Down",
		"Space":      "space",
		"F1":         "F1", "F2": "F2", "F3": "F3", "F4": "F4",
		"F5": "F5", "F6": "F6", "F7": "F7", "F8": "F8",
		"F9": "F9", "F10": "F10", "F11": "F11", "F12": "F12",
		"-": "minus", "=": "equal", "[": "bracketleft", "]": "bracketright",
		"\\": "backslash", ";": "semicolon", "'": "apostrophe", ",": "comma",
		".": "period", "/": "slash", "`": "grave", " ": "space",
	}
	sym, ok := keyMap[chord.Key]
	if !ok {
		if len(chord.Key) == 1 && ((chord.Key[0] >= 'a' && chord.Key[0] <= 'z') || (chord.Key[0] >= 'A' && chord.Key[0] <= 'Z') || (chord.Key[0] >= '0' && chord.Key[0] <= '9')) {
			sym = chord.Key
		} else {
			return "", false
		}
	}
	var parts []string
	if chord.Control {
		parts = append(parts, "ctrl")
	}
	if chord.Alt {
		parts = append(parts, "alt")
	}
	if chord.Shift {
		parts = append(parts, "shift")
	}
	if chord.Meta {
		parts = append(parts, "super")
	}
	parts = append(parts, sym)
	return strings.Join(parts, "+"), true
}
