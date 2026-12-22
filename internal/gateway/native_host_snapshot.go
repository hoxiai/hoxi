package gateway

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// compactBrowserSnapshotForModel returns a copy of a hoxi_browser action result
// whose snapshot controls omit CSS selectors. Both the desktop browser and the
// Chrome Link extension keep the @eN -> selector map on their side, so the model
// only needs the refs; long nth-of-type selector chains for up to 200 controls
// would otherwise be re-billed on every later step. The original result stays
// untouched for tool metadata.
func compactBrowserSnapshotForModel(parsed map[string]any) map[string]any {
	snap, ok := parsed["snapshot"].(map[string]any)
	if !ok {
		return parsed
	}
	controls, ok := snap["controls"].([]any)
	if !ok || len(controls) == 0 {
		return parsed
	}
	slim := make([]any, 0, len(controls))
	stripped := false
	for _, item := range controls {
		ctrl, isMap := item.(map[string]any)
		if !isMap {
			slim = append(slim, item)
			continue
		}
		ref, _ := ctrl["ref"].(string)
		if _, hasSelector := ctrl["selector"]; !hasSelector || ref == "" {
			// Without a ref the selector is the only usable handle.
			slim = append(slim, ctrl)
			continue
		}
		copyCtrl := make(map[string]any, len(ctrl))
		for k, v := range ctrl {
			if k != "selector" && k != "shadowPath" {
				copyCtrl[k] = v
			}
		}
		slim = append(slim, copyCtrl)
		stripped = true
	}
	if !stripped {
		return parsed
	}
	snapCopy := make(map[string]any, len(snap))
	for k, v := range snap {
		snapCopy[k] = v
	}
	snapCopy["controls"] = slim
	out := make(map[string]any, len(parsed))
	for k, v := range parsed {
		out[k] = v
	}
	out["snapshot"] = snapCopy
	return out
}

// compactComputerSnapshotForModel trims redundant per-element fields from a
// hoxi_computer observation before handing it to the model: omits per-element
// windowID (repeated at top level) and screen-absolute bounds when windowBounds
// is present (preventing coordinate-space confusion and reducing token usage),
// and rounds windowBounds to whole pixels. Metadata retains the full payload.
func compactComputerSnapshotForModel(parsed map[string]any) map[string]any {
	elements, ok := parsed["elements"].([]any)
	if !ok || len(elements) == 0 {
		return parsed
	}
	slim := make([]any, 0, len(elements))
	changed := false
	for _, item := range elements {
		el, isMap := item.(map[string]any)
		if !isMap {
			slim = append(slim, item)
			continue
		}
		_, hasWinBounds := el["windowBounds"].(map[string]any)
		copyEl := make(map[string]any, len(el))
		for k, v := range el {
			if k == "windowID" {
				changed = true
				continue
			}
			if k == "bounds" && hasWinBounds {
				changed = true
				continue
			}
			if k == "windowBounds" {
				if wb, ok := v.(map[string]any); ok {
					copyEl[k] = roundRectMap(wb)
					changed = true
					continue
				}
			}
			if k == "secure" {
				if b, isBool := v.(bool); isBool && !b {
					changed = true
					continue
				}
			}
			copyEl[k] = v
		}
		slim = append(slim, copyEl)
	}
	if !changed {
		return parsed
	}
	out := make(map[string]any, len(parsed))
	for k, v := range parsed {
		out[k] = v
	}
	out["elements"] = slim
	return out
}

func roundRectMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if f, ok := v.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
			out[k] = math.Round(f)
		} else {
			out[k] = v
		}
	}
	return out
}

// normalizeComputerAgentInput losslessly coerces common model JSON type slips
// (e.g. integer windowID -> string, digit-string elementID -> integer, whole-number
// float deltaX/deltaY/clickCount -> integer) while preserving any genuinely
// invalid or unknown fields so decodeComputerJSON still rejects them.
func normalizeComputerAgentInput(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return raw
	}
	changed := false
	if v, ok := obj["windowID"]; ok {
		if num, isNum := v.(json.Number); isNum {
			if _, err := num.Int64(); err == nil {
				obj["windowID"] = num.String()
				changed = true
			}
		}
	}
	for _, intField := range []string{"elementID", "deltaX", "deltaY", "clickCount"} {
		if coerceComputerIntField(obj, intField) {
			changed = true
		}
	}
	if rawSteps, ok := obj["steps"].([]any); ok {
		for _, item := range rawSteps {
			if stepObj, isMap := item.(map[string]any); isMap {
				for _, intField := range []string{"elementID", "deltaX", "deltaY", "clickCount"} {
					if coerceComputerIntField(stepObj, intField) {
						changed = true
					}
				}
			}
		}
	}
	if v, ok := obj["seconds"]; ok {
		if s, isStr := v.(string); isStr {
			if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				obj["seconds"] = f
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

func coerceComputerIntField(obj map[string]any, field string) bool {
	v, ok := obj[field]
	if !ok {
		return false
	}
	switch val := v.(type) {
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
			obj[field] = n
			return true
		}
	case json.Number:
		if _, err := val.Int64(); err != nil {
			if f, fErr := val.Float64(); fErr == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) {
				obj[field] = int64(f)
				return true
			}
		}
	}
	return false
}
