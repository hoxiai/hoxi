package browser

import (
	"errors"
	"math"
	"net/url"
	"regexp"
	"strings"
)

func navigationURL(raw string) bool {
	if raw == "about:blank" {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}

func validCoord(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 16384
}

func validateAction(a Action, agent bool) error {
	if a.RequestID != "" && a.Action != "upload_cancel" {
		return errors.New("requestID is only valid for a file request")
	}
	if a.Accept != nil && a.Action != "dialog" {
		return errors.New("accept is only valid for a page dialog")
	}
	if a.Async && (agent || !navigationAction(a.Action)) {
		return errors.New("async navigation is UI only")
	}
	if a.ScaleFactor != nil && a.Action != "zoom" {
		return errors.New("scaleFactor is only valid for zoom")
	}
	if a.Action != "resize" && (a.Width != nil || a.Height != nil || a.DeviceScaleFactor != nil) {
		return errors.New("width and height are only valid for resize")
	}
	if a.TabID != "" {
		switch a.Action {
		case "close":
			return errors.New("close stops the whole browser; use tab_close with tabID")
		case "mode", "control", "pair", "resize", "viewport_reset":
			return errors.New("tabID is not valid for browser-wide actions")
		}
	}
	if a.FullPage != nil && a.Action != "resize" {
		return errors.New("fullPage is only valid for resize")
	}
	if a.Manual != nil && a.Action != "control" {
		return errors.New("manual is only valid for control")
	}
	if a.Window != nil && (agent || (a.Action != "mode" && a.Action != "navigate" && a.Action != "tab_new")) {
		return errors.New("window is only valid for UI mode, navigate or tab_new")
	}
	if a.Background != nil && (agent || a.Action != "mode" || a.Window == nil || *a.Window) {
		return errors.New("background is only valid for UI headless mode")
	}
	if a.Action != "pointer" && (a.Phase != "" || a.Modifiers != 0) {
		return errors.New("phase and modifiers are only valid for pointer")
	}
	if a.Action != "pointer" && a.Action != "click" && (a.Button != "" || a.ClickCount != 0) {
		return errors.New("button and clickCount are only valid for pointer or click")
	}
	if a.Clear && a.Action != "type" {
		return errors.New("clear is only valid for type")
	}
	hasPostWait := a.WaitForHiddenText != "" || a.WaitForSelector != ""
	if hasPostWait {
		if !agent || (!navigationAction(a.Action) && a.Action != "tab_new" && a.Action != "click") {
			return errors.New("waitForHiddenText and waitForSelector are only valid for agent navigate, tab_new, reload, back, forward, or click")
		}
		if (a.WaitForHiddenText != "" && strings.TrimSpace(a.WaitForHiddenText) == "") ||
			(a.WaitForSelector != "" && strings.TrimSpace(a.WaitForSelector) == "") {
			return errors.New("waitForHiddenText and waitForSelector must not be whitespace-only")
		}
		if len(strings.TrimSpace(a.WaitForHiddenText)) > 512 || len(strings.TrimSpace(a.WaitForSelector)) > 512 {
			return errors.New("waitForHiddenText and waitForSelector must be at most 512 characters")
		}
	}
	if a.Frame != "" {
		if !agent || a.Action != "evaluate" {
			return errors.New("frame is only valid for agent evaluate")
		}
		if strings.TrimSpace(a.Frame) == "" {
			return errors.New("frame selector must not be whitespace-only")
		}
		if len(strings.TrimSpace(a.Frame)) > 512 {
			return errors.New("frame selector must be at most 512 characters")
		}
	}
	if a.SaveTo != "" {
		if !agent || (a.Action != "evaluate" && a.Action != "network") {
			return errors.New("saveTo is only valid for agent evaluate or network")
		}
		if strings.TrimSpace(a.SaveTo) == "" {
			return errors.New("saveTo path must not be whitespace-only")
		}
		if len(strings.TrimSpace(a.SaveTo)) > 512 {
			return errors.New("saveTo path must be at most 512 characters")
		}
	}
	if len(a.ResourceTypes) > 0 {
		if a.Action != "network" {
			return errors.New("resourceTypes is only valid for network")
		}
		if _, err := normalizeNetworkResourceTypes(a.ResourceTypes); err != nil {
			return err
		}
	}
	if a.ExcludeURL != "" {
		if a.Action != "network" {
			return errors.New("excludeUrl is only valid for network")
		}
		if strings.TrimSpace(a.ExcludeURL) == "" {
			return errors.New("excludeUrl must not be whitespace-only")
		}
		if _, err := compileExcludeURLMatcher(a.ExcludeURL); err != nil {
			return err
		}
	}
	if a.MinBodyBytes != 0 {
		if a.Action != "network" {
			return errors.New("minBodyBytes is only valid for network")
		}
		if a.MinBodyBytes < 0 || a.MinBodyBytes > maxEvaluateSaveToBytes {
			return errors.New("minBodyBytes must be between 0 and 16777216")
		}
	}
	if a.MaxTextChars != 0 {
		if a.Action != "snapshot" && !a.IncludeSnapshot {
			return errors.New("maxTextChars is only valid for snapshot or actions with includeSnapshot=true")
		}
		if a.MaxTextChars < 1 || a.MaxTextChars > maxSnapshotTextChars {
			return errors.New("maxTextChars must be between 1 and 65536")
		}
	}
	if a.Scope != "" {
		if a.Action != "snapshot" && !a.IncludeSnapshot {
			return errors.New("scope is only valid for snapshot or actions with includeSnapshot=true")
		}
		switch strings.ToLower(strings.TrimSpace(a.Scope)) {
		case snapshotScopeFull, snapshotScopeMain:
		default:
			return errors.New("scope must be main or full")
		}
	}
	if a.MaxControls != 0 {
		if a.Action != "snapshot" && !a.IncludeSnapshot {
			return errors.New("maxControls is only valid for snapshot or actions with includeSnapshot=true")
		}
		if a.MaxControls < minSnapshotMaxControls || a.MaxControls > maxSnapshotControls {
			return errors.New("maxControls must be between 40 and 200")
		}
	}
	if a.TimeoutMs != 0 && a.Action != "wait" && a.Action != "evaluate" && a.Action != "downloads" && !navigationAction(a.Action) && a.Action != "tab_new" && !(a.Action == "click" && hasPostWait) {
		return errors.New("timeoutMs is only valid for wait, evaluate, downloads, navigation actions, or click with post-wait")
	}
	if a.TimeoutMs < 0 || a.TimeoutMs > 30000 {
		return errors.New("timeoutMs must be between 0 and 30000")
	}
	if a.State != "" && a.Action != "wait" {
		return errors.New("state is only valid for wait")
	}
	if a.WaitUntil != "" && !navigationAction(a.Action) && a.Action != "tab_new" {
		return errors.New("waitUntil is only valid for navigate, tab_new, reload, back, or forward")
	}
	if a.Annotate && a.Action != "screenshot" {
		return errors.New("annotate is only valid for screenshot")
	}
	if a.Region != nil {
		if a.Action != "screenshot" {
			return errors.New("region is only valid for screenshot")
		}
		if a.Annotate {
			return errors.New("region cannot be combined with annotate on screenshot")
		}
		if err := validateRegion(a.Region); err != nil {
			return err
		}
	}
	if a.ViewportOnly && a.Action != "snapshot" && a.Action != "screenshot" {
		return errors.New("viewportOnly is only valid for snapshot or screenshot")
	}
	if a.IncludeSnapshot && (!agent || !actionSupportsIncludeSnapshot(a.Action)) {
		return errors.New("includeSnapshot is only valid for agent interaction, navigation, wait, or batch actions")
	}
	if a.IncludeBody && a.Action != "network" && a.Action != "downloads" {
		return errors.New("includeBody is only valid for network or downloads")
	}
	if strings.TrimSpace(a.Target) != "" {
		if !agent || (a.Action != "locate" && a.Action != "click" && a.Action != "hover" && a.Action != "type") {
			return errors.New("target is only valid for agent locate, click, hover, or type")
		}
		if len(strings.TrimSpace(a.Target)) > 256 {
			return errors.New("target description must be at most 256 characters")
		}
		if strings.TrimSpace(a.Selector) != "" {
			return errors.New("target and selector cannot both be set")
		}
	}
	if a.Refine != nil && a.Action != "locate" && strings.TrimSpace(a.Target) == "" {
		return errors.New("refine is only valid for locate or when target is set")
	}
	if len(a.Steps) > 0 && a.Action != "batch" {
		return errors.New("steps is only valid for batch")
	}
	if a.Action != "drag" && (a.TargetSelector != "" || a.EndX != 0 || a.EndY != 0) {
		return errors.New("targetSelector, endX and endY are only valid for drag")
	}
	if len(a.Files) > 0 && a.Action != "upload" {
		return errors.New("files is only valid for upload")
	}
	switch a.Action {
	case "mode":
		if agent || a.Window == nil {
			return errors.New("only UI may set browser mode")
		}
	case "focus":
		if agent {
			return errors.New("only UI may focus the browser window")
		}
	case "zoom_reset":
		if agent {
			return errors.New("only UI may reset page zoom")
		}
	case "viewport_reset":
		if agent {
			return errors.New("only UI may restore the Chrome Link viewport")
		}
	case "upload_cancel":
		if agent || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(a.RequestID) {
			return errors.New("only UI may cancel an identified file request")
		}
	case "pair":
		if agent {
			return errors.New("only UI may pair Chrome")
		}
	case "resize":
		if agent || a.Width == nil || a.Height == nil {
			return errors.New("only UI may resize; integer width and height are required")
		}
		width, height := *a.Width, *a.Height
		scale := 1.0
		if a.DeviceScaleFactor != nil {
			scale = *a.DeviceScaleFactor
		}
		if math.IsNaN(scale) || math.IsInf(scale, 0) || scale < 1 || scale > 2 || width < 1 || width > 4096 || height < 1 || height > 4096 || math.Ceil(float64(width)*scale)*math.Ceil(float64(height)*scale) > 8388608 {
			return errors.New("viewport dimensions must be 1..4096 with at most 8388608 pixels")
		}
	case "navigate":
		if !navigationURL(a.URL) {
			return errors.New("only http, https and about:blank navigation is allowed")
		}
		if err := validateWaitUntil(a.WaitUntil); err != nil {
			return err
		}
	case "tab_new":
		if a.URL != "" && !navigationURL(a.URL) {
			return errors.New("invalid tab URL")
		}
		if err := validateWaitUntil(a.WaitUntil); err != nil {
			return err
		}
	case "control":
		if agent || a.Manual == nil {
			return errors.New("only UI may set manual control")
		}
	case "stop_loading":
		if agent {
			return errors.New("only UI may stop loading")
		}
	case "context", "copy", "paste":
		if agent {
			return errors.New("only UI may use clipboard actions")
		}
		if !validCoord(a.X) || !validCoord(a.Y) || a.Selector != "" || a.URL != "" || a.Key != "" ||
			a.DeltaX != 0 || a.DeltaY != 0 || a.TabID != "" || (a.Action != "paste" && a.Text != "") ||
			(a.Action == "copy" && (a.X != 0 || a.Y != 0)) || len(a.Text) > 262144 {
			return errors.New("invalid clipboard action")
		}
		units := 0
		for _, r := range a.Text {
			units++
			if r > 0xffff {
				units++
			}
		}
		if units > 65536 {
			return errors.New("clipboard text exceeds 65536 characters")
		}
	case "evaluate":
		if !agent || a.Text == "" {
			return errors.New("evaluate requires an agent and text expression")
		}
	case "tab_select", "tab_close":
		if a.TabID == "" {
			return errors.New("tabID required")
		}
	case "pointer":
		return validatePointer(a, agent)
	case "wheel", "zoom":
		return validateGesture(a, agent)
	case "click":
		if strings.TrimSpace(a.Selector) == "" && strings.TrimSpace(a.Target) == "" && (!validCoord(a.X) || !validCoord(a.Y)) {
			return errors.New("click requires selector, target, or valid coordinates")
		}
		if a.Button != "" && a.Button != "left" && a.Button != "right" && a.Button != "middle" {
			return errors.New("click button must be left, right, or middle")
		}
		if a.ClickCount < 0 || a.ClickCount > 3 {
			return errors.New("clickCount must be between 1 and 3")
		}
	case "drag":
		if strings.TrimSpace(a.Selector) == "" && (!validCoord(a.X) || !validCoord(a.Y)) {
			return errors.New("drag requires start selector or valid coordinates")
		}
		if strings.TrimSpace(a.TargetSelector) == "" && (!validCoord(a.EndX) || !validCoord(a.EndY)) {
			return errors.New("drag requires targetSelector or valid end coordinates")
		}
	case "dialog":
		if a.Accept == nil {
			return errors.New("dialog requires accept boolean")
		}
	case "upload":
		if len(a.Files) == 0 || len(a.Files) > maxAgentUploadFiles {
			return errors.New("upload requires 1..10 workspace-relative file paths")
		}
		for _, f := range a.Files {
			if strings.TrimSpace(f) == "" {
				return errors.New("upload file path must not be empty")
			}
		}
	case "type":
		if a.Key != "" {
			_, err := keyAction(a.Key)
			return err
		}
	case "select":
		if strings.TrimSpace(a.Selector) == "" || a.Text == "" {
			return errors.New("select requires selector and text")
		}
	case "hover":
		if strings.TrimSpace(a.Selector) == "" && strings.TrimSpace(a.Target) == "" && (!validCoord(a.X) || !validCoord(a.Y)) {
			return errors.New("hover requires selector, target, or valid coordinates")
		}
	case "locate":
		if !agent || strings.TrimSpace(a.Target) == "" {
			return errors.New("locate requires an agent and target description")
		}
	case "network", "downloads":
	case "wait":
		switch strings.ToLower(strings.TrimSpace(a.State)) {
		case "", "visible", "hidden", "networkidle":
		default:
			return errors.New("wait state must be visible, hidden, or networkidle")
		}
	case "key":
		_, err := keyAction(a.Key)
		return err
	case "back", "forward", "reload":
		if err := validateWaitUntil(a.WaitUntil); err != nil {
			return err
		}
	case "batch":
		if !agent {
			return errors.New("batch is only valid for agent actions")
		}
		if err := validateBatchSteps(a.Steps); err != nil {
			return err
		}
	case "scroll", "snapshot", "screenshot", "diagnostics", "close":
	default:
		return errors.New("unknown browser action")
	}
	return nil
}

func validateWaitUntil(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "domcontentloaded", "load", "networkidle":
		return nil
	default:
		return errors.New("waitUntil must be domcontentloaded, load, or networkidle")
	}
}
