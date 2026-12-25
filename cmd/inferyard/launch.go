package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"strconv"
	"strings"

	"inferyard/internal/clientconnect"
	"inferyard/internal/platforms"
	"inferyard/internal/proxy"
)

type launchDeps struct {
	stdin            io.Reader
	stdout           io.Writer
	stderr           io.Writer
	isTTY            func() bool
	getwd            func() (string, error)
	environ          func() []string
	listConnectors   func() []clientconnect.Connector
	lookupConnector  func(string) (clientconnect.Connector, bool)
	probeGateway     func(context.Context, string) (clientconnect.GatewayInfo, error)
	discoverServices func(context.Context) (*platforms.ServiceDiscoveryExecution, error)
	startProxy       func(context.Context, proxy.Config) (*proxy.Server, error)
	execClient       func(context.Context, clientconnect.LaunchPlan, []string, io.Reader, io.Writer, io.Writer) (int, error)
	releaseSignals   func()
}

func defaultLaunchDeps() launchDeps {
	return launchDeps{
		stdin:            os.Stdin,
		stdout:           os.Stdout,
		stderr:           os.Stderr,
		isTTY:            func() bool { return isTerminalFile(os.Stdin) && isTerminalFile(os.Stdout) },
		getwd:            os.Getwd,
		environ:          os.Environ,
		listConnectors:   clientconnect.List,
		lookupConnector:  clientconnect.Lookup,
		probeGateway:     clientconnect.ProbeLocalGateway,
		discoverServices: platforms.DiscoverServices,
		startProxy:       proxy.Start,
		execClient:       defaultExecClient,
	}
}

func normalizeLaunchDeps(d launchDeps) launchDeps {
	def := defaultLaunchDeps()
	if d.stdin == nil {
		d.stdin = def.stdin
	}
	if d.stdout == nil {
		d.stdout = def.stdout
	}
	if d.stderr == nil {
		d.stderr = def.stderr
	}
	if d.isTTY == nil {
		d.isTTY = def.isTTY
	}
	if d.getwd == nil {
		d.getwd = def.getwd
	}
	if d.environ == nil {
		d.environ = def.environ
	}
	if d.listConnectors == nil {
		d.listConnectors = def.listConnectors
	}
	if d.lookupConnector == nil {
		d.lookupConnector = def.lookupConnector
	}
	if d.probeGateway == nil {
		d.probeGateway = def.probeGateway
	}
	if d.discoverServices == nil {
		d.discoverServices = def.discoverServices
	}
	if d.startProxy == nil {
		d.startProxy = def.startProxy
	}
	if d.execClient == nil {
		d.execClient = def.execClient
	}
	return d
}

func init() {
	registerCmds(map[string]func([]string) int{
		"launch": handleLaunch,
	})
}

func handleLaunch(args []string) int {
	ctx, stop := termCtx()
	defer stop()
	deps := defaultLaunchDeps()
	deps.releaseSignals = stop
	return runLaunchWithDeps(ctx, args, deps)
}

func runLaunchWithDeps(ctx context.Context, args []string, deps launchDeps) int {
	deps = normalizeLaunchDeps(deps)

	opts, showHelp, parseErr := parseLaunchArgs(args)
	if showHelp {
		_, _ = io.WriteString(deps.stdout, launchHelpText)
		return exitOK
	}
	if parseErr != nil {
		return emitLaunchErr(deps, opts.JSON || argsRequestJSON(args), exitBlocked, "invalid_input", parseErr.Error(), nil)
	}

	switch {
	case opts.List:
		return runLaunchList(ctx, opts, deps)
	case opts.Restore:
		return runLaunchRestore(ctx, opts, deps)
	default:
		return runLaunchConnect(ctx, opts, deps)
	}
}

func runLaunchList(ctx context.Context, opts launchOptions, deps launchDeps) int {
	resolved, err := resolveLaunchGateway(ctx, deps, opts.GatewayURL, nil, false)
	if err != nil && errors.Is(err, context.Canceled) {
		return emitLaunchCancelled(deps, opts.JSON)
	}
	// --list always degrades gracefully when no local gateway is running.
	if err != nil {
		resolved.Info.Running = false
		if strings.TrimSpace(resolved.Info.Error) == "" {
			resolved.Info.Error = err.Error()
		}
		if resolved.Source == "" {
			resolved.Source = "offline"
		}
	}

	conns := deps.listConnectors()
	statuses := detectAllClients(ctx, conns, resolved.Info)
	if ctx.Err() != nil {
		return emitLaunchCancelled(deps, opts.JSON)
	}

	if opts.JSON {
		return emitLaunchJSONOK(deps, "listed", map[string]any{
			"gateway":        resolved.Info,
			"gateway_source": resolved.Source,
			"clients":        statuses,
		})
	}
	formatClientListHuman(deps.stdout, resolved, statuses)
	return exitOK
}

func runLaunchRestore(ctx context.Context, opts launchOptions, deps launchDeps) int {
	var conn clientconnect.Connector
	if opts.Client != "" {
		c, ok := deps.lookupConnector(opts.Client)
		if !ok {
			return emitUnknownClientErr(deps, opts.JSON, opts.Client)
		}
		conn = c
	} else {
		if opts.Yes || opts.JSON || !deps.isTTY() {
			return emitLaunchErr(deps, opts.JSON, exitBlocked, "client_required",
				`missing client name; run "inferyard launch <client> --restore" or "inferyard launch --list"`, nil)
		}
		conns := deps.listConnectors()
		statuses := detectAllClients(ctx, conns, clientconnect.GatewayInfo{Running: false})
		picked, err := promptSelectClient(bufio.NewReader(deps.stdin), deps.stdout, conns, statuses, true)
		if err != nil {
			if errors.Is(err, errPromptCancelled) {
				return emitLaunchCancelled(deps, opts.JSON)
			}
			return emitLaunchErr(deps, opts.JSON, exitBlocked, "invalid_input", err.Error(), nil)
		}
		conn = picked
	}

	meta := conn.Meta()
	if !clientconnect.SupportsRestore(conn) {
		return emitLaunchErr(deps, opts.JSON, exitBlocked, "restore_unsupported",
			fmt.Sprintf("%s (%s) does not support automatic config restore", meta.DisplayName, meta.ID),
			map[string]any{"client_id": meta.ID})
	}

	res, err := clientconnect.Restore(ctx, conn, clientconnect.GatewayInfo{})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return emitLaunchCancelled(deps, opts.JSON)
		}
		return emitLaunchErr(deps, opts.JSON, exitError, "restore_failed", err.Error(), map[string]any{"client_id": meta.ID})
	}

	if opts.JSON {
		return emitLaunchJSONOK(deps, "restored", map[string]any{
			"client_id":    meta.ID,
			"display_name": meta.DisplayName,
			"config_path":  res.ConfigPath,
			"removed":      res.Removed,
			"message":      res.Message,
		})
	}
	msg := cmp.Or(strings.TrimSpace(res.Message), fmt.Sprintf("Restored %s configuration", meta.DisplayName))
	_, _ = fmt.Fprintln(deps.stdout, msg)
	return exitOK
}

func runLaunchConnect(ctx context.Context, opts launchOptions, deps launchDeps) int {
	var resolved resolvedGateway
	defer func() {
		if resolved.Close != nil {
			resolved.Close()
		}
	}()

	reader := bufio.NewReader(deps.stdin)
	conn, resolved, failCode := resolveLaunchClientAndGateway(ctx, opts, deps, reader)
	if failCode >= 0 {
		return failCode
	}

	selectedModel := opts.Model
	if selectedModel == "" {
		if !opts.Yes && !opts.JSON && deps.isTTY() && len(resolved.Info.Routes) > 1 {
			m, err := promptSelectModel(reader, deps.stdout, resolved.Info)
			if err != nil {
				if errors.Is(err, errPromptCancelled) {
					return emitLaunchCancelled(deps, opts.JSON)
				}
				return emitLaunchErr(deps, opts.JSON, exitBlocked, "invalid_input", err.Error(), nil)
			}
			selectedModel = m
		} else {
			selectedModel = cmp.Or(strings.TrimSpace(resolved.Info.CurrentModel), clientconnect.DefaultCurrentModel)
		}
	}

	meta := conn.Meta()
	targetGW := clientconnect.WithModel(resolved.Info, selectedModel)

	if opts.ConfigOnly {
		return runLaunchConfigure(ctx, opts, deps, conn, resolved, targetGW, selectedModel)
	}

	ephemeralCodex := resolved.ProxyToken != "" && meta.ID == "codex"
	if !ephemeralCodex && connectorSupportsConfigWrite(conn) {
		var restoreTempConfig func()
		if resolved.ProxyToken != "" {
			restoreTempConfig = snapshotClientConfigForRollback(conn, targetGW)
			defer restoreTempConfig()
		}
		if _, err := conn.Apply(ctx, targetGW); err != nil {
			if errors.Is(err, context.Canceled) {
				return emitLaunchCancelled(deps, opts.JSON)
			}
			return emitLaunchErr(deps, opts.JSON, exitError, "config_apply_failed", err.Error(), map[string]any{"client_id": meta.ID})
		}
	}

	workDir := strings.TrimSpace(opts.WorkDir)
	if workDir == "" {
		if wd, err := deps.getwd(); err == nil {
			workDir = wd
		}
	}

	plan, err := clientconnect.PrepareLaunch(ctx, conn, resolved.Info, clientconnect.LaunchOptions{
		Model:     selectedModel,
		WorkDir:   workDir,
		ExtraArgs: opts.ExtraArgs,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return emitLaunchCancelled(deps, opts.JSON)
		}
		reason := "launch_prepare_failed"
		msg := err.Error()
		if strings.Contains(msg, "not found on PATH") {
			reason = "binary_not_found"
			if meta.WebsiteURL != "" {
				msg = fmt.Sprintf("%s (install: %s)", msg, meta.WebsiteURL)
			}
		}
		return emitLaunchErr(deps, opts.JSON, exitBlocked, reason, msg, map[string]any{"client_id": meta.ID})
	}

	if ephemeralCodex {
		plan.Args = append(ephemeralCodexProviderArgs(resolved.Info.BaseURL), plan.Args...)
	}

	if resolved.ProxyToken != "" {
		envCopy := maps.Clone(plan.Env)
		if envCopy == nil {
			envCopy = map[string]string{}
		}
		envCopy["INFERYARD_API_KEY"] = resolved.ProxyToken
		plan.Env = envCopy
	}

	mergedEnv := mergeLaunchEnv(deps.environ(), plan.Env, runtime.GOOS)
	if !opts.JSON {
		_, _ = fmt.Fprintf(deps.stderr, "Launching %s (model: %s, gateway: %s)...\n",
			cmp.Or(plan.DisplayName, meta.DisplayName, meta.ID),
			cmp.Or(plan.Model, selectedModel),
			cmp.Or(plan.GatewayURL, targetGW.BaseURL),
		)
	}

	execCtx := ctx
	if deps.releaseSignals != nil {
		deps.releaseSignals()
		execCtx = context.Background()
	}

	code, err := deps.execClient(execCtx, plan, mergedEnv, deps.stdin, deps.stdout, deps.stderr)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return emitLaunchCancelled(deps, opts.JSON)
		}
		return emitLaunchErr(deps, opts.JSON, cmp.Or(code, exitError), "launch_exec_failed", err.Error(), map[string]any{"client_id": meta.ID})
	}
	return code
}

func resolveLaunchClientAndGateway(
	ctx context.Context,
	opts launchOptions,
	deps launchDeps,
	reader *bufio.Reader,
) (clientconnect.Connector, resolvedGateway, int) {
	if opts.Client != "" {
		conn, ok := deps.lookupConnector(opts.Client)
		if !ok {
			return nil, resolvedGateway{}, emitUnknownClientErr(deps, opts.JSON, opts.Client)
		}
		if !opts.ConfigOnly && !clientconnect.SupportsLaunch(conn) {
			return nil, resolvedGateway{}, emitLaunchUnsupportedErr(deps, opts.JSON, conn)
		}
		resolved, err := resolveLaunchGateway(ctx, deps, opts.GatewayURL, conn, !opts.ConfigOnly)
		if err != nil {
			return nil, resolved, handleGatewayResolveErr(deps, opts.JSON, opts.GatewayURL, err)
		}
		return conn, resolved, -1
	}

	if opts.Yes || opts.JSON || !deps.isTTY() {
		return nil, resolvedGateway{}, emitLaunchErr(deps, opts.JSON, exitBlocked, "client_required",
			`missing client name; run "inferyard launch <client>" or "inferyard launch --list"`, nil)
	}
	resolved, err := resolveLaunchGateway(ctx, deps, opts.GatewayURL, nil, false)
	if err != nil {
		return nil, resolved, handleGatewayResolveErr(deps, opts.JSON, opts.GatewayURL, err)
	}
	conns := deps.listConnectors()
	statuses := detectAllClients(ctx, conns, resolved.Info)
	conn, pErr := promptSelectClient(reader, deps.stdout, conns, statuses, false)
	if pErr != nil {
		if errors.Is(pErr, errPromptCancelled) {
			return nil, resolved, emitLaunchCancelled(deps, opts.JSON)
		}
		return nil, resolved, emitLaunchErr(deps, opts.JSON, exitBlocked, "invalid_input", pErr.Error(), nil)
	}
	if !opts.ConfigOnly && !clientconnect.SupportsLaunch(conn) {
		return nil, resolved, emitLaunchUnsupportedErr(deps, opts.JSON, conn)
	}
	if !opts.ConfigOnly && resolved.Source == "discovered" && conn.Meta().WireAPI == clientconnect.WireAPIResponses {
		if pErr := attachResponsesBridgeProxy(ctx, deps, &resolved); pErr != nil {
			return nil, resolved, emitLaunchErr(deps, opts.JSON, exitError, "proxy_start_failed", pErr.Error(), nil)
		}
	}
	return conn, resolved, -1
}

func runLaunchConfigure(
	ctx context.Context,
	opts launchOptions,
	deps launchDeps,
	conn clientconnect.Connector,
	resolved resolvedGateway,
	targetGW clientconnect.GatewayInfo,
	selectedModel string,
) int {
	meta := conn.Meta()
	res, err := conn.Apply(ctx, targetGW)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return emitLaunchCancelled(deps, opts.JSON)
		}
		return emitLaunchErr(deps, opts.JSON, exitError, "config_apply_failed", err.Error(), map[string]any{"client_id": meta.ID})
	}
	launchCmd := clientconnect.FormatLaunchSnippet(meta.ID, selectedModel)
	if opts.JSON {
		return emitLaunchJSONOK(deps, "configured", map[string]any{
			"client_id":      meta.ID,
			"display_name":   meta.DisplayName,
			"model":          selectedModel,
			"gateway_url":    targetGW.BaseURL,
			"gateway_source": resolved.Source,
			"config_path":    res.ConfigPath,
			"message":        res.Message,
			"launch_command": launchCmd,
		})
	}
	_, _ = fmt.Fprintf(deps.stdout, "Configured %s for InferYard\n", meta.DisplayName)
	if res.ConfigPath != "" {
		_, _ = fmt.Fprintf(deps.stdout, "  Config:  %s\n", res.ConfigPath)
	}
	_, _ = fmt.Fprintf(deps.stdout, "  Gateway: %s\n", targetGW.BaseURL)
	_, _ = fmt.Fprintf(deps.stdout, "  Model:   %s\n", selectedModel)
	if launchCmd != "" {
		_, _ = fmt.Fprintf(deps.stdout, "  Launch:  %s\n", launchCmd)
	}
	return exitOK
}

func connectorSupportsConfigWrite(conn clientconnect.Connector) bool {
	if _, isDecl := conn.(*clientconnect.DeclarativeConnector); isDecl {
		return clientconnect.SupportsRestore(conn)
	}
	return true
}

func ephemeralCodexProviderArgs(baseURL string) []string {
	return []string{
		"-c", `model_providers.inferyard.name="InferYard"`,
		"-c", "model_providers.inferyard.base_url=" + strconv.Quote(strings.TrimSpace(baseURL)),
		"-c", `model_providers.inferyard.wire_api="responses"`,
		"-c", `model_providers.inferyard.env_key="INFERYARD_API_KEY"`,
	}
}

func snapshotClientConfigForRollback(conn clientconnect.Connector, gw clientconnect.GatewayInfo) func() {
	cfgPath := strings.TrimSpace(conn.Detect(context.Background(), gw).ConfigPath)
	if cfgPath == "" {
		return func() {}
	}
	orig, err := os.ReadFile(cfgPath)
	existed := err == nil
	var perm os.FileMode = 0o600
	if existed {
		if info, sErr := os.Stat(cfgPath); sErr == nil {
			perm = info.Mode().Perm()
		}
	} else if !os.IsNotExist(err) {
		return func() {}
	}
	return func() {
		if existed {
			_ = os.WriteFile(cfgPath, orig, perm)
			return
		}
		_ = os.Remove(cfgPath)
	}
}
