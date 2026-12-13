package core

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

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
			currentPID = parsePositivePID(line[1:])
			currentCmd, sawAddress = "", false
		case 'c':
			if currentPID > 0 {
				currentCmd = unescapeLsofField(strings.TrimSpace(line[1:]))
			}
		case 'n':
			if currentPID > 0 {
				sawAddress = true
				sockets = append(sockets, buildLsofSocket(currentPID, currentCmd, line[1:]))
			}
		}
	}
	flush()
	return sockets
}

func parsePositivePID(raw string) int {
	if pid, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && pid > 0 {
		return pid
	}
	return 0
}

func buildLsofSocket(pid int, cmd, rawAddr string) lsofEstablishedSocket {
	addr := strings.TrimSpace(rawAddr)
	s := lsofEstablishedSocket{pid: pid, cmd: cmd, address: addr}
	s.localHost, s.localPort, s.remoteHost, s.remotePort, s.hasPair = parseLsofEndpointPair(addr)
	return s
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

func isServerSocketPID(pid int, exclude, serverPIDs map[int]bool) bool {
	if serverPIDs != nil {
		return serverPIDs[pid]
	}
	return exclude[pid]
}

func collectServerLocalHosts(sockets []lsofEstablishedSocket, port int, exclude, serverPIDs map[int]bool) map[string]bool {
	hosts := map[string]bool{}
	for _, s := range sockets {
		if !s.hasPair || !isServerSocketPID(s.pid, exclude, serverPIDs) || s.localHost == "" {
			continue
		}
		if port <= 0 || s.localPort == port {
			hosts[s.localHost] = true
		}
	}
	return hosts
}

func classifyExcludedSocket(s lsofEstablishedSocket, port int, isServer bool) (remoteHost string, includeDetail bool) {
	if isServer && s.hasPair && (port <= 0 || s.localPort == port) {
		if host, nonLoopback := nonLoopbackRemoteHost(s.address); nonLoopback {
			return host, true
		}
	}
	return "", isExcludedSocketDetail(s, port)
}

func isExcludedSocketDetail(s lsofEstablishedSocket, port int) bool {
	if !s.hasPair {
		return true
	}
	if port > 0 && s.localPort != port && s.remotePort != port {
		return false
	}
	return isLsofLoopbackHost(s.localHost) || isLsofLoopbackHost(s.remoteHost)
}

func matchesExternalClientSocket(s lsofEstablishedSocket, port int, serverLocalHosts map[string]bool) bool {
	if port <= 0 {
		return true
	}
	if !s.hasPair || s.remotePort != port {
		return false
	}
	if len(serverLocalHosts) > 0 {
		return serverLocalHosts[s.remoteHost]
	}
	return isLsofLoopbackHost(s.remoteHost)
}

func appendCappedDetail(dst []ExternalConnDetail, s lsofEstablishedSocket, excluded bool) []ExternalConnDetail {
	if len(dst) >= maxExclusivityDetailConns {
		return dst
	}
	return append(dst, ExternalConnDetail{PID: s.pid, Command: s.cmd, Address: s.address, Excluded: excluded})
}

func mergeConnectionDetails(primary, secondary []ExternalConnDetail) []ExternalConnDetail {
	if len(primary) >= maxExclusivityDetailConns {
		return primary[:maxExclusivityDetailConns]
	}
	rem := min(maxExclusivityDetailConns-len(primary), len(secondary))
	out := make([]ExternalConnDetail, 0, len(primary)+rem)
	out = append(out, primary...)
	out = append(out, secondary[:rem]...)
	return out
}

func classifyLsofEstablished(sockets []lsofEstablishedSocket, port int, exclude, serverPIDs map[int]bool) ([]string, []ExternalConnDetail, bool) {
	serverLocalHosts := collectServerLocalHosts(sockets, port, exclude, serverPIDs)
	byPID, remoteHosts := map[int]string{}, map[string]bool{}
	var triggerDetails, contextDetails []ExternalConnDetail
	hasUnexcluded := false
	for _, s := range sockets {
		if s.pid <= 0 {
			continue
		}
		if exclude[s.pid] {
			host, keep := classifyExcludedSocket(s, port, isServerSocketPID(s.pid, exclude, serverPIDs))
			if host != "" {
				remoteHosts[host] = true
				triggerDetails = appendCappedDetail(triggerDetails, s, true)
			} else if keep {
				contextDetails = appendCappedDetail(contextDetails, s, true)
			}
			continue
		}
		if !matchesExternalClientSocket(s, port, serverLocalHosts) {
			continue
		}
		hasUnexcluded = true
		if byPID[s.pid] == "" {
			byPID[s.pid] = s.cmd
		}
		triggerDetails = appendCappedDetail(triggerDetails, s, false)
	}
	clients := formatDetectedClients(byPID, remoteHosts)
	if len(clients) == 0 {
		return nil, nil, false
	}
	return clients, mergeConnectionDetails(triggerDetails, contextDetails), hasUnexcluded
}

func formatDetectedClients(byPID map[int]string, remoteHosts map[string]bool) []string {
	if len(byPID) == 0 && len(remoteHosts) == 0 {
		return nil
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
	hosts := make([]string, 0, len(remoteHosts))
	for host := range remoteHosts {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		clients = append(clients, fmt.Sprintf("LAN (%s)", host))
	}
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
