package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"inferyard/internal/clientconnect"
	"inferyard/internal/platforms"
	"inferyard/internal/proxy"
)

const noGatewayActionMessage = "no running InferYard local gateway or standalone OpenAI-compatible server found; start a model in InferYard Studio or pass --gateway <url>"

var errNoRunningGateway = errors.New(noGatewayActionMessage)

type resolvedGateway struct {
	Info       clientconnect.GatewayInfo
	Source     string
	Upstream   string
	ProxyToken string
	Close      func()
}

func resolveLaunchGateway(
	ctx context.Context,
	deps launchDeps,
	explicitURL string,
	conn clientconnect.Connector,
	needProxy bool,
) (resolvedGateway, error) {
	if err := ctx.Err(); err != nil {
		return resolvedGateway{}, err
	}

	if trimmed := strings.TrimSpace(explicitURL); trimmed != "" {
		gw, err := deps.probeGateway(ctx, trimmed)
		if err != nil {
			return resolvedGateway{
				Info:   clientconnect.GatewayInfo{Running: false, Error: err.Error()},
				Source: "explicit",
			}, err
		}
		res := resolvedGateway{Info: gw, Source: "explicit", Upstream: gw.BaseURL}
		if needProxy && needsResponsesBridge(res, conn) {
			if pErr := attachResponsesBridgeProxy(ctx, deps, &res); pErr != nil {
				return resolvedGateway{}, pErr
			}
		}
		return res, nil
	}

	if gw, err := deps.probeGateway(ctx, ""); err == nil && gw.Running {
		return resolvedGateway{Info: gw, Source: "studio", Upstream: gw.BaseURL}, nil
	}
	if err := ctx.Err(); err != nil {
		return resolvedGateway{}, err
	}

	if deps.discoverServices != nil {
		execRes, err := deps.discoverServices(ctx)
		if ctx.Err() != nil {
			return resolvedGateway{}, ctx.Err()
		}
		if err == nil && execRes != nil {
			if sd, tErr := execRes.TypedResult(); tErr == nil {
				if ep, ok := selectDiscoveredEndpoint(sd); ok {
					gw := gatewayInfoFromEndpoint(ep)
					if gw.ContextWindow <= 0 {
						if probed, pErr := clientconnect.ProbeLocalGateway(ctx, ep.URL); pErr == nil {
							mergeProbedContextWindow(&gw, probed)
						}
					}
					res := resolvedGateway{
						Info:     gw,
						Source:   "discovered",
						Upstream: ep.URL,
					}
					if needProxy && needsResponsesBridge(res, conn) {
						if pErr := attachResponsesBridgeProxy(ctx, deps, &res); pErr != nil {
							return resolvedGateway{}, pErr
						}
					}
					return res, nil
				}
			}
		}
	}

	return resolvedGateway{
		Info: clientconnect.GatewayInfo{
			Running: false,
			Error:   noGatewayActionMessage,
		},
		Source: "offline",
	}, errNoRunningGateway
}

func needsResponsesBridge(res resolvedGateway, conn clientconnect.Connector) bool {
	if conn == nil || conn.Meta().WireAPI != clientconnect.WireAPIResponses {
		return false
	}
	if res.Source == "discovered" {
		return true
	}
	return res.Source == "explicit" && !res.Info.IsInferYardGateway
}

func mergeProbedContextWindow(dst *clientconnect.GatewayInfo, probed clientconnect.GatewayInfo) {
	if dst == nil {
		return
	}
	byID := make(map[string]int64, len(probed.Routes))
	for _, r := range probed.Routes {
		if r.ContextWindow > 0 {
			if id := strings.TrimSpace(r.ModelID); id != "" {
				byID[id] = r.ContextWindow
			}
			if up := strings.TrimSpace(r.UpstreamModel); up != "" {
				byID[up] = r.ContextWindow
			}
		}
	}
	for i := range dst.Routes {
		if dst.Routes[i].ContextWindow <= 0 {
			if cw := byID[strings.TrimSpace(dst.Routes[i].ModelID)]; cw > 0 {
				dst.Routes[i].ContextWindow = cw
			}
		}
	}
	if dst.ContextWindow <= 0 {
		for _, r := range dst.Routes {
			if r.IsCurrent && r.ContextWindow > 0 {
				dst.ContextWindow = r.ContextWindow
				break
			}
		}
	}
	if dst.ContextWindow <= 0 && probed.ContextWindow > 0 {
		dst.ContextWindow = probed.ContextWindow
	}
}

func attachResponsesBridgeProxy(ctx context.Context, deps launchDeps, res *resolvedGateway) error {
	if res == nil || res.Close != nil {
		return nil
	}
	upstream := cmp.Or(strings.TrimSpace(res.Upstream), strings.TrimSpace(res.Info.BaseURL))
	if upstream == "" {
		return errors.New("cannot start Responses API bridge: empty upstream URL")
	}
	srv, err := deps.startProxy(ctx, proxy.Config{
		UpstreamBaseURL: upstream,
	})
	if err != nil {
		return fmt.Errorf("start local Responses API bridge for %s: %w", upstream, err)
	}
	res.Info.BaseURL = srv.BaseURL()
	res.ProxyToken = srv.AuthToken()
	res.Close = func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Close(closeCtx)
	}
	return nil
}

func selectDiscoveredEndpoint(sd platforms.ServiceDiscovery) (platforms.DiscoveredEndpoint, bool) {
	var best platforms.DiscoveredEndpoint
	bestScore := -1
	for _, svc := range sd.Services {
		for _, ep := range svc.Endpoints {
			if strings.TrimSpace(ep.URL) == "" || len(ep.Models) == 0 {
				continue
			}
			score := 0
			if ep.Loaded != nil && *ep.Loaded {
				score += 4
			}
			if ep.Health != nil && *ep.Health == "2xx" {
				score += 2
			}
			if !ep.AmbiguousListener {
				score += 1
			}
			if score > bestScore {
				best = ep
				bestScore = score
			}
		}
	}
	return best, bestScore >= 0
}

func gatewayInfoFromEndpoint(ep platforms.DiscoveredEndpoint) clientconnect.GatewayInfo {
	base := strings.TrimRight(strings.TrimSpace(ep.URL), "/")
	if base != "" && !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	routes := make([]clientconnect.GatewayRoute, 0, len(ep.Models))
	seen := make(map[string]struct{}, len(ep.Models))
	for _, rawID := range ep.Models {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		routes = append(routes, clientconnect.GatewayRoute{
			ModelID:       id,
			UpstreamModel: id,
			IsCurrent:     len(routes) == 0,
		})
	}
	currentModel := clientconnect.DefaultCurrentModel
	if len(routes) > 0 {
		currentModel = routes[0].ModelID
	}
	return clientconnect.GatewayInfo{
		BaseURL:      base,
		Running:      true,
		CurrentModel: currentModel,
		Routes:       routes,
	}
}

func detectAllClients(ctx context.Context, conns []clientconnect.Connector, gw clientconnect.GatewayInfo) []clientconnect.ClientStatus {
	statuses := make([]clientconnect.ClientStatus, len(conns))
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Add(1)
		go func(idx int, conn clientconnect.Connector) {
			defer wg.Done()
			statuses[idx] = conn.Detect(ctx, gw)
		}(i, c)
	}
	wg.Wait()
	return statuses
}

func mergeLaunchEnv(base, unset []string, overrides map[string]string, goos string) []string {
	sameKey := func(a, b string) bool {
		return (goos == "windows" && strings.EqualFold(a, b)) || a == b
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, cur := range base {
		if curKey, _, ok := strings.Cut(cur, "="); ok && slices.ContainsFunc(unset, func(u string) bool { return sameKey(curKey, u) }) {
			continue
		}
		out = append(out, cur)
	}
	for _, k := range slices.Sorted(maps.Keys(overrides)) {
		entry := k + "=" + overrides[k]
		idx := slices.IndexFunc(out, func(cur string) bool {
			curKey, _, ok := strings.Cut(cur, "=")
			return ok && sameKey(curKey, k)
		})
		if idx >= 0 {
			out[idx] = entry
		} else {
			out = append(out, entry)
		}
	}
	return out
}

func defaultExecClient(
	ctx context.Context,
	plan clientconnect.LaunchPlan,
	env []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) (int, error) {
	if ctx != nil && ctx.Err() != nil {
		return exitInterrupted, ctx.Err()
	}
	cmd := exec.Command(plan.Binary, plan.Args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = env
	if wd := strings.TrimSpace(plan.WorkDir); wd != "" {
		cmd.Dir = wd
	}
	if err := cmd.Start(); err != nil {
		return exitError, err
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}

	var waitErr error
	interrupted := false
	for {
		select {
		case waitErr = <-waitDone:
			goto done
		case sig := <-sigCh:
			interrupted = true
			if sig == syscall.SIGTERM && cmd.Process != nil {
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
		case <-ctxDone:
			ctxDone = nil
			interrupted = true
			if cmd.Process != nil {
				_ = cmd.Process.Signal(os.Interrupt)
			}
		}
	}

done:
	if waitErr == nil {
		return exitOK, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		type signaledStatus interface {
			Signaled() bool
		}
		if ws, ok := exitErr.Sys().(signaledStatus); ok && ws.Signaled() {
			return exitInterrupted, nil
		}
		if code := exitErr.ExitCode(); code >= 0 {
			return code, nil
		}
		return exitInterrupted, nil
	}
	if interrupted {
		return exitInterrupted, nil
	}
	return exitError, waitErr
}
