package browser

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// MaxBatchSteps bounds sequential browser steps in a single action='batch' call.
	MaxBatchSteps = 8

	maxBatchRequestTimeout = 60 * time.Second
)

// BatchStep is one tightly-scoped UI interaction or wait step inside action='batch'.
// Only non-privileged same-page interactions are permitted; navigation, upload,
// evaluate, dialogs, tab lifecycle, and UI-only fields are intentionally omitted.
type BatchStep struct {
	Action     string  `json:"action"`
	Selector   string  `json:"selector,omitempty"`
	Text       string  `json:"text,omitempty"`
	Key        string  `json:"key,omitempty"`
	Clear      bool    `json:"clear,omitempty"`
	TimeoutMs  int     `json:"timeoutMs,omitempty"`
	State      string  `json:"state,omitempty"`
	Button     string  `json:"button,omitempty"`
	ClickCount int     `json:"clickCount,omitempty"`
	X          float64 `json:"x,omitempty"`
	Y          float64 `json:"y,omitempty"`
	DeltaX     float64 `json:"deltaX,omitempty"`
	DeltaY     float64 `json:"deltaY,omitempty"`
}

func isAllowedBatchStepAction(act string) bool {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case "click", "type", "select", "key", "hover", "scroll", "wait":
		return true
	default:
		return false
	}
}

func (s BatchStep) toAction() Action {
	return Action{
		Action:     strings.ToLower(strings.TrimSpace(s.Action)),
		Selector:   s.Selector,
		Text:       s.Text,
		Key:        s.Key,
		Clear:      s.Clear,
		TimeoutMs:  s.TimeoutMs,
		State:      s.State,
		Button:     s.Button,
		ClickCount: s.ClickCount,
		X:          s.X,
		Y:          s.Y,
		DeltaX:     s.DeltaX,
		DeltaY:     s.DeltaY,
	}
}

func validateBatchSteps(steps []BatchStep) error {
	if len(steps) == 0 || len(steps) > MaxBatchSteps {
		return fmt.Errorf("batch requires 1..%d steps", MaxBatchSteps)
	}
	for i, step := range steps {
		act := strings.ToLower(strings.TrimSpace(step.Action))
		if !isAllowedBatchStepAction(act) {
			return fmt.Errorf("batch step %d action %q is not allowed (permitted: click, type, select, key, hover, scroll, wait)", i+1, step.Action)
		}
		if err := validateAction(step.toAction(), true); err != nil {
			return fmt.Errorf("batch step %d (%s): %w", i+1, act, err)
		}
	}
	return nil
}

func batchRequestTimeout(steps []BatchStep) time.Duration {
	budget := 10 * time.Second
	for _, s := range steps {
		if strings.EqualFold(strings.TrimSpace(s.Action), "wait") {
			if s.TimeoutMs > 0 {
				budget += time.Duration(s.TimeoutMs) * time.Millisecond
			} else if strings.TrimSpace(s.Selector) != "" || s.Text != "" || strings.TrimSpace(s.State) != "" {
				budget += 5 * time.Second
			} else {
				budget += 1 * time.Second
			}
		} else {
			budget += 5 * time.Second
		}
	}
	if budget < 30*time.Second {
		budget = 30 * time.Second
	}
	if budget > maxBatchRequestTimeout {
		budget = maxBatchRequestTimeout
	}
	return budget
}

type batchStepOutcome struct {
	Step   int            `json:"step"`
	Action string         `json:"action"`
	OK     bool           `json:"ok"`
	Error  string         `json:"error,omitempty"`
	Detail map[string]any `json:"detail,omitempty"`
}

func (sc *scope) performBatch(ctx context.Context, callerDir string, a Action) (map[string]any, error) {
	if err := validateBatchSteps(a.Steps); err != nil {
		return nil, err
	}
	var startURL string
	startTab := sc.tabID
	if st, err := sc.state(ctx); err == nil {
		startURL = strings.TrimSpace(st.URL)
	}

	results := make([]batchStepOutcome, 0, len(a.Steps))
	completed := 0
	var openedTabID string

	buildBatchResponse := func(ok, stoppedEarly bool, stoppedReason string, failedStep int, failedAction, failedErr string) map[string]any {
		summary := map[string]any{
			"ok":             ok,
			"totalSteps":     len(a.Steps),
			"completedSteps": completed,
			"results":        results,
		}
		if stoppedEarly {
			summary["stoppedEarly"] = true
			summary["remainingSteps"] = len(a.Steps) - completed
		}
		if stoppedReason != "" {
			summary["stoppedReason"] = stoppedReason
		}
		if failedStep > 0 {
			summary["failedStep"] = failedStep
			summary["failedAction"] = failedAction
			summary["failedError"] = failedErr
		}
		out := map[string]any{"batch": summary}
		if openedTabID != "" {
			out["openedTabID"] = openedTabID
		}
		return out
	}

	for i, rawStep := range a.Steps {
		if err := ctx.Err(); err != nil {
			if completed == 0 {
				return nil, err
			}
			return buildBatchResponse(false, true, "canceled", i+1, rawStep.Action, err.Error()), nil
		}
		if sc.manual || sc.controlPending() {
			if completed == 0 {
				return nil, actionConflictError{msg: "manual control is active"}
			}
			return buildBatchResponse(false, true, "manual_control", i+1, rawStep.Action, "manual control is active"), nil
		}
		// state() can select a fallback between steps if the target closes.
		if sc.tabID != startTab || (a.TabID != "" && sc.tabID != a.TabID) {
			const msg = "requested tab is unavailable; refresh browser state"
			if completed == 0 {
				return nil, actionConflictError{msg: msg}
			}
			return buildBatchResponse(false, true, "tab_changed", i+1, rawStep.Action, msg), nil
		}
		if sc.workflows != nil && sc.tabID != "" {
			if wf := sc.workflows.snapshot(sc.tabID); wf.Dialog != nil {
				return buildBatchResponse(true, true, "active_dialog", 0, "", ""), nil
			}
		}

		stepAct := rawStep.toAction()
		stepExtra, err := sc.performInDir(ctx, callerDir, stepAct)
		if err != nil {
			if completed == 0 {
				return nil, err
			}
			results = append(results, batchStepOutcome{
				Step:   i + 1,
				Action: stepAct.Action,
				OK:     false,
				Error:  err.Error(),
			})
			return buildBatchResponse(false, true, "step_error", i+1, stepAct.Action, err.Error()), nil
		}

		completed++
		outcome := batchStepOutcome{
			Step:   i + 1,
			Action: stepAct.Action,
			OK:     true,
		}
		if len(stepExtra) > 0 {
			outcome.Detail = stepExtra
			if tab, ok := stepExtra["openedTabID"].(string); ok && tab != "" {
				openedTabID = tab
			}
		}
		results = append(results, outcome)

		// Stop early before running further steps if a step opened a popup,
		// raised a JS dialog, switched tabs, or navigated to a different URL.
		if i+1 < len(a.Steps) {
			if openedTabID != "" || sc.tabID != startTab {
				return buildBatchResponse(true, true, "popup_opened", 0, "", ""), nil
			}
			if sc.workflows != nil && sc.tabID != "" {
				if wf := sc.workflows.snapshot(sc.tabID); wf.Dialog != nil {
					return buildBatchResponse(true, true, "active_dialog", 0, "", ""), nil
				}
			}
			if startURL != "" {
				if cur, sErr := sc.state(ctx); sErr == nil {
					if curURL := strings.TrimSpace(cur.URL); curURL != "" && curURL != startURL {
						return buildBatchResponse(true, true, "url_changed", 0, "", ""), nil
					}
				}
			}
		}
	}

	return buildBatchResponse(true, false, "", 0, "", ""), nil
}

func (s *Service) executeExtensionBatch(ctx context.Context, sc *scope, a Action, agent bool) (map[string]any, error) {
	if err := validateBatchSteps(a.Steps); err != nil {
		return nil, err
	}
	var startURL, startTab string
	var lastResult map[string]any
	if initRes, err := sc.extension.call(ctx, Action{Action: "state", TabID: a.TabID}); err == nil {
		startURL, _ = initRes["url"].(string)
		startTab, _ = initRes["tabID"].(string)
		lastResult = initRes
	} else if a.TabID != "" {
		return nil, err
	}

	results := make([]batchStepOutcome, 0, len(a.Steps))
	completed := 0
	attachBatch := func(res map[string]any, ok, stoppedEarly bool, stoppedReason string, failedStep int, failedAction, failedErr string) map[string]any {
		if res == nil {
			res = map[string]any{}
		}
		summary := map[string]any{
			"ok":             ok,
			"totalSteps":     len(a.Steps),
			"completedSteps": completed,
			"results":        results,
		}
		if stoppedEarly {
			summary["stoppedEarly"] = true
			summary["remainingSteps"] = len(a.Steps) - completed
		}
		if stoppedReason != "" {
			summary["stoppedReason"] = stoppedReason
		}
		if failedStep > 0 {
			summary["failedStep"] = failedStep
			summary["failedAction"] = failedAction
			summary["failedError"] = failedErr
		}
		res["batch"] = summary
		return res
	}

	for i, rawStep := range a.Steps {
		if err := ctx.Err(); err != nil {
			if completed == 0 {
				return nil, err
			}
			return attachBatch(lastResult, false, true, "canceled", i+1, rawStep.Action, err.Error()), nil
		}
		if sc.manual || sc.controlPending() {
			if completed == 0 {
				return nil, errors.New("manual control is active")
			}
			return attachBatch(lastResult, false, true, "manual_control", i+1, rawStep.Action, "manual control is active"), nil
		}
		if lastResult != nil && lastResult["activeDialog"] != nil {
			return attachBatch(lastResult, true, true, "active_dialog", 0, "", ""), nil
		}
		stepAct := rawStep.toAction()
		stepAct.TabID = a.TabID
		res, err := sc.extension.call(ctx, struct {
			Action
			Activity bool `json:"agentActivity,omitempty"`
		}{stepAct, agent})
		if err != nil {
			if completed == 0 {
				return nil, err
			}
			results = append(results, batchStepOutcome{
				Step:   i + 1,
				Action: stepAct.Action,
				OK:     false,
				Error:  err.Error(),
			})
			return attachBatch(lastResult, false, true, "step_error", i+1, stepAct.Action, err.Error()), nil
		}
		lastResult = res
		completed++
		results = append(results, batchStepOutcome{Step: i + 1, Action: stepAct.Action, OK: true})
		if i+1 < len(a.Steps) {
			if res["activeDialog"] != nil {
				return attachBatch(lastResult, true, true, "active_dialog", 0, "", ""), nil
			}
			curTab, _ := res["tabID"].(string)
			if startTab != "" && curTab != "" && curTab != startTab {
				return attachBatch(lastResult, true, true, "popup_opened", 0, "", ""), nil
			}
			curURL, _ := res["url"].(string)
			if startURL != "" && curURL != "" && curURL != startURL {
				return attachBatch(lastResult, true, true, "url_changed", 0, "", ""), nil
			}
		}
	}
	return attachBatch(lastResult, true, false, "", 0, "", ""), nil
}
