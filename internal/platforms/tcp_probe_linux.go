//go:build linux

package platforms

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ListProcessTreeTCPSockets lists LISTEN and ESTABLISHED TCP sockets held by pids via /proc.
func ListProcessTreeTCPSockets(pids []int) ([]TCPSocket, error) {
	byInode, err := readLinuxTCPTables()
	if err != nil {
		return nil, err
	}
	if len(byInode) == 0 {
		return nil, nil
	}
	var out []TCPSocket
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		out = append(out, matchLinuxPIDSockets(pid, byInode)...)
	}
	return out, nil
}

// FindLoopbackTCPClientOwners locates local processes owning loopback TCP client sockets
// connecting to port from clientPorts via /proc/net/tcp{,6} and /proc/<pid>/fd.
func FindLoopbackTCPClientOwners(port int, clientPorts map[int]bool, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	if port <= 0 || len(clientPorts) == 0 {
		return nil, false
	}
	byInode, err := readLinuxTCPTables()
	if err != nil {
		return nil, false
	}
	wantInodes := make(map[string]TCPSocket)
	for inode, sock := range byInode {
		if sock.State == TCPSocketEstablished && sock.RemotePort == port && IsLoopbackAddr(sock.RemoteIP) && clientPorts[sock.LocalPort] {
			wantInodes[inode] = sock
		}
	}
	if len(wantInodes) == 0 {
		return nil, false
	}
	procEntries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false
	}
	var owners []LoopbackClientOwner
	for _, ent := range procEntries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 || excludePIDs[pid] {
			continue
		}
		matched := matchLinuxPIDSockets(pid, wantInodes)
		if len(matched) == 0 {
			continue
		}
		comm := readLinuxProcComm(pid)
		for _, sock := range matched {
			owners = append(owners, LoopbackClientOwner{
				PID:        pid,
				Command:    comm,
				LocalIP:    sock.LocalIP,
				LocalPort:  sock.LocalPort,
				RemoteIP:   sock.RemoteIP,
				RemotePort: sock.RemotePort,
			})
		}
		// Remove resolved sockets by matching port/remote to allow early exit.
		for inode, s := range wantInodes {
			for _, m := range matched {
				if s.LocalPort == m.LocalPort && s.RemotePort == m.RemotePort && s.LocalIP == m.LocalIP && s.RemoteIP == m.RemoteIP {
					delete(wantInodes, inode)
					break
				}
			}
		}
		if len(wantInodes) == 0 {
			break
		}
	}
	return owners, len(wantInodes) == 0 && len(owners) > 0
}

func readLinuxProcComm(pid int) string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func readLinuxTCPTables() (map[string]TCPSocket, error) {
	byInode := make(map[string]TCPSocket)
	readable := 0
	if parseLinuxTCPProbeTable("/proc/net/tcp", false, byInode) {
		readable++
	}
	if parseLinuxTCPProbeTable("/proc/net/tcp6", true, byInode) {
		readable++
	}
	if readable == 0 {
		return nil, errors.New("proc tcp table unreadable")
	}
	return byInode, nil
}

func matchLinuxPIDSockets(pid int, byInode map[string]TCPSocket) []TCPSocket {
	fdDir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil
	}
	var out []TCPSocket
	for _, ent := range entries {
		target, err := os.Readlink(filepath.Join(fdDir, ent.Name()))
		if err != nil || !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
			continue
		}
		inode := target[len("socket:[") : len(target)-1]
		if sock, ok := byInode[inode]; ok {
			sock.PID = pid
			out = append(out, sock)
		}
	}
	return out
}

func parseLinuxTCPProbeTable(path string, ipv6 bool, out map[string]TCPSocket) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return parseLinuxTCPProbeTableContent(string(raw), ipv6, out)
}

func parseLinuxTCPProbeTableContent(content string, ipv6 bool, out map[string]TCPSocket) bool {
	lines := strings.Split(content, "\n")
	for i := 1; i < len(lines); i++ {
		fields := strings.Fields(lines[i])
		if len(fields) < 10 {
			continue
		}
		var state TCPSocketState
		switch fields[3] {
		case "01":
			state = TCPSocketEstablished
		case "0A":
			state = TCPSocketListen
		default:
			continue
		}
		laddr, lport, okL := parseLinuxHexEndpoint(fields[1], ipv6)
		if !okL {
			continue
		}
		if state == TCPSocketListen {
			out[fields[9]] = TCPSocket{State: state, LocalIP: laddr, LocalPort: lport}
			continue
		}
		raddr, rport, okR := parseLinuxHexEndpoint(fields[2], ipv6)
		if !okR {
			continue
		}
		out[fields[9]] = TCPSocket{State: state, LocalIP: laddr, LocalPort: lport, RemoteIP: raddr, RemotePort: rport}
	}
	return true
}

func parseLinuxHexEndpoint(token string, ipv6 bool) (netip.Addr, int, bool) {
	ipHex, portHex, ok := strings.Cut(token, ":")
	if !ok {
		return netip.Addr{}, 0, false
	}
	p64, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil || p64 == 0 {
		return netip.Addr{}, 0, false
	}
	addr, ok := parseLinuxHexAddr(ipHex, ipv6)
	if !ok {
		return netip.Addr{}, 0, false
	}
	return addr, int(p64), true
}

func parseLinuxHexAddr(ipHex string, ipv6 bool) (netip.Addr, bool) {
	b, err := hex.DecodeString(ipHex)
	if err != nil {
		return netip.Addr{}, false
	}
	if !ipv6 {
		if len(b) != 4 {
			return netip.Addr{}, false
		}
		var out [4]byte
		binary.LittleEndian.PutUint32(out[:], binary.BigEndian.Uint32(b))
		return netip.AddrFrom4(out), true
	}
	if len(b) != 16 {
		return netip.Addr{}, false
	}
	var out [16]byte
	for i := 0; i < 16; i += 4 {
		binary.LittleEndian.PutUint32(out[i:i+4], binary.BigEndian.Uint32(b[i:i+4]))
	}
	return netip.AddrFrom16(out), true
}
