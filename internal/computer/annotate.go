package computer

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"strconv"
	"strings"
)

const (
	maxAnnotatedBadges = 120
	annotateJPEGQual   = 86
)

// crisp 5x7 bitmap glyphs for ASCII digits '0'..'9'.
var digitGlyphs5x7 = [10][7]uint8{
	{0b01110, 0b10001, 0b10011, 0b10101, 0b11001, 0b10001, 0b01110}, // 0
	{0b00100, 0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110}, // 1
	{0b01110, 0b10001, 0b00001, 0b00110, 0b01000, 0b10000, 0b11111}, // 2
	{0b11110, 0b00001, 0b00001, 0b01110, 0b00001, 0b00001, 0b11110}, // 3
	{0b00010, 0b00110, 0b01010, 0b10010, 0b11111, 0b00010, 0b00010}, // 4
	{0b11111, 0b10000, 0b11110, 0b00001, 0b00001, 0b10001, 0b01110}, // 5
	{0b01110, 0b10000, 0b11110, 0b10001, 0b10001, 0b10001, 0b01110}, // 6
	{0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b01000, 0b01000}, // 7
	{0b01110, 0b10001, 0b10001, 0b01110, 0b10001, 0b10001, 0b01110}, // 8
	{0b01110, 0b10001, 0b10001, 0b01111, 0b00001, 0b00001, 0b01110}, // 9
}

func decodeBase64JPEG(b64 string) (image.Image, bool) {
	if strings.TrimSpace(b64) == "" {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) < 4 {
		return nil, false
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil || img == nil {
		return nil, false
	}
	return img, true
}

func encodeBase64JPEG(img image.Image, quality int) (string, bool) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), true
}

// cropSnapshotImage extracts a window-relative sub-region from a captured
// full-window JPEG. When the decoded image is unavailable (e.g. fake test data),
// it returns ok=false so callers can gracefully fall back.
func cropSnapshotImage(b64 string, windowBounds Rect, region Rect) (string, int, int, bool) {
	src, ok := decodeBase64JPEG(b64)
	if !ok || windowBounds.Width <= 0 || windowBounds.Height <= 0 || region.Width <= 0 || region.Height <= 0 {
		return "", 0, 0, false
	}
	sb := src.Bounds()
	imgW, imgH := sb.Dx(), sb.Dy()
	if imgW < 2 || imgH < 2 {
		return "", 0, 0, false
	}
	scaleX := float64(imgW) / windowBounds.Width
	scaleY := float64(imgH) / windowBounds.Height

	x0 := clampInt(int(math.Floor(region.X*scaleX)), 0, imgW-1)
	y0 := clampInt(int(math.Floor(region.Y*scaleY)), 0, imgH-1)
	x1 := clampInt(int(math.Ceil((region.X+region.Width)*scaleX)), x0+1, imgW)
	y1 := clampInt(int(math.Ceil((region.Y+region.Height)*scaleY)), y0+1, imgH)
	cropW, cropH := x1-x0, y1-y0
	if cropW < 1 || cropH < 1 {
		return "", 0, 0, false
	}
	dst := image.NewRGBA(image.Rect(0, 0, cropW, cropH))
	draw.Draw(dst, dst.Bounds(), src, image.Pt(sb.Min.X+x0, sb.Min.Y+y0), draw.Src)
	encoded, ok := encodeBase64JPEG(dst, annotateJPEGQual)
	if !ok {
		return "", 0, 0, false
	}
	return encoded, cropW, cropH, true
}

// annotateSnapshotImage overlays compact Set-of-Mark (SoM) bounding boxes and
// elementID pill badges onto a screenshot JPEG so vision models can ground
// elementIDs directly on the image without guessing coordinates.
func annotateSnapshotImage(b64 string, windowBounds Rect, cropRegion *Rect, elements []Element) (string, int) {
	if len(elements) == 0 || windowBounds.Width <= 0 || windowBounds.Height <= 0 {
		return b64, 0
	}
	src, ok := decodeBase64JPEG(b64)
	if !ok {
		return b64, 0
	}
	sb := src.Bounds()
	imgW, imgH := sb.Dx(), sb.Dy()
	if imgW < 16 || imgH < 16 {
		return b64, 0
	}
	view := Rect{X: 0, Y: 0, Width: windowBounds.Width, Height: windowBounds.Height}
	if cropRegion != nil && cropRegion.Width > 0 && cropRegion.Height > 0 {
		view = *cropRegion
	}
	scaleX := float64(imgW) / view.Width
	scaleY := float64(imgH) / view.Height

	canvas := image.NewRGBA(image.Rect(0, 0, imgW, imgH))
	draw.Draw(canvas, canvas.Bounds(), src, sb.Min, draw.Src)

	placed := make([]image.Rectangle, 0, maxAnnotatedBadges)
	count := 0
	for _, el := range elements {
		if count >= maxAnnotatedBadges {
			break
		}
		if !isAnnotatableElement(el) || el.WindowBounds == nil {
			continue
		}
		wb := *el.WindowBounds
		if !rectsIntersect(wb, view) {
			continue
		}
		rx0 := clampInt(int(math.Round((wb.X-view.X)*scaleX)), 0, imgW-1)
		ry0 := clampInt(int(math.Round((wb.Y-view.Y)*scaleY)), 0, imgH-1)
		rx1 := clampInt(int(math.Round((wb.X+wb.Width-view.X)*scaleX)), 0, imgW-1)
		ry1 := clampInt(int(math.Round((wb.Y+wb.Height-view.Y)*scaleY)), 0, imgH-1)
		if rx1-rx0 < 4 || ry1-ry0 < 4 {
			continue
		}
		// Skip near-full-window containers that would clutter the entire frame.
		if float64(rx1-rx0) > float64(imgW)*0.92 && float64(ry1-ry0) > float64(imgH)*0.85 {
			continue
		}

		badgeColor := somColorForElement(el)
		drawBoxOutline(canvas, image.Rect(rx0, ry0, rx1, ry1), badgeColor)

		label := strconv.Itoa(el.ID)
		bw, bh := somBadgeSize(label)
		badgeRect, found := pickBadgePlacement(image.Rect(rx0, ry0, rx1, ry1), bw, bh, imgW, imgH, placed)
		if found {
			drawSomBadge(canvas, badgeRect, label, badgeColor)
			placed = append(placed, badgeRect)
		}
		count++
	}
	if count == 0 {
		return b64, 0
	}
	encoded, ok := encodeBase64JPEG(canvas, annotateJPEGQual)
	if !ok {
		return b64, 0
	}
	return encoded, count
}

func isAnnotatableElement(el Element) bool {
	if el.ID <= 0 || el.Secure || el.Disabled {
		return false
	}
	if el.Source == "ocr" {
		return true
	}
	return isInteractiveElementRole(el.Role)
}

func isInteractiveElementRole(role string) bool {
	switch role {
	case "AXButton", "AXTextField", "AXTextArea", "AXComboBox", "AXSearchField",
		"AXCheckBox", "AXRadioButton", "AXPopUpButton", "AXMenuButton", "AXMenuItem",
		"AXMenuBarItem", "AXLink", "AXTab", "AXSwitch", "AXSlider", "AXIncrementor",
		"AXDisclosureTriangle", "AXSegmentedControl", "AXColorWell", "AXDateField",
		"AXTimeField", "AXGroup", "AXCell", "AXRow",
		"ControlType.Button", "ControlType.Edit", "ControlType.ComboBox",
		"ControlType.CheckBox", "ControlType.RadioButton", "ControlType.MenuItem",
		"ControlType.TabItem", "ControlType.Hyperlink", "ControlType.ListItem",
		"ControlType.Slider", "ControlType.SplitButton", "ControlType.TreeItem",
		"push button", "toggle button", "check box", "radio button", "text",
		"entry", "combo box", "menu item", "check menu item", "radio menu item",
		"page tab", "link", "slider", "spin button", "list item", "tree item",
		"switch", "menu", "tool bar button",
		"OCRText":
		return true
	default:
		return false
	}
}

func somColorForElement(el Element) color.RGBA {
	if el.Source == "ocr" || el.Role == "OCRText" {
		return color.RGBA{R: 217, G: 83, B: 18, A: 255} // high-contrast orange
	}
	lower := strings.ToLower(el.Role)
	switch {
	case strings.Contains(lower, "text") || strings.Contains(lower, "edit") || strings.Contains(lower, "search") || strings.Contains(lower, "combo"):
		return color.RGBA{R: 13, G: 138, B: 74, A: 255} // emerald for text inputs
	case strings.Contains(lower, "tab") || strings.Contains(lower, "menu") || strings.Contains(lower, "check") || strings.Contains(lower, "switch") || strings.Contains(lower, "radio"):
		return color.RGBA{R: 124, G: 45, B: 178, A: 255} // purple for tabs/menus/toggles
	default:
		return color.RGBA{R: 18, G: 98, B: 226, A: 255} // vivid blue for buttons/links
	}
}

func somBadgeSize(label string) (int, int) {
	if len(label) == 0 {
		return 0, 0
	}
	// Each digit is 5px wide + 1px spacing, plus 3px horizontal padding each side.
	w := len(label)*6 - 1 + 6
	h := 7 + 4 // 7px tall + 2px top/bottom padding
	return w, h
}

func pickBadgePlacement(box image.Rectangle, bw, bh, imgW, imgH int, placed []image.Rectangle) (image.Rectangle, bool) {
	candidates := [5]image.Point{
		{X: box.Min.X, Y: box.Min.Y - bh},         // top-left above
		{X: box.Min.X + 1, Y: box.Min.Y + 1},      // top-left inside
		{X: box.Max.X - bw, Y: box.Min.Y - bh},    // top-right above
		{X: box.Max.X - bw - 1, Y: box.Min.Y + 1}, // top-right inside
		{X: box.Min.X, Y: box.Max.Y},              // bottom-left below
	}
	for _, pt := range candidates {
		x := clampInt(pt.X, 0, max(0, imgW-bw))
		y := clampInt(pt.Y, 0, max(0, imgH-bh))
		cand := image.Rect(x, y, x+bw, y+bh)
		if !overlapsAny(cand, placed) {
			return cand, true
		}
	}
	return image.Rectangle{}, false
}

func overlapsAny(r image.Rectangle, list []image.Rectangle) bool {
	for _, other := range list {
		if r.Overlaps(other) {
			return true
		}
	}
	return false
}

func drawBoxOutline(dst *image.RGBA, r image.Rectangle, c color.RGBA) {
	b := dst.Bounds()
	minX := clampInt(r.Min.X, b.Min.X, b.Max.X-1)
	minY := clampInt(r.Min.Y, b.Min.Y, b.Max.Y-1)
	maxX := clampInt(r.Max.X, b.Min.X, b.Max.X-1)
	maxY := clampInt(r.Max.Y, b.Min.Y, b.Max.Y-1)
	border := color.RGBA{R: c.R, G: c.G, B: c.B, A: 190}
	for x := minX; x <= maxX; x++ {
		blendPixel(dst, x, minY, border)
		blendPixel(dst, x, maxY, border)
	}
	for y := minY; y <= maxY; y++ {
		blendPixel(dst, minX, y, border)
		blendPixel(dst, maxX, y, border)
	}
}

func drawSomBadge(dst *image.RGBA, r image.Rectangle, label string, bg color.RGBA) {
	b := dst.Bounds()
	clamped := r.Intersect(b)
	if clamped.Empty() {
		return
	}
	// Solid badge fill with crisp white 1px halo on bottom/right for legibility.
	for y := clamped.Min.Y; y < clamped.Max.Y; y++ {
		for x := clamped.Min.X; x < clamped.Max.X; x++ {
			dst.SetRGBA(x, y, bg)
		}
	}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	startX := r.Min.X + 3
	startY := r.Min.Y + 2
	for i := 0; i < len(label); i++ {
		ch := label[i]
		if ch < '0' || ch > '9' {
			continue
		}
		glyph := digitGlyphs5x7[ch-'0']
		gx := startX + i*6
		for row := 0; row < 7; row++ {
			bits := glyph[row]
			for col := 0; col < 5; col++ {
				if bits&(1<<(4-col)) != 0 {
					px, py := gx+col, startY+row
					if image.Pt(px, py).In(b) {
						dst.SetRGBA(px, py, white)
					}
				}
			}
		}
	}
}

func blendPixel(dst *image.RGBA, x, y int, src color.RGBA) {
	cur := dst.RGBAAt(x, y)
	alpha := uint32(src.A)
	inv := 255 - alpha
	dst.SetRGBA(x, y, color.RGBA{
		R: uint8((uint32(src.R)*alpha + uint32(cur.R)*inv) / 255),
		G: uint8((uint32(src.G)*alpha + uint32(cur.G)*inv) / 255),
		B: uint8((uint32(src.B)*alpha + uint32(cur.B)*inv) / 255),
		A: 255,
	})
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func rectsIntersect(a, b Rect) bool {
	return a.X < b.X+b.Width && a.X+a.Width > b.X && a.Y < b.Y+b.Height && a.Y+a.Height > b.Y
}

// filterElementsToRegion retains elements intersecting region while preserving
// secure fields that intersect it so security checks remain complete.
func filterElementsToRegion(elements []Element, region Rect) []Element {
	out := make([]Element, 0, len(elements))
	for _, el := range elements {
		if el.WindowBounds == nil {
			continue
		}
		if rectsIntersect(*el.WindowBounds, region) {
			out = append(out, el)
		}
	}
	return out
}
