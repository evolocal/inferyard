package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"inferyard/studio/internal/remotenode"
)

type hubListFlag struct {
	addrs []string
}

func (f *hubListFlag) String() string {
	return strings.Join(f.addrs, ",")
}

func (f *hubListFlag) Set(raw string) error {
	for _, part := range strings.Split(raw, ",") {
		addr := strings.TrimSpace(part)
		if addr == "" {
			return fmt.Errorf("--hub address must not be empty")
		}
		if err := validateConnectHubAddr(addr); err != nil {
			return err
		}
		f.addrs = append(f.addrs, addr)
	}
	return nil
}

func validateConnectHubAddr(addr string) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("invalid --hub address %q", addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid --hub port in %q", addr)
	}
	return nil
}

type nodeConnectFlags struct {
	stateDir string
	hubs     []string
}

func parseNodeConnectFlags(args []string, stderr io.Writer) (nodeConnectFlags, bool) {
	var cfg nodeConnectFlags
	var hubs hubListFlag
	fs := flag.NewFlagSet("node connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.stateDir, "state-dir", "", "node state directory (defaults to INFERYARD_NODE_STATE_DIR or ~/.inferyard/node)")
	fs.Var(&hubs, "hub", "override Hub host:port (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return cfg, false
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return cfg, false
	}
	cfg.hubs = hubs.addrs
	return cfg, true
}

func runNodeConnect(args []string, _ io.Writer, stderr io.Writer) int {
	cfg, ok := parseNodeConnectFlags(args, stderr)
	if !ok {
		return 1
	}
	resolvedStateDir, err := remotenode.ResolveStateDir(cfg.stateDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "resolve state dir: %v\n", err)
		return 1
	}
	agent, err := remotenode.NewAgent(remotenode.AgentOptions{
		StateDir:   resolvedStateDir,
		HubAddrs:   cfg.hubs,
		CLIVersion: effectiveVersion(),
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "init remote node agent: %v\n", err)
		return 1
	}
	defer func() { _ = agent.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := agent.Run(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "remote node agent: %v\n", err)
		return 1
	}
	return 0
}
