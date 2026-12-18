package core

import (
	"net"
	"net/netip"
	"os"
	"strconv"
	"time"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core/proctree"
)

type nativeConnKey struct {
	is6  bool
	port int
}

var (
	listProcessTreeTCPSocketsFunc   = platforms.ListProcessTreeTCPSockets
	findLoopbackTCPClientOwnersFunc = platforms.FindLoopbackTCPClientOwners
)

func formatNativeTCPPair(localIP netip.Addr, localPort int, remoteIP netip.Addr, remotePort int) string {
	lhost := ""
	if localIP.IsValid() {
		lhost = localIP.Unmap().String()
	}
	rhost := ""
	if remoteIP.IsValid() {
		rhost = remoteIP.Unmap().String()
	}
	return net.JoinHostPort(lhost, strconv.Itoa(localPort)) + "->" + net.JoinHostPort(rhost, strconv.Itoa(remotePort))
}

func filterServerPortSockets(socks []platforms.TCPSocket, port int) (sawListen bool, established []platforms.TCPSocket) {
	for _, s := range socks {
		if s.LocalPort != port {
			continue
		}
		switch s.State {
		case platforms.TCPSocketListen:
			sawListen = true
		case platforms.TCPSocketEstablished:
			if s.RemotePort > 0 && s.RemoteIP.IsValid() {
				established = append(established, s)
			}
		}
	}
	return sawListen, established
}

func collectOwnClientPortsNative(pids []int, port int, dst map[nativeConnKey]bool) error {
	if len(pids) == 0 {
		return nil
	}
	socks, err := listProcessTreeTCPSocketsFunc(pids)
	if err != nil {
		return err
	}
	for _, s := range socks {
		if s.State == platforms.TCPSocketEstablished && s.RemotePort == port && platforms.IsLoopbackAddr(s.RemoteIP) {
			dst[nativeConnKey{is6: s.RemoteIP.Unmap().Is6(), port: s.LocalPort}] = true
		}
	}
	return nil
}

func classifyServerSocketsNative(established []platforms.TCPSocket, own map[nativeConnKey]bool) (lanConns, unmatchedLoopback []platforms.TCPSocket) {
	for _, c := range established {
		if !platforms.IsLoopbackAddr(c.RemoteIP) {
			if !c.RemoteIP.Unmap().IsUnspecified() {
				lanConns = append(lanConns, c)
			}
			continue
		}
		if !own[nativeConnKey{is6: c.RemoteIP.Unmap().Is6(), port: c.RemotePort}] {
			unmatchedLoopback = append(unmatchedLoopback, c)
		}
	}
	return lanConns, unmatchedLoopback
}

func expandDescendantPIDs(selfPID int, exclude map[int]bool, existingPIDs []int) ([]int, []int) {
	if descendantPIDsFunc == nil {
		return existingPIDs, nil
	}
	var added []int
	for _, pid := range descendantPIDsFunc(selfPID) {
		if pid > 0 && !exclude[pid] {
			exclude[pid] = true
			added = append(added, pid)
		}
	}
	if len(added) == 0 {
		return existingPIDs, nil
	}
	return append(existingPIDs, added...), added
}

func buildNativeExternalProbe(
	port, selfPID int,
	exclude map[int]bool,
	lanConns, unmatchedLoopback []platforms.TCPSocket,
	owners []platforms.LoopbackClientOwner,
) ExternalConnProbe {
	byPID := map[int]string{}
	remoteHosts := map[string]bool{}
	var details []ExternalConnDetail

	for _, o := range owners {
		if o.PID > 0 && byPID[o.PID] == "" {
			byPID[o.PID] = o.Command
		}
		if len(details) < maxExclusivityDetailConns {
			details = append(details, ExternalConnDetail{
				PID:      o.PID,
				Command:  o.Command,
				Address:  formatNativeTCPPair(o.LocalIP, o.LocalPort, o.RemoteIP, o.RemotePort),
				Excluded: false,
			})
		}
	}
	for _, c := range lanConns {
		host := c.RemoteIP.Unmap().String()
		remoteHosts[host] = true
		if len(details) < maxExclusivityDetailConns {
			details = append(details, ExternalConnDetail{
				PID:      c.PID,
				Address:  formatNativeTCPPair(c.LocalIP, c.LocalPort, c.RemoteIP, c.RemotePort),
				Excluded: true,
			})
		}
	}
	clients := formatDetectedClients(byPID, remoteHosts)
	if len(clients) == 0 && len(unmatchedLoopback) > 0 {
		for _, c := range unmatchedLoopback {
			addr := formatNativeTCPPair(c.LocalIP, c.LocalPort, c.RemoteIP, c.RemotePort)
			if len(details) < maxExclusivityDetailConns {
				details = append(details, ExternalConnDetail{PID: c.PID, Address: addr, Excluded: false})
			}
			clients = append(clients, net.JoinHostPort(c.RemoteIP.Unmap().String(), strconv.Itoa(c.RemotePort)))
		}
	}
	return ExternalConnProbe{
		Status:      ExclusivityExternal,
		DetectedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		Clients:     clients,
		Count:       len(clients),
		Port:        port,
		SelfPID:     selfPID,
		ExcludePIDs: sortedExcludePIDs(exclude),
		Connections: details,
	}
}

// probeServerPortNative checks TCP exclusivity for serverPIDs on port via native
// OS APIs (libproc on macOS, /proc/net/tcp on Linux, GetExtendedTcpTable on Windows).
// Returns (probe, resolved, needsAttrFallback):
//   - resolved=true means probe is authoritative without spawning lsof.
//   - needsAttrFallback=true means native detection already proved an external loopback peer
//     exists, so probe holds the native External result if lsof attribution is unavailable.
func probeServerPortNative(port int, excludePIDs []int) (ExternalConnProbe, bool, bool) {
	if port <= 0 || port > 65535 || len(excludePIDs) == 0 {
		return ExternalConnProbe{}, false, false
	}
	serverPIDs := proctree.UniquePositivePIDs(excludePIDs)
	if len(serverPIDs) == 0 {
		return ExternalConnProbe{}, false, false
	}
	socks, err := listProcessTreeTCPSocketsFunc(serverPIDs)
	if err != nil {
		return ExternalConnProbe{}, false, false
	}
	sawListen, established := filterServerPortSockets(socks, port)
	if len(established) == 0 {
		if !sawListen {
			return ExternalConnProbe{}, false, false
		}
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, true, false
	}

	selfPID := os.Getpid()
	exclude, _ := buildProbeExclusions(selfPID, serverPIDs)
	ownPIDs := proctree.UniquePositivePIDs(append([]int{selfPID}, serverPIDs...))
	ownPorts := map[nativeConnKey]bool{}
	if err := collectOwnClientPortsNative(ownPIDs, port, ownPorts); err != nil {
		return ExternalConnProbe{}, false, false
	}

	lanConns, unmatchedLoopback := classifyServerSocketsNative(established, ownPorts)
	if len(unmatchedLoopback) > 0 {
		var descPIDs []int
		ownPIDs, descPIDs = expandDescendantPIDs(selfPID, exclude, ownPIDs)
		if len(descPIDs) > 0 {
			_ = collectOwnClientPortsNative(descPIDs, port, ownPorts)
			lanConns, unmatchedLoopback = classifyServerSocketsNative(established, ownPorts)
		}
	}
	if len(lanConns) == 0 && len(unmatchedLoopback) == 0 {
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, true, false
	}

	// Re-check once to avoid false positives from short-lived own HTTP connections closing mid-probe.
	if len(unmatchedLoopback) > 0 {
		socks2, err2 := listProcessTreeTCPSocketsFunc(serverPIDs)
		err3 := collectOwnClientPortsNative(ownPIDs, port, ownPorts)
		if err2 == nil && err3 == nil {
			_, established2 := filterServerPortSockets(socks2, port)
			lanConns, unmatchedLoopback = classifyServerSocketsNative(established2, ownPorts)
			if len(lanConns) == 0 && len(unmatchedLoopback) == 0 {
				return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, true, false
			}
		}
	}

	var owners []platforms.LoopbackClientOwner
	allLoopbackAttributed := len(unmatchedLoopback) == 0
	if len(unmatchedLoopback) > 0 {
		wantPorts := make(map[int]bool, len(unmatchedLoopback))
		for _, c := range unmatchedLoopback {
			wantPorts[c.RemotePort] = true
		}
		owners, allLoopbackAttributed = findLoopbackTCPClientOwnersFunc(port, wantPorts, exclude)
	}

	nativeProbe := buildNativeExternalProbe(port, selfPID, exclude, lanConns, unmatchedLoopback, owners)
	if allLoopbackAttributed {
		return nativeProbe, true, false
	}
	return nativeProbe, false, true
}
