package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/localnode"
	"inferyard/studio/internal/mcp"
	"inferyard/studio/internal/remote"
)

const mcpShutdownTimeout = 10 * time.Second

var errHeadlessHubDisabled = errors.New("remote hub is disabled in standalone headless mcp mode")

func runMCPCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fs, stateDir, socketPath := newDaemonFlagSet("mcp", stderr)
	configDir := fs.String("config-dir", "", "InferYard Studio config directory containing settings.json")
	clientID := fs.String("client-id", "", "optional localnode client identifier")
	if fs.Parse(args) != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return failf(stderr, 1, "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	rawSocket := strings.TrimSpace(*socketPath)
	if rawSocket == "" {
		rawSocket = strings.TrimSpace(os.Getenv("INFERYARD_NODE_SOCKET"))
	}
	var resolvedState string
	var err error
	if explicit := strings.TrimSpace(*stateDir); explicit != "" {
		resolvedState = filepath.Clean(explicit)
	} else if rawSocket != "" && filepath.IsAbs(rawSocket) {
		resolvedState = filepath.Dir(filepath.Clean(rawSocket))
	} else if resolvedState, err = localnode.DefaultStateDir(); err != nil {
		return failf(stderr, 1, "inferyardd mcp: resolve state dir: %v", err)
	}
	sockPath := localnode.ResolveSocketPath(resolvedState, rawSocket)

	resolvedConfig := strings.TrimSpace(*configDir)
	if resolvedConfig != "" {
		resolvedConfig = filepath.Clean(resolvedConfig)
	} else {
		base, cfgErr := os.UserConfigDir()
		if cfgErr != nil {
			return failf(stderr, 1, "inferyardd mcp: resolve config dir: %v", cfgErr)
		}
		resolvedConfig = filepath.Join(base, "InferYard Studio")
	}

	core.Version = effectiveVersion()
	selfBinary, _ := os.Executable()
	startupCtx, startupCancel := context.WithCancel(context.Background())
	stopAbort := context.AfterFunc(ctx, startupCancel)
	svc, err := core.New(startupCtx, core.Options{
		SettingsPath: filepath.Join(resolvedConfig, "settings.json"),
		RemoteHub:    headlessHub{},
		LocalNode: &localnode.DialConfig{
			StateDir: resolvedState, SocketPath: sockPath,
			ClientID: strings.TrimSpace(*clientID), ClientKind: localnode.ClientKindCLI, DaemonBinary: selfBinary,
		},
	})
	stopAbort()
	if err != nil {
		startupCancel()
		return failf(stderr, 1, "inferyardd mcp: %v", err)
	}
	svc.SetKeepServicesOnShutdown(true)
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), mcpShutdownTimeout)
		defer cancel()
		if shutErr := svc.ShutdownWithOptions(shutCtx, false); shutErr != nil {
			_, _ = fmt.Fprintf(stderr, "inferyardd mcp shutdown: %v\n", shutErr)
		}
		startupCancel()
	}()
	if err := mcp.RunStdioDirect(ctx, mcp.NewHandler(svc), stdin, stdout); err != nil {
		return failf(stderr, 1, "inferyardd mcp: %v", err)
	}
	return 0
}

// headlessHub is a no-listener remote.Hub stub so standalone `inferyardd mcp`
// never binds Studio's :48860 Hub port and can coexist with Studio GUI.
type headlessHub struct{}

var _ remote.Hub = headlessHub{}

func (headlessHub) Start(context.Context) error                     { return nil }
func (headlessHub) Close() error                                    { return nil }
func (headlessHub) Addr() string                                    { return "" }
func (headlessHub) HTTPJoinAddr() string                            { return "" }
func (headlessHub) CASha256() string                                { return "" }
func (headlessHub) CancelPairingSession(string) error               { return errHeadlessHubDisabled }
func (headlessHub) PendingPairingRequests() []remote.PairingRequest { return nil }
func (headlessHub) Peers() []remote.NodePeer                        { return nil }
func (headlessHub) Peer(string) (remote.NodePeer, bool)             { return nil, false }
func (headlessHub) RevokeNode(string) error                         { return errHeadlessHubDisabled }
func (headlessHub) CloseTunnel(string) error                        { return errHeadlessHubDisabled }
func (headlessHub) Tunnels() []remote.TunnelInfo                    { return []remote.TunnelInfo{} }
func (headlessHub) ActivePairingSession() (remote.PairingSession, bool) {
	return remote.PairingSession{}, false
}
func (headlessHub) StartPairingSession(context.Context, remote.PairingSessionOptions) (remote.PairingSession, error) {
	return remote.PairingSession{}, errHeadlessHubDisabled
}
func (headlessHub) DecidePairing(remote.PairingDecision) (remote.PairedNodeCredentials, error) {
	return remote.PairedNodeCredentials{}, errHeadlessHubDisabled
}
func (headlessHub) OpenTunnel(context.Context, remote.OpenTunnelRequest) (remote.TunnelInfo, error) {
	return remote.TunnelInfo{}, errHeadlessHubDisabled
}
func (headlessHub) SubscribeEvents() (<-chan remote.HubEvent, func()) {
	ch := make(chan remote.HubEvent)
	close(ch)
	return ch, func() {}
}
