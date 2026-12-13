package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ExclusivityExclusive      = "exclusive"
	ExclusivityExternal       = "external"
	ExclusivityUnknown        = "unknown"
	exclusivityProbeTimeout   = 2 * time.Second
	maxExclusivityDetailConns = 32
)

type ExternalConnDetail struct {
	PID      int    `json:"pid,omitempty"`
	Command  string `json:"command,omitempty"`
	Address  string `json:"address,omitempty"`
	Excluded bool   `json:"excluded,omitempty"`
}

type ExternalConnProbe struct {
	Status      string               `json:"status"`
	Clients     []string             `json:"clients,omitempty"`
	Count       int                  `json:"count,omitempty"`
	Port        int                  `json:"port,omitempty"`
	SelfPID     int                  `json:"self_pid,omitempty"`
	ExcludePIDs []int                `json:"exclude_pids,omitempty"`
	Connections []ExternalConnDetail `json:"connections,omitempty"`
}

type lsofExecFunc func(ctx context.Context, port int) (stdout, stderr []byte, exitCode int, err error)

var (
	lsofRunner         lsofExecFunc = runLsofEstablished
	probePortFunc                   = probePortWithLsof
	descendantPIDsFunc              = descendantPIDsOf
	lookupLsofOnce                  = sync.OnceValues(func() (string, error) { return exec.LookPath("lsof") })
)

func ProbePortExternalConnections(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
	if port <= 0 || port > 65535 {
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	return probePortFunc(ctx, port, excludePIDs)
}

func probePortWithLsof(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
	if runtime.GOOS == "windows" {
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	if (ctx == nil || ctx.Err() == nil) && lsofRunner != nil && reflect.ValueOf(lsofRunner).Pointer() == reflect.ValueOf(runLsofEstablished).Pointer() {
		if fast, ok := probeServerPortIdleNative(port, excludePIDs); ok {
			return fast
		}
	}
	return probePortUsingRunner(ctx, port, excludePIDs, lsofRunner)
}

func probePortUsingRunner(ctx context.Context, port int, excludePIDs []int, runner lsofExecFunc) ExternalConnProbe {
	unknown := ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	if port <= 0 || port > 65535 || runner == nil {
		return unknown
	}
	probeCtx, cancel := context.WithTimeout(cmp.Or[context.Context](ctx, context.Background()), exclusivityProbeTimeout)
	defer cancel()

	stdout, stderr, exitCode, err := runner(probeCtx, port)
	if err != nil {
		if probeCtx.Err() != nil || errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return unknown
		}
		if exitCode == 1 && len(bytes.TrimSpace(stdout)) == 0 && len(bytes.TrimSpace(stderr)) == 0 {
			return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}
		}
		return unknown
	}
	if exitCode != 0 {
		return unknown
	}

	selfPID := os.Getpid()
	exclude := make(map[int]bool, len(excludePIDs)+4)
	exclude[selfPID] = true
	serverPIDs := make(map[int]bool, len(excludePIDs))
	for _, pid := range excludePIDs {
		if pid > 0 {
			exclude[pid] = true
			serverPIDs[pid] = true
		}
	}
	sockets := parseLsofEstablishedSockets(stdout)
	clients, matched, hasUnexcluded := classifyLsofEstablished(sockets, port, exclude, serverPIDs)
	if len(clients) > 0 && descendantPIDsFunc != nil && hasUnexcluded {
		for _, pid := range descendantPIDsFunc(selfPID) {
			if pid > 0 {
				exclude[pid] = true
			}
		}
		clients, matched, _ = classifyLsofEstablished(sockets, port, exclude, serverPIDs)
	}
	if len(clients) > 0 {
		return ExternalConnProbe{
			Status:      ExclusivityExternal,
			Clients:     clients,
			Count:       len(clients),
			Port:        port,
			SelfPID:     selfPID,
			ExcludePIDs: sortedExcludePIDs(exclude),
			Connections: matched,
		}
	}
	return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}
}

func sortedExcludePIDs(exclude map[int]bool) []int {
	if len(exclude) == 0 {
		return nil
	}
	pids := make([]int, 0, len(exclude))
	for pid, ok := range exclude {
		if ok && pid > 0 {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids
}

type lsofEstablishedSocket struct {
	pid        int
	cmd        string
	address    string
	localHost  string
	localPort  int
	remoteHost string
	remotePort int
	hasPair    bool
}

func parseLsofEstablishedSockets(output []byte) []lsofEstablishedSocket {
	var sockets []lsofEstablishedSocket
	currentPID, currentCmd := 0, ""
	sawAddress := false
	flush := func() {
		if currentPID > 0 && !sawAddress {
			sockets = append(sockets, lsofEstablishedSocket{pid: currentPID, cmd: currentCmd})
		}
	}
	for _, rawLine := range strings.Split(string(output), "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			flush()
			if pid, err := strconv.Atoi(strings.TrimSpace(line[1:])); err == nil && pid > 0 {
				currentPID = pid
			} else {
				currentPID = 0
			}
			currentCmd = ""
			sawAddress = false
		case 'c':
			if currentPID > 0 {
				currentCmd = unescapeLsofField(strings.TrimSpace(line[1:]))
			}
		case 'n':
			if currentPID > 0 {
				sawAddress = true
				addr := strings.TrimSpace(line[1:])
				s := lsofEstablishedSocket{pid: currentPID, cmd: currentCmd, address: addr}
				s.localHost, s.localPort, s.remoteHost, s.remotePort, s.hasPair = parseLsofEndpointPair(addr)
				sockets = append(sockets, s)
			}
		}
	}
	flush()
	return sockets
}

func parseLsofEndpointPair(networkName string) (localHost string, localPort int, remoteHost string, remotePort int, ok bool) {
	localRaw, remoteRaw, hasArrow := strings.Cut(strings.TrimSpace(networkName), "->")
	if !hasArrow {
		return "", 0, "", 0, false
	}
	lh, lp, lok := parseLsofHostPort(localRaw)
	rh, rp, rok := parseLsofHostPort(remoteRaw)
	if !lok || !rok {
		return "", 0, "", 0, false
	}
	return lh, lp, rh, rp, true
}

func parseLsofHostPort(raw string) (string, int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", 0, false
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", 0, false
	}
	port, err := strconv.Atoi(strings.TrimSpace(portStr))
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, false
	}
	host = normalizeLsofHost(host)
	if host == "" {
		return "", 0, false
	}
	return host, port, true
}

func normalizeLsofHost(raw string) string {
	host := strings.Trim(strings.TrimSpace(raw), "[]")
	if zoneIdx := strings.IndexByte(host, '%'); zoneIdx > 0 {
		host = host[:zoneIdx]
	}
	if host == "" {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

func isLsofLoopbackHost(host string) bool {
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func classifyLsofEstablished(sockets []lsofEstablishedSocket, port int, exclude, serverPIDs map[int]bool) ([]string, []ExternalConnDetail, bool) {
	serverLocalHosts := map[string]bool{}
	isServer := func(pid int) bool {
		if serverPIDs != nil {
			return serverPIDs[pid]
		}
		return exclude[pid]
	}
	for _, s := range sockets {
		if s.hasPair && isServer(s.pid) && (port <= 0 || s.localPort == port) && s.localHost != "" {
			serverLocalHosts[s.localHost] = true
		}
	}

	byPID, remoteHosts := map[int]string{}, map[string]bool{}
	var details []ExternalConnDetail
	hasUnexcluded := false
	addDetail := func(s lsofEstablishedSocket, excluded bool) {
		if len(details) >= maxExclusivityDetailConns {
			return
		}
		details = append(details, ExternalConnDetail{
			PID:      s.pid,
			Command:  s.cmd,
			Address:  s.address,
			Excluded: excluded,
		})
	}
	for _, s := range sockets {
		if s.pid <= 0 {
			continue
		}
		if exclude[s.pid] {
			if s.hasPair && isServer(s.pid) && (port <= 0 || s.localPort == port) {
				if host, nonLoopback := nonLoopbackRemoteHost(s.address); nonLoopback {
					remoteHosts[host] = true
					addDetail(s, true)
					continue
				}
			}
			if port <= 0 || !s.hasPair || s.localPort == port || s.remotePort == port {
				if !s.hasPair || isLsofLoopbackHost(s.localHost) || isLsofLoopbackHost(s.remoteHost) {
					addDetail(s, true)
				}
			}
			continue
		}
		if port > 0 {
			if !s.hasPair || s.remotePort != port || (!isLsofLoopbackHost(s.remoteHost) && !serverLocalHosts[s.remoteHost]) {
				continue
			}
		}
		hasUnexcluded = true
		if byPID[s.pid] == "" {
			byPID[s.pid] = s.cmd
		}
		addDetail(s, false)
	}
	if len(byPID) == 0 && len(remoteHosts) == 0 {
		return nil, nil, false
	}
	pids := make([]int, 0, len(byPID))
	for pid := range byPID {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	clients := make([]string, 0, len(pids)+len(remoteHosts))
	for _, pid := range pids {
		if name := strings.TrimSpace(byPID[pid]); name == "" {
			clients = append(clients, fmt.Sprintf("PID %d", pid))
		} else {
			clients = append(clients, fmt.Sprintf("%s (PID %d)", name, pid))
		}
	}
	if len(remoteHosts) > 0 {
		hosts := make([]string, 0, len(remoteHosts))
		for host := range remoteHosts {
			hosts = append(hosts, host)
		}
		sort.Strings(hosts)
		for _, host := range hosts {
			clients = append(clients, fmt.Sprintf("LAN (%s)", host))
		}
	}
	return clients, details, hasUnexcluded
}

func runLsofEstablished(ctx context.Context, port int) ([]byte, []byte, int, error) {
	lsofPath, err := lookupLsofOnce()
	if err != nil {
		return nil, nil, -1, err
	}
	cmd := exec.CommandContext(ctx, lsofPath, "-nP", fmt.Sprintf("-iTCP:%d", port), "-sTCP:ESTABLISHED", "-F", "pcn")
	var stdout, stderr boundedProcessOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err = cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return stdout.Bytes(), stderr.Bytes(), exitErr.ExitCode(), err
		}
		return stdout.Bytes(), stderr.Bytes(), -1, err
	}
	return stdout.Bytes(), stderr.Bytes(), 0, nil
}

func parseLsofEstablished(output []byte, exclude map[int]bool) []string {
	clients, _, _ := classifyLsofEstablished(parseLsofEstablishedSockets(output), 0, exclude, nil)
	return clients
}

func nonLoopbackRemoteHost(networkName string) (string, bool) {
	_, remote, ok := strings.Cut(strings.TrimSpace(networkName), "->")
	if !ok {
		return "", false
	}
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return "", false
	}
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	host = normalizeLsofHost(host)
	if host == "" || host == "*" || isLsofLoopbackHost(host) {
		return "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() {
			return "", false
		}
		return ip.String(), true
	}
	return host, true
}

func unescapeLsofField(s string) string {
	if !strings.Contains(s, `\x`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if i+3 < len(s) && s[i] == '\\' && s[i+1] == 'x' {
			if val, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(val))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (s *Service) ProbeServiceConnections(ctx context.Context, serviceID string) ExternalConnProbe {
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	s.mu.Lock()
	entry := s.findManagedEntryLocked(id)
	if entry == nil {
		s.mu.Unlock()
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	port, exclude := cmp.Or(entry.state.Port, portFromEndpoint(entry.state.Endpoint)), entryProcessPIDsLocked(entry)
	s.mu.Unlock()
	if port <= 0 {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	return ProbePortExternalConnections(ctx, port, exclude)
}

func (s *Service) ProbeEndpointConnections(ctx context.Context, endpoint string, extraExcludePIDs ...int) ExternalConnProbe {
	port := portFromEndpoint(endpoint)
	if port <= 0 {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	exclude := s.managedPIDsOnPort(port)
	for _, pid := range extraExcludePIDs {
		if pid > 0 {
			exclude = append(exclude, pid)
		}
	}
	return ProbePortExternalConnections(ctx, port, exclude)
}

func (s *Service) managedPIDsOnPort(port int) []int {
	if port <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var pids []int
	s.forEachActiveEntryLocked(func(e *engineEntry) {
		if entryEffectivePort(e) == port {
			pids = append(pids, entryProcessPIDsLocked(e)...)
		}
	})
	return pids
}
