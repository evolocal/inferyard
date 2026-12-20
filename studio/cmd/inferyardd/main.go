package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/embedded"
	_ "inferyard/internal/engine/drivers/all"
	"inferyard/internal/matrix"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/localnode"
)

var version = ""

func effectiveVersion() string {
	if v := strings.TrimPrefix(strings.TrimSpace(version), "v"); v != "" {
		return v
	}
	if v := strings.TrimPrefix(strings.TrimSpace(core.Version), "v"); v != "" && v != "dev" {
		return v
	}
	if v := embedded.ToolVersion(); v != "" {
		return v
	}
	return "dev"
}

type readyNotice struct {
	Ready    bool   `json:"ready"`
	PID      int    `json:"pid"`
	Socket   string `json:"socket"`
	StateDir string `json:"state_dir"`
}

func main() {
	os.Exit(runWithIO(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runWithIO(args, os.Stdin, stdout, stderr)
}

func runWithIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 1
	}
	switch args[0] {
	case "--version", "-version", "version":
		_, _ = fmt.Fprintf(stdout, "inferyardd %s\n", effectiveVersion())
		return 0
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	case "node":
		return runNodeCommand(args[1:], stdout, stderr)
	case "status":
		return runStatusCommand(args[1:], stdout, stderr)
	case "service":
		return runServiceCommand(args[1:], stdout, stderr)
	case "job":
		return runJobCommand(args[1:], stdout, stderr)
	case "mcp":
		return runMCPCommand(args[1:], stdin, stdout, stderr)
	case "_internal":
		return runInternalCommand(args[1:], stdin, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command: %s\n", args[0])
		printUsage(stderr)
		return 1
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage:")
	_, _ = fmt.Fprintln(w, "  inferyardd --version")
	_, _ = fmt.Fprintln(w, "  inferyardd node serve [--state-dir DIR] [--socket PATH] [--host-lock-dir DIR]")
	_, _ = fmt.Fprintln(w, "  inferyardd node join [CODE] [--code CODE] [--hub HOST:PORT]... [--ca-sha256 HEX] [--state-dir DIR] [--no-autostart] [--json]")
	_, _ = fmt.Fprintln(w, "  inferyardd node connect [--state-dir DIR] [--hub HOST:PORT]")
	_, _ = fmt.Fprintln(w, "  inferyardd node autostart <install|uninstall> [--state-dir DIR] [--json]")
	_, _ = fmt.Fprintln(w, "  inferyardd status [--socket PATH] [--state-dir DIR]")
	_, _ = fmt.Fprintln(w, "  inferyardd service <list|start|stop> [flags]")
	_, _ = fmt.Fprintln(w, "  inferyardd job <list|enqueue|cancel> [flags]")
	_, _ = fmt.Fprintln(w, "  inferyardd mcp [--state-dir DIR] [--socket PATH] [--config-dir DIR] [--client-id ID]")
}

func runNodeCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printNodeUsage(stderr)
		return 1
	}
	switch args[0] {
	case "serve":
		return runNodeServe(args[1:], stdout, stderr)
	case "join":
		return runNodeJoin(args[1:], stdout, stderr)
	case "connect":
		return runNodeConnect(args[1:], stdout, stderr)
	case "autostart":
		return runNodeAutostart(args[1:], stdout, stderr)
	default:
		printNodeUsage(stderr)
		return 1
	}
}

func printNodeUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage:")
	_, _ = fmt.Fprintln(w, "  inferyardd node serve [--state-dir DIR] [--socket PATH] [--host-lock-dir DIR]")
	_, _ = fmt.Fprintln(w, "  inferyardd node join [CODE] [--code CODE] [--hub HOST:PORT]... [--ca-sha256 HEX] [--state-dir DIR] [--no-autostart] [--json]")
	_, _ = fmt.Fprintln(w, "  inferyardd node connect [--state-dir DIR] [--hub HOST:PORT]")
	_, _ = fmt.Fprintln(w, "  inferyardd node autostart <install|uninstall> [--state-dir DIR] [--json]")
}

func runNodeServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("node serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "daemon state directory (holds node.lock, node.sock, node.db)")
	socketPath := fs.String("socket", "", "transport socket path or filename inside --state-dir")
	hostLockDir := fs.String("host-lock-dir", "", "directory containing inferyard-host.lock and inferyard-host.state.json")
	if err := fs.Parse(args); err != nil {
		return 1
	}

	resolvedStateDir, err := resolveStateDir(*stateDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "resolve state dir: %v\n", err)
		return 1
	}
	lockDir := strings.TrimSpace(*hostLockDir)
	if lockDir == "" {
		lockDir = localnode.DefaultHostLockDir()
	}

	daemon, err := localnode.Start(localnode.Config{
		StateDir:    resolvedStateDir,
		SocketPath:  *socketPath,
		HostLockDir: lockDir,
	})
	if err != nil {
		if errors.Is(err, localnode.ErrAlreadyRunning) {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return localnode.ExitCodeAlreadyRunning
		}
		_, _ = fmt.Fprintf(stderr, "start inferyardd: %v\n", err)
		return 1
	}
	return waitForDaemonShutdown(daemon, resolvedStateDir, stdout, stderr)
}

func waitForDaemonShutdown(daemon *localnode.Daemon, stateDir string, stdout, stderr io.Writer) int {
	_ = writeJSON(stdout, readyNotice{
		Ready:    true,
		PID:      os.Getpid(),
		Socket:   daemon.SocketPath(),
		StateDir: stateDir,
	})

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
	signal.Stop(sigCh)

	if err := daemon.Close(); err != nil {
		_, _ = fmt.Fprintf(stderr, "close inferyardd: %v\n", err)
		return 1
	}
	return 0
}

func runStatusCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "daemon state directory")
	socketPath := fs.String("socket", "", "daemon socket path")
	if err := fs.Parse(args); err != nil {
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), cliRPCTimeout)
	defer cancel()
	client, err := dialTarget(ctx, *stateDir, *socketPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dial inferyardd: %v\n", err)
		return 1
	}
	defer func() { _ = client.Close() }()

	status, err := client.Status(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "status: %v\n", err)
		return 1
	}
	if err := writeJSON(stdout, status); err != nil {
		_, _ = fmt.Fprintf(stderr, "encode status: %v\n", err)
		return 1
	}
	return 0
}

const cliRPCTimeout = 10 * time.Second

func resolveStateDir(explicit string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed, nil
	}
	return localnode.DefaultStateDir()
}

func resolveClientSocket(stateDir, socketPath string) (string, error) {
	rawSocket := strings.TrimSpace(socketPath)
	if rawSocket == "" {
		rawSocket = strings.TrimSpace(os.Getenv("INFERYARD_NODE_SOCKET"))
	}
	if rawSocket != "" && filepath.IsAbs(rawSocket) {
		return filepath.Clean(rawSocket), nil
	}
	dir, err := resolveStateDir(stateDir)
	if err != nil {
		return "", err
	}
	return localnode.ResolveSocketPath(dir, rawSocket), nil
}

func dialTarget(ctx context.Context, stateDir, socketPath string) (*localnode.Client, error) {
	addr, err := resolveClientSocket(stateDir, socketPath)
	if err != nil {
		return nil, err
	}
	return localnode.Dial(ctx, addr)
}

func writeJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(value)
}

func runInternalCommand(args []string, _ io.Reader, stdout, stderr io.Writer) int {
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
		return matrix.RunMatrixWorker(ctx, args[1:], effectiveVersion(), stdout, stderr)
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
