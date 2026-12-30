package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

var snapshotRefPattern = regexp.MustCompile(`^@e([1-9][0-9]{0,2})$`)

type actionConflictError struct {
	msg string
}

func (e actionConflictError) Error() string { return e.msg }

func (sc *scope) clearSnapshotRefs(tabID string) {
	if sc == nil || tabID == "" || sc.snapshotRefs == nil {
		return
	}
	delete(sc.snapshotRefs, tabID)
}

func (sc *scope) setSnapshotTargets(tabID string, refs map[string]snapshotTarget) {
	if sc == nil || tabID == "" {
		return
	}
	if sc.snapshotRefs == nil {
		sc.snapshotRefs = make(map[string]map[string]snapshotTarget)
	}
	sc.snapshotRefs[tabID] = refs
}

func (sc *scope) recordSnapshotRefs(tabID string, raw any) {
	if sc == nil || tabID == "" {
		return
	}
	refs := make(map[string]snapshotTarget)
	if m, ok := raw.(map[string]any); ok {
		if ctrls, ok := m["controls"].([]any); ok {
			for _, item := range ctrls {
				cm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				addSnapshotTarget(refs, cm, "", 0, 0)
			}
		}
	}
	sc.setSnapshotTargets(tabID, refs)
}

func (sc *scope) resolveTarget(tabID, raw string) (snapshotTarget, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "@") {
		return snapshotTarget{Selector: trimmed}, nil
	}
	if !snapshotRefPattern.MatchString(trimmed) {
		return snapshotTarget{}, actionConflictError{msg: fmt.Sprintf("invalid snapshot ref %q (expected @e1..@e200 or a CSS selector)", trimmed)}
	}
	if sc != nil && sc.snapshotRefs != nil {
		if tabMap := sc.snapshotRefs[tabID]; tabMap != nil {
			if target, ok := tabMap[trimmed]; ok && (target.Selector != "" || target.BackendNodeID != 0) {
				return target, nil
			}
		}
	}
	return snapshotTarget{}, actionConflictError{msg: fmt.Sprintf("snapshot ref %s not found or expired; call snapshot first", trimmed)}
}

func (sc *scope) resolveSelector(tabID, raw string) (string, error) {
	target, err := sc.resolveTarget(tabID, raw)
	if err != nil {
		return "", err
	}
	return target.Selector, nil
}

func (sc *scope) performSnapshot(ctx context.Context, viewportOnly bool, maxTextChars ...int) (map[string]any, error) {
	limit := 0
	if len(maxTextChars) > 0 {
		limit = maxTextChars[0]
	}
	return sc.performSnapshotWithOpts(ctx, viewportOnly, limit)
}

func (sc *scope) performSnapshotAction(ctx context.Context, a Action) (map[string]any, error) {
	return sc.performSnapshotWithOpts(ctx, a.ViewportOnly, a.MaxTextChars, snapshotOptions{
		ViewportOnly: a.ViewportOnly,
		MaxTextChars: a.MaxTextChars,
		Scope:        normalizeSnapshotScope(a.Scope),
		MaxControls:  resolveSnapshotMaxControls(a.MaxControls),
	})
}

func (sc *scope) performDiagnostics() map[string]any {
	items := []Diagnostic{}
	if sc != nil && sc.diagnostics != nil {
		if d := sc.diagnostics[sc.tabID]; d != nil {
			items = d.snapshot(false)
		}
	}
	return map[string]any{"diagnostics": items}
}

// checkSelectorPresenceJS checks whether a target (ref, shadowPath, >>> selector,
// text pseudo-selector, or CSS selector) is currently present and visible in the frame,
// returning {visible, invalid} so invalid CSS selectors fail fast.
const checkSelectorPresenceJS = `((opts)=>{` + querySelectorHelperJS + `
 const found = findEl();
 if (found.invalid) return { visible: false, invalid: found.invalid };
 const e = found.el;
 if (!e || !e.getClientRects || !e.getClientRects().length) return { visible: false };
 const r = e.getBoundingClientRect();
 if (r.width < 1 || r.height < 1) return { visible: false };
 const cs = getComputedStyle(e);
 return { visible: cs.display !== "none" && cs.visibility !== "hidden" && cs.visibility !== "collapse" && parseFloat(cs.opacity) > 0.01 };
})`

// checkTextPresenceJS checks whether visible text in the frame (including open
// Shadow DOM, excluding <style>/<script>/<noscript>/<template> nodes) contains
// the requested substring.
const checkTextPresenceJS = `((needle)=>{
 const target = String(needle || "");
 if (!target) return true;
 if ((document.body?.innerText || "").includes(target)) return true;
 const SKIP_TAGS = new Set(["style", "script", "noscript", "template"]);
 const shadowHasText = (sr) => {
  const walkNodes = (node) => {
   if (!node) return false;
   const nt = node.nodeType;
   if (nt === 3) {
    return (node.nodeValue || "").includes(target);
   }
   if (nt === 1) {
    const tag = (node.localName || node.tagName || "").toLowerCase();
    if (SKIP_TAGS.has(tag) || node.hidden) return false;
    try {
     const st = node.style;
     if (st && (st.display === "none" || st.visibility === "hidden" || st.visibility === "collapse")) return false;
     const cs = getComputedStyle(node);
     if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return false;
    } catch {}
   }
   if (nt === 1 || nt === 11) {
    for (let c = node.firstChild; c; c = c.nextSibling) {
     if (walkNodes(c)) return true;
    }
   }
   return false;
  };
  return walkNodes(sr);
 };
 const walk = (root, depth) => {
  if (!root || depth > 5) return false;
  const all = root.querySelectorAll ? root.querySelectorAll("*") : [];
  for (let i = 0; i < all.length; i++) {
   if (all[i].shadowRoot) {
    if (shadowHasText(all[i].shadowRoot)) return true;
    if (walk(all[i].shadowRoot, depth + 1)) return true;
   }
  }
  return false;
 };
 return walk(document, 0);
})`

func (sc *scope) performWait(ctx context.Context, a Action) (map[string]any, error) {
	start := time.Now()
	selRaw := strings.TrimSpace(a.Selector)
	textRaw := a.Text
	urlSub := strings.TrimSpace(a.URL)
	waitState := strings.ToLower(strings.TrimSpace(a.State))

	hasCondition := selRaw != "" || textRaw != "" || urlSub != "" || waitState == "networkidle"
	if !hasCondition {
		durMs := a.TimeoutMs
		if durMs <= 0 {
			durMs = 1000
		}
		if durMs > 10000 {
			durMs = 10000
		}
		timer := time.NewTimer(time.Duration(durMs) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return map[string]any{"waitedMs": int(time.Since(start).Milliseconds())}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	var target snapshotTarget
	if selRaw != "" {
		var err error
		target, err = sc.resolveTarget(sc.tabID, selRaw)
		if err != nil {
			// When waiting for a previously snapped @eN to disappear ("hidden"),
			// an already-expired ref means the element is gone.
			if waitState == "hidden" && strings.HasPrefix(selRaw, "@") {
				return map[string]any{"matched": true, "waitedMs": 0}, nil
			}
			return nil, err
		}
	}

	durMs := a.TimeoutMs
	if durMs <= 0 {
		durMs = 5000
	}
	if durMs > 30000 {
		durMs = 30000
	}
	deadline := start.Add(time.Duration(durMs) * time.Millisecond)
	wantHidden := waitState == "hidden"

	checkOnce := func() (bool, error) {
		if waitState == "networkidle" {
			if n := sc.navigations[sc.tabID]; n != nil && !n.isNetworkIdle(400*time.Millisecond) {
				return false, nil
			}
		}
		if urlSub != "" {
			var href string
			if err := sc.withTab(ctx, chromedp.Evaluate(`location.href`, &href)); err != nil {
				return false, err
			}
			if !strings.Contains(href, urlSub) {
				return false, nil
			}
		}
		if selRaw != "" {
			var visible bool
			var err error
			if target.BackendNodeID != 0 {
				err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
					_, visible = probeBackendDOMNode(tctx, target.BackendNodeID)
					return nil
				}))
			} else {
				optsJSON, _ := json.Marshal(map[string]any{
					"refKey":     target.RefKey,
					"selector":   target.Selector,
					"shadowPath": target.ShadowPath,
				})
				expr := checkSelectorPresenceJS + "(" + string(optsJSON) + ")"
				var probe struct {
					Visible bool   `json:"visible"`
					Invalid string `json:"invalid"`
				}
				err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
					return sc.evalInFrameJSON(tctx, target.FrameID, expr, &probe)
				}))
				if err == nil && probe.Invalid != "" {
					return false, actionConflictError{msg: fmt.Sprintf("invalid selector %q (%s); use a valid CSS selector, :has-text(\"...\"), or a @eN ref from snapshot", selRaw, probe.Invalid)}
				}
				visible = probe.Visible
			}
			if err != nil {
				var conflictErr actionConflictError
				if errors.As(err, &conflictErr) {
					return false, err
				}
				if wantHidden {
					visible = false
				} else {
					return false, err
				}
			}
			if wantHidden && visible {
				return false, nil
			}
			if !wantHidden && !visible {
				return false, nil
			}
		}
		if textRaw != "" {
			needleJSON, _ := json.Marshal(textRaw)
			expr := checkTextPresenceJS + "(" + string(needleJSON) + ")"
			found, err := sc.evalBoolAnyFrame(ctx, expr)
			if err != nil {
				return false, err
			}
			if wantHidden && found {
				return false, nil
			}
			if !wantHidden && !found {
				return false, nil
			}
		}
		return true, nil
	}

	for {
		matched, err := checkOnce()
		if err != nil {
			if isTransientNavigationCDPError(err) && time.Now().Before(deadline) {
				matched = false
			} else {
				return nil, err
			}
		}
		if matched {
			return map[string]any{"matched": true, "waitedMs": int(time.Since(start).Milliseconds())}, nil
		}
		if time.Now().After(deadline) {
			return map[string]any{"matched": false, "waitedMs": int(time.Since(start).Milliseconds())}, nil
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

func (sc *scope) evalBoolInFrame(ctx context.Context, frameID cdp.FrameID, expr string) (bool, error) {
	var ok bool
	err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		if frameID == "" {
			return chromedp.Evaluate(expr, &ok).Do(tctx)
		}
		worldID, err := sc.ensureFrameWorld(tctx, frameID)
		if err != nil {
			return err
		}
		rem, exp, err := cdpruntime.Evaluate(expr).WithContextID(worldID).WithReturnByValue(true).Do(tctx)
		if err != nil || exp != nil || rem == nil || len(rem.Value) == 0 {
			return err
		}
		return json.Unmarshal(rem.Value, &ok)
	}))
	return ok, err
}

func (sc *scope) evalBoolAnyFrame(ctx context.Context, expr string) (bool, error) {
	var found bool
	err := sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		if err := chromedp.Evaluate(expr, &found).Do(tctx); err != nil {
			return err
		}
		if found {
			return nil
		}
		for _, fr := range collectChildFrames(tctx) {
			rem, exp, err := cdpruntime.Evaluate(expr).WithContextID(fr.world).WithReturnByValue(true).Do(tctx)
			if err != nil || exp != nil || rem == nil || len(rem.Value) == 0 {
				continue
			}
			var hit bool
			if json.Unmarshal(rem.Value, &hit) == nil && hit {
				found = true
				return nil
			}
		}
		return nil
	}))
	return found, err
}
