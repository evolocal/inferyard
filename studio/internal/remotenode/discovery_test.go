package remotenode

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func TestDiscoveryInterfaceAndIPv4Filtering(t *testing.T) {
	ignoredIfaces := []string{
		"docker0", "br-12345", "vethabc", "virbr0", "cni0", "flannel.1",
		"cali1234", "podman0", "bridge100", "vmenet0", "vmnet8", "vboxnet0",
		"awdl0", "llw0", "tun0", "utun4", "wintun0", "tailscale0", "wg0",
		"vEthernet (WSL)", "vEthernet (Default Switch)", "vEthernet (DockerNAT)", "vEthernet (NAT)",
	}
	for _, name := range ignoredIfaces {
		if !isVirtualBridgeInterface(name) {
			t.Fatalf("expected %q to be filtered as virtual bridge/tunnel", name)
		}
	}
	allowedIfaces := []string{
		"en0", "eth0", "wlan0", "Ethernet", "Wi-Fi", "vEthernet (External Switch)", "vEthernet (LAN Bridged)",
	}
	for _, name := range allowedIfaces {
		if isVirtualBridgeInterface(name) {
			t.Fatalf("expected %q NOT to be filtered", name)
		}
	}

	filteredIPs := []string{"127.0.0.1", "0.0.0.0", "224.0.0.1", "239.255.48.86", "169.254.10.20", "198.18.0.1", "198.19.255.254"}
	for _, raw := range filteredIPs {
		if !isFilteredDiscoveryIPv4(net.ParseIP(raw)) {
			t.Fatalf("expected IPv4 %s to be filtered", raw)
		}
	}
	allowedIPs := []string{"192.168.1.42", "10.0.0.5", "172.16.0.10", "198.20.0.1", "198.17.255.1"}
	for _, raw := range allowedIPs {
		if isFilteredDiscoveryIPv4(net.ParseIP(raw)) {
			t.Fatalf("expected IPv4 %s NOT to be filtered", raw)
		}
	}

	mustCIDR := func(s string) net.Addr {
		t.Helper()
		ip, ipNet, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", s, err)
		}
		ipNet.IP = ip
		return ipNet
	}
	pairs := activeLANIPv4BroadcastsFrom([]netInterfaceSnapshot{
		{name: "en0", flags: net.FlagUp, addrs: []net.Addr{mustCIDR("192.168.1.42/24"), mustCIDR("fe80::1/64")}},
		{name: "en1", flags: 0, addrs: []net.Addr{mustCIDR("192.168.2.10/24")}}, // down
		{name: "docker0", flags: net.FlagUp, addrs: []net.Addr{mustCIDR("172.17.0.1/16")}},
		{name: "vEthernet (WSL)", flags: net.FlagUp, addrs: []net.Addr{mustCIDR("172.25.0.1/20")}},
		{name: "vEthernet (External Switch)", flags: net.FlagUp, addrs: []net.Addr{mustCIDR("10.10.4.12/22")}},
		{name: "eth1", flags: net.FlagUp, addrs: []net.Addr{mustCIDR("10.0.0.1/31"), mustCIDR("10.0.0.2/32"), mustCIDR("198.18.0.1/24")}},
	})
	want := []LANBroadcastPair{
		{LocalIP: "192.168.1.42", Broadcast: "192.168.1.255"},
		{LocalIP: "10.10.4.12", Broadcast: "10.10.7.255"},
	}
	if len(pairs) != len(want) || pairs[0] != want[0] || pairs[1] != want[1] {
		t.Fatalf("activeLANIPv4BroadcastsFrom = %+v, want %+v", pairs, want)
	}
}

func TestDiscoveryOfferMACAndVerification(t *testing.T) {
	code := "839-204"
	nonce := "0123456789abcdef0123456789abcdef"
	caFP := strings.Repeat("ab", 32)
	hubAddrs := []string{"192.168.1.10:48860", "10.0.0.5:48860"}

	probeMAC, err := DiscoveryProbeMAC(code, nonce)
	if err != nil || len(probeMAC) != 64 {
		t.Fatalf("DiscoveryProbeMAC = (%q, %v)", probeMAC, err)
	}
	offerMAC, err := DiscoveryOfferMAC(code, nonce, strings.ToUpper(caFP), hubAddrs)
	if err != nil || len(offerMAC) != 64 {
		t.Fatalf("DiscoveryOfferMAC = (%q, %v)", offerMAC, err)
	}

	rawValid, _ := json.Marshal(map[string]any{
		"magic":     remote.DiscoveryMagic,
		"nonce":     nonce,
		"hub_port":  48860,
		"hub_addrs": hubAddrs,
		"ca_sha256": strings.ToUpper(caFP),
		"mac":       offerMAC,
	})
	res, ok := parseVerifiedOffer(rawValid, code, nonce, "192.168.1.99")
	if !ok {
		t.Fatal("expected valid offer to verify")
	}
	if res.CASha256 != caFP {
		t.Fatalf("CASha256 = %q, want %q", res.CASha256, caFP)
	}
	if len(res.HubAddrs) != 3 || res.HubAddrs[0] != "192.168.1.99:48860" || res.HubAddrs[1] != "192.168.1.10:48860" {
		t.Fatalf("unexpected ordered HubAddrs: %v", res.HubAddrs)
	}

	// Tampered MAC or wrong nonce or wrong magic must fail.
	tampered, _ := json.Marshal(map[string]any{
		"magic":     remote.DiscoveryMagic,
		"nonce":     nonce,
		"hub_port":  48860,
		"hub_addrs": hubAddrs,
		"ca_sha256": caFP,
		"mac":       strings.Repeat("0", 64),
	})
	if _, ok := parseVerifiedOffer(tampered, code, nonce, "192.168.1.99"); ok {
		t.Fatal("tampered MAC offer must be rejected")
	}
	if _, ok := parseVerifiedOffer(rawValid, code, "ffffffffffffffffffffffffffffffff", "192.168.1.99"); ok {
		t.Fatal("mismatched nonce must be rejected")
	}
}

func TestDiscoverHubLANAndFetchPairInfoAgainstRealHub(t *testing.T) {
	hub, err := remote.NewHub(remote.HubConfig{
		DataDir:        t.TempDir(),
		ListenAddr:     "127.0.0.1:0",
		TunnelPortMin:  18300,
		TunnelPortMax:  18310,
		CandidateHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	session, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	_, hubPort, err := ParseHubAddr(hub.Addr())
	if err != nil {
		t.Fatalf("ParseHubAddr(%q): %v", hub.Addr(), err)
	}

	// 1. Broadcast/loopback LAN discovery with DiscoverPort.
	res, err := DiscoverHubLAN(context.Background(), session.FormattedCode, DiscoverOptions{
		Port:    hubPort,
		Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("DiscoverHubLAN: %v", err)
	}
	if res.CASha256 != hub.CASha256() || len(res.HubAddrs) == 0 || res.HubAddrs[0] != hub.Addr() {
		t.Fatalf("unexpected DiscoverHubLAN result: %+v (want ca=%s addr=%s)", res, hub.CASha256(), hub.Addr())
	}

	// 2. FetchPairInfo over unicast UDP.
	udpInfo, err := FetchPairInfo(context.Background(), []string{hub.Addr()}, session.FormattedCode, 2*time.Second)
	if err != nil {
		t.Fatalf("FetchPairInfo(UDP): %v", err)
	}
	if udpInfo.CASha256 != hub.CASha256() {
		t.Fatalf("FetchPairInfo(UDP) CASha256 = %q, want %q", udpInfo.CASha256, hub.CASha256())
	}

	// 3. FetchPairInfo HTTP /pair-info fallback when UDP is unavailable and proxy env is poisoned.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	httpHub, err := remote.NewHub(remote.HubConfig{
		DataDir:        t.TempDir(),
		ListenAddr:     "127.0.0.1:0",
		UDPJoinAddr:    "127.0.0.1:99999",
		TunnelPortMin:  18320,
		TunnelPortMax:  18330,
		CandidateHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("NewHub(http-only): %v", err)
	}
	if err := httpHub.Start(context.Background()); err != nil {
		t.Fatalf("httpHub.Start: %v", err)
	}
	t.Cleanup(func() { _ = httpHub.Close() })

	httpSession, err := httpHub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession(http): %v", err)
	}
	httpInfo, err := FetchPairInfo(context.Background(), []string{httpHub.Addr()}, httpSession.Code, 3*time.Second)
	if err != nil {
		t.Fatalf("FetchPairInfo(HTTP fallback): %v", err)
	}
	if httpInfo.CASha256 != httpHub.CASha256() || httpInfo.HubAddrs[0] != httpHub.Addr() {
		t.Fatalf("unexpected FetchPairInfo(HTTP) result: %+v", httpInfo)
	}
}
