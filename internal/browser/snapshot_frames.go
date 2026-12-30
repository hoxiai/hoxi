package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// snapshotTarget holds the server-side locator for a single @eN snapshot ref.
// Refs resolve primarily against the in-page WeakRef map (immune to DOM
// re-ordering and nth-of-type drift) and fall back to ShadowPath + Selector.
type snapshotTarget struct {
	Selector      string
	ShadowPath    []string
	FrameID       cdp.FrameID
	FrameOffX     float64
	FrameOffY     float64
	BackendNodeID cdp.BackendNodeID
	RefKey        string
	Tag           string
	Role          string
}

type frameEvalEntry struct {
	id           cdp.FrameID
	url          string
	name         string
	offX         float64
	offY         float64
	inViewport   bool
	outsideNoise bool
	world        cdpruntime.ExecutionContextID
}

func evaluateFrameSnapshot(
	ctx context.Context,
	worldID cdpruntime.ExecutionContextID,
	opts map[string]any,
) (map[string]any, error) {
	optsJSON, err := json.Marshal(opts)
	if err != nil {
		return nil, err
	}
	expr := snapshotFrameJS + "(" + string(optsJSON) + ")"
	if worldID == 0 {
		var snap map[string]any
		if err := chromedp.Evaluate(expr, &snap).Do(ctx); err != nil {
			return nil, err
		}
		return snap, nil
	}
	rem, exp, err := cdpruntime.Evaluate(expr).
		WithContextID(worldID).
		WithReturnByValue(true).
		Do(ctx)
	if err != nil {
		return nil, err
	}
	if exp != nil {
		return nil, fmt.Errorf("frame snapshot failed: %s", exp.Text)
	}
	if rem == nil || len(rem.Value) == 0 {
		return nil, nil
	}
	var snap map[string]any
	if err := json.Unmarshal(rem.Value, &snap); err != nil {
		return nil, err
	}
	return snap, nil
}

func frameOriginLabel(rawURL, name string, idx int) string {
	name = strings.TrimSpace(name)
	if name != "" && len(name) <= 32 {
		return fmt.Sprintf("iframe:%s", name)
	}
	u := strings.TrimSpace(rawURL)
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		if trimmed := strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://"); trimmed != "" {
			if slash := strings.IndexByte(trimmed, '/'); slash > 0 {
				trimmed = trimmed[:slash]
			}
			if len(trimmed) <= 48 {
				return fmt.Sprintf("iframe:%s", trimmed)
			}
		}
	}
	return fmt.Sprintf("iframe#%d", idx)
}

func collectChildFrames(ctx context.Context) []frameEvalEntry {
	tree, err := page.GetFrameTree().Do(ctx)
	if err != nil || tree == nil || len(tree.ChildFrames) == 0 {
		return nil
	}
	var inView, outView []frameEvalEntry
	var walk func(nodes []*page.FrameTree, parentOffX, parentOffY float64, parentInVP, parentNoise bool)
	walk = func(nodes []*page.FrameTree, parentOffX, parentOffY float64, parentInVP, parentNoise bool) {
		for _, node := range nodes {
			if node == nil || node.Frame == nil || len(inView)+len(outView) >= maxSnapshotFrames {
				return
			}
			u := strings.TrimSpace(node.Frame.URL)
			if u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") && u != "about:blank" && u != "about:srcdoc" {
				continue
			}
			offX, offY, visible, inVP, inNoise := childFrameOffsetWithNoise(ctx, node.Frame.ID, parentOffX, parentOffY)
			if !visible {
				continue
			}
			worldID, wErr := page.CreateIsolatedWorld(node.Frame.ID).WithWorldName(hoxiRefWorldName).Do(ctx)
			if wErr != nil || worldID == 0 {
				continue
			}
			effInVP := parentInVP && inVP
			effNoise := parentNoise || inNoise
			entry := frameEvalEntry{
				id:           node.Frame.ID,
				url:          u,
				name:         node.Frame.Name,
				offX:         offX,
				offY:         offY,
				inViewport:   effInVP,
				outsideNoise: effNoise,
				world:        worldID,
			}
			if effInVP {
				inView = append(inView, entry)
			} else {
				outView = append(outView, entry)
			}
			if len(node.ChildFrames) > 0 {
				walk(node.ChildFrames, offX, offY, effInVP, effNoise)
			}
		}
	}
	walk(tree.ChildFrames, 0, 0, true, false)
	return append(inView, outView...)
}

func frameOwnerViewportBoxWithNoise(ctx context.Context, owner cdp.BackendNodeID) (ScreenshotRegion, bool, bool, bool) {
	if owner == 0 {
		return ScreenshotRegion{}, false, false, false
	}
	obj, err := dom.ResolveNode().WithBackendNodeID(owner).Do(ctx)
	if err == nil && obj != nil && obj.ObjectID != "" {
		defer func() { _ = cdpruntime.ReleaseObject(obj.ObjectID).Do(ctx) }()
		const rectFn = `function(){
			const r = this.getBoundingClientRect();
			if (!r || r.width < 1 || r.height < 1) return { visible: false };
			const cs = getComputedStyle(this);
			if (cs.display === "none" || cs.visibility === "hidden" || parseFloat(cs.opacity) <= 0.01) return { visible: false };
			const vw = window.innerWidth || document.documentElement?.clientWidth || 0;
			const vh = window.innerHeight || document.documentElement?.clientHeight || 0;
			const inVP = r.bottom > 0 && r.top < vh && r.right > 0 && r.left < vw;
			const bx = (parseFloat(cs.borderLeftWidth) || 0) + (parseFloat(cs.paddingLeft) || 0);
			const by = (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.paddingTop) || 0);
			const brx = (parseFloat(cs.borderRightWidth) || 0) + (parseFloat(cs.paddingRight) || 0);
			const bry = (parseFloat(cs.borderBottomWidth) || 0) + (parseFloat(cs.paddingBottom) || 0);
			let inNoise = false;
			try {
				const noiseEl = this.closest('footer,nav,aside,[role="navigation"],[role="contentinfo"],[role="complementary"]');
				if (noiseEl && !this.closest('main,[role="main"],dialog,[role="dialog"],[role="alertdialog"]')) {
					inNoise = true;
				}
			} catch {}
			return {
				visible: true,
				inViewport: inVP,
				inNoise: inNoise,
				x: r.left + bx,
				y: r.top + by,
				width: Math.max(1, r.width - bx - brx),
				height: Math.max(1, r.height - by - bry),
			};
		}`
		rem, exp, cErr := cdpruntime.CallFunctionOn(rectFn).
			WithObjectID(obj.ObjectID).
			WithReturnByValue(true).
			Do(ctx)
		if cErr == nil && exp == nil && rem != nil && len(rem.Value) > 0 {
			var rect struct {
				Visible    bool    `json:"visible"`
				InViewport bool    `json:"inViewport"`
				InNoise    bool    `json:"inNoise"`
				X          float64 `json:"x"`
				Y          float64 `json:"y"`
				Width      float64 `json:"width"`
				Height     float64 `json:"height"`
			}
			if json.Unmarshal(rem.Value, &rect) == nil {
				return ScreenshotRegion{X: rect.X, Y: rect.Y, Width: rect.Width, Height: rect.Height}, rect.Visible, rect.InViewport, rect.InNoise
			}
		}
	}
	// Fallback to DOM.getBoxModel if the owner lives in an inaccessible context.
	box, err := dom.GetBoxModel().WithBackendNodeID(owner).Do(ctx)
	if err != nil || box == nil || box.Width < 1 || box.Height < 1 || len(box.Content) < 2 {
		return ScreenshotRegion{}, false, false, false
	}
	return ScreenshotRegion{X: box.Content[0], Y: box.Content[1], Width: float64(box.Width), Height: float64(box.Height)}, true, true, false
}

func frameOwnerViewportBox(ctx context.Context, owner cdp.BackendNodeID) (ScreenshotRegion, bool, bool) {
	box, visible, inVP, _ := frameOwnerViewportBoxWithNoise(ctx, owner)
	return box, visible, inVP
}

func frameOwnerViewportOffset(ctx context.Context, owner cdp.BackendNodeID) (float64, float64, bool, bool) {
	box, visible, inVP := frameOwnerViewportBox(ctx, owner)
	return box.X, box.Y, visible, inVP
}

func childFrameOffsetWithNoise(ctx context.Context, frameID cdp.FrameID, parentOffX, parentOffY float64) (float64, float64, bool, bool, bool) {
	ownerBackend, _, err := dom.GetFrameOwner(frameID).Do(ctx)
	if err != nil || ownerBackend == 0 {
		return parentOffX, parentOffY, false, false, false
	}
	box, visible, inVP, inNoise := frameOwnerViewportBoxWithNoise(ctx, ownerBackend)
	if !visible {
		return parentOffX, parentOffY, false, false, false
	}
	return parentOffX + box.X, parentOffY + box.Y, true, inVP, inNoise
}

func (sc *scope) performSnapshotWithOpts(ctx context.Context, viewportOnly bool, maxTextChars int, extraOpts ...snapshotOptions) (map[string]any, error) {
	opts := snapshotOptions{
		ViewportOnly: viewportOnly,
		MaxTextChars: maxTextChars,
		Scope:        snapshotScopeFull,
		MaxControls:  defaultSnapshotMaxControls,
	}
	if len(extraOpts) > 0 {
		opts = extraOpts[0]
	}
	scopeMode := normalizeSnapshotScope(opts.Scope)
	controlLimit := resolveSnapshotMaxControls(opts.MaxControls)
	textLimit := resolveSnapshotMaxTextChars(opts.MaxTextChars)

	var mainSnap map[string]any
	var allControls []any
	var textBuilder strings.Builder
	textRunes := 0
	textTruncated := false
	totalControls := 0
	filteredControls := 0
	targets := make(map[string]snapshotTarget)

	appendBoundedText := func(chunk string) {
		if chunk == "" {
			return
		}
		if textRunes >= textLimit {
			textTruncated = true
			return
		}
		rem := textLimit - textRunes
		rc := len([]rune(chunk))
		if rc > rem {
			textBuilder.WriteString(truncateRunes(chunk, rem))
			textRunes = textLimit
			textTruncated = true
			return
		}
		textBuilder.WriteString(chunk)
		textRunes += rc
	}

	err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		// Discover visible child iframes first so heavy main documents never
		// starve on-screen iframes (e.g. payment/SSO/embedded detail frames).
		allChildFrames := collectChildFrames(tctx)
		var childFrames []frameEvalEntry
		inViewFrameCount := 0
		for _, fr := range allChildFrames {
			if opts.ViewportOnly && !fr.inViewport {
				continue
			}
			if scopeMode == snapshotScopeMain && fr.outsideNoise {
				continue
			}
			childFrames = append(childFrames, fr)
			if fr.inViewport {
				inViewFrameCount++
			}
		}
		reservedCap := min(60, controlLimit/3)
		reservedForFrames := min(inViewFrameCount*min(20, max(5, controlLimit/5)), reservedCap)
		mainMax := controlLimit - reservedForFrames
		if mainMax < min(100, controlLimit) && controlLimit >= 100 {
			mainMax = 100
		}
		if mainMax < 1 {
			mainMax = controlLimit
		}

		snap, err := evaluateFrameSnapshot(tctx, 0, map[string]any{
			"maxCount":     mainMax,
			"startIndex":   1,
			"viewportOnly": opts.ViewportOnly,
			"scope":        scopeMode,
			"maxTextChars": textLimit,
		})
		if err != nil {
			return err
		}
		mainSnap = snap
		if trunc, _ := snap["textTruncated"].(bool); trunc {
			textTruncated = true
		}
		if txt, _ := snap["text"].(string); txt != "" {
			appendBoundedText(txt)
		}
		if tc, ok := snap["totalControls"].(float64); ok {
			totalControls += int(tc)
		}
		if fc, ok := snap["filteredControls"].(float64); ok {
			filteredControls += int(fc)
		}
		if ctrls, ok := snap["controls"].([]any); ok {
			for _, item := range ctrls {
				allControls = append(allControls, item)
				if cm, ok := item.(map[string]any); ok {
					addSnapshotTarget(targets, cm, "", 0, 0)
				}
			}
		}

		// Traverse visible child iframes (including cross-origin iframes via
		// CDP isolated worlds) while respecting the total controlLimit budget.
		for idx, fr := range childFrames {
			remaining := controlLimit - len(allControls)
			if remaining <= 0 {
				break
			}
			label := frameOriginLabel(fr.url, fr.name, idx+1)
			remText := textLimit - textRunes
			fSnap, fErr := evaluateFrameSnapshot(tctx, fr.world, map[string]any{
				"maxCount":     remaining,
				"startIndex":   len(allControls) + 1,
				"viewportOnly": opts.ViewportOnly,
				"scope":        scopeMode,
				"offX":         fr.offX,
				"offY":         fr.offY,
				"frameLabel":   label,
				"skipText":     remText <= 0,
				"maxTextChars": max(remText, 1),
			})
			if fErr != nil || fSnap == nil {
				continue
			}
			if tc, ok := fSnap["totalControls"].(float64); ok {
				totalControls += int(tc)
			}
			if fc, ok := fSnap["filteredControls"].(float64); ok {
				filteredControls += int(fc)
			}
			if trunc, _ := fSnap["textTruncated"].(bool); trunc {
				textTruncated = true
			}
			if fTxt, _ := fSnap["text"].(string); strings.TrimSpace(fTxt) != "" {
				if textRunes < textLimit {
					appendBoundedText("\n[" + label + "]\n")
					appendBoundedText(fTxt)
				} else {
					textTruncated = true
				}
			}
			if ctrls, ok := fSnap["controls"].([]any); ok {
				for _, item := range ctrls {
					allControls = append(allControls, item)
					if cm, ok := item.(map[string]any); ok {
						addSnapshotTarget(targets, cm, fr.id, fr.offX, fr.offY)
					}
				}
			}
		}

		// Supplement with Chrome's native Accessibility Tree so closed Shadow DOM
		// (`attachShadow({mode:"closed"})`) and pure-ARIA widgets also receive live @eN refs.
		if rem := controlLimit - len(allControls); rem > 0 {
			axAdded, axTargets := collectClosedAXControls(tctx, allControls, len(allControls)+1, rem, opts.ViewportOnly, scopeMode)
			if len(axAdded) > 0 {
				allControls = append(allControls, axAdded...)
				totalControls += len(axAdded)
				for k, v := range axTargets {
					targets[k] = v
				}
			}
		}
		return nil
	}))
	if err != nil {
		return nil, err
	}

	if allControls == nil {
		allControls = []any{}
	}
	outSnap := map[string]any{
		"text":          textBuilder.String(),
		"controls":      allControls,
		"totalControls": totalControls,
	}
	if scopeMode == snapshotScopeMain {
		outSnap["scope"] = snapshotScopeMain
		if filteredControls > 0 {
			outSnap["filteredControls"] = filteredControls
		}
	}
	if totalControls > len(allControls) {
		outSnap["controlsTruncated"] = true
	}
	if textTruncated {
		outSnap["textTruncated"] = true
	}
	if mainSnap != nil {
		if vp, ok := mainSnap["viewport"]; ok {
			outSnap["viewport"] = vp
		}
	}
	sc.setSnapshotTargets(sc.tabID, targets)
	return map[string]any{"snapshot": outSnap}, nil
}

func addSnapshotTarget(dst map[string]snapshotTarget, cm map[string]any, frameID cdp.FrameID, offX, offY float64) {
	ref, _ := cm["ref"].(string)
	sel, _ := cm["selector"].(string)
	if ref == "" || sel == "" {
		return
	}
	var shadowPath []string
	if rawPath, ok := cm["shadowPath"].([]any); ok {
		for _, p := range rawPath {
			if s, ok := p.(string); ok && s != "" {
				shadowPath = append(shadowPath, s)
			}
		}
	}
	tag, _ := cm["tag"].(string)
	role, _ := cm["role"].(string)
	dst[ref] = snapshotTarget{
		Selector:   sel,
		ShadowPath: shadowPath,
		FrameID:    frameID,
		FrameOffX:  offX,
		FrameOffY:  offY,
		RefKey:     ref,
		Tag:        tag,
		Role:       role,
	}
}
