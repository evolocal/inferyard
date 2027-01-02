package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/embedded"
	"inferyard/internal/matrix"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/internal/localnode"
)

const cliRPCTimeout = 10 * time.Second

var version = ""

func effectiveVersion() string {
	for _, v := range []string{version, core.Version} {
		if t := strings.TrimPrefix(strings.TrimSpace(v), "v"); t != "" && t != "dev" {
			return t
		}
	}
	if v := embedded.ToolVersion(); v != "" {
		return v
	}
	return "dev"
}

func main() {
	agentbench.MaybeHandleTestCLI(os.Args)
	os.Exit(runWithIO(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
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
		return runDaemonSimple("status", "status", args[1:], stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
			return c.Status(ctx)
		})
	case "service":
		return runServiceCommand(args[1:], stdout, stderr)
	case "job":
		return runJobCommand(args[1:], stdout, stderr)
	case "mcp":
		return runMCPCommand(args[1:], stdin, stdout, stderr)
	case "_internal":
		return runInternalCommand(args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command: %s\n", args[0])
		printUsage(stderr)
		return 1
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  inferyardd --version
  inferyardd node serve [--state-dir DIR] [--socket PATH] [--host-lock-dir DIR] [--idle-timeout DURATION]
  inferyardd node shutdown [--state-dir DIR] [--socket PATH] [--force] [--reason TEXT]
  inferyardd node join [CODE] [--code CODE] [--hub HOST:PORT]... [--tsnet] [--tsnet-control-url URL] [--ca-sha256 HEX] [--state-dir DIR] [--no-autostart] [--json]
  inferyardd node connect [--state-dir DIR] [--hub HOST:PORT]
  inferyardd node autostart <install|uninstall> [--state-dir DIR] [--json]
  inferyardd status [--socket PATH] [--state-dir DIR]
  inferyardd service <list|start|stop> [flags]
  inferyardd job <list|enqueue|cancel> [flags]
  inferyardd mcp [--state-dir DIR] [--socket PATH] [--config-dir DIR] [--client-id ID]
`)
}

type stringListFlag []string

func (s *stringListFlag) String() string     { return strings.Join(*s, ",") }
func (s *stringListFlag) Set(v string) error { *s = append(*s, v); return nil }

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

func failf(w io.Writer, code int, format string, args ...any) int {
	_, _ = fmt.Fprintf(w, format+"\n", args...)
	return code
}

func withDaemonClient(stateDir, socketPath, action string, stdout, stderr io.Writer, fn func(context.Context, *localnode.Client) (any, error)) int {
	ctx, cancel := context.WithTimeout(context.Background(), cliRPCTimeout)
	defer cancel()
	addr, err := resolveClientSocket(stateDir, socketPath)
	if err != nil {
		return failf(stderr, 1, "dial inferyardd: %v", err)
	}
	client, err := localnode.Dial(ctx, addr)
	if err != nil {
		return failf(stderr, 1, "dial inferyardd: %v", err)
	}
	defer func() { _ = client.Close() }()
	res, err := fn(ctx, client)
	if err != nil {
		return failf(stderr, 1, "%s: %v", action, err)
	}
	return emitJSON(stdout, stderr, action, res)
}

func newDaemonFlagSet(name string, stderr io.Writer) (*flag.FlagSet, *string, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs, fs.String("state-dir", "", "daemon state directory"), fs.String("socket", "", "daemon socket path")
}

func runDaemonSimple(name, action string, args []string, stdout, stderr io.Writer, fn func(context.Context, *localnode.Client) (any, error)) int {
	fs, stateDir, socketPath := newDaemonFlagSet(name, stderr)
	if fs.Parse(args) != nil {
		return 1
	}
	return withDaemonClient(*stateDir, *socketPath, action, stdout, stderr, fn)
}

func runDaemonID(name, action string, args []string, stdout, stderr io.Writer, fn func(context.Context, *localnode.Client, string) (any, error)) int {
	fs, stateDir, socketPath := newDaemonFlagSet(name, stderr)
	targetID := fs.String("id", "", "target ID")
	if fs.Parse(args) != nil {
		return 1
	}
	id := resolveTargetID(*targetID, fs.Args())
	if id == "" {
		_, _ = fmt.Fprintln(stderr, "--id is required")
		return 1
	}
	return withDaemonClient(*stateDir, *socketPath, action, stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
		return fn(ctx, c, id)
	})
}

func resolveTargetID(flagVal string, positional []string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v
	}
	if len(positional) > 0 {
		return strings.TrimSpace(positional[0])
	}
	return ""
}

func withRegisteredClient(stateDir, socketPath, clientID, clientKind, action string, stdout, stderr io.Writer, fn func(context.Context, *localnode.Client) (any, error)) int {
	cid := defaultClientID(clientID)
	return withDaemonClient(stateDir, socketPath, action, stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
		if _, err := c.RegisterClient(ctx, cid, clientKind); err != nil {
			return nil, fmt.Errorf("register client: %w", err)
		}
		res, err := fn(ctx, c)
		if err == nil {
			_, _ = c.ClientDisconnect(ctx, cid, false)
		}
		return res, err
	})
}

func defaultClientID(explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	return fmt.Sprintf("cli-%d", os.Getpid())
}

func emitJSON(stdout, stderr io.Writer, label string, value any) int {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return failf(stderr, 1, "encode %s: %v", label, err)
	}
	return 0
}

func runServiceCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: inferyardd service <list|start|stop> [flags]")
		return 1
	}
	switch args[0] {
	case "list":
		return runDaemonSimple("service list", "list services", args[1:], stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
			svcs, err := c.ListServices(ctx)
			if err == nil && svcs == nil {
				svcs = []localnode.ServiceRecord{}
			}
			return localnode.ListServicesResult{Services: svcs}, err
		})
	case "start":
		fs, stateDir, socketPath := newDaemonFlagSet("service start", stderr)
		id := fs.String("id", "", "service ID")
		cmdPath := fs.String("cmd", "", "executable command to spawn")
		retention := fs.String("retention", localnode.RetentionKeepOnExit, "retention policy (keep_on_exit or stop_with_owner)")
		clientID := fs.String("client-id", "", "client identifier (default cli-<pid>)")
		clientKind := fs.String("client-kind", localnode.ClientKindCLI, "client kind (cli or studio)")
		lease := fs.Bool("lease", false, "acquire a lease for this client")
		var cmdArgs, cmdEnv stringListFlag
		fs.Var(&cmdArgs, "arg", "repeatable command argument")
		fs.Var(&cmdEnv, "env", "repeatable KEY=VALUE environment entry")
		if fs.Parse(args[1:]) != nil {
			return 1
		}
		if *id == "" || *cmdPath == "" {
			_, _ = fmt.Fprintln(stderr, "--id and --cmd are required")
			return 1
		}
		cmdArgs = append(cmdArgs, fs.Args()...)
		return withRegisteredClient(*stateDir, *socketPath, *clientID, *clientKind, "start service", stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
			return c.StartService(ctx, localnode.StartServiceParams{
				ServiceID: *id, Cmd: *cmdPath, Args: []string(cmdArgs), Env: []string(cmdEnv), Retention: *retention, AcquireLease: *lease,
			})
		})
	case "stop":
		return runDaemonID("service stop", "stop service", args[1:], stdout, stderr, func(ctx context.Context, c *localnode.Client, id string) (any, error) {
			return c.StopService(ctx, id)
		})
	default:
		_, _ = fmt.Fprintf(stderr, "unknown service command: %s\n", args[0])
		return 1
	}
}

func runJobCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: inferyardd job <list|enqueue|cancel> [flags]")
		return 1
	}
	switch args[0] {
	case "list":
		return runDaemonSimple("job list", "list jobs", args[1:], stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
			jobs, err := c.ListJobs(ctx)
			if err == nil && jobs == nil {
				jobs = []localnode.JobRecord{}
			}
			return localnode.ListJobsResult{Jobs: jobs}, err
		})
	case "enqueue":
		fs, stateDir, socketPath := newDaemonFlagSet("job enqueue", stderr)
		jobID := fs.String("id", "", "job ID")
		ownerID := fs.String("owner-client-id", "", "optional owner client ID override")
		clientID := fs.String("client-id", "", "client identifier (default cli-<pid>)")
		clientKind := fs.String("client-kind", localnode.ClientKindCLI, "client kind (cli or studio)")
		if fs.Parse(args[1:]) != nil {
			return 1
		}
		id := resolveTargetID(*jobID, fs.Args())
		if id == "" {
			_, _ = fmt.Fprintln(stderr, "--id is required")
			return 1
		}
		return withRegisteredClient(*stateDir, *socketPath, *clientID, *clientKind, "enqueue job", stdout, stderr, func(ctx context.Context, c *localnode.Client) (any, error) {
			return c.EnqueueJob(ctx, id, *ownerID)
		})
	case "cancel":
		return runDaemonID("job cancel", "cancel job", args[1:], stdout, stderr, func(ctx context.Context, c *localnode.Client, id string) (any, error) {
			return c.CancelJob(ctx, id)
		})
	default:
		_, _ = fmt.Fprintf(stderr, "unknown job command: %s\n", args[0])
		return 1
	}
}

func runInternalCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return failf(stderr, 2, "_internal: expected subcommand (sample-memory, matrix-run)")
	}
	switch args[0] {
	case "sample-memory":
		fs := flag.NewFlagSet("_internal sample-memory", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		maxProcs := fs.Int("max-processes", 4096, "maximum number of processes to sample")
		if err := fs.Parse(args[1:]); err != nil {
			return failf(stderr, 2, "_internal sample-memory: %v", err)
		}
		if fs.NArg() > 0 {
			return failf(stderr, 2, "_internal sample-memory: unexpected arguments: %s", strings.Join(fs.Args(), " "))
		}
		if *maxProcs <= 0 {
			return failf(stderr, 2, "_internal sample-memory: --max-processes must be positive")
		}
		return platforms.RunSampleMemoryWorker(stdout, *maxProcs)
	case "matrix-run":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return matrix.RunMatrixWorker(ctx, args[1:], effectiveVersion(), stdout, stderr)
	default:
		return failf(stderr, 2, "_internal: unknown subcommand %q", args[0])
	}
}
