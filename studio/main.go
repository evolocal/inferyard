package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"inferyard/internal/embedded"
	"inferyard/internal/logging"
	"inferyard/internal/matrix"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/desktop"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/localnode"
	"inferyard/studio/internal/mcp"
	"inferyard/studio/internal/pages"
)

//go:embed VERSION
var studioVersionRaw string

//go:embed resources/icon.png
var appIconPNG []byte

var applyDevelopmentOptions = func(*core.Options) {}

func main() {
	os.Exit(runMain())
}

func resolveStudioVersion() (string, bool) {
	if v := strings.TrimPrefix(strings.TrimSpace(embedded.VersionOverride), "v"); v != "" {
		return v, true
	}
	version := strings.TrimSpace(studioVersionRaw)
	if version == "" || strings.ContainsAny(version, "\r\n") {
		_, _ = fmt.Fprintln(os.Stderr, "studio/VERSION must contain one version")
		return "", false
	}
	return version, true
}

func resolveStudioConfigDir(boundPaths *core.BoundPaths) string {
	if boundPaths != nil && strings.TrimSpace(boundPaths.Settings) != "" {
		return filepath.Dir(boundPaths.Settings)
	}
	if d, err := os.UserConfigDir(); err == nil && strings.TrimSpace(d) != "" {
		return filepath.Join(d, "InferYard Studio")
	}
	return ""
}

func initStudioLogging(boundPaths *core.BoundPaths) (*slog.Logger, io.Closer) {
	cfg := logging.FromEnv("studio")
	cfg.Writer = os.Stderr
	cfgDir := resolveStudioConfigDir(boundPaths)
	if cfg.FilePath == "" && cfgDir != "" {
		cfg.FilePath = filepath.Join(cfgDir, "logs", "studio.log")
	}
	logger, closer, err := logging.New(cfg)
	if err != nil {
		fallbackCfg := cfg
		fallbackCfg.FilePath = ""
		if fb, fbCloser, fbErr := logging.New(fallbackCfg); fbErr == nil {
			fb.Warn("studio_log_file_open_failed", "path", cfg.FilePath, "error", err)
			logger, closer = fb, fbCloser
		} else {
			logger, closer = logging.Nop(), io.NopCloser(nil)
		}
	}
	logging.SetDefault(logger)
	return logger, closer
}

func runMCPStdioBridge(ctx context.Context, options startupOptions) int {
	if err := mcp.RunStdioBridge(ctx, mcp.BridgeOptions{EndpointPath: options.mcpEndpointFile}, os.Stdin, os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func runInternalCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "_internal: expected subcommand (sample-memory, matrix-run)")
		return 2
	}
	switch args[0] {
	case "sample-memory":
		return runInternalSampleMemory(args[1:], stdout, stderr)
	case "matrix-run":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		ver, ok := resolveStudioVersion()
		if !ok {
			ver = embedded.ToolVersion()
		}
		return matrix.RunMatrixWorker(ctx, args[1:], ver, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "_internal: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runInternalSampleMemory(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("_internal sample-memory", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	maxProcs := fs.Int("max-processes", 4096, "maximum number of processes to sample")
	if err := fs.Parse(args); err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal sample-memory: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "_internal sample-memory: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if *maxProcs <= 0 {
		_, _ = fmt.Fprintln(stderr, "_internal sample-memory: --max-processes must be positive")
		return 2
	}
	return platforms.RunSampleMemoryWorker(stdout, *maxProcs)
}

func shutdownStudio(service *core.Service, mcpServer *mcp.LocalServer, localGateway *core.LocalGateway, status devStatusReporter) bool {
	studioLog := logging.Component("studio")
	if localGateway != nil {
		gwCloseCtx, gwStop := context.WithTimeout(context.Background(), 5*time.Second)
		if err := localGateway.Close(gwCloseCtx); err != nil {
			studioLog.Warn("studio_local_gateway_shutdown_failed", "error", err)
		}
		gwStop()
	}
	if mcpServer != nil {
		mcpCloseCtx, mcpStop := context.WithTimeout(context.Background(), 5*time.Second)
		if err := mcpServer.Close(mcpCloseCtx); err != nil {
			studioLog.Warn("studio_mcp_shutdown_failed", "error", err)
		}
		mcpStop()
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	if err := service.Shutdown(shutdownCtx); err != nil {
		studioLog.Error("studio_shutdown_failed", "error", err)
		status.report("shutdown_failed", err.Error())
		return false
	}
	studioLog.Info("studio_stopped")
	status.report("stopped", "")
	return true
}

type deepLinkDispatcher struct {
	mu      sync.Mutex
	handler func(string)
	pending string
}

func (d *deepLinkDispatcher) Deliver(rawURL string) {
	trimmed := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(strings.ToLower(trimmed), "inferyard://") {
		return
	}
	d.mu.Lock()
	fn := d.handler
	if fn == nil {
		d.pending = trimmed
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	fn(trimmed)
}

func (d *deepLinkDispatcher) Bind(fn func(string)) {
	d.mu.Lock()
	d.handler = fn
	pending := d.pending
	d.pending = ""
	d.mu.Unlock()
	if pending != "" && fn != nil {
		fn(pending)
	}
}

func startDesktopUI(ctx context.Context, service *core.Service, mcpServer *mcp.LocalServer, links *deepLinkDispatcher, status devStatusReporter, initialDeepLink string) {
	var (
		tray        *desktop.TrayController
		navigate    func(string)
		requestQuit func()
	)
	desktopLogf := func(format string, args ...any) {
		logging.Component("studio.desktop").Warn("desktop_notice", "message", fmt.Sprintf(format, args...))
	}
	suppress := pages.New(ctx, service, "", pages.WindowHooks{
		BindTray: func(win *mygo.Window) func(bool) error {
			tray = desktop.NewTrayController(desktop.TrayConfig{
				Window:  win,
				ToolTip: win.Title(),
				OnQuit: func() {
					if requestQuit != nil {
						requestQuit()
						return
					}
					mygo.App.Quit()
				},
				Logf: desktopLogf,
			})
			return tray.SetEnabled
		},
		MinimizeToTray: func() error { return tray.MinimizeToTray() },
		RestoreFromTray: func() {
			if tray != nil {
				tray.RestoreWindow()
			}
		},
		OnLocaleChanged: func(string) {
			if tray != nil {
				tray.RefreshLocale()
			}
		},
		BindTrayControls: func(nav func(string), quit func()) {
			navigate = nav
			requestQuit = quit
		},
		BindDeepLink: func(open func(string)) {
			dispatch := func(rawURL string) {
				if tray != nil {
					tray.RestoreWindow()
				}
				open(rawURL)
			}
			if mcpServer != nil {
				mcpServer.SetDeepLinkHandler(dispatch)
			}
			if links != nil {
				links.Bind(dispatch)
			}
		},
		InitialDeepLink: initialDeepLink,
	})
	desktop.StartTrayStatusBridgeWithOptions(ctx, service, tray, desktop.TrayBridgeOptions{
		OnNavigate: func(page string) {
			if tray != nil {
				tray.RestoreWindow()
			}
			if navigate != nil {
				navigate(page)
			}
		},
	})
	service.SetUpdateQuitHook(func() { mygo.App.Quit() })
	service.StartBackgroundUpdateCheck()
	service.StartBackgroundEngineUpdateCheck()
	desktop.SubscribeWithFilter(ctx, service.Bus, suppress, func(message desktop.Message) error {
		return mygo.NewNotification(mygo.NotificationOptions{Title: message.Title, Body: message.Body}).Show()
	}, desktopLogf)
	status.report("ready", "")
}

func studioLocalNodeDisabledByEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("INFERYARD_LOCAL_NODE"))) {
	case "0", "false", "off", "no":
		return true
	default:
		return false
	}
}

func resolveStudioLocalNodeConfig(boundPaths *core.BoundPaths, version, hostStatePath string) (*localnode.DialConfig, string) {
	if studioLocalNodeDisabledByEnv() {
		return nil, "disabled_by_env"
	}
	daemonBin := localnode.ResolveDaemonBinary("")
	if daemonBin == "" {
		return nil, "binary_not_found"
	}
	stateDir := strings.TrimSpace(os.Getenv("INFERYARD_NODE_STATE_DIR"))
	if stateDir != "" {
		stateDir = filepath.Clean(stateDir)
	} else if boundPaths != nil && strings.TrimSpace(boundPaths.Settings) != "" {
		stateDir = filepath.Join(filepath.Dir(boundPaths.Settings), "node")
	} else {
		var err error
		if stateDir, err = localnode.DefaultStateDir(); err != nil || strings.TrimSpace(stateDir) == "" {
			return nil, "state_dir_unavailable"
		}
	}
	hostLockDir := ""
	if trimmed := strings.TrimSpace(hostStatePath); trimmed != "" {
		hostLockDir = filepath.Dir(trimmed)
	}
	sockPath := strings.TrimSpace(os.Getenv("INFERYARD_NODE_SOCKET"))
	if sockPath == "" {
		if candidate := filepath.Join(stateDir, localnode.DefaultSocketName); len(candidate) >= 100 {
			sum := sha256.Sum256([]byte(filepath.Clean(stateDir)))
			sockPath = filepath.Join(os.TempDir(), "iyd-"+hex.EncodeToString(sum[:6]), localnode.DefaultSocketName)
			if runtime.GOOS != "windows" && len(sockPath) >= 100 {
				sockPath = filepath.Join("/tmp", "iyd-"+hex.EncodeToString(sum[:6]), localnode.DefaultSocketName)
			}
		}
	}
	return &localnode.DialConfig{
		StateDir:           stateDir,
		SocketPath:         sockPath,
		HostLockDir:        hostLockDir,
		DaemonBinary:       daemonBin,
		ClientKind:         localnode.ClientKindStudio,
		ExpectedVersion:    version,
		MinProtocolVersion: localnode.CurrentProtocolVersion,
		IdleTimeout:        5 * time.Minute,
		StartTimeout:       10 * time.Second,
	}, ""
}

func runMain() (exitCode int) {
	options, err := parseOptions(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if options.internalMode {
		return runInternalCommand(options.internalArgs, os.Stdout, os.Stderr)
	}
	version, ok := resolveStudioVersion()
	if !ok {
		return 1
	}
	core.Version = version
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if options.mcpMode {
		return runMCPStdioBridge(ctx, options)
	}
	mygo.App.SetLanguages(l10n.SupportedLanguages()...)
	boundPaths, windowStates, status, err := developmentBindings(options)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if options.deepLink != "" {
		cfgDir := ""
		if boundPaths != nil && strings.TrimSpace(boundPaths.Settings) != "" {
			cfgDir = filepath.Dir(boundPaths.Settings)
		}
		if mcp.ForwardDeepLink(ctx, cfgDir, options.deepLink) {
			return 0
		}
	}
	studioLog, logCloser := initStudioLogging(boundPaths)
	defer func() { _ = logCloser.Close() }()
	studioLog.Info("studio_starting", "version", version, "config_dir", resolveStudioConfigDir(boundPaths))
	coreOpts := core.Options{Paths: boundPaths}
	applyDevelopmentOptions(&coreOpts)
	if lnCfg, reason := resolveStudioLocalNodeConfig(boundPaths, version, coreOpts.HostStatePath); lnCfg != nil {
		coreOpts.LocalNode = lnCfg
	} else if reason != "" {
		studioLog.Info("studio_local_node_disabled", "reason", reason)
	}
	service, err := core.New(ctx, coreOpts)
	if err != nil {
		studioLog.Error("studio_service_init_failed", "error", err)
		return 1
	}
	mcpServer, mcpErr := mcp.StartLocalServer(service, mcp.ServerOptions{})
	if mcpErr != nil {
		studioLog.Warn("studio_mcp_server_disabled", "error", mcpErr)
	}
	localGateway, gwErr := core.StartLocalGateway(service, core.LocalGatewayOptions{})
	if gwErr != nil {
		service.RecordLocalGatewayError(gwErr)
		studioLog.Warn("studio_local_gateway_disabled", "error", gwErr)
	}
	service.StartAutoEnvironmentSetup()
	service.StartBackgroundCLILinkRepair()
	go func() { _ = desktop.RegisterURLScheme() }()
	defer func() {
		if !shutdownStudio(service, mcpServer, localGateway, status) {
			exitCode = 1
		}
	}()
	if windowStates != nil {
		mygo.App.SetWindowStateStore(windowStates)
	}
	links := &deepLinkDispatcher{}
	mygo.App.OnOpenURL(links.Deliver)
	runApp(ctx, func() { startDesktopUI(ctx, service, mcpServer, links, status, options.deepLink) })
	return exitCode
}

func runApp(ctx context.Context, ready func()) {
	studioLog := logging.Component("studio")
	mygo.App.WhenReady(func() {
		if err := mygo.App.Dock.SetIcon(appIconPNG); err != nil {
			studioLog.Warn("studio_dock_icon_failed", "error", err)
		}
		ready()
	})
	go func() { <-ctx.Done(); mygo.App.Quit() }()
	if err := mygo.App.Run(); err != nil {
		studioLog.Error("studio_app_run_failed", "error", err)
	}
}
