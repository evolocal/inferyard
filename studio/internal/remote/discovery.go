package remote

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"
	"golang.org/x/net/ipv4"
)

type discoveryProbe struct {
	Magic string `json:"magic"`
	Nonce string `json:"nonce"`
	MAC   string `json:"mac"`
}

type discoveryOffer struct {
	Magic    string   `json:"magic"`
	Nonce    string   `json:"nonce"`
	HubPort  int      `json:"hub_port"`
	HubAddrs []string `json:"hub_addrs"`
	CASha256 string   `json:"ca_sha256"`
	MAC      string   `json:"mac"`
}

func DiscoveryMACKey(code, nonce string) ([]byte, error) {
	return scrypt.Key([]byte(code), []byte("inferyard:discover:v1:"+nonce), 32768, 8, 1, 32)
}

func DiscoveryProbeMAC(key []byte, nonce string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("discover:" + nonce))
	return hex.EncodeToString(mac.Sum(nil))
}

func DiscoveryOfferMAC(key []byte, nonce, caSha256 string, hubPort int, hubAddrs []string) string {
	mac := hmac.New(sha256.New, key)
	var lenBuf [4]byte
	writeStr := func(s string) {
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s)))
		_, _ = mac.Write(lenBuf[:])
		_, _ = mac.Write([]byte(s))
	}
	for _, f := range []string{"offer:v2", nonce, strconv.Itoa(hubPort), strings.ToLower(strings.TrimSpace(caSha256))} {
		writeStr(f)
	}
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(hubAddrs)))
	_, _ = mac.Write(lenBuf[:])
	for _, addr := range hubAddrs {
		writeStr(addr)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *hub) verifyAndBuildDiscoveryOffer(nonce, macHex string) (discoveryOffer, bool) {
	if len(nonce) < 16 || len(nonce) > 64 || strings.IndexFunc(nonce, func(r rune) bool {
		return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') || r == '-' || r == '_')
	}) >= 0 {
		return discoveryOffer{}, false
	}
	macLower := strings.ToLower(strings.TrimSpace(macHex))
	probeKey := nonce + ":raw:" + macLower
	if len(macLower) > 128 {
		sum := sha256.Sum256([]byte(macLower))
		probeKey = nonce + ":sha256:" + hex.EncodeToString(sum[:])
	}
	h.discoveryMu.Lock()
	defer h.discoveryMu.Unlock()
	active, session, ok := h.activePairingHandle()
	if !ok {
		return discoveryOffer{}, false
	}
	h.mu.RLock()
	_, failed := active.failedProbes[probeKey]
	cachedKey := active.verifiedKeys[nonce]
	sameActive := h.pairing == active
	h.mu.RUnlock()
	if !sameActive || failed {
		return discoveryOffer{}, false
	}
	key := cachedKey
	if len(key) == 0 {
		var err error
		key, err = DiscoveryMACKey(session.Code, nonce)
		if err != nil {
			return discoveryOffer{}, false
		}
	}
	if !hmac.Equal([]byte(macLower), []byte(DiscoveryProbeMAC(key, nonce))) {
		h.recordDiscoveryFailure(active, probeKey)
		return discoveryOffer{}, false
	}
	if len(cachedKey) == 0 {
		h.mu.Lock()
		if h.pairing == active {
			if active.verifiedKeys == nil {
				active.verifiedKeys = make(map[string][]byte)
			}
			if len(active.verifiedKeys) < 64 {
				active.verifiedKeys[nonce] = key
			}
		}
		h.mu.Unlock()
	}
	port := listenerPort(h.Addr())
	if cur, _, stillOK := h.activePairingHandle(); !stillOK || cur != active || port == 0 {
		return discoveryOffer{}, false
	}
	addrs, caSha := h.candidateAddresses(port), h.CASha256()
	return discoveryOffer{
		Magic: DiscoveryMagic, Nonce: nonce, HubPort: port, HubAddrs: addrs, CASha256: caSha,
		MAC: DiscoveryOfferMAC(key, nonce, caSha, port, addrs),
	}, true
}

func joinDiscoveryMulticast(conn net.PacketConn) {
	if conn == nil {
		return
	}
	groupIP := net.ParseIP(DiscoveryMulticastAddr)
	if groupIP == nil {
		return
	}
	pconn := ipv4.NewPacketConn(conn)
	group := &net.UDPAddr{IP: groupIP}
	ifaces, err := net.Interfaces()
	if err != nil {
		_ = pconn.JoinGroup(nil, group)
		return
	}
	joined := false
	for i := range ifaces {
		iface := &ifaces[i]
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagLoopback != 0 || isVirtualBridgeInterface(iface.Name) {
			continue
		}
		if pconn.JoinGroup(iface, group) == nil {
			joined = true
		}
	}
	if !joined {
		_ = pconn.JoinGroup(nil, group)
	}
}

func listenDiscoveryUDP(explicitAddr, tcpAddr string) net.PacketConn {
	if explicitAddr != "" {
		conn, _ := net.ListenPacket("udp4", explicitAddr)
		if host, _, err := net.SplitHostPort(explicitAddr); err == nil {
			if ip := net.ParseIP(strings.Trim(host, "[]")); ip == nil || !ip.IsLoopback() {
				joinDiscoveryMulticast(conn)
			}
		}
		return conn
	}
	host, port, err := net.SplitHostPort(tcpAddr)
	if err != nil || port == "" {
		return nil
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsLoopback() {
		conn, _ := net.ListenPacket("udp4", net.JoinHostPort("127.0.0.1", port))
		return conn
	}
	for _, p := range []string{fmt.Sprint(DefaultHubPort), port} {
		if conn, err := net.ListenPacket("udp4", net.JoinHostPort("", p)); err == nil {
			joinDiscoveryMulticast(conn)
			return conn
		}
	}
	return nil
}

func (h *hub) serveDiscoveryUDP(conn net.PacketConn) {
	buf := make([]byte, 2048)
	for {
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if !h.isClosed() && !errors.Is(err, net.ErrClosed) {
				continue
			}
			return
		}
		var probe discoveryProbe
		if json.Unmarshal(buf[:n], &probe) != nil || probe.Magic != DiscoveryMagic {
			continue
		}
		if offer, ok := h.verifyAndBuildDiscoveryOffer(probe.Nonce, probe.MAC); ok {
			if encoded, err := json.Marshal(offer); err == nil {
				_, _ = conn.WriteTo(encoded, remoteAddr)
			}
		}
	}
}
