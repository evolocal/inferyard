package remotenode

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/redaction"
	"inferyard/internal/supervisor"
)

const (
	defaultServicePortStart    = 48857
	defaultReadyTimeout        = 180 * time.Second
	defaultProbeInterval       = 75 * time.Millisecond
	defaultAdoptedInterval     = 2 * time.Second
	preloadFailureReasonPrefix = supervisor.PreloadFailureReasonPrefix
)

var loopbackProbeTransport = &http.Transport{
	Proxy:               nil,
	DisableKeepAlives:   false,
	MaxIdleConns:        4,
	MaxIdleConnsPerHost: 2,
	IdleConnTimeout:     5 * time.Second,
	TLSHandshakeTimeout: 2 * time.Second,
}

var loopbackProbeClient = &http.Client{
	Transport: loopbackProbeTransport,
}

func isServicePortAvailable(port int, lanAccess bool) bool {
	hosts := []string{"127.0.0.1"}
	if lanAccess {
		hosts = []string{"127.0.0.1", "0.0.0.0"}
	}
	for _, host := range hosts {
		ln, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", host, port))
		if err != nil {
			return false
		}
		_ = ln.Close()
	}
	return true
}

func servicePortStart() int {
	if raw := strings.TrimSpace(os.Getenv("INFERYARD_SERVICE_PORT_START")); raw != "" {
		if port, err := strconv.Atoi(raw); err == nil && port >= 1024 && port <= 65535 {
			return port
		}
	}
	return defaultServicePortStart
}

func allocateServicePort(reserved map[int]struct{}, lanAccess bool) (int, error) {
	for port := servicePortStart(); port <= 65535; port++ {
		if _, used := reserved[port]; used {
			continue
		}
		if isServicePortAvailable(port, lanAccess) {
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func loopbackPortEndpoint(port int) string {
	if port <= 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

func supportsGracefulUnload(family string) bool {
	return supervisor.SupportsGracefulUnload(family)
}

func unloadEngineService(ctx context.Context, family string, port int) bool {
	return unloadEngineServiceWithExit(ctx, family, port, nil)
}

func unloadEngineServiceWithExit(ctx context.Context, family string, port int, exitedCh <-chan struct{}) bool {
	return supervisor.UnloadEngine(ctx, family, loopbackPortEndpoint(port), exitedCh)
}

func unloadStrataService(ctx context.Context, port int) bool {
	return unloadEngineService(ctx, "strata", port)
}

func probeServedModelOnce(ctx context.Context, port int, timeout time.Duration) string {
	return supervisor.ProbeServedModel(ctx, loopbackProbeClient, loopbackPortEndpoint(port), timeout)
}

func probeServiceDetailed(ctx context.Context, port int, timeout time.Duration) (bool, string, string) {
	res := supervisor.ProbeHealth(ctx, loopbackProbeClient, supervisor.HealthProbeOptions{
		Endpoint:            loopbackPortEndpoint(port),
		AllowModelsFallback: true,
		FetchServedModel:    true,
		Timeout:             timeout,
	})
	return res.Ready, res.ServedModel, res.FatalErr
}

func probeServiceOnce(ctx context.Context, port int, timeout time.Duration) (bool, string) {
	ready, served, _ := probeServiceDetailed(ctx, port, timeout)
	return ready, served
}

func waitForServiceReady(
	ctx context.Context,
	port int,
	isAlive func() bool,
	timeout time.Duration,
	interval time.Duration,
) (bool, string, string) {
	return waitForServiceReadyWithExit(ctx, port, isAlive, nil, timeout, interval)
}

func waitForServiceReadyWithExit(
	ctx context.Context,
	port int,
	isAlive func() bool,
	exitedCh <-chan struct{},
	timeout time.Duration,
	interval time.Duration,
) (bool, string, string) {
	return supervisor.WaitForReady(ctx, loopbackProbeClient, supervisor.WaitReadyOptions{
		Endpoint:            loopbackPortEndpoint(port),
		Timeout:             timeout,
		Interval:            interval,
		AllowModelsFallback: true,
		FetchServedModel:    true,
		IsAlive:             isAlive,
		ExitedCh:            exitedCh,
	})
}

func sanitizeDiagnosticLine(raw string, limit int) string {
	return redaction.SanitizeText(raw, limit, true)
}

func sanitizedLogTail(logPath string, maxLines int) []string {
	if logPath == "" || maxLines <= 0 {
		return nil
	}
	raw, err := readLogTail(logPath, defaultServiceLogLimitBytes)
	if err != nil || raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > 80 {
		lines = lines[len(lines)-80:]
	}
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		sanitized := sanitizeDiagnosticLine(line, 512)
		if sanitized == "" {
			continue
		}
		cleaned = append(cleaned, sanitized)
	}
	if len(cleaned) > maxLines {
		cleaned = cleaned[len(cleaned)-maxLines:]
	}
	return cleaned
}
