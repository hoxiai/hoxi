package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/appbridge"
	"github.com/hoxiai/hoxi/internal/auth"
	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/cloudflared"
	"github.com/hoxiai/hoxi/internal/codeindex"
	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/devpulse"
	"github.com/hoxiai/hoxi/internal/diagnostics"
	"github.com/hoxiai/hoxi/internal/forge"
	"github.com/hoxiai/hoxi/internal/handoff"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/mcpauth"
	"github.com/hoxiai/hoxi/internal/opencode/ocapi"
	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/pairing"
	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/recall"
	"github.com/hoxiai/hoxi/internal/reclaim"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/scheduler"
	"github.com/hoxiai/hoxi/internal/skills"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/tunnel"
	"github.com/hoxiai/hoxi/internal/updater"
	"github.com/hoxiai/hoxi/internal/workspace"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type Gateway struct {
	openCodePort  int
	openCode      *ocapi.Client
	rootDir       string
	wsBaseURL     string
	distFS        fs.FS
	proxy         *httputil.ReverseProxy
	mux           *http.ServeMux
	status        *statusbar.Tracker
	worktrees     *worktree.Manager
	workspaces    *workspace.Store
	providers     *provider.Service
	appBridge     *appbridge.Service
	handoff       *handoff.Service
	runner        *runner.Service
	skills        *skills.Service
	browser       *browser.Service
	computer      *computer.Service
	auth          *auth.Service
	extensions    []Extension
	accountRoutes *http.ServeMux
	cloudTools    bool
	updater       *updater.Checker
	sandbox       *sandbox.Manager
	codeIndex     *codeindex.Service
	recallSvc     *recall.Service
	orchestration *orchestration.Service
	scheduler     *scheduler.Service
	forge         *forge.Service
	tunnel        *tunnel.Manager
	pairing       *pairing.Service
	cloudflared   *cloudflared.Manager
	mcpAuth       *mcpauth.Service
	ledger        *reclaim.Ledger

	desktopBridgeState
	securityGateState
	updateGateState
	engineGateState
	nativeHostState
	audioGenerator llm.AudioGenerator
	audioWrites    sync.Map // real path -> in-flight output reservation, removed on every exit
	devPulse       *devpulse.Service
	devPulseOnce   sync.Once
	requestLog     requestLogCache
	storageCleanMu sync.Mutex
	autoArchive    sessionArchiveState
	launchState    launchProfileState
}

func New(openCodePort int, password, rootDir string, distFS fs.FS, status *statusbar.Tracker) *Gateway {
	var runnerSvc *runner.Service
	openCode := ocapi.NewForPort(openCodePort, password)
	targetURL, _ := url.Parse("http://127.0.0.1:" + strconv.Itoa(openCodePort))
	proxy := httputil.NewSingleHostReverseProxy(targetURL)

	// Share the engine client's loopback transport: it bypasses system
	// HTTP_PROXY / HTTPS_PROXY (e.g. Clash/Surge) so 127.0.0.1 never returns 502.
	proxy.Transport = ocapi.Transport()
	// Instant flush for /event SSE streaming
	proxy.FlushInterval = -1
	proxy.ErrorLog = diagnostics.NewQuietHTTPServerLogger()

	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.Host = targetURL.Host
		// OpenCode rejects WebSocket upgrades whose Origin is not a loopback
		// HTTP origin. Present the upstream's own origin so native clients
		// (wails://wails) can attach to PTYs; the gateway already validated
		// the caller's Origin above.
		if req.Header.Get("Origin") != "" {
			req.Header.Set("Origin", targetURL.Scheme+"://"+targetURL.Host)
		}
		// OpenCode serve uses HTTP Basic Auth with username "opencode"
		openCode.Authorize(req)
	}

	proxy.ModifyResponse = func(resp *http.Response) error {
		if runnerSvc != nil {
			if err := filterRunnerResponse(resp, runnerSvc); err != nil {
				return err
			}
		}
		if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
			resp.Body = newSSETapReadCloser(resp.Body, func(line string) {
				if status != nil {
					status.InspectSSELine(line)
				}
				inspectOpenCodeError(line)
			})
		}
		return nil
	}

	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		writeJSONError(w, http.StatusBadGateway, "opencode service unavailable: "+err.Error())
	}

	workspaces := workspace.NewStore(rootDir)
	rootDir = workspaces.PrimaryRootDir(rootDir)

	wtMgr := worktree.NewManager(rootDir)
	providers := provider.NewService(openCodePort, password, rootDir, proxy)
	if status != nil {
		providers.SetOnProviderDegraded(status.SetProviderDegraded)
	}
	wireAssistRoutes(providers, wtMgr)
	handoffSvc := handoff.NewService(openCodePort, password, rootDir, providers)
	providers.SetOnProviderDisconnected(handoffSvc.NotifyProviderDisconnected)
	runnerSvc = runner.NewService(rootDir, wtMgr, status, "")
	wireHandoffNativeMaterializer(handoffSvc, runnerSvc)
	runnerSvc.SetProjectResolver(workspaces)
	runnerSvc.ConfigureOpenCode(openCode.BaseURL(), password)
	runnerSvc.SetPermissionRulesSource(providers.PermissionRules)
	runnerSvc.SetApprovalPolicyHook(providers.EnforceAskPermissions)
	if status != nil {
		status.SetSessionResolver(runnerSvc.ResolveSessionTarget)
	}
	updaterSvc := updater.NewChecker(buildinfo.Version, nil)
	forgeSvc := forge.NewService()

	g := &Gateway{
		openCodePort: openCodePort,
		openCode:     openCode,
		rootDir:      rootDir,
		distFS:       distFS,
		proxy:        proxy,
		mux:          http.NewServeMux(),
		status:       status,
		worktrees:    wtMgr,
		workspaces:   workspaces,
		providers:    providers,
		appBridge:    appbridge.NewService(),
		handoff:      handoffSvc,
		runner:       runnerSvc,
		browser:      browser.New(),
		computer:     computer.New(),
		updater:      updaterSvc,
		sandbox:      sandbox.NewManager(""),
		codeIndex:    codeindex.NewService(""),
		forge:        forgeSvc,
	}
	g.browser.SetSessionResolver(runnerSvc.ResolveBrowserSession)
	g.browser.SetSessionBusyChecker(runnerSvc.IsSessionBusy)
	g.initComputerHUD()
	// A deleted conversation's own Chrome profile (often 100-200 MB), computer grant, and sandbox state go too.
	runnerSvc.SetSessionDeletedHook(func(sessionID string) {
		g.browser.ForgetSession(sessionID)
		g.forgetExtensionSession(sessionID)
		if g.computer != nil {
			g.computer.ForgetSession(sessionID)
		}
		if g.sandbox != nil {
			_ = g.sandbox.Remove(sessionID)
		}
		if g.scheduler != nil {
			g.scheduler.ForgetSession(sessionID)
		}
		if g.orchestration != nil {
			g.orchestration.ForgetParentSession(sessionID)
		}
		if mgr := g.getLSPManager(); mgr != nil {
			mgr.ForgetSessionWorktree(sessionID)
		}
		if g.dataProfileMgr != nil {
			g.dataProfileMgr.StopForwardsBySession(sessionID)
		}
	})
	if g.codeIndex != nil {
		g.codeIndex.SetEmbedder(providers)
		runnerSvc.SetDirectoryWarmerContext(func(ctx context.Context, dir string) {
			// Warm the local lexical/AST index at startup; only pre-warm semantic
			// vectors automatically when the embedding model runs on local loopback
			// (avoiding unsolicited cloud uploads or API spend).
			_, _ = g.codeIndex.StatusContext(ctx, dir)
			if providers.HasLocalLoopbackEmbeddingModel() {
				_, _ = g.codeIndex.WarmVectorsContext(ctx, dir, 96)
			}
		})
	}
	g.initExtensions()
	g.initNativeHost()
	g.loadBrowserSettings()
	g.loadSessionArchiveSettings()
	if profileDir := hoxipaths.BrowserProfileDir(); profileDir != "" {
		g.browser.SetProfileRoot(profileDir)
		g.browser.SetDefaultWindowMode(true)
	}
	g.recallSvc = recall.NewService(&gatewayRecallSource{g: g})
	if g.runner != nil {
		options := []orchestration.Option{orchestration.WithLLM(providers)}
		if dir := hoxipaths.Join("orchestration"); dir != "" {
			options = append(options, orchestration.WithStore(orchestration.NewStore(dir)))
		}
		g.orchestration = orchestration.NewService(convoySessions{runner: g.runner, providers: g.providers, workspaces: g.workspaces}, options...)
	}
	g.skills = skills.NewService(openCode.BaseURL(), password, g.resolveSkillContext)
	g.skills.SetMarketplace(skills.NewMarketplaceService("", nil))
	runnerSvc.SetImageClient(providers)
	runnerSvc.SetVideoClient(providers)
	runnerSvc.SetAudioClient(providers)
	runnerSvc.SetStreamClient(providers)
	runnerSvc.SetLLM(providers)
	searchHook, inspectHook, impactHook := buildNativeCodeIndexHooks(g.codeIndex)
	nativeEngine := newGatewayNativeAgent(providers, searchHook, inspectHook, impactHook, providers.LoadHoxiConfigDoc, g.invokeNativeHostTool, g.buildNativeSkillCatalogPrompt)
	nativeEngine.cloudTools = g.cloudToolsAvailable
	nativeEngine.generatedAudio = func() bool { return g.audioGenerator != nil }
	nativeEngine.repoMap = buildNativeRepoMapHook(g.codeIndex)
	nativeEngine.codeIndexDirty = g.codeIndex.MarkDirty
	nativeEngine.onFilesEdited = g.notifyNativeLSPFilesEdited
	nativeEngine.onMCPToolsListed = g.observeNativeMCPTools
	nativeEngine.lspEnabled = func() bool { return g.getLSPManager() != nil }
	nativeEngine.directoryConfig = providers.LoadNativeConfigDoc
	nativeEngine.sessionMCP = g.extensionSessionMCPServers
	runnerSvc.SetNativeEngine(nativeEngine)
	runnerSvc.SetSessionMCPResolver(g.extensionSessionMCPServers)
	runnerSvc.SetSkillResolver(func(ctx context.Context, directory, sessionID string, sel runner.SkillSelection) (runner.ResolvedSkill, error) {
		detail, err := g.skills.ResolveSelection(ctx, directory, sessionID, skills.SkillSelection{
			Key:     sel.Key,
			Name:    sel.Name,
			Runtime: sel.Runtime,
		})
		if err != nil {
			return runner.ResolvedSkill{}, err
		}
		return runner.ResolvedSkill{Name: detail.Name, Content: detail.Content}, nil
	})
	providers.SetBusyCheck(g.isAnySessionBusy)
	g.tunnel = tunnel.NewManager(tunnel.Options{Handler: http.HandlerFunc(g.serveTunnelRequest), Version: buildinfo.Version})
	g.pairing = pairing.NewService(hoxipaths.PairingTokenPath(), hoxipaths.DefaultLANPairingPort)
	g.cloudflared = cloudflared.NewManager(cloudflared.Options{IngressURL: "http://" + hoxipaths.DefaultRemoteIngressAddr})
	g.pairing.SetRelayURL(func() string {
		if extBase := g.extensionRemoteRelayBaseURL(); extBase != "" {
			return extBase
		}
		cloudflareStatus := g.cloudflared.Status()
		host := ""
		if cloudflareStatus.Enabled && cloudflareStatus.State == cloudflared.StateOnline {
			host = strings.TrimSpace(cloudflareStatus.Hostname)
		}
		lower := strings.ToLower(host)
		switch {
		case strings.HasPrefix(lower, "https://"):
			host = host[len("https://"):]
		case strings.HasPrefix(lower, "http://"):
			host = host[len("http://"):]
		}
		if i := strings.IndexByte(host, '/'); i >= 0 {
			host = host[:i]
		}
		host = strings.TrimSpace(strings.TrimRight(host, "/"))
		if host != "" {
			return "https://" + host
		}
		if g.tunnel != nil {
			return g.tunnel.RelayProxyURL()
		}
		return ""
	})
	g.pairing.SetRelayDeviceID(func() string {
		if g.extensionRemoteRelayBaseURL() == "" {
			return ""
		}
		return g.extensionRemoteRelayDeviceID()
	})
	g.pairing.SetDefaultShortCodeRelayURL(g.extensionDefaultShortCodeRelayURL)
	g.scheduler = newGatewaySchedulerService(g)
	workspaces.SetFolderRelinkHandler(func(projectID, oldPath, newPath string) error {
		err := runnerSvc.RelinkProject(projectID, oldPath, newPath)
		if err == nil && g.scheduler != nil {
			g.scheduler.RelinkProject(projectID, oldPath, newPath)
		}
		return err
	})

	g.registerRoutes(distFS)
	if g.auth != nil {
		g.auth.VerifyStoredAccount()
	}
	return g
}

func (g *Gateway) SetBrowserAgentToken(token string) {
	g.originMu.Lock()
	g.browserAgentToken = token
	g.originMu.Unlock()
	g.browser.SetAgentToken(token)
}

// SetBrowserLedger records headless Chrome processes and profiles so the next
// Hoxi start can reclaim them after this process dies without CloseBrowser.
func (g *Gateway) SetBrowserLedger(ledger *reclaim.Ledger) {
	g.originMu.Lock()
	g.ledger = ledger
	g.originMu.Unlock()
	g.browser.SetLedger(ledger)
}

func (g *Gateway) SetBrowserFileUI(save func(name, title string) (string, error), open func(path string, reveal bool) error) {
	g.browser.SetFileUI(save, open)
}

// SetEngineInstaller lets the desktop host resolve, verify and restart the
// supervised OpenCode daemon when the user asks to install or retry. The
// installer reports the binary path it actually resolved; restart forces a
// fresh process even when the current one is healthy.
func (g *Gateway) SetEngineInstaller(fn func(context.Context, bool) (string, error)) {
	g.engineMu.Lock()
	g.engineInstaller = fn
	g.engineMu.Unlock()
}

func (g *Gateway) HandleAuthCallback(ctx context.Context, rawURL string) error {
	if g.auth == nil {
		return errors.New("desktop account extension is unavailable")
	}
	return g.auth.HandleCallback(ctx, rawURL)
}

func (g *Gateway) CloseBrowser() {
	if g.scheduler != nil {
		g.scheduler.Stop()
	}
	g.closeExtensions()
	g.browser.Close()
	g.closeMCPAuth()
	g.closeNativeHost()
	if g.computer != nil {
		g.computer.Stop()
	}
	g.closeComputerHUD()
	agent.CloseStdioMCPPool()
	if g.runner != nil {
		g.runner.CloseAll()
	}
	g.orchestration.Close(3 * time.Second)
	if g.runner != nil && g.runner.Store() != nil {
		g.runner.Store().ClosePersistence()
	}
	if g.handoff != nil {
		g.handoff.StopCredentialSync()
	}
}

func (g *Gateway) SetWSBaseURL(wsURL string) {
	g.wsBaseURL = wsURL
	if g.browser != nil {
		g.browser.SetBridgeURL(wsURL)
	}
	if g.providers != nil {
		httpBase := strings.Replace(strings.Replace(wsURL, "wss://", "https://", 1), "ws://", "http://", 1)
		g.providers.SetRelayBaseURL(httpBase)
	}
	if g.handoff != nil {
		g.handoff.SetWSBaseURL(wsURL)
	}
	if g.runner != nil {
		// Runner approval hooks (agy, Claude Code) call back over the same loopback listener.
		httpBase := strings.Replace(strings.Replace(wsURL, "wss://", "https://", 1), "ws://", "http://", 1)
		g.runner.SetHookBaseURL(httpBase)
	}
}

// EnableAgyApprovalHook lets the runner keep Hoxi's PreToolUse hook installed
// in ~/.gemini/config/hooks.json before each Antigravity turn.
func (g *Gateway) EnableAgyApprovalHook() {
	if g.runner != nil {
		g.runner.EnableAgyHookAutoInstall()
	}
}

func (g *Gateway) SetOpenDirectoryDialog(fn func() (string, error)) {
	g.dialogMu.Lock()
	defer g.dialogMu.Unlock()
	if fn == nil {
		g.onOpenDirectoryDialog = nil
		return
	}
	g.onOpenDirectoryDialog = func(OpenDirectoryOptions) (string, error) {
		return fn()
	}
}

func (g *Gateway) SetOpenDirectoryDialogWithOptions(fn func(OpenDirectoryOptions) (string, error)) {
	g.dialogMu.Lock()
	defer g.dialogMu.Unlock()
	g.onOpenDirectoryDialog = fn
}

func (g *Gateway) SetDesktopFocusHandler(fn func(directory, sessionID string)) {
	g.dialogMu.Lock()
	defer g.dialogMu.Unlock()
	g.onFocusDesktop = fn
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if source := remoteSource(r); source != "" {
		r.Header.Set(runner.ApprovalSourceHeader, source)
	} else {
		r.Header.Set(runner.ApprovalSourceHeader, "desktop")
	}
	// The local OpenAI-compatible relay authenticates with its own hk-* keys
	// instead of the gateway token, and desktop AI clients (VS Code
	// extensions, Electron apps, curl) send Origins and Sec-Fetch-Site values
	// the browser guard rejects. The Host check still applies, so a
	// DNS-rebinding page cannot reach it.
	if provider.IsRelayPath(r.URL.Path) {
		// Defense in depth: even if a future edit added /v1/* to the tunnel
		// allow-list, a remote caller still cannot spend the user's provider
		// credits with a relay key.
		if isRemoteRequest(r) {
			writeJSONError(w, http.StatusForbidden, "the local model relay is not available to remote controllers")
			return
		}
		if !trustedHost(r.Host) {
			http.Error(w, "untrusted Host", http.StatusForbidden)
			return
		}
		if g.providers == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "provider service is not available")
			return
		}
		g.providers.ServeRelay(w, r)
		return
	}
	if isAppProtocolPath(r.URL.Path) {
		g.serveAppProtocol(w, r)
		return
	}
	if isAppGrantPath(r.URL.Path) {
		if !g.allowAppGrantAdmin(w, r) || !g.admitAppUpdateRequest(w, r) {
			return
		}
		if updateMutation(r) {
			defer g.finishUpdateRequest()
		}
		g.mux.ServeHTTP(w, r)
		return
	}
	// This dedicated route authenticates one-use scope-bound extension handshakes.
	if r.URL.Path == "/api/hoxi/browser/extension" && !isRemoteRequest(r) {
		g.browser.ServeExtension(w, r)
		return
	}
	// Encoded separators can make ServeMux see a different set of path
	// segments than the decoded URL. Never proxy a QA token on such a path.
	if r.URL.RawPath != "" && (r.URL.Path == "/api/hoxi/intake" || strings.HasPrefix(r.URL.Path, "/api/hoxi/intake/") || strings.HasPrefix(r.URL.Path, "/qa/")) {
		http.NotFound(w, r)
		return
	}
	if !isRemoteRequest(r) && g.isExtensionPublicPortalAPIPath(r.URL.Path) {
		if !trustedHost(r.Host) {
			http.Error(w, "untrusted Host", http.StatusForbidden)
			return
		}
		g.serveExtensionPublicPortal(w, r)
		return
	}
	if !g.allowRequest(w, r) {
		return
	}
	if !g.routeConversation(w, r) {
		return
	}
	if !g.admitUpdateRequest(w, r) {
		return
	}
	if updateMutation(r) {
		defer g.finishUpdateRequest()
	}
	if !g.guardSessionScope(w, r) {
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Range, X-Hoxi-Browser, X-Hoxi-Computer, X-Hoxi-Directory, X-Hoxi-Token, X-Hoxi-Account-Revision, X-Hoxi-Work-UI, X-Hoxi-Work-App, X-Hoxi-Store-Id, MCP-Protocol-Version")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges, X-Preview-Path, X-Preview-Title, X-Preview-Width, X-Preview-Height, X-Preview-Blocked-Nav")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if rawOpenCodePermissionReply(r) {
		writeJSONError(w, http.StatusForbidden, "answer permissions through /api/hoxi/permission/{id}/reply")
		return
	}
	var ok bool
	if r, ok = g.guardUpstreamPassthrough(w, r); !ok {
		return
	}
	g.observeUpdateDirectory(r)
	g.mux.ServeHTTP(w, r)
}

func (g *Gateway) registerRoutes(distFS fs.FS) {
	g.mux.HandleFunc(workAppRegistryPath, g.handleRemoteApps)
	g.mux.HandleFunc(workAppOverviewPath, g.handleRemoteApps)
	g.mux.HandleFunc(workPackageSessionsPrefix, g.handleRemoteApps)
	diagnosticHandler := diagnostics.Handler()
	g.mux.Handle("/api/hoxi/diagnostics", diagnosticHandler)
	g.mux.Handle("/api/hoxi/diagnostics/", diagnosticHandler)
	g.mux.HandleFunc("/api/hoxi/telemetry", g.handleTelemetry)
	loadGitAttribution()
	g.mux.HandleFunc("/api/hoxi/git/attribution", g.handleGitAttribution)
	g.mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	g.mux.HandleFunc("/api/hoxi/bootstrap", func(w http.ResponseWriter, r *http.Request) {
		var st statusbar.Summary
		if g.status != nil {
			st = g.status.Snapshot()
		}
		// The loopback gateway token never leaves the machine to a remote caller.
		tok := g.GatewayToken()
		if isRemoteRequest(r) {
			tok = ""
		}
		if tok != "" {
			http.SetCookie(w, &http.Cookie{
				Name:     gatewayTokenCookieName,
				Value:    tok,
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			})
		}
		resp := map[string]any{
			"appVersion":          buildinfo.Version,
			"rootDir":             g.rootDir,
			"defaultWorkspaceDir": hoxipaths.EnsureDefaultWorkspaceDir(),
			"wsBaseURL":           g.wsBaseURL,
			"browserIdleMinutes":  g.browserIdleMinutes(),
			"autoArchiveDays":     g.autoArchiveDays(),
			"status":              st,
		}
		if tok != "" {
			resp["gatewayToken"] = tok
		}
		if !isRemoteRequest(r) {
			if lp := g.resolveDesktopLaunchProfile(); lp != nil {
				resp["launchProfile"] = lp
			}
		}
		if g.tunnel != nil {
			if ts := g.tunnel.Status(); ts.Enabled && ts.ControllerURL != "" && ts.NodeID > 0 {
				resp["nodeId"] = ts.NodeID
				resp["controllerUrl"] = ts.ControllerURL
				resp["tunnel"] = map[string]any{
					"nodeId":        ts.NodeID,
					"controllerUrl": ts.ControllerURL,
					"relayUrl":      g.tunnel.RelayProxyURL(),
				}
			}
		}
		writeJSON(w, http.StatusOK, resp)
	})

	g.mux.HandleFunc("/api/hoxi/dialog/open-directory", g.handleOpenDirectoryDialog)
	g.mux.HandleFunc("/api/hoxi/dialog/open-file", g.handleOpenFileDialog)
	g.mux.HandleFunc("/api/hoxi/file/save-images", g.handleSaveImages)
	g.mux.HandleFunc("/api/hoxi/file/save", g.handleSaveFile)

	g.mux.HandleFunc("/api/hoxi/desktop/focus", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		var body struct {
			Directory string `json:"directory"`
			SessionID string `json:"sessionID"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		g.dialogMu.RLock()
		focusFn := g.onFocusDesktop
		g.dialogMu.RUnlock()
		if focusFn == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "desktop window not attached")
			return
		}
		focusFn(strings.TrimSpace(body.Directory), strings.TrimSpace(body.SessionID))
		g.QueueDesktopIntent(DesktopIntent{
			SessionID: body.SessionID,
			Directory: body.Directory,
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	g.mux.HandleFunc("/api/hoxi/desktop/intent", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		intent, ok := g.consumeDesktopIntentForRequest(r)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{"intent": nil})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"intent": intent})
	})
	g.registerDesktopNotifyRoute(g.mux)
	g.registerDesktopCompanionRoutes(g.mux)
	g.registerDesktopOverlayRoutes(g.mux)
	g.registerDesktopWindowRoutes(g.mux)

	g.mux.HandleFunc("/api/hoxi/system-info", g.handleSystemRuntimeInfo)
	g.mux.HandleFunc("/api/hoxi/system/cli-link", g.handleSystemCLILink)
	g.mux.HandleFunc("/api/hoxi/system/storage", g.handleSystemStorage)
	g.mux.HandleFunc("/api/hoxi/system/storage/clean", g.handleSystemStorageClean)
	g.mux.HandleFunc("/api/hoxi/system/storage/old-sessions", g.handleOldSessionsPreview)
	g.mux.HandleFunc("/api/hoxi/system/storage/old-sessions/delete", g.handleOldSessionsDelete)
	g.mux.HandleFunc("/api/hoxi/system/session-archive", g.handleSessionArchiveSettings)
	g.mux.HandleFunc("/api/hoxi/engine/install", g.handleEngineInstall)
	g.mux.HandleFunc("/api/hoxi/keep-awake", g.handleKeepAwake)
	g.mux.HandleFunc("/api/hoxi/browser/settings", g.handleBrowserSettings)
	g.mux.HandleFunc("/api/hoxi/runner/agy-channel", g.handleAgyChannel)
	g.mux.HandleFunc("/api/hoxi/sandbox/session", g.handleSandboxSession)
	g.mux.HandleFunc("/api/hoxi/clipboard/images", g.handleClipboardImages)
	g.mux.HandleFunc("/api/hoxi/clipboard/image", g.handleClipboardImageWrite)
	g.mux.HandleFunc("/api/hoxi/dev-pulse", g.handleDevPulse)
	g.mux.HandleFunc("/api/hoxi/dev-pulse/history", g.handleDevPulseHistory)
	g.mux.HandleFunc("/api/hoxi/memory", g.handleMemory)
	g.mux.HandleFunc("/api/hoxi/memory/promote", g.handleMemoryPromote)
	g.mux.HandleFunc("/api/hoxi/request-log", g.handleRequestLog)
	g.mux.HandleFunc("/api/hoxi/request-log/content", g.handleRequestLogContent)

	g.providers.RegisterRoutes(g.mux)
	g.registerMediaRoutes()
	g.registerAppGrantAdminRoutes()
	g.handoff.RegisterRoutes(g.mux)
	g.worktrees.RegisterRoutes(g.mux)
	g.tunnel.RegisterRoutes(g.mux)
	g.pairing.RegisterRoutes(g.mux)
	g.cloudflared.RegisterRoutes(g.mux)
	g.workspaces.RegisterRoutes(g.mux)
	g.browser.RegisterRoutes(g.mux)
	for _, route := range []string{"permissions", "apps", "active", "state", "grant", "revoke", "pause", "stop", "action"} {
		g.mux.HandleFunc("/api/hoxi/computer/"+route, g.handleComputer)
	}
	if g.runner != nil {
		g.runner.RegisterRoutes(g.mux)
	}
	if g.skills != nil {
		g.skills.RegisterRoutes(g.mux)
	}
	if g.codeIndex != nil {
		g.codeIndex.RegisterRoutes(g.mux)
	}
	if g.recallSvc != nil {
		g.recallSvc.RegisterRoutes(g.mux)
	}
	if g.orchestration != nil {
		g.orchestration.RegisterRoutes(g.mux)
	}
	if g.scheduler != nil {
		g.scheduler.RegisterRoutes(g.mux, isRemoteRequest, g.verifyStrictDesktopTokenRequest("Scheduled tasks"))
	}
	if g.forge != nil {
		g.forge.RegisterRoutes(g.mux)
	}

	g.reserveAccountRoutes()
	g.registerExtensionRoutes()
	if g.updater != nil {
		h := updater.NewHTTPHandler(g.updater)
		h.SetDraining(g.UpdateDraining)
		g.mux.Handle("/api/hoxi/updater", h)
		g.mux.Handle("/api/hoxi/updater/", h)
	}
	// Reserve optional model directory namespaces. Without an extension, never
	// forward these requests (or any credentials) to the /api/ CLI proxy.
	g.mux.Handle("/api/hoxi/models/", http.NotFoundHandler())
	g.mux.Handle("/api/hoxi/gateways/", http.NotFoundHandler())
	// A missing portal must never fall through to the desktop SPA or CLI proxy.
	for _, p := range []string{"/qa", "/qa/", "/api/hoxi/intake", "/api/hoxi/intake/"} {
		g.mux.Handle(p, DesktopOnlyHandler("route is not available", http.NotFoundHandler()))
	}

	g.registerNativeHostRoutes()

	// OpenCode API prefixes (remaining fallback routes)
	for _, prefix := range openCodeProxyPrefixes {
		if prefix == "/pty" || prefix == "/agent" || prefix == "/command" || prefix == "/lsp" || prefix == "/project" || prefix == "/skill" || prefix == "/path" {
			continue
		}
		g.mux.Handle(prefix, g.proxy)
		g.mux.Handle(prefix+"/", g.proxy)
	}
	g.mux.HandleFunc("/file/content", g.handleFileContent)
	g.mux.HandleFunc("/api/file/content", g.handleFileContent)
	g.mux.HandleFunc("/api/hoxi/file/content", g.handleFileContent)
	g.mux.HandleFunc("/api/hoxi/file/validate", g.handleFileValidate)
	g.mux.HandleFunc("/api/hoxi/file/list", g.handleFileList)
	g.mux.HandleFunc("/api/hoxi/file/search", g.handleFileSearch)
	g.mux.HandleFunc("/api/hoxi/file/open", g.handleFileOpen)
	g.mux.HandleFunc("/api/hoxi/file/stage", g.handleFileStage)
	g.mux.HandleFunc("/api/hoxi/file/inspect-dropped", g.handleFileInspectDropped)
	g.mux.HandleFunc("/api/hoxi/file/assets", g.handleFileAssets)
	g.mux.HandleFunc("/api/hoxi/file/spreadsheet-edit", g.handleFileSpreadsheetEdit)
	g.mux.Handle("/api/", http.StripPrefix("/api", g.proxy))

	if distFS != nil {
		g.mux.Handle("/", spaStaticHandler(distFS))
	}
}

func spaStaticHandler(distFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(distFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleanPath == "" || cleanPath == "." {
			cleanPath = "index.html"
		}
		if f, err := distFS.Open(cleanPath); err != nil {
			r.URL.Path = "/"
			cleanPath = "index.html"
		} else {
			_ = f.Close()
		}
		if cleanPath == "index.html" {
			if data, err := distFS.Open("index.html"); err == nil {
				defer data.Close()
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-cache")
				_, _ = io.Copy(w, data)
				return
			}
		}
		if strings.HasPrefix(cleanPath, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		fileServer.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
