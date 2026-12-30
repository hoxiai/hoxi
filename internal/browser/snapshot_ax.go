package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	cdpruntime "github.com/chromedp/cdproto/runtime"
)

const maxAXCandidateProbes = 80

var axInteractiveRoles = map[string]bool{
	"button":           true,
	"link":             true,
	"textbox":          true,
	"searchbox":        true,
	"checkbox":         true,
	"radio":            true,
	"switch":           true,
	"combobox":         true,
	"listbox":          true,
	"option":           true,
	"menuitem":         true,
	"menuitemcheckbox": true,
	"menuitemradio":    true,
	"tab":              true,
	"slider":           true,
	"spinbutton":       true,
	"treeitem":         true,
}

var (
	axSensitiveNameRe  = regexp.MustCompile(`(?i)(passw|pwd|secret|token|apikey|api_key|private.?key|access.?key|auth.?token|bearer|cookie|session.?id|otp|totp|cvv|cvc|ssn|\bpin\b|credit.?card|card.?number)`)
	axSensitiveValueRe = regexp.MustCompile(`^(sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{12,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[0-9A-Za-z-]{16,}|-----BEGIN [A-Z ]+PRIVATE KEY-----)`)
)

type rawAXValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

type rawAXProperty struct {
	Name  string      `json:"name"`
	Value *rawAXValue `json:"value"`
}

type rawAXNode struct {
	Ignored          bool              `json:"ignored"`
	Role             *rawAXValue       `json:"role"`
	Name             *rawAXValue       `json:"name"`
	Value            *rawAXValue       `json:"value"`
	Properties       []rawAXProperty   `json:"properties"`
	BackendDOMNodeID cdp.BackendNodeID `json:"backendDOMNodeId"`
}

type rawAXTreeResult struct {
	Nodes []rawAXNode `json:"nodes"`
}

func axValueString(v *rawAXValue) string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func axValueBool(v *rawAXValue) bool {
	if v == nil || len(v.Value) == 0 {
		return false
	}
	var b bool
	if json.Unmarshal(v.Value, &b) == nil {
		return b
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return strings.EqualFold(s, "true")
	}
	return false
}

type axDOMProbe struct {
	Visible           bool    `json:"visible"`
	InViewport        bool    `json:"inViewport"`
	OutsideMain       bool    `json:"outsideMain"`
	X                 float64 `json:"x"`
	Y                 float64 `json:"y"`
	W                 float64 `json:"w"`
	H                 float64 `json:"h"`
	Tag               string  `json:"tag"`
	Type              string  `json:"type"`
	Sensitive         bool    `json:"sensitive"`
	Disabled          bool    `json:"disabled"`
	IsContentEditable bool    `json:"isContentEditable"`
}

const probeBackendNodeFn = `function(){
 if (!this || !this.isConnected) return { visible: false };
 if (this.closest && this.closest("[inert]")) return { visible: false };
 const rects = this.getClientRects ? this.getClientRects() : null;
 if (!rects || !rects.length) return { visible: false };
 const r = this.getBoundingClientRect();
 if (!r || r.width < 1 || r.height < 1) return { visible: false };
 const cs = getComputedStyle(this);
 if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse" || parseFloat(cs.opacity) <= 0.01) {
  return { visible: false };
 }
 const vw = window.innerWidth || document.documentElement?.clientWidth || 0;
 const vh = window.innerHeight || document.documentElement?.clientHeight || 0;
 const inVP = r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw;
 const tp = typeof this.type === "string" ? this.type.trim().toLowerCase() : "";
 const ac = (this.getAttribute?.("autocomplete") || "").toLowerCase();
 const attrHint = (this.name || "") + " " + (this.id || "") + " " + (this.getAttribute?.("aria-label") || "") + " " + (this.getAttribute?.("placeholder") || "");
 const sensitive = tp === "password" || ac.includes("password") || ac.includes("one-time-code") || ac.includes("cc-") ||
  /(passw|pwd|secret|token|apikey|api_key|private.?key|access.?key|auth.?token|bearer|otp|totp|cvv|cvc|ssn|\bpin\b|credit.?card|card.?number)/i.test(attrHint);
 let outsideMain = false;
 try {
  const inDlg = Boolean(this.closest && this.closest('dialog[open],[role="dialog"],[role="alertdialog"],[aria-modal="true"]'));
  if (!inDlg) {
   if (this.closest && this.closest('footer,nav,aside,[role="navigation"],[role="contentinfo"],[role="complementary"]')) {
    outsideMain = true;
   } else if (this.closest && this.closest('header,[role="banner"]') && !this.closest('main,[role="main"]')) {
    outsideMain = true;
   }
  }
 } catch {}
 return {
  visible: true,
  inViewport: inVP,
  outsideMain,
  x: r.left,
  y: r.top,
  w: r.width,
  h: r.height,
  tag: (this.localName || "").toLowerCase(),
  type: tp.slice(0, 32),
  sensitive,
  disabled: Boolean(this.disabled || this.getAttribute?.("aria-disabled") === "true"),
  isContentEditable: Boolean(this.isContentEditable),
 };
}`

func probeBackendDOMNode(ctx context.Context, backendID cdp.BackendNodeID) (axDOMProbe, bool) {
	if backendID == 0 {
		return axDOMProbe{}, false
	}
	obj, err := dom.ResolveNode().WithBackendNodeID(backendID).Do(ctx)
	if err != nil || obj == nil || obj.ObjectID == "" {
		return axDOMProbe{}, false
	}
	defer func() { _ = cdpruntime.ReleaseObject(obj.ObjectID).Do(ctx) }()
	rem, exp, err := cdpruntime.CallFunctionOn(probeBackendNodeFn).
		WithObjectID(obj.ObjectID).
		WithReturnByValue(true).
		Do(ctx)
	if err != nil || exp != nil || rem == nil || len(rem.Value) == 0 {
		return axDOMProbe{}, false
	}
	var out axDOMProbe
	if json.Unmarshal(rem.Value, &out) != nil || !out.Visible {
		return axDOMProbe{}, false
	}
	return out, true
}

func boxMatchesExisting(box [4]int, existing [][4]int) bool {
	cx := float64(box[0]) + float64(box[2])/2
	cy := float64(box[1]) + float64(box[3])/2
	for _, b := range existing {
		ex := float64(b[0]) + float64(b[2])/2
		ey := float64(b[1]) + float64(b[3])/2
		if math.Abs(cx-ex) <= 5 && math.Abs(cy-ey) <= 5 && math.Abs(float64(box[2]-b[2])) <= 8 && math.Abs(float64(box[3]-b[3])) <= 8 {
			return true
		}
	}
	return false
}

// collectClosedAXControls queries Chrome's native Accessibility Tree to surface
// interactive controls that light/open-Shadow DOM traversal cannot see (notably
// closed Shadow DOM `attachShadow({mode:"closed"})` and pure-ARIA widgets).
func collectClosedAXControls(
	ctx context.Context,
	existingControls []any,
	startIndex int,
	maxAdd int,
	viewportOnly bool,
	scopeMode ...string,
) ([]any, map[string]snapshotTarget) {
	if maxAdd <= 0 {
		return nil, nil
	}
	wantMain := len(scopeMode) > 0 && normalizeSnapshotScope(scopeMode[0]) == snapshotScopeMain
	_ = accessibility.Enable().Do(ctx)
	var tree rawAXTreeResult
	if err := cdp.Execute(ctx, accessibility.CommandGetFullAXTree, nil, &tree); err != nil || len(tree.Nodes) == 0 {
		return nil, nil
	}
	nodes := tree.Nodes

	existingBoxes := make([][4]int, 0, len(existingControls))
	existingTexts := make(map[string]int, len(existingControls))
	for _, item := range existingControls {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if txt, _ := cm["text"].(string); txt != "" {
			existingTexts[strings.ToLower(strings.TrimSpace(txt))]++
		}
		if rawBox, ok := cm["box"].([]any); ok && len(rawBox) == 4 {
			toInt := func(v any) int {
				switch n := v.(type) {
				case float64:
					return int(math.Round(n))
				case int:
					return n
				default:
					return 0
				}
			}
			existingBoxes = append(existingBoxes, [4]int{toInt(rawBox[0]), toInt(rawBox[1]), toInt(rawBox[2]), toInt(rawBox[3])})
		}
	}

	var novel, rest []rawAXNode
	seenBackend := make(map[cdp.BackendNodeID]bool)
	for _, node := range nodes {
		if node.Ignored || node.BackendDOMNodeID == 0 || seenBackend[node.BackendDOMNodeID] {
			continue
		}
		role := strings.ToLower(axValueString(node.Role))
		if !axInteractiveRoles[role] {
			continue
		}
		seenBackend[node.BackendDOMNodeID] = true
		name := strings.ToLower(strings.TrimSpace(axValueString(node.Name)))
		if name != "" && existingTexts[name] == 0 {
			novel = append(novel, node)
		} else {
			rest = append(rest, node)
		}
	}

	ordered := append(novel, rest...)
	if len(ordered) > maxAXCandidateProbes {
		ordered = ordered[:maxAXCandidateProbes]
	}

	var added []any
	targets := make(map[string]snapshotTarget)
	for _, node := range ordered {
		if len(added) >= maxAdd {
			break
		}
		probe, ok := probeBackendDOMNode(ctx, node.BackendDOMNodeID)
		if !ok {
			continue
		}
		if viewportOnly && !probe.InViewport {
			continue
		}
		if wantMain && probe.OutsideMain {
			continue
		}
		box := [4]int{
			int(math.Round(probe.X)),
			int(math.Round(probe.Y)),
			int(math.Round(probe.W)),
			int(math.Round(probe.H)),
		}
		if boxMatchesExisting(box, existingBoxes) {
			continue
		}
		existingBoxes = append(existingBoxes, box)

		role := strings.ToLower(axValueString(node.Role))
		name := clipped(axValueString(node.Name), 200)
		ref := fmt.Sprintf("@e%d", startIndex+len(added))
		tag := probe.Tag
		if tag == "" {
			tag = role
		}
		entry := map[string]any{
			"ref":    ref,
			"tag":    tag,
			"role":   role,
			"text":   name,
			"box":    []any{float64(box[0]), float64(box[1]), float64(box[2]), float64(box[3])},
			"source": "ax",
		}
		if probe.InViewport {
			entry["inViewport"] = true
		}
		if probe.Type != "" && (tag == "input" || tag == "button") {
			entry["type"] = probe.Type
		}
		if probe.Disabled {
			entry["disabled"] = true
		}
		for _, prop := range node.Properties {
			if prop.Value == nil {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(prop.Name)) {
			case "disabled":
				if axValueBool(prop.Value) {
					entry["disabled"] = true
				}
			case "readonly":
				if axValueBool(prop.Value) {
					entry["readonly"] = true
				}
			case "required":
				if axValueBool(prop.Value) {
					entry["required"] = true
				}
			case "checked":
				if axValueBool(prop.Value) {
					entry["checked"] = true
				}
			case "expanded":
				if axValueBool(prop.Value) {
					entry["expanded"] = true
				}
			case "selected":
				if axValueBool(prop.Value) {
					entry["selected"] = true
				}
			case "focused":
				if axValueBool(prop.Value) {
					entry["focused"] = true
				}
			}
		}
		if !probe.Sensitive && !axSensitiveNameRe.MatchString(name) && (role == "textbox" || role == "searchbox" || role == "combobox") {
			if val := clipped(axValueString(node.Value), 120); val != "" && !axSensitiveValueRe.MatchString(val) {
				entry["value"] = val
			}
		}
		added = append(added, entry)
		targets[ref] = snapshotTarget{
			BackendNodeID: node.BackendDOMNodeID,
			RefKey:        ref,
			Tag:           tag,
			Role:          role,
		}
	}
	return added, targets
}

// locateBackendNodeActionable resolves a CDP BackendNodeID (for closed Shadow DOM
// or AX-sourced refs) directly via CDP DOM.scrollIntoViewIfNeeded + DOM.resolveNode.
func locateBackendNodeActionable(ctx context.Context, backendID cdp.BackendNodeID, opts actionableOpts) (locateElementResult, error) {
	if opts.scroll {
		_ = dom.ScrollIntoViewIfNeeded().WithBackendNodeID(backendID).Do(ctx)
	}
	obj, err := dom.ResolveNode().WithBackendNodeID(backendID).Do(ctx)
	if err != nil || obj == nil || obj.ObjectID == "" {
		return locateElementResult{Status: "stale"}, nil
	}
	defer func() { _ = cdpruntime.ReleaseObject(obj.ObjectID).Do(ctx) }()

	const fn = `function(opts){
		if (!this || !this.isConnected) return { status: "stale" };
		if (opts.scroll) {
			try { this.scrollIntoView({ block: "center", inline: "center", behavior: "instant" }); } catch {}
		}
		const rects = this.getClientRects ? this.getClientRects() : null;
		if (!rects || !rects.length) return { status: "not_visible" };
		const r = this.getBoundingClientRect();
		if (!r || r.width < 1 || r.height < 1) return { status: "not_visible" };
		const cs = getComputedStyle(this);
		if (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse" || parseFloat(cs.opacity) <= 0.01) {
			return { status: "not_visible" };
		}
		if (opts.requireEnabled && (this.disabled || this.getAttribute?.("aria-disabled") === "true")) {
			return { status: "disabled", tag: this.localName || "" };
		}
		let focused = false;
		if (opts.focus) {
			try { this.focus({ preventScroll: true }); } catch { try { this.focus(); } catch {} }
			focused = true;
		}
		const vw = window.innerWidth || document.documentElement?.clientWidth || 0;
		const vh = window.innerHeight || document.documentElement?.clientHeight || 0;
		const cx = Math.max(0.5, Math.min(Math.max(1, vw - 0.5), r.left + r.width / 2));
		const cy = Math.max(0.5, Math.min(Math.max(1, vh - 0.5), r.top + r.height / 2));
		return {
			status: "ok",
			x: cx,
			y: cy,
			width: r.width,
			height: r.height,
			focused,
			isContentEditable: Boolean(this.isContentEditable),
			tag: this.localName || "",
		};
	}`
	argJSON, _ := json.Marshal(map[string]any{
		"scroll":         opts.scroll,
		"requireEnabled": opts.requireEnabled,
		"focus":          opts.focus,
	})
	rem, exp, err := cdpruntime.CallFunctionOn(fn).
		WithObjectID(obj.ObjectID).
		WithArguments([]*cdpruntime.CallArgument{{Value: argJSON}}).
		WithReturnByValue(true).
		Do(ctx)
	if err != nil || exp != nil || rem == nil || len(rem.Value) == 0 {
		return locateElementResult{Status: "stale"}, nil
	}
	var out locateElementResult
	if err := json.Unmarshal(rem.Value, &out); err != nil {
		return locateElementResult{Status: "not_found"}, nil
	}
	return out, nil
}

func isAXProtectedNode(node rawAXNode) bool {
	for _, prop := range node.Properties {
		if prop.Value != nil && strings.EqualFold(strings.TrimSpace(prop.Name), "protected") && axValueBool(prop.Value) {
			return true
		}
	}
	return false
}

func isAXEditableOrInputRole(role string, node rawAXNode) bool {
	switch role {
	case "textbox", "searchbox", "combobox", "spinbutton", "password":
		return true
	}
	for _, prop := range node.Properties {
		if prop.Value != nil && strings.EqualFold(strings.TrimSpace(prop.Name), "editable") {
			if s := strings.ToLower(axValueString(prop.Value)); s != "" && s != "none" && s != "false" {
				return true
			}
			if axValueBool(prop.Value) {
				return true
			}
		}
	}
	return false
}

// collectAXSensitiveFieldBoxes inspects Chrome's Accessibility Tree so password,
// OTP, secret, and card inputs inside closed Shadow DOM or pure-ARIA controls
// are masked and refused by visual grounding.
func collectAXSensitiveFieldBoxes(ctx context.Context, frameID cdp.FrameID, frameBox *ScreenshotRegion) ([]ScreenshotRegion, error) {
	_ = accessibility.Enable().Do(ctx)
	var params any
	if frameID != "" {
		params = map[string]any{"frameId": frameID}
	}
	var tree rawAXTreeResult
	if err := cdp.Execute(ctx, accessibility.CommandGetFullAXTree, params, &tree); err != nil {
		return nil, err
	}
	var boxes []ScreenshotRegion
	seen := make(map[cdp.BackendNodeID]bool)
	for _, node := range tree.Nodes {
		if node.Ignored || node.BackendDOMNodeID == 0 || seen[node.BackendDOMNodeID] {
			continue
		}
		role := strings.ToLower(axValueString(node.Role))
		name := axValueString(node.Name)
		protected := isAXProtectedNode(node)
		nameSensitive := axSensitiveNameRe.MatchString(name)
		if !protected && !isAXEditableOrInputRole(role, node) {
			continue
		}
		seen[node.BackendDOMNodeID] = true
		probe, ok := probeBackendDOMNode(ctx, node.BackendDOMNodeID)
		var rawBox ScreenshotRegion
		if ok {
			if !probe.Sensitive && !protected && !nameSensitive {
				continue
			}
			rawBox = ScreenshotRegion{X: probe.X, Y: probe.Y, Width: probe.W, Height: probe.H}
		} else if protected || nameSensitive {
			bm, err := dom.GetBoxModel().WithBackendNodeID(node.BackendDOMNodeID).Do(ctx)
			if err != nil || bm == nil || bm.Width < 1 || bm.Height < 1 || len(bm.Border) < 2 {
				continue
			}
			rawBox = ScreenshotRegion{X: bm.Border[0], Y: bm.Border[1], Width: float64(bm.Width), Height: float64(bm.Height)}
		} else {
			continue
		}
		if frameBox != nil {
			if clipped, keep := shiftAndClipFrameBox(rawBox, *frameBox); keep {
				boxes = append(boxes, clipped)
			}
		} else if rawBox.Width >= 1 && rawBox.Height >= 1 {
			boxes = append(boxes, rawBox)
		}
	}
	return boxes, nil
}
