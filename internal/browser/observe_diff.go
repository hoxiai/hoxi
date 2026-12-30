package browser

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

type trackedControlState struct {
	Key      string
	Ref      string
	Tag      string
	Role     string
	Text     string
	Value    string
	Disabled bool
	Checked  bool
	Expanded bool
	Selected bool
}

type tabSnapshotSummary struct {
	URL      string
	Title    string
	Scope    string
	Controls map[string]trackedControlState
}

func snapshotSummaryCacheKey(tabID, scopeMode string) string {
	return tabID + "\x00" + normalizeSnapshotScope(scopeMode)
}

func snapshotScopeFromMap(snap map[string]any, fallback string) string {
	if snap != nil {
		if raw, ok := snap["scope"].(string); ok && strings.TrimSpace(raw) != "" {
			return normalizeSnapshotScope(raw)
		}
	}
	return normalizeSnapshotScope(fallback)
}

const maxDiffEntriesPerBucket = 20

func controlDiffKey(cm map[string]any) string {
	sel, _ := cm["selector"].(string)
	frame, _ := cm["frame"].(string)
	if sel != "" {
		if frame != "" {
			return frame + "|" + sel
		}
		return sel
	}
	tag, _ := cm["tag"].(string)
	role, _ := cm["role"].(string)
	text, _ := cm["text"].(string)
	ref, _ := cm["ref"].(string)
	return strings.Join([]string{frame, tag, role, text, ref}, "|")
}

func summarizeSnapshot(url, title string, snap map[string]any, scopeMode ...string) tabSnapshotSummary {
	effScope := snapshotScopeFull
	if len(scopeMode) > 0 {
		effScope = normalizeSnapshotScope(scopeMode[0])
	}
	effScope = snapshotScopeFromMap(snap, effScope)
	sum := tabSnapshotSummary{
		URL:      strings.TrimSpace(url),
		Title:    strings.TrimSpace(title),
		Scope:    effScope,
		Controls: make(map[string]trackedControlState),
	}
	if snap == nil {
		return sum
	}
	rawCtrls, _ := snap["controls"].([]any)
	for _, item := range rawCtrls {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if effScope == snapshotScopeMain {
			if outside, _ := cm["outsideScope"].(bool); outside {
				continue
			}
		}
		k := controlDiffKey(cm)
		if k == "" {
			continue
		}
		ref, _ := cm["ref"].(string)
		tag, _ := cm["tag"].(string)
		role, _ := cm["role"].(string)
		text, _ := cm["text"].(string)
		val, _ := cm["value"].(string)
		disabled, _ := cm["disabled"].(bool)
		checked, _ := cm["checked"].(bool)
		expanded, _ := cm["expanded"].(bool)
		selected, _ := cm["selected"].(bool)
		sum.Controls[k] = trackedControlState{
			Key:      k,
			Ref:      ref,
			Tag:      tag,
			Role:     role,
			Text:     text,
			Value:    val,
			Disabled: disabled,
			Checked:  checked,
			Expanded: expanded,
			Selected: selected,
		}
	}
	return sum
}

func formatCompactControl(c trackedControlState) map[string]any {
	out := map[string]any{"ref": c.Ref, "tag": c.Tag}
	if c.Role != "" {
		out["role"] = c.Role
	}
	if c.Text != "" {
		out["text"] = c.Text
	}
	if c.Value != "" {
		out["value"] = c.Value
	}
	if c.Disabled {
		out["disabled"] = true
	}
	if c.Checked {
		out["checked"] = true
	}
	if c.Expanded {
		out["expanded"] = true
	}
	if c.Selected {
		out["selected"] = true
	}
	return out
}

func computeSnapshotDiff(prev, cur tabSnapshotSummary) map[string]any {
	diff := map[string]any{}
	changed := false
	if prev.URL != cur.URL {
		diff["urlChanged"] = map[string]string{"from": prev.URL, "to": cur.URL}
		changed = true
	}
	if prev.Title != cur.Title {
		diff["titleChanged"] = map[string]string{"from": prev.Title, "to": cur.Title}
		changed = true
	}

	var added []trackedControlState
	var removed []trackedControlState
	var updated []map[string]any

	for k, c := range cur.Controls {
		old, existed := prev.Controls[k]
		if !existed {
			added = append(added, c)
			continue
		}
		changes := make([]string, 0, 5)
		if old.Text != c.Text {
			changes = append(changes, fmt.Sprintf("text:%q->%q", clipped(old.Text, 40), clipped(c.Text, 40)))
		}
		if old.Value != c.Value {
			changes = append(changes, fmt.Sprintf("value:%q->%q", clipped(old.Value, 40), clipped(c.Value, 40)))
		}
		if old.Disabled != c.Disabled {
			changes = append(changes, fmt.Sprintf("disabled:%v->%v", old.Disabled, c.Disabled))
		}
		if old.Checked != c.Checked {
			changes = append(changes, fmt.Sprintf("checked:%v->%v", old.Checked, c.Checked))
		}
		if old.Expanded != c.Expanded {
			changes = append(changes, fmt.Sprintf("expanded:%v->%v", old.Expanded, c.Expanded))
		}
		if old.Selected != c.Selected {
			changes = append(changes, fmt.Sprintf("selected:%v->%v", old.Selected, c.Selected))
		}
		if len(changes) > 0 {
			entry := formatCompactControl(c)
			entry["changes"] = changes
			updated = append(updated, entry)
		}
	}
	for k, old := range prev.Controls {
		if _, still := cur.Controls[k]; !still {
			removed = append(removed, old)
		}
	}

	sort.Slice(added, func(i, j int) bool { return added[i].Ref < added[j].Ref })
	sort.Slice(removed, func(i, j int) bool { return removed[i].Ref < removed[j].Ref })
	sort.Slice(updated, func(i, j int) bool {
		ri, _ := updated[i]["ref"].(string)
		rj, _ := updated[j]["ref"].(string)
		return ri < rj
	})

	if len(added) > 0 {
		changed = true
		capN := min(len(added), maxDiffEntriesPerBucket)
		items := make([]map[string]any, 0, capN)
		for _, c := range added[:capN] {
			items = append(items, formatCompactControl(c))
		}
		diff["addedControls"] = items
		if len(added) > capN {
			diff["addedTruncated"] = len(added) - capN
		}
	}
	if len(removed) > 0 {
		changed = true
		capN := min(len(removed), maxDiffEntriesPerBucket)
		items := make([]map[string]any, 0, capN)
		for _, c := range removed[:capN] {
			items = append(items, formatCompactControl(c))
		}
		diff["removedControls"] = items
		if len(removed) > capN {
			diff["removedTruncated"] = len(removed) - capN
		}
	}
	if len(updated) > 0 {
		changed = true
		capN := min(len(updated), maxDiffEntriesPerBucket)
		diff["changedControls"] = updated[:capN]
		if len(updated) > capN {
			diff["changedTruncated"] = len(updated) - capN
		}
	}
	if cur.Scope == snapshotScopeMain {
		diff["scope"] = snapshotScopeMain
	}
	diff["changed"] = changed
	return diff
}

// recordAndDiffSnapshot stores the current tab's snapshot summary (scoped by
// snapshot scope so out-of-scope background noise changes never expand into
// spurious diffs) and returns a compact diff against the prior snapshot for
// that tab and scope (nil on first capture).
func (sc *scope) recordAndDiffSnapshot(tabID, url, title string, snap map[string]any, scopeMode ...string) map[string]any {
	if sc == nil || tabID == "" || snap == nil {
		return nil
	}
	fallback := snapshotScopeFull
	if len(scopeMode) > 0 {
		fallback = scopeMode[0]
	}
	effScope := snapshotScopeFromMap(snap, fallback)
	cur := summarizeSnapshot(url, title, snap, effScope)
	cacheKey := snapshotSummaryCacheKey(tabID, effScope)
	sc.tabMu.Lock()
	if sc.lastSnapshots == nil {
		sc.lastSnapshots = make(map[string]tabSnapshotSummary)
	}
	prev, hadPrev := sc.lastSnapshots[cacheKey]
	sc.lastSnapshots[cacheKey] = cur
	sc.tabMu.Unlock()
	if !hadPrev || prev.Scope != cur.Scope {
		return nil
	}
	return computeSnapshotDiff(prev, cur)
}

func (sc *scope) deleteLastSnapshot(tabID string) {
	if sc == nil || tabID == "" {
		return
	}
	sc.tabMu.Lock()
	delete(sc.lastSnapshots, tabID)
	delete(sc.lastSnapshots, snapshotSummaryCacheKey(tabID, snapshotScopeFull))
	delete(sc.lastSnapshots, snapshotSummaryCacheKey(tabID, snapshotScopeMain))
	sc.tabMu.Unlock()
}

func (sc *scope) clearLastSnapshots() {
	if sc == nil {
		return
	}
	sc.tabMu.Lock()
	clear(sc.lastSnapshots)
	sc.tabMu.Unlock()
}

func actionSupportsIncludeSnapshot(act string) bool {
	switch act {
	case "navigate", "tab_new", "reload", "back", "forward",
		"click", "type", "select", "key", "hover", "scroll", "drag",
		"dialog", "upload", "wait", "batch":
		return true
	default:
		return false
	}
}

func batchStoppedEarlyOrFailed(extra map[string]any) bool {
	if extra == nil {
		return false
	}
	bm, ok := extra["batch"].(map[string]any)
	if !ok {
		return false
	}
	if stopped, _ := bm["stoppedEarly"].(bool); stopped {
		reason, _ := bm["stoppedReason"].(string)
		return reason != "active_dialog" && reason != "manual_control" && reason != "canceled"
	}
	if okVal, hasOK := bm["ok"].(bool); hasOK && !okVal {
		return true
	}
	return false
}

// attachPostActionSnapshot captures a fresh viewport snapshot (updating live
// @eN refs) and attaches both snapshot + compact snapshotDiff to result when
// requested via includeSnapshot or triggered automatically by batch early-stop.
func (sc *scope) attachPostActionSnapshot(ctx context.Context, state State, action Action, result map[string]any) {
	if sc == nil || state.TabID == "" || sc.manual || sc.controlPending() {
		return
	}
	if result["activeDialog"] != nil || result["handoffRequired"] != nil {
		return
	}
	scopeMode := normalizeSnapshotScope(action.Scope)
	if existingSnap, ok := result["snapshot"].(map[string]any); ok {
		if diff := sc.recordAndDiffSnapshot(state.TabID, state.URL, state.Title, existingSnap, scopeMode); diff != nil {
			result["snapshotDiff"] = diff
		}
		return
	}
	wantAuto := action.Action == "batch" && batchStoppedEarlyOrFailed(result)
	if !action.IncludeSnapshot && !wantAuto {
		return
	}
	snapCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	snapRes, err := sc.performSnapshotWithOpts(snapCtx, true, action.MaxTextChars, snapshotOptions{
		ViewportOnly: true,
		MaxTextChars: action.MaxTextChars,
		Scope:        scopeMode,
		MaxControls:  resolveSnapshotMaxControls(action.MaxControls),
	})
	if err != nil || snapRes == nil {
		return
	}
	if snap, ok := snapRes["snapshot"].(map[string]any); ok {
		result["snapshot"] = snap
		if diff := sc.recordAndDiffSnapshot(state.TabID, state.URL, state.Title, snap, scopeMode); diff != nil {
			result["snapshotDiff"] = diff
		}
	}
}
