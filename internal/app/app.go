package app

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hoxiai/hoxi/internal/agyhook"
	"github.com/hoxiai/hoxi/internal/appbridge"
	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/cli"
	"github.com/hoxiai/hoxi/internal/diagnostics"
	"github.com/hoxiai/hoxi/internal/gateway"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/notify"
	"github.com/hoxiai/hoxi/internal/opencode"
	"github.com/hoxiai/hoxi/internal/osopen"
	"github.com/hoxiai/hoxi/internal/overlay"
	"github.com/hoxiai/hoxi/internal/reclaim"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/telemetry"
	"github.com/hoxiai/hoxi/internal/updater"
	"github.com/hoxiai/hoxi/internal/workspace"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

var (
	// BuildVariant defaults to "dev" so `wails dev` and `go run` automatically run as Hoxi Dev
	// without colliding with an installed production `/Applications/Hoxi.app`.
	// Production builds override this via -ldflags "-X github.com/hoxiai/hoxi/internal/app.BuildVariant=release".
	BuildVariant = "dev"
	appIconBytes []byte

	memoryLimitOnce sync.Once
)

// defaultGoMemoryLimit is a soft ceiling, not a target: the collector only
// works harder as the heap approaches it. GOMEMLIMIT overrides it.
const defaultGoMemoryLimit = 768 << 20

func applyDefaultMemoryLimit() {
	memoryLimitOnce.Do(func() {
		if strings.TrimSpace(os.Getenv("GOMEMLIMIT")) == "" {
			debug.SetMemoryLimit(defaultGoMemoryLimit)
		}
	})
}

func SetAppIcon(icon []byte) {
	appIconBytes = icon
}

type Config struct {
	Address   string
	OpenCode  string
	RootDir   string
	AppID     string
	AppTab    string
	NoDesktop bool
}

type DesktopApp struct {
	contextMu       sync.RWMutex
	context         context.Context
	revealOnStartup bool
	cfg             Config
	logger          *slog.Logger
	childMu         sync.Mutex
	child           *opencode.Daemon
	childDone       chan struct{}
	childGen        uint64
	childStopped    bool
	engineMu        sync.Mutex
	runCtx          context.Context
	daemonCancel    context.CancelFunc
	sigCtx          context.Context
	openCodePort    int
	openCodePass    string
	identity        AppIdentity
	respawn         *respawner
	respawns        []time.Time
	gateway         *gateway.Gateway
	status          *statusbar.Tracker
	notifier        *notify.Service
	wsServer        *http.Server
	lanServer       *http.Server
	ingressServer   *http.Server
	browserEnv      []string
	ledger          *reclaim.Ledger
	windowTracker   *windowGeometryTracker
	overlayMgr      *overlay.Manager
}

func Run(distFS fs.FS) {
	if isWailsBindingsBuild {
		// Wails builds and executes the binary with `-tags bindings` to inspect
		// options.App.Bind. Exit immediately without starting daemons, binding
		// ports, or clobbering a running instance's runtime-endpoint file.
		if err := wails.Run(&options.App{}); err != nil {
			fmt.Fprintf(os.Stderr, "hoxi: wails bindings generation failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	// agy runs `hoxi agy-hook` as a short-lived PreToolUse hook; never start the app for it.
	if len(os.Args) > 1 && os.Args[1] == agyhook.Subcommand {
		os.Exit(agyhook.Run(os.Stdin, os.Stdout, os.Getenv))
	}
	mountOptionalSurface()
	raiseOpenFileLimit()
	opencode.EnrichSystemPath()

	exePath, _ := os.Executable()
	identity := ResolveIdentity(BuildVariant, exePath)
	telemetry.SetDefaultEnabled(identity.Variant == "release")
	if identity.Variant == "dev" && strings.TrimSpace(os.Getenv("HOXI_SERVER_URL")) == "" && strings.TrimSpace(os.Getenv("HOXI_REGION")) == "" {
		if conn, err := net.DialTimeout("tcp", hoxipaths.DefaultDevServerHostPort, 150*time.Millisecond); err == nil {
			_ = conn.Close()
			_ = os.Setenv("HOXI_SERVER_URL", hoxipaths.DefaultDevServerBaseURL)
		}
	}
	if rewritten, ok := cli.IsServeCommand(os.Args); ok {
		os.Args = rewritten
	}
	if cli.ShouldHandle(os.Args, os.Getenv) {
		cli.SetHostDaemonRunner(RunHostDaemon)
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		os.Exit(cli.Run(ctx, os.Args, os.Stdin, os.Stdout, os.Stderr, envOr("HOXI_BRIDGE_ADDR", identity.DefaultBridgeAddr), StartEphemeralHeadless))
	}

	var cfg Config
	var showVersion bool
	flag.StringVar(&cfg.Address, "address", envOr("HOXI_BRIDGE_ADDR", identity.DefaultBridgeAddr), "address for the hoxi loopback bridge / headless server")
	flag.StringVar(&cfg.OpenCode, "opencode", envOr("HOXI_OPENCODE", "opencode"), "path to the opencode executable")
	flag.StringVar(&cfg.RootDir, "dir", envOr("HOXI_ROOT_DIR", ""), "workspace root directory")
	flag.BoolVar(&cfg.NoDesktop, "no-desktop", os.Getenv("HOXI_NO_DESKTOP") == "1", "run in headless HTTP mode without Wails desktop window")
	flag.BoolVar(&showVersion, "version", false, "print the embedded Hoxi version and exit")
	registerLaunchAppFlags(&cfg)
	flag.Parse()
	if showVersion {
		fmt.Println(buildinfo.Version)
		return
	}
	// Before any daemon, port or log file: a repeat launch goes to the running window.
	if !cfg.NoDesktop && handOffToRunningInstance(identity.BundleID) {
		return
	}
	if !cfg.NoDesktop && identity.Variant == "release" && exePath != "" {
		go hoxipaths.RefreshOutdatedCLILink(exePath, os.Getenv("PATH"))
	}

	cfg.RootDir = workspace.ResolveInitialRootDir(cfg.RootDir)

	logErr := diagnostics.Initialize()
	logger := slog.New(diagnostics.NewHandler(os.Stderr))
	slog.SetDefault(logger)
	if logErr != nil {
		logger.Warn("diagnostics storage unavailable")
	}
	diagnostics.Record(diagnostics.Entry{Kind: "system", Level: "INFO", Source: "app", Message: "application starting"})
	defer diagnostics.Record(diagnostics.Entry{Kind: "system", Level: "INFO", Source: "app", Message: "application stopped"})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	port := 0
	password, err := generateRandomHex(16)
	if err != nil {
		logger.Error("failed to generate gateway secret", "error", err)
		os.Exit(1)
	}

	applyDefaultMemoryLimit()
	statusTracker := statusbar.NewTracker()
	statusTracker.SetAvailable(true)
	gw := gateway.New(port, password, cfg.RootDir, distFS, statusTracker)
	gw.SetLaunchApp(cfg.AppID, cfg.AppTab)
	gw.EnableAgyApprovalHook()
	gw.StartEnginePrewarm(ctx)
	gw.StartStorageMaintenance(ctx)
	gw.StartLegacySessionImport()
	gw.StartIdleMemoryRelease(ctx)
	gw.StartScheduler(ctx)
	gw.StartAccountVerification(ctx)
	defer gw.CloseBrowser()
	ledger := openReclaimLedger(logger)
	gw.SetBrowserLedger(ledger)
	go sweepReclaimLedger(ledger, logger)

	daemonCtx, cancelDaemon := context.WithCancel(context.Background())
	defer cancelDaemon()
	app := &DesktopApp{
		cfg:          cfg,
		identity:     identity,
		logger:       logger,
		gateway:      gw,
		status:       statusTracker,
		notifier:     notify.NewService(),
		runCtx:       daemonCtx,
		daemonCancel: cancelDaemon,
		sigCtx:       ctx,
		openCodePort: port,
		openCodePass: password,
		ledger:       ledger,
	}
	defer app.killChild()
	gw.SetEngineInstaller(func(ctx context.Context, restart bool) (string, error) {
		if restart {
			return app.RestartEngine(ctx)
		}
		return app.EnsureEngine(ctx)
	})

	// The plugin must know the actual fallback port before OpenCode starts.
	host, _, addrErr := net.SplitHostPort(cfg.Address)
	if addrErr != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		logger.Error("bridge address must use a loopback IP", "address", cfg.Address)
		return
	}
	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		logger.Warn("failed to bind preferred loopback address, falling back to random port", "addr", cfg.Address, "error", err)
		listener, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			logger.Error("failed to bind loopback listener", "error", err)
			return
		}
	}
	defer listener.Close()
	loopbackAddr := listener.Addr().String()
	gw.SetWSBaseURL("ws://" + loopbackAddr)
	uiOrigins := loopbackUIOrigins(listener.Addr().(*net.TCPAddr))
	if !cfg.NoDesktop {
		// Wails on Windows uses HTTP(S) loopback-like origins rather than wails://.
		uiOrigins = append(uiOrigins, "http://wails.localhost", "https://wails.localhost", "http://app.wails.localhost")
	}
	if identity.Variant == "dev" {
		uiOrigins = append(uiOrigins, "http://localhost:5421", "http://127.0.0.1:5421", "http://localhost:5411", "http://127.0.0.1:5411", "http://localhost:34115", "http://127.0.0.1:34115", "wails://wails.localhost:34115", "http://wails.localhost:34115")
		// Wails exports its actual development listener (including custom ports).
		if devServer := os.Getenv("devserver"); devServer != "" {
			uiOrigins = append(uiOrigins, "http://"+devServer)
			if _, port, err := net.SplitHostPort(devServer); err == nil {
				uiOrigins = append(uiOrigins, "wails://wails.localhost:"+port, "http://wails.localhost:"+port)
			}
		}
	} else {
		uiOrigins = append(uiOrigins, "http://localhost:5411", "http://127.0.0.1:5411")
	}
	if origin := os.Getenv("HOXI_BROWSER_UI_ORIGIN"); origin != "" {
		uiOrigins = append(uiOrigins, origin)
	}
	gw.SetBrowserUIOrigins(uiOrigins...)
	gatewayToken, err := generateRandomHex(32)
	if err != nil {
		logger.Error("failed to generate gateway token", "error", err)
		return
	}
	gw.SetGatewayToken(gatewayToken)
	gw.StartRemoteTunnel(hoxipaths.TunnelConfigPath(identity.Variant), listener.Addr().(*net.TCPAddr).Port)
	gw.SetSummaryNotifier(func(sessionID, body string) {
		_ = app.notifier.Show(notify.Request{Title: "Hoxi", Body: body, SessionID: sessionID})
	})
	defer gw.StopRemoteTunnel()
	gw.StartCloudflared(hoxipaths.CloudflaredConfigPath(), logger)
	defer gw.StopCloudflared()
	gw.StartExtensionRelays(identity.Variant)
	defer gw.StopExtensionRelays()
	browserToken, err := generateRandomHex(32)
	if err != nil {
		logger.Error("failed to generate browser credential", "error", err)
		return
	}
	gw.SetBrowserAgentToken(browserToken)
	gw.SetComputerAgentToken(browserToken)
	defer app.killChild()
	wsServer := &http.Server{Handler: gw, ErrorLog: diagnostics.NewQuietHTTPServerLogger(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	app.wsServer = wsServer
	defer wsServer.Close()
	go func() {
		if err := wsServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			logger.Error("loopback server stopped unexpectedly", "error", err)
		}
	}()

	// Publish the actual bound port, including fallback-port startups.
	if !cfg.NoDesktop {
		if err := appbridge.WriteRuntimeEndpoint(appbridge.RuntimeEndpoint{BaseURL: "http://" + loopbackAddr, PID: os.Getpid()}); err != nil {
			logger.Warn("local application discovery file unavailable", "error", err)
		} else {
			defer app.clearAppRuntimeEndpoint()
		}
	}

	// LAN pairing listener: the phone dials this Mac directly on the local
	// network using the QR from Settings → Remote. Token-gated and best effort:
	// if the port is taken, desktop access still works over loopback/GoPanel.
	if lanListener, lanErr := net.Listen("tcp", fmt.Sprintf(":%d", hoxipaths.DefaultLANPairingPort)); lanErr == nil {
		defer lanListener.Close()
		app.lanServer = &http.Server{
			Handler:           http.HandlerFunc(gw.ServeLANRequest),
			ErrorLog:          diagnostics.NewQuietHTTPServerLogger(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       90 * time.Second,
		}
		lanServer := app.lanServer
		defer lanServer.Close()
		go func() {
			if err := lanServer.Serve(lanListener); err != nil && err != http.ErrServerClosed {
				logger.Error("LAN pairing listener stopped unexpectedly", "error", err)
			}
		}()
	} else {
		logger.Warn("LAN pairing port unavailable; mobile LAN pairing is disabled", "port", hoxipaths.DefaultLANPairingPort, "error", lanErr)
	}

	// Reverse-proxy ingress: a local forwarder (for example cloudflared for a
	// Cloudflare Tunnel) proxies public requests to this loopback port. The
	// pairing token and the remote route allow-list still gate every request.
	if ingressListener, ingressErr := net.Listen("tcp", hoxipaths.DefaultRemoteIngressAddr); ingressErr == nil {
		defer ingressListener.Close()
		app.ingressServer = &http.Server{
			Handler:           http.HandlerFunc(gw.ServeIngressRequest),
			ErrorLog:          diagnostics.NewQuietHTTPServerLogger(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       90 * time.Second,
		}
		ingressServer := app.ingressServer
		defer ingressServer.Close()
		go func() {
			if err := ingressServer.Serve(ingressListener); err != nil && err != http.ErrServerClosed {
				logger.Error("remote ingress listener stopped unexpectedly", "error", err)
			}
		}()
	} else {
		logger.Warn("remote ingress port unavailable; relay access is disabled", "addr", hoxipaths.DefaultRemoteIngressAddr, "error", ingressErr)
	}

	// Hoxi runs its in-process Go Native Agent engine by default; OpenCode is
	// invoked on demand as a single-turn CLI runner rather than a boot daemon.
	statusTracker.SetAvailable(true)

	updater.SetBeforeRestart(func() {
		app.persistWindowGeometry()
		prepCtx, cancel := context.WithTimeout(context.Background(), gw.RestartDrainBudget())
		defer cancel()
		gw.PrepareForRestart(prepCtx)
	})
	defer updater.SetBeforeRestart(nil)
	gw.ResumeAfterRestart(ctx)
	if cfg.NoDesktop {
		telemetry.Start(ctx, logger)
		logger.Info("hoxi headless server is ready", "url", "http://"+loopbackAddr, "opencodePort", port)
		<-ctx.Done()
		prepCtx, prepCancel := context.WithTimeout(context.Background(), gw.RestartDrainBudget())
		gw.PrepareForRestart(prepCtx)
		prepCancel()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = wsServer.Shutdown(shutdownCtx)
		if app.lanServer != nil {
			_ = app.lanServer.Shutdown(shutdownCtx)
		}
		if app.ingressServer != nil {
			_ = app.ingressServer.Shutdown(shutdownCtx)
		}
		gw.StopExtensionRelays()
		gw.StopCloudflared()
		gw.StopRemoteTunnel()
		return
	}

	gw.SetDesktopNotifier(func(notification gateway.DesktopNotification) error {
		return app.notifier.Show(notify.Request{
			Title:     notification.Title,
			Body:      notification.Body,
			SessionID: notification.SessionID,
		})
	})
	gw.SetDesktopNotificationPermission(
		func() gateway.DesktopNotificationPermission {
			return desktopNotificationPermission(app.notifier.Status())
		},
		func() gateway.DesktopNotificationPermission {
			return desktopNotificationPermission(app.notifier.RequestPermission())
		},
	)
	app.notifier.SetOnClick(func(sessionID string) {
		app.showWindow()
		if sessionID != "" {
			gw.QueueDesktopIntent(gateway.DesktopIntent{SessionID: sessionID})
		}
	})

	gw.SetOpenDirectoryDialogWithOptions(func(opts gateway.OpenDirectoryOptions) (string, error) {
		ctx := app.desktopContext()
		if ctx == nil {
			return "", fmt.Errorf("desktop window context not ready")
		}
		title := strings.TrimSpace(opts.Title)
		if title == "" {
			title = "Select Workspace Project Folder"
		}
		return wailsruntime.OpenDirectoryDialog(ctx, wailsruntime.OpenDialogOptions{
			Title:            title,
			DefaultDirectory: opts.DefaultDirectory,
		})
	})
	app.configureBrowserFiles(gw)
	app.configureComputer(gw)
	app.configureFileAccess(gw)
	app.configureUnconfinedCommand(gw)
	app.configureDesktopCompanion(gw)
	app.configureDesktopOverlay(gw)
	gw.SetAppConnectRedirect(func(ctx context.Context, target string) error {
		if err := appbridge.ValidateRedirectURI(target); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return osopen.Open(ctx, target, false)
	})
	gw.SetDesktopFocusHandler(func(_, _ string) {
		app.showWindow()
	})
	gw.SetDesktopWindowCloseHandler(app.closeWindow)
	gw.SetDesktopIntentNotifier(func() {
		if ctx := app.desktopContext(); ctx != nil {
			emitDesktopIntent(ctx)
		}
	})

	sanitizeFrontendDevServerEnv(logger, 1500*time.Millisecond)

	windowStore := newWindowStateStore(hoxipaths.WindowStatePath(), logger)
	savedWindow, loadWinErr := windowStore.Load()
	if loadWinErr != nil {
		logger.Warn("failed to load saved window geometry; using adaptive default", "error", loadWinErr)
	}
	launchWindow := resolveWindowLaunchSpec(primaryScreenWorkArea(), savedWindow, runtime.GOOS)
	app.windowTracker = newWindowGeometryTracker(windowStore, launchWindow, logger)

	err = wails.Run(&options.App{
		Title:                    identity.Title,
		Width:                    launchWindow.Width,
		Height:                   launchWindow.Height,
		MinWidth:                 launchWindow.MinWidth,
		MinHeight:                launchWindow.MinHeight,
		WindowStartState:         launchWindow.StartState,
		Frameless:                usesFramelessWindow(runtime.GOOS),
		HideWindowOnClose:        hideWindowOnClose(runtime.GOOS),
		EnableDefaultContextMenu: true,
		DragAndDrop:              buildDragAndDropOptions(),
		BackgroundColour:         options.NewRGBA(244, 247, 251, 255),
		AssetServer: &assetserver.Options{
			Assets:     distFS,
			Handler:    gw,
			Middleware: assetServerMiddleware(gw),
		},
		Windows: buildWindowsAppOptions(),
		Mac: &mac.Options{
			OnUrlOpen:            app.onURLOpen,
			TitleBar:             mac.TitleBarHiddenInset(),
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			About: &mac.AboutInfo{
				Title:   identity.Title,
				Message: "Native command center for parallel AI engineering.\nMany agents. One workspace.\n" + hoxipaths.ServerBaseURL(),
				Icon:    appIconBytes,
			},
		},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               identity.BundleID,
			OnSecondInstanceLaunch: app.onSecondInstance,
		},
		OnStartup:     app.startup,
		OnBeforeClose: app.beforeClose,
		OnShutdown:    app.shutdown,
	})
	if err != nil {
		logger.Error("wails application exited with error", "error", err)
		app.clearAppRuntimeEndpoint()
		os.Exit(1)
	}
}

func (a *DesktopApp) setChild(c *opencode.Daemon) {
	a.childMu.Lock()
	defer a.childMu.Unlock()
	if a.childStopped {
		_ = c.Process.Kill()
		_ = c.Wait()
		return
	}
	// Never orphan a previous daemon: detach it first (its waiter then sees a
	// newer owner and neither clears the status nor respawns), then kill it and
	// let that waiter reap it.
	if prev := a.child; prev != nil && prev != c && prev.Process != nil {
		_ = prev.Process.Kill()
	}
	a.child = c
	if a.status != nil {
		a.status.SetAvailable(true)
	}
	done := make(chan struct{})
	a.childDone = done
	go func() {
		err := c.Wait()
		a.childMu.Lock()
		stopped := a.childStopped
		current := a.child == c
		restart := a.respawn
		if current {
			a.child = nil
			if a.status != nil {
				a.status.SetAvailable(false)
			}
		}
		a.childMu.Unlock()
		if !stopped && a.logger != nil {
			if err != nil {
				exitCode := -1
				if c.ProcessState != nil {
					exitCode = c.ProcessState.ExitCode()
				}
				a.logger.Error("opencode daemon exited unexpectedly", "source", "opencode", "exitCode", exitCode)
			} else {
				a.logger.Warn("opencode daemon exited unexpectedly", "source", "opencode", "exitCode", 0)
			}
		}
		close(done)
		if !stopped && current && restart != nil {
			go a.respawnChild(restart)
		}
	}()
}

func (a *DesktopApp) killChild() {
	if a.daemonCancel != nil {
		a.daemonCancel()
	}
	a.childMu.Lock()
	a.childStopped = true
	a.childGen++
	if a.status != nil {
		a.status.SetAvailable(false)
	}
	done := a.childDone
	if a.child != nil && a.child.Process != nil {
		_ = a.child.Process.Kill()
		a.child = nil
	}
	a.childMu.Unlock()
	if done != nil {
		<-done
	}
}

// BootstrapOpenCodeAsync resolves (downloading when missing) and starts the
// daemon in the background. It shares engineMu with EnsureEngine so a settings
// page retry and the boot-time bootstrap never download or start twice.
func (a *DesktopApp) BootstrapOpenCodeAsync(ctx context.Context, port int, password string) {
	a.engineMu.Lock()
	defer a.engineMu.Unlock()
	a.childMu.Lock()
	running := a.child != nil
	a.childMu.Unlock()
	if running {
		return
	}
	binPath, err := opencode.ResolveOrInstall(ctx, a.cfg.OpenCode, a.logger)
	if err != nil {
		a.logger.Error("background opencode resolution failed", "error", err)
		return
	}
	child, err := a.startResolvedEngine(ctx, binPath, port, password)
	if err != nil {
		a.logger.Error("background opencode daemon start failed", "error", err)
		return
	}
	a.setChild(child)
}

func (a *DesktopApp) startup(ctx context.Context) {
	a.contextMu.Lock()
	a.context = ctx
	reveal := a.revealOnStartup
	a.revealOnStartup = false
	a.contextMu.Unlock()
	if a.sigCtx != nil {
		go func(sigCtx, wailsCtx context.Context) {
			select {
			case <-sigCtx.Done():
				wailsruntime.Quit(wailsCtx)
			case <-wailsCtx.Done():
			}
		}(a.sigCtx, ctx)
	}
	statusbar.SetActionHandler(a.handleStatusBarMenuAction)
	statusbar.Start(ctx)
	statusbar.Update(a.status.Snapshot())
	startPlatformWindowObserver(ctx, a.windowTracker)
	a.startDesktopCompanion()
	if a.notifier != nil {
		a.notifier.Start()
	}
	installNativeAbout(a.identity.Title, buildinfo.Version, hoxipaths.ServerBaseURL())
	installNativeWebViewDownloads()
	markInstanceReady(a.identity.BundleID)
	for _, link := range launchURLs(os.Args[1:]) {
		a.onURLOpen(link) // Windows: Hoxi was started by opening a hoxi:// link
	}
	telemetry.Start(ctx, a.logger)
	if BuildVariant == "release" && !hoxipaths.AuxiliaryNetworkDisabled() {
		// Wails startup can precede the Cocoa run loop; never wait for it here.
		go func() {
			if err := updater.StartNative(func(force bool) bool {
				if force {
					return a.gateway.BeginUpdateForced()
				}
				return a.gateway.BeginUpdate()
			}, a.gateway.ReleaseUpdate); err != nil {
				a.logger.Info("native updates unavailable", "error", err)
			}
		}()
	}
	if reveal {
		a.showWindow()
	}
}

func (a *DesktopApp) beforeClose(ctx context.Context) bool {
	capturePlatformWindowState(ctx, a.windowTracker)
	if a.windowTracker != nil {
		a.windowTracker.Flush()
	}
	return false
}

func (a *DesktopApp) persistWindowGeometry() {
	if a.windowTracker == nil {
		return
	}
	capturePlatformWindowState(a.desktopContext(), a.windowTracker)
	a.windowTracker.Flush()
}

func (a *DesktopApp) clearAppRuntimeEndpoint() {
	if err := appbridge.ClearRuntimeEndpoint(os.Getpid()); err != nil && a.logger != nil {
		a.logger.Warn("could not remove application discovery file", "error", err)
	}
}

func (a *DesktopApp) shutdown(_ context.Context) {
	stopPlatformWindowObserver()
	if a.windowTracker != nil {
		a.windowTracker.Close()
	}
	a.stopDesktopCompanion()
	a.stopDesktopOverlay()
	statusbar.SetActionHandler(nil)
	statusbar.Stop()
	if a.gateway != nil {
		prepCtx, prepCancel := context.WithTimeout(context.Background(), a.gateway.RestartDrainBudget())
		a.gateway.PrepareForRestart(prepCtx)
		prepCancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if a.wsServer != nil {
		_ = a.wsServer.Shutdown(ctx)
	}
	if a.lanServer != nil {
		_ = a.lanServer.Shutdown(ctx)
	}
	if a.ingressServer != nil {
		_ = a.ingressServer.Shutdown(ctx)
	}
	a.killChild()
	if a.gateway != nil {
		a.gateway.StopExtensionRelays()
		a.gateway.StopCloudflared()
		a.gateway.StopRemoteTunnel()
		a.gateway.CloseBrowser()
	}
	updater.StopNative()
}

func (a *DesktopApp) onURLOpen(rawURL string) {
	if in, ok := ParseConnectDeepLink(rawURL); ok {
		if a.gateway != nil {
			if _, err := a.gateway.BeginAppConnect(in); err == nil {
				a.showWindow()
			} else if a.logger != nil {
				a.logger.Warn("application connection request was rejected")
			}
		}
		return
	}
	// Session deep links navigate the existing window; they never touch the auth flow.
	if intent, ok := ParseDeepLink(rawURL); ok {
		a.showWindow()
		if a.gateway != nil {
			a.gateway.QueueDesktopIntent(intent)
		}
		return
	}
	if !isAuthCallbackDeepLink(rawURL) {
		if a.logger != nil {
			a.logger.Warn("ignored unsupported URL scheme callback")
		}
		return
	}
	a.showWindow()
	// URL events can arrive before OnStartup; the gateway already owns the live auth attempt.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := a.gateway.HandleAuthCallback(ctx, rawURL); err != nil {
			// Callback URLs and transport errors can contain credentials. Never log them.
			if a.logger != nil {
				a.logger.Warn("desktop authorization callback was not completed; polling remains available")
			}
		}
	}()
}

func (a *DesktopApp) showWindow() {
	a.contextMu.Lock()
	ctx := a.context
	if ctx == nil {
		a.revealOnStartup = true
	}
	a.contextMu.Unlock()
	if ctx != nil {
		wailsruntime.WindowShow(ctx)
		wailsruntime.WindowUnminimise(ctx)
	}
}

func (a *DesktopApp) desktopContext() context.Context {
	a.contextMu.RLock()
	defer a.contextMu.RUnlock()
	return a.context
}

func (a *DesktopApp) configureDesktopCompanion(gw *gateway.Gateway) {
	if !statusbar.PetSupported() {
		return
	}
	gw.SetDesktopCompanionBridge(
		func(st gateway.DesktopCompanionState) gateway.DesktopCompanionSyncStatus {
			res := statusbar.SyncPet(statusbar.PetPayload{
				Visible:         st.Visible,
				Minimized:       st.Minimized,
				DarkTheme:       st.DarkTheme,
				Persona:         st.Persona,
				PersonaName:     st.PersonaName,
				Mood:            st.Mood,
				BadgeLabel:      st.BadgeLabel,
				LevelText:       st.LevelText,
				Dialogue:        st.Dialogue,
				ShowBubble:      st.ShowBubble,
				TargetSessionID: st.TargetSessionID,
				AccentHex:       st.AccentHex,
				AvatarKey:       st.AvatarKey,
				AvatarDataURL:   st.AvatarDataURL,
			})
			return gateway.DesktopCompanionSyncStatus{
				Supported:  res.Supported,
				NeedAvatar: res.NeedAvatar,
			}
		},
		statusbar.ResetPetPosition,
	)
}

func (a *DesktopApp) startDesktopCompanion() {
	statusbar.StartPet()
}

func (a *DesktopApp) stopDesktopCompanion() {
	statusbar.StopPet()
}
