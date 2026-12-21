package overlay

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
)

const (
	// MaxActiveOverlays caps simultaneous native floating overlays to bound memory and GPU surfaces.
	MaxActiveOverlays = 8
	// MaxOverlayHTMLBytes bounds the HTML payload passed to a native overlay WebView.
	MaxOverlayHTMLBytes = 8 << 20 // 8 MiB
	// MaxOverlayMessageBytes bounds structured JSON messages exchanged with an overlay.
	MaxOverlayMessageBytes = 256 << 10 // 256 KiB

	DefaultWidth   = 640
	DefaultHeight  = 220
	MinWidthLimit  = 120
	MinHeightLimit = 48
	MaxWidthLimit  = 3840
	MaxHeightLimit = 2160
	MinOpacity     = 0.2
	MaxOpacity     = 1.0

	PlacementTopCenter    = "top-center"
	PlacementTopLeft      = "top-left"
	PlacementTopRight     = "top-right"
	PlacementBottomCenter = "bottom-center"
	PlacementBottomLeft   = "bottom-left"
	PlacementBottomRight  = "bottom-right"
	PlacementCenter       = "center"

	EventOpened  = "opened"
	EventUpdated = "updated"
	EventBounds  = "bounds"
	EventClosed  = "closed"
	EventMessage = "message"
)

var (
	ErrUnsupportedPlatform = errors.New("desktop floating overlays are not supported on this platform or headless runtime")
	ErrInvalidOverlayKey   = errors.New("invalid overlay key")
	ErrOverlayNotFound     = errors.New("overlay not found")
	ErrOverlayLimitReached = errors.New("active desktop overlay limit reached")
	ErrInvalidOverlaySpec  = errors.New("invalid overlay specification")

	reOverlayKey = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,127}$`)
)

// Rect describes logical screen coordinates with top-left origin.
type Rect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Capabilities reports what the native floating overlay driver supports on this host.
type Capabilities struct {
	Supported          bool   `json:"supported"`
	Platform           string `json:"platform"`
	Transparent        bool   `json:"transparent"`
	ClickThrough       bool   `json:"clickThrough"`
	ExcludeFromCapture bool   `json:"excludeFromCapture"`
	AlwaysOnTop        bool   `json:"alwaysOnTop"`
	NativeDrag         bool   `json:"nativeDrag"`
}

// OpenSpec configures a native desktop floating WebView overlay window.
type OpenSpec struct {
	Key                string  `json:"key"`
	Title              string  `json:"title"`
	HTML               string  `json:"html"`
	Width              int     `json:"width"`
	Height             int     `json:"height"`
	MinWidth           int     `json:"minWidth"`
	MinHeight          int     `json:"minHeight"`
	MaxWidth           int     `json:"maxWidth"`
	MaxHeight          int     `json:"maxHeight"`
	X                  *int    `json:"x,omitempty"`
	Y                  *int    `json:"y,omitempty"`
	Placement          string  `json:"placement,omitempty"`
	AlwaysOnTop        bool    `json:"alwaysOnTop"`
	ClickThrough       bool    `json:"clickThrough"`
	HideUnlockBadge    bool    `json:"hideUnlockBadge,omitempty"`
	ExcludeFromCapture bool    `json:"excludeFromCapture"`
	Focusable          bool    `json:"focusable"`
	Resizable          bool    `json:"resizable"`
	Opacity            float64 `json:"opacity"`
	RememberBounds     bool    `json:"rememberBounds"`
	AllowOffPrimary    bool    `json:"allowOffPrimary,omitempty"`
}

// UpdatePatch updates live properties on an open overlay without recreating it.
type UpdatePatch struct {
	Title              *string  `json:"title,omitempty"`
	HTML               *string  `json:"html,omitempty"`
	X                  *int     `json:"x,omitempty"`
	Y                  *int     `json:"y,omitempty"`
	Width              *int     `json:"width,omitempty"`
	Height             *int     `json:"height,omitempty"`
	AlwaysOnTop        *bool    `json:"alwaysOnTop,omitempty"`
	ClickThrough       *bool    `json:"clickThrough,omitempty"`
	ExcludeFromCapture *bool    `json:"excludeFromCapture,omitempty"`
	Focusable          *bool    `json:"focusable,omitempty"`
	Resizable          *bool    `json:"resizable,omitempty"`
	Opacity            *float64 `json:"opacity,omitempty"`
	Visible            *bool    `json:"visible,omitempty"`
	ResetBounds        bool     `json:"resetBounds,omitempty"`
}

// State is the sanitized runtime snapshot of a managed overlay window.
type State struct {
	Key                string       `json:"key"`
	Title              string       `json:"title"`
	Open               bool         `json:"open"`
	Visible            bool         `json:"visible"`
	Bounds             Rect         `json:"bounds"`
	AlwaysOnTop        bool         `json:"alwaysOnTop"`
	ClickThrough       bool         `json:"clickThrough"`
	ExcludeFromCapture bool         `json:"excludeFromCapture"`
	Focusable          bool         `json:"focusable"`
	Resizable          bool         `json:"resizable"`
	Opacity            float64      `json:"opacity"`
	Capabilities       Capabilities `json:"capabilities"`
}

// Event describes lifecycle, geometry, or guest-to-host message events from an overlay.
type Event struct {
	Type      string          `json:"type"`
	Key       string          `json:"key"`
	State     *State          `json:"state,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Timestamp int64           `json:"timestamp"`
}

// MessageHandler processes raw JSON messages emitted by an overlay WebView bridge.
type MessageHandler func(key string, rawJSON string)

// ValidateKey ensures key is a bounded, safe namespaced identifier.
func ValidateKey(key string) error {
	trimmed := strings.TrimSpace(key)
	if trimmed != key || !reOverlayKey.MatchString(trimmed) || strings.Contains(trimmed, "..") {
		return fmt.Errorf("%w: %q", ErrInvalidOverlayKey, key)
	}
	return nil
}

// ValidPlacement reports whether p is a supported default anchor placement.
func ValidPlacement(p string) bool {
	switch strings.TrimSpace(p) {
	case "", PlacementTopCenter, PlacementTopLeft, PlacementTopRight,
		PlacementBottomCenter, PlacementBottomLeft, PlacementBottomRight, PlacementCenter:
		return true
	default:
		return false
	}
}

// NormalizePlacement canonicalizes p to a known placement constant.
func NormalizePlacement(p string) string {
	switch strings.TrimSpace(p) {
	case PlacementTopLeft, PlacementTopRight, PlacementBottomCenter,
		PlacementBottomLeft, PlacementBottomRight, PlacementCenter:
		return strings.TrimSpace(p)
	default:
		return PlacementTopCenter
	}
}

// ClampOpacity bounds opacity into [MinOpacity, MaxOpacity], defaulting 0/NaN to 1.0.
func ClampOpacity(v float64) float64 {
	if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return MaxOpacity
	}
	if v < MinOpacity {
		return MinOpacity
	}
	if v > MaxOpacity {
		return MaxOpacity
	}
	return math.Round(v*100) / 100
}

// SanitizeTitle strips control characters and caps length for OS window titles.
func SanitizeTitle(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "Hoxi Overlay"
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= 120 {
			break
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "Hoxi Overlay"
	}
	return out
}

func normalizeConstraints(spec *OpenSpec) {
	if spec.MinWidth < MinWidthLimit {
		spec.MinWidth = MinWidthLimit
	}
	if spec.MinWidth > MaxWidthLimit {
		spec.MinWidth = MaxWidthLimit
	}
	if spec.MinHeight < MinHeightLimit {
		spec.MinHeight = MinHeightLimit
	}
	if spec.MinHeight > MaxHeightLimit {
		spec.MinHeight = MaxHeightLimit
	}
	if spec.MaxWidth <= 0 || spec.MaxWidth > MaxWidthLimit {
		spec.MaxWidth = MaxWidthLimit
	}
	if spec.MaxWidth < spec.MinWidth {
		spec.MaxWidth = spec.MinWidth
	}
	if spec.MaxHeight <= 0 || spec.MaxHeight > MaxHeightLimit {
		spec.MaxHeight = MaxHeightLimit
	}
	if spec.MaxHeight < spec.MinHeight {
		spec.MaxHeight = spec.MinHeight
	}
	if spec.Width <= 0 {
		spec.Width = DefaultWidth
	}
	if spec.Height <= 0 {
		spec.Height = DefaultHeight
	}
	spec.Width = clampInt(spec.Width, spec.MinWidth, spec.MaxWidth)
	spec.Height = clampInt(spec.Height, spec.MinHeight, spec.MaxHeight)
	spec.Placement = NormalizePlacement(spec.Placement)
	spec.Opacity = ClampOpacity(spec.Opacity)
	spec.Title = SanitizeTitle(spec.Title)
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

// ResolveInitialBounds computes a visible top-left logical Rect for an overlay on workArea.
func ResolveInitialBounds(workArea Rect, spec OpenSpec, saved *Rect) Rect {
	normalizeConstraints(&spec)
	if workArea.Width <= 0 || workArea.Height <= 0 {
		workArea = Rect{X: 0, Y: 0, Width: 1440, Height: 900}
	}

	w := spec.Width
	h := spec.Height
	if saved != nil && spec.RememberBounds && spec.X == nil && spec.Y == nil {
		if saved.Width > 0 {
			w = clampInt(saved.Width, spec.MinWidth, spec.MaxWidth)
		}
		if saved.Height > 0 {
			h = clampInt(saved.Height, spec.MinHeight, spec.MaxHeight)
		}
	}
	if w > workArea.Width {
		w = max(spec.MinWidth, workArea.Width)
	}
	if h > workArea.Height {
		h = max(spec.MinHeight, workArea.Height)
	}

	const margin = 18
	var x, y int
	switch {
	case spec.X != nil && spec.Y != nil:
		x, y = *spec.X, *spec.Y
	case saved != nil && spec.RememberBounds:
		x, y = saved.X, saved.Y
	default:
		x, y = anchorOrigin(workArea, w, h, spec.Placement, margin)
		if spec.X != nil {
			x = *spec.X
		}
		if spec.Y != nil {
			y = *spec.Y
		}
	}

	candidate := Rect{X: x, Y: y, Width: w, Height: h}
	if !(spec.AllowOffPrimary && spec.X != nil && spec.Y != nil) && !rectsIntersectEnough(candidate, workArea) {
		ax, ay := anchorOrigin(workArea, w, h, spec.Placement, margin)
		candidate.X = ax
		candidate.Y = ay
	}
	return candidate
}

func anchorOrigin(area Rect, w, h int, placement string, margin int) (int, int) {
	switch placement {
	case PlacementTopLeft:
		return area.X + margin, area.Y + margin
	case PlacementTopRight:
		return area.X + area.Width - w - margin, area.Y + margin
	case PlacementBottomLeft:
		return area.X + margin, area.Y + area.Height - h - margin
	case PlacementBottomRight:
		return area.X + area.Width - w - margin, area.Y + area.Height - h - margin
	case PlacementBottomCenter:
		return area.X + (area.Width-w)/2, area.Y + area.Height - h - margin
	case PlacementCenter:
		return area.X + (area.Width-w)/2, area.Y + (area.Height-h)/2
	default: // PlacementTopCenter
		return area.X + (area.Width-w)/2, area.Y + margin
	}
}

func rectsIntersectEnough(a, b Rect) bool {
	left := max(a.X, b.X)
	top := max(a.Y, b.Y)
	right := min(a.X+a.Width, b.X+b.Width)
	bottom := min(a.Y+a.Height, b.Y+b.Height)
	return right-left >= 64 && bottom-top >= 32
}
