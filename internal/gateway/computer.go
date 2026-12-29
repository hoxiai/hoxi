package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/runner"
)

func (g *Gateway) SetComputerAgentToken(token string) {
	g.originMu.Lock()
	g.computerAgentToken = token
	g.originMu.Unlock()
}

// ComputerAppConfirmation describes one app grant shown in the native
// confirmation dialog. RequestedByAgent is true when the model, not the
// Computer panel, asked for the app. AutoApprove indicates whether continuous
// input (skipping per-action approval cards) will be active once allowed.
type ComputerAppConfirmation struct {
	App              computer.App
	Scope            computer.Scope
	ProjectName      string
	SessionTitle     string
	Locale           string
	RequestedByAgent bool
	AutoApprove      bool
}

func (g *Gateway) SetComputerAppConfirmation(confirm func(context.Context, ComputerAppConfirmation) (bool, error)) {
	g.originMu.Lock()
	g.confirmComputerApp = confirm
	g.originMu.Unlock()
}

// defaultComputerAutoApprove enables continuous input by default after an app
// passes native confirmation outside Manual and Unattended modes.
func (g *Gateway) defaultComputerAutoApprove() bool {
	if g == nil || g.runner == nil {
		return false
	}
	switch g.runner.ApprovalPolicy().Mode {
	case runner.ApprovalModeAuto, runner.ApprovalModeSmart, runner.ApprovalModeTrusted:
		return true
	default:
		return false
	}
}

// grantComputerApp grants an app only after the user accepts the native
// dialog, whoever asked. Without a dialog (headless mode) nothing is granted.
// Agent requests show one dialog at a time so a model cannot stack prompts.
func (g *Gateway) grantComputerApp(ctx context.Context, scope computer.Scope, app computer.App, locale string, byAgent, autoApprove bool) (*computer.Grant, int, error) {
	return g.confirmComputerGrant(ctx, scope, app, locale, byAgent, computer.GrantOptions{AutoApprove: autoApprove})
}

func (g *Gateway) confirmComputerGrant(ctx context.Context, scope computer.Scope, app computer.App, locale string, byAgent bool, opts computer.GrantOptions) (*computer.Grant, int, error) {
	if g.runner != nil && g.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended {
		opts.AutoApprove = false
	}
	if byAgent {
		if !g.computerConfirming.CompareAndSwap(false, true) {
			return nil, http.StatusConflict, errors.New("app_confirmation_pending")
		}
		defer g.computerConfirming.Store(false)
	}
	g.originMu.Lock()
	confirm := g.confirmComputerApp
	if !byAgent && (locale == "zh-CN" || locale == "en-US") {
		g.computerLocale = locale
	}
	if byAgent || locale == "" {
		locale = g.computerLocale
	}
	g.originMu.Unlock()
	if confirm == nil {
		return nil, http.StatusServiceUnavailable, errors.New("native_desktop_app_confirmation_required")
	}
	version := g.computer.AuthorizationVersion()
	owner := g.computerOwnerFor(scope)
	accepted, err := confirm(ctx, ComputerAppConfirmation{
		App: app, Scope: scope, Locale: locale, RequestedByAgent: byAgent, AutoApprove: opts.AutoApprove,
		ProjectName: owner.ProjectName, SessionTitle: owner.SessionTitle,
	})
	if err != nil || !accepted || ctx.Err() != nil || version != g.computer.AuthorizationVersion() {
		return nil, http.StatusForbidden, errors.New("app_permission_not_granted")
	}
	if g.runner != nil && g.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended {
		opts.AutoApprove = false
	}
	grant, err := g.computer.AuthorizeWithOptions(ctx, scope, app.ID, version, opts)
	if err != nil {
		return nil, http.StatusConflict, err
	}
	if g.runner != nil {
		g.runner.CancelComputerApprovals(scope.SessionID)
	}
	return grant, http.StatusOK, nil
}
func (g *Gateway) computerScope(r *http.Request) (computer.Scope, error) {
	q := r.URL.Query()
	if len(q["sessionID"]) != 1 || len(q["directory"]) != 1 || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`).MatchString(q.Get("sessionID")) {
		return computer.Scope{}, errors.New("session_and_directory_required")
	}
	dir := q.Get("directory")
	if !filepath.IsAbs(dir) {
		return computer.Scope{}, errors.New("directory_must_be_absolute")
	}
	dir, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return computer.Scope{}, err
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return computer.Scope{}, errors.New("directory_not_found")
	}
	session, err := g.runner.ResolveComputerSession(q.Get("sessionID"), dir)
	if err != nil {
		return computer.Scope{}, err
	}
	return computer.Scope{SessionID: session, Directory: dir}, nil
}
func (g *Gateway) trustedComputerUI(origin, authority string) (bool, bool, bool) {
	g.originMu.RLock()
	defer g.originMu.RUnlock()
	configuredHost := false
	for allowed := range g.uiOrigins {
		if u, err := url.Parse(allowed); err == nil && u.Host == authority {
			configuredHost = true
		}
	}
	nativeOrigin := origin == "wails://wails" || origin == "wails://wails.localhost" || origin == "wails://app.wails.localhost"
	native := nativeHost(authority) || g.uiOrigins["wails://"+authority]
	return nativeOrigin || g.uiOrigins[origin], configuredHost, native
}
func (g *Gateway) computerCaller(r *http.Request) (bool, error) {
	if isRemoteRequest(r) || !trustedHost(r.Host) {
		return false, errors.New("computer_use_is_desktop_only")
	}
	agent, auth := r.Header.Get("X-Hoxi-Agent"), r.Header.Get("Authorization")
	if agent != "" || auth != "" {
		g.originMu.RLock()
		token := g.computerAgentToken
		g.originMu.RUnlock()
		if agent != "true" || token == "" || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" || r.Header.Get("X-Hoxi-Computer") != "" || subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+token)) != 1 {
			return false, errors.New("computer_agent_authentication_required")
		}
		return true, nil
	}
	origin := r.Header.Get("Origin")
	allowedOrigin, configuredHost, native := g.trustedComputerUI(origin, r.Host)
	if origin != "" {
		if len(r.Header.Values("Origin")) == 1 && allowedOrigin {
			return false, nil
		}
		return false, errors.New("computer_ui_origin_required")
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if !native && site == "" {
		if ref, err := url.Parse(r.Header.Get("Referer")); err == nil && ref.Scheme == "wails" {
			allowedRef, _, refNative := g.trustedComputerUI(ref.Scheme+"://"+ref.Host, ref.Host)
			native = allowedRef && refNative
		}
	}
	if r.Header.Get("X-Hoxi-Computer") == "true" && (native || configuredHost) && (site == "same-origin" || (site == "" && native)) {
		return false, nil
	}
	return false, errors.New("computer_ui_origin_required")
}
func decodeComputerJSON(w http.ResponseWriter, r *http.Request, body any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(body); err != nil {
		return err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("one_json_object_required")
	}
	return nil
}
func (g *Gateway) handleComputer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	agent, err := g.computerCaller(r)
	if err != nil {
		writeJSONError(w, 403, err.Error())
		return
	}
	operation := strings.TrimPrefix(r.URL.Path, "/api/hoxi/computer/")
	if agent && operation != "action" {
		writeJSONError(w, 403, "only_computer_agent_actions_allowed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if operation == "permissions" || operation == "apps" {
		if r.Method != "GET" && !(operation == "permissions" && r.Method == "POST") {
			writeJSONError(w, 405, "method_not_allowed")
			return
		}
		if operation == "apps" {
			apps, err := g.computer.Apps(ctx)
			if err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"apps": apps})
			return
		}
		prompt := ""
		if r.Method == "POST" {
			var req struct {
				Permission string `json:"permission"`
			}
			if decodeComputerJSON(w, r, &req) != nil || (req.Permission != "accessibility" && req.Permission != "screen" && req.Permission != "reset" && req.Permission != "reveal") {
				writeJSONError(w, 400, "permission_required")
				return
			}
			prompt = req.Permission
		}
		permission, err := g.computer.Permissions(ctx, prompt)
		if err != nil {
			writeJSONError(w, 409, err.Error())
			return
		}
		writeJSON(w, 200, permission)
		return
	}
	if operation == "grounding" {
		g.handleComputerGrounding(w, r)
		return
	}
	if operation == "virtual-desktop" {
		g.handleComputerVirtualDesktop(w, r)
		return
	}
	if operation == "background-only" {
		if r.Method != http.MethodPost {
			writeJSONError(w, 405, "POST_required")
			return
		}
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if decodeComputerJSON(w, r, &req) != nil || req.Enabled == nil {
			writeJSONError(w, 400, "enabled_required")
			return
		}
		if err := g.computer.SetBackgroundOnly(*req.Enabled); err != nil {
			writeJSONError(w, 500, "computer_settings_unavailable")
			return
		}
		writeJSON(w, 200, map[string]bool{"backgroundOnly": *req.Enabled})
		return
	}
	if operation == "active" {
		if r.Method != "GET" {
			writeJSONError(w, 405, "GET_required")
			return
		}
		writeJSON(w, 200, map[string]any{"grants": g.computerGrantsForUI(g.computer.ActiveGrants())})
		return
	}
	if operation == "stop" {
		if r.Method != "POST" {
			writeJSONError(w, 405, "POST_required")
			return
		}
		g.computer.Stop()
		g.runner.CancelComputerApprovals("")
		writeJSON(w, 200, map[string]bool{"stopped": true})
		return
	}
	scope, err := g.computerScope(r)
	if err != nil {
		writeJSONError(w, 400, err.Error())
		return
	}
	if operation == "state" {
		if r.Method != "GET" {
			writeJSONError(w, 405, "GET_required")
			return
		}
		writeJSON(w, 200, map[string]any{"grant": g.computerGrantForUI(g.computer.CurrentWithBadge(ctx, scope))})
		return
	}
	if r.Method != "POST" {
		writeJSONError(w, 405, "POST_required")
		return
	}
	switch operation {
	case "grant":
		var req struct {
			AppID         string `json:"appID"`
			Locale        string `json:"locale,omitempty"`
			AutoApprove   *bool  `json:"autoApprove,omitempty"`
			ExecutionMode string `json:"executionMode,omitempty"`
			YieldToUser   *bool  `json:"yieldToUser,omitempty"`
		}
		if decodeComputerJSON(w, r, &req) != nil || strings.TrimSpace(req.AppID) == "" {
			writeJSONError(w, 400, "app_id_required")
			return
		}
		var execMode computer.ExecutionMode
		if strings.TrimSpace(req.ExecutionMode) != "" {
			parsed, err := computer.ParseExecutionMode(req.ExecutionMode)
			if err != nil {
				writeJSONError(w, 400, err.Error())
				return
			}
			execMode = parsed
		}
		app, err := g.computer.ResolveApp(ctx, req.AppID)
		if err != nil {
			status := 403
			if err.Error() != "target_app_not_allowed" {
				status = 409
			}
			writeJSONError(w, status, err.Error())
			return
		}
		autoApprove := g.defaultComputerAutoApprove()
		if req.AutoApprove != nil {
			autoApprove = *req.AutoApprove
		}
		grant, status, err := g.confirmComputerGrant(ctx, scope, *app, req.Locale, false, computer.GrantOptions{
			AutoApprove: autoApprove, Mode: execMode, YieldToUser: req.YieldToUser,
		})
		if err != nil {
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"grant": g.computerGrantForUI(grant)})
	case "revoke":
		var target computer.GrantTarget
		if r.ContentLength != 0 && decodeComputerJSON(w, r, &target) != nil {
			writeJSONError(w, 400, "invalid_computer_action")
			return
		}
		if !g.computer.RevokeGrant(scope, target) {
			writeJSONError(w, 409, "app_grant_changed_or_paused")
			return
		}
		g.runner.CancelComputerApprovals(scope.SessionID)
		writeJSON(w, 200, map[string]any{"grant": nil})
	case "pause":
		var req struct {
			computer.GrantTarget
			Paused        *bool   `json:"paused,omitempty"`
			AutoApprove   *bool   `json:"autoApprove,omitempty"`
			ExecutionMode *string `json:"executionMode,omitempty"`
			YieldToUser   *bool   `json:"yieldToUser,omitempty"`
		}
		if decodeComputerJSON(w, r, &req) != nil || (req.Paused == nil && req.AutoApprove == nil && req.ExecutionMode == nil && req.YieldToUser == nil) {
			writeJSONError(w, 400, "paused_required")
			return
		}
		// Pausing rotates the control ID. Never partly apply a versioned
		// request that would reuse its old ID for another setting.
		if req.ControlID != "" && req.Paused != nil && (req.ExecutionMode != nil || req.AutoApprove != nil || req.YieldToUser != nil) {
			writeJSONError(w, 400, "invalid_computer_action")
			return
		}
		var parsedMode computer.ExecutionMode
		if req.ExecutionMode != nil {
			mode, err := computer.ParseExecutionMode(*req.ExecutionMode)
			if err != nil {
				writeJSONError(w, 400, err.Error())
				return
			}
			parsedMode = mode
		}
		if req.AutoApprove != nil && *req.AutoApprove && g.runner != nil && g.runner.ApprovalPolicy().Mode == runner.ApprovalModeUnattended {
			cur := g.computer.Current(scope)
			if cur == nil || !cur.VirtualDesktop {
				writeJSONError(w, 403, "desktop_input_unavailable_in_unattended_mode")
				return
			}
		}
		if parsedMode != "" {
			if err := g.computer.SetExecutionModeForGrant(scope, req.GrantTarget, parsedMode); err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
		}
		if req.Paused != nil {
			if !g.computer.PauseForGrant(scope, req.GrantTarget, *req.Paused) {
				writeJSONError(w, 409, "app_grant_changed_or_paused")
				return
			}
			if *req.Paused {
				g.runner.CancelComputerApprovals(scope.SessionID)
			}
		}
		if req.AutoApprove != nil && !g.computer.SetAutoApproveForGrant(scope, req.GrantTarget, *req.AutoApprove) {
			writeJSONError(w, 409, "app_grant_changed_or_paused")
			return
		}
		if req.YieldToUser != nil && !g.computer.SetYieldForGrant(scope, req.GrantTarget, *req.YieldToUser) {
			writeJSONError(w, 409, "app_grant_changed_or_paused")
			return
		}
		writeJSON(w, 200, map[string]any{"grant": g.computerGrantForUI(g.computer.Current(scope))})
	case "action":
		type computerBatchStep struct {
			Action          string   `json:"action"`
			ElementID       int      `json:"elementID,omitempty"`
			X               *float64 `json:"x,omitempty"`
			Y               *float64 `json:"y,omitempty"`
			EndX            float64  `json:"endX,omitempty"`
			EndY            float64  `json:"endY,omitempty"`
			CoordinateSpace string   `json:"coordinateSpace,omitempty"`
			DeltaX          int      `json:"deltaX,omitempty"`
			DeltaY          int      `json:"deltaY,omitempty"`
			Button          string   `json:"button,omitempty"`
			ClickCount      int      `json:"clickCount,omitempty"`
			Modifiers       []string `json:"modifiers,omitempty"`
			Target          string   `json:"target,omitempty"`
			Refine          *bool    `json:"refine,omitempty"`
			Text            string   `json:"text,omitempty"`
			Key             string   `json:"key,omitempty"`
			Clear           bool     `json:"clear,omitempty"`
		}
		var req struct {
			Action          string                  `json:"action"`
			App             string                  `json:"app,omitempty"`
			WindowID        string                  `json:"windowID,omitempty"`
			ObservationID   string                  `json:"observationID,omitempty"`
			ElementID       int                     `json:"elementID,omitempty"`
			X               *float64                `json:"x,omitempty"`
			Y               *float64                `json:"y,omitempty"`
			EndX            float64                 `json:"endX,omitempty"`
			EndY            float64                 `json:"endY,omitempty"`
			CoordinateSpace string                  `json:"coordinateSpace,omitempty"`
			DeltaX          int                     `json:"deltaX,omitempty"`
			DeltaY          int                     `json:"deltaY,omitempty"`
			Button          string                  `json:"button,omitempty"`
			ClickCount      int                     `json:"clickCount,omitempty"`
			Modifiers       []string                `json:"modifiers,omitempty"`
			Target          string                  `json:"target,omitempty"`
			Refine          *bool                   `json:"refine,omitempty"`
			Text            string                  `json:"text,omitempty"`
			Key             string                  `json:"key,omitempty"`
			Clear           bool                    `json:"clear,omitempty"`
			Seconds         *float64                `json:"seconds,omitempty"`
			Condition       *computer.WaitCondition `json:"condition,omitempty"`
			Screenshot      bool                    `json:"screenshot,omitempty"`
			Annotate        *bool                   `json:"annotate,omitempty"`
			OCR             *bool                   `json:"ocr,omitempty"`
			Region          *computer.Rect          `json:"region,omitempty"`
			MenuPath        []string                `json:"menuPath,omitempty"`
			Steps           []computerBatchStep     `json:"steps,omitempty"`
		}
		if decodeComputerJSON(w, r, &req) != nil {
			writeJSONError(w, 400, "invalid_computer_action")
			return
		}
		if req.Seconds != nil && req.Action != "wait" {
			writeJSONError(w, 400, "seconds_only_supported_on_wait")
			return
		}
		if req.Condition != nil {
			if req.Action != "wait" {
				writeJSONError(w, 400, "condition_only_supported_on_wait")
				return
			}
			if err := req.Condition.Validate(req.WindowID); err != nil {
				writeJSONError(w, 400, err.Error())
				return
			}
		}
		if req.Clear && req.Action != "type" {
			writeJSONError(w, 400, "clear_only_supported_on_type")
			return
		}
		if req.Region != nil && req.Action != "screenshot" && req.Action != "state" {
			writeJSONError(w, 400, "region_only_supported_on_screenshot_or_state")
			return
		}
		if len(req.MenuPath) > 0 && req.Action != "menu" {
			writeJSONError(w, 400, "menu_path_only_supported_on_menu")
			return
		}
		if len(req.Steps) > 0 && req.Action != "batch" {
			writeJSONError(w, 400, "steps_only_supported_on_batch")
			return
		}
		if len(req.Modifiers) > 0 && req.Action != "click" {
			writeJSONError(w, 400, "modifiers_only_supported_on_click")
			return
		}
		if strings.TrimSpace(req.Target) != "" && req.Action != "locate" && req.Action != "click" && req.Action != "move" && req.Action != "scroll" && req.Action != "type" {
			writeJSONError(w, 400, "target_not_supported_for_action")
			return
		}
		if req.Refine != nil && req.Action != "locate" && req.Action != "click" && req.Action != "move" && req.Action != "scroll" && req.Action != "type" && req.Action != "batch" {
			writeJSONError(w, 400, "refine_not_supported_for_action")
			return
		}
		if _, err := computer.NormalizeCoordinateSpace(req.CoordinateSpace); err != nil {
			writeJSONError(w, 400, err.Error())
			return
		}
		annotate := agent
		if req.Annotate != nil {
			annotate = *req.Annotate
		}
		makeObserveOpts := func(withImage bool) computer.ObserveOptions {
			return computer.ObserveOptions{
				Image:           withImage,
				Annotate:        annotate,
				OCR:             req.OCR,
				Region:          req.Region,
				CoordinateSpace: req.CoordinateSpace,
				RefObservation:  req.ObservationID,
			}
		}
		if req.Action == "status" {
			writeJSON(w, 200, map[string]any{"grant": g.computer.CurrentWithBadge(ctx, scope)})
			return
		}
		if req.Action == "apps" {
			apps, err := g.computer.Apps(ctx)
			if err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"apps": apps})
			return
		}
		if targetQuery := strings.TrimSpace(req.App); targetQuery != "" {
			target, err := g.computer.ResolveApp(ctx, targetQuery)
			if err != nil {
				writeJSONError(w, 403, err.Error())
				return
			}
			if current := g.computer.Current(scope); current == nil || current.App.ID != target.ID {
				// Switching apps only happens on a read, and only after the
				// user confirms the exact app in the native dialog.
				if req.Action != "state" && req.Action != "screenshot" {
					writeJSONError(w, 409, "inspect_app_before_input")
					return
				}
				if _, status, err := g.grantComputerApp(ctx, scope, *target, "", agent, g.defaultComputerAutoApprove()); err != nil {
					writeJSONError(w, status, err.Error())
					return
				}
			}
		}
		if req.Action == "state" || req.Action == "screenshot" {
			snapshot, err := g.computer.ObserveWithOptions(ctx, scope, req.WindowID, makeObserveOpts(req.Action == "screenshot"))
			if err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
			writeJSON(w, 200, snapshot)
			return
		}
		if req.Action == "menu" && len(req.MenuPath) == 0 {
			items, err := g.computer.ListMenus(ctx, scope)
			if err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"items": items})
			return
		}
		if req.Action == "locate" {
			res, err := g.computer.Locate(ctx, scope, req.WindowID, req.Target, req.Refine)
			if err != nil {
				status := 409
				if err.Error() == "invalid_grounding_target" {
					status = 400
				}
				writeJSONError(w, status, err.Error())
				return
			}
			writeJSON(w, 200, res)
			return
		}
		if req.Action == "wait" {
			dur := computer.DefaultWaitDuration
			if req.Seconds != nil {
				sec := *req.Seconds
				if math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 || sec > computer.MaxWaitDuration.Seconds() {
					writeJSONError(w, 400, "invalid_wait_seconds")
					return
				}
				dur = time.Duration(sec * float64(time.Second))
				if dur <= 0 {
					dur = time.Millisecond
				}
			}
			snapshot, err := g.computer.WaitWithOptions(ctx, scope, req.WindowID, dur, makeObserveOpts(req.Screenshot), req.Condition)
			if err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
			writeJSON(w, 200, snapshot)
			return
		}
		if !agent {
			writeJSONError(w, 403, "native_input_requires_agent_approval")
			return
		}
		approveInput := func(grant *computer.Grant, payload any) bool {
			if g.runner == nil {
				writeJSONError(w, 403, "computer_action_not_approved")
				return false
			}
			if grant.AutoApprove {
				var err error
				if grant.VirtualDesktop {
					_, err = g.runner.ResolveComputerSession(scope.SessionID, scope.Directory)
				} else {
					err = g.runner.ValidateComputerActionScope(scope.SessionID, scope.Directory)
				}
				if err != nil {
					writeJSONError(w, 403, "computer_action_not_approved")
					return false
				}
				return true
			}
			approved, err := g.runner.RequestComputerApproval(ctx, scope.SessionID, scope.Directory, grant.App.Name, grant.App.ID, payload)
			if err != nil || !approved {
				writeJSONError(w, 403, "computer_action_not_approved")
				return false
			}
			return true
		}
		if req.Action == "menu" {
			cleanPath, err := computer.ValidateMenuPath(req.MenuPath)
			if err != nil {
				writeJSONError(w, 400, err.Error())
				return
			}
			grant := g.computer.Current(scope)
			if grant == nil || grant.Paused {
				writeJSONError(w, 403, "app_permission_required_or_paused")
				return
			}
			if !approveInput(grant, map[string]any{"action": "menu", "menuPath": cleanPath}) {
				return
			}
			receipt, err := g.computer.ExecuteMenu(ctx, scope, cleanPath, req.WindowID, makeObserveOpts(req.Screenshot), grant.AutoApprove)
			if err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
			writeJSON(w, 200, struct {
				computer.InputReceipt
				*computer.Snapshot
			}{receipt, receipt.Snapshot})
			return
		}
		if req.Action == "batch" {
			steps := make([]computer.Action, 0, len(req.Steps))
			for _, st := range req.Steps {
				cs := st.CoordinateSpace
				if cs == "" {
					cs = req.CoordinateSpace
				}
				ref := st.Refine
				if ref == nil {
					ref = req.Refine
				}
				act := computer.Action{
					Action:          st.Action,
					WindowID:        req.WindowID,
					ObservationID:   req.ObservationID,
					ElementID:       st.ElementID,
					PointProvided:   st.X != nil || st.Y != nil,
					EndX:            st.EndX,
					EndY:            st.EndY,
					CoordinateSpace: cs,
					DeltaX:          st.DeltaX,
					DeltaY:          st.DeltaY,
					Button:          st.Button,
					ClickCount:      st.ClickCount,
					Modifiers:       st.Modifiers,
					Target:          st.Target,
					Refine:          ref,
					Text:            st.Text,
					Key:             st.Key,
					Clear:           st.Clear,
				}
				if st.X != nil {
					act.X = *st.X
				}
				if st.Y != nil {
					act.Y = *st.Y
				}
				steps = append(steps, act)
			}
			if err := computer.ValidateBatch(req.ObservationID, req.WindowID, steps); err != nil {
				writeJSONError(w, 400, err.Error())
				return
			}
			grant := g.computer.Current(scope)
			if grant == nil || grant.Paused {
				writeJSONError(w, 403, "app_permission_required_or_paused")
				return
			}
			if !approveInput(grant, map[string]any{"action": "batch", "windowID": req.WindowID, "steps": steps}) {
				return
			}
			receipt, err := g.computer.ExecuteBatch(ctx, scope, req.ObservationID, req.WindowID, steps, makeObserveOpts(req.Screenshot), grant.AutoApprove)
			if err != nil {
				writeJSONError(w, 409, err.Error())
				return
			}
			writeJSON(w, 200, struct {
				computer.BatchReceipt
				*computer.Snapshot
			}{receipt, receipt.Snapshot})
			return
		}
		action := computer.Action{
			Action:          req.Action,
			WindowID:        req.WindowID,
			ObservationID:   req.ObservationID,
			ElementID:       req.ElementID,
			PointProvided:   req.X != nil || req.Y != nil,
			EndX:            req.EndX,
			EndY:            req.EndY,
			CoordinateSpace: req.CoordinateSpace,
			DeltaX:          req.DeltaX,
			DeltaY:          req.DeltaY,
			Button:          req.Button,
			ClickCount:      req.ClickCount,
			Modifiers:       req.Modifiers,
			Target:          req.Target,
			Refine:          req.Refine,
			Text:            req.Text,
			Key:             req.Key,
			Clear:           req.Clear,
		}
		if req.X != nil {
			action.X = *req.X
		}
		if req.Y != nil {
			action.Y = *req.Y
		}
		if err := computer.ValidateAction(action); err != nil {
			writeJSONError(w, 400, err.Error())
			return
		}
		grant := g.computer.Current(scope)
		if grant == nil || grant.Paused {
			writeJSONError(w, 403, "app_permission_required_or_paused")
			return
		}
		if !approveInput(grant, action) {
			return
		}
		receipt, err := g.computer.ExecuteAndObserveWithOptions(ctx, scope, action, makeObserveOpts(req.Screenshot), grant.AutoApprove)
		if err != nil {
			if receipt.InputStatus == "uncertain" {
				writeJSON(w, 409, struct {
					computer.InputReceipt
					Error string `json:"error"`
				}{receipt, "input_may_have_been_partially_dispatched_observe_before_retry: " + err.Error()})
			} else {
				writeJSONError(w, 409, err.Error())
			}
			return
		}
		writeJSON(w, 200, struct {
			computer.InputReceipt
			*computer.Snapshot
		}{receipt, receipt.Snapshot})
	default:
		writeJSONError(w, 404, "computer_route_not_found")
	}
}
