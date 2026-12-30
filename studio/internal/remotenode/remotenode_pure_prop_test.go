package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"inferyard/studio/internal/remote"
	"pgregory.net/rapid"
)

func TestPropRemotenodeDiscoveryOfferMACAndFirstPort(t *testing.T) {
	hex64Gen := rapid.StringMatching(`[0-9a-f]{64}`)
	nonceGen := rapid.StringMatching(`[0-9a-f]{32}`)

	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "key")
		nonce := nonceGen.Draw(rt, "nonce")
		caLower := hex64Gen.Draw(rt, "caLower")
		port := rapid.IntRange(1, 65535).Draw(rt, "port")
		altPort := rapid.IntRange(1, 65535).Filter(func(p int) bool { return p != port }).Draw(rt, "altPort")

		caWire := caLower
		if rapid.Bool().Draw(rt, "upperCA") {
			caWire = strings.ToUpper(caWire)
		}
		if rapid.Bool().Draw(rt, "colonCA") {
			caWire = caWire[:32] + ":" + caWire[32:]
		}

		hostGen := rapid.SampledFrom([]string{"192.168.1.10", "10.0.0.5", "::1", "hub.local"})
		numAddrs := rapid.IntRange(1, 4).Draw(rt, "numAddrs")
		addrs := make([]string, numAddrs)
		for i := range addrs {
			h := hostGen.Draw(rt, fmt.Sprintf("host_%d", i))
			p := rapid.IntRange(1, 65535).Draw(rt, fmt.Sprintf("p_%d", i))
			addrs[i] = net.JoinHostPort(h, strconv.Itoa(p))
		}

		wantHost, p0Str, _ := net.SplitHostPort(addrs[0])
		wantP0, _ := strconv.Atoi(p0Str)
		gotHost, gotP0, pErr := ParseHubAddr(addrs[0])
		if pErr != nil || gotHost != wantHost || gotP0 != wantP0 {
			rt.Fatalf("ParseHubAddr(%q) = (%q, %d, %v), want (%q, %d, nil)", addrs[0], gotHost, gotP0, pErr, wantHost, wantP0)
		}
		badAddr := rapid.SampledFrom([]string{"", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:abc", "[::1]:-1", "http://127.0.0.1:48860"}).Draw(rt, "badAddr")
		if _, _, err := ParseHubAddr(badAddr); err == nil {
			rt.Fatalf("ParseHubAddr(%q) unexpectedly succeeded", badAddr)
		}

		validMAC := remote.DiscoveryOfferMAC(key, nonce, caLower, port, addrs)
		encodeOffer := func(oNonce string, oPort int, oAddrs []string, oCA, oMAC string) []byte {
			raw, _ := json.Marshal(map[string]any{
				"magic":     remote.DiscoveryMagic,
				"nonce":     oNonce,
				"hub_port":  oPort,
				"hub_addrs": oAddrs,
				"ca_sha256": oCA,
				"mac":       oMAC,
			})
			return raw
		}

		res, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, port, addrs, caWire, validMAC), key, nonce, "192.168.1.99")
		if !ok {
			rt.Fatalf("parseVerifiedOfferWithKey rejected valid signed offer")
		}
		if res.CASha256 != caLower {
			rt.Fatalf("verified CASha256 = %q, want %q", res.CASha256, caLower)
		}

		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, altPort, addrs, caWire, validMAC), key, nonce, "192.168.1.99"); ok {
			rt.Fatalf("parseVerifiedOfferWithKey accepted tampered HubPort %d != %d", altPort, port)
		}

		caMut := caLower[:63] + map[bool]string{true: "0", false: "1"}[caLower[63] != '0']
		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, port, addrs, caMut, validMAC), key, nonce, "192.168.1.99"); ok {
			rt.Fatalf("parseVerifiedOfferWithKey accepted mutated CASha256")
		}

		a := rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "a")
		b := rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "b")
		delim := rapid.SampledFrom([]string{",", ":"}).Draw(rt, "delim")
		joinedAddrs := []string{a + delim + b}
		splitAddrs := []string{a, b}
		joinedMAC := remote.DiscoveryOfferMAC(key, nonce, caLower, port, joinedAddrs)
		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, port, splitAddrs, caLower, joinedMAC), key, nonce, ""); ok {
			rt.Fatalf("parseVerifiedOfferWithKey suffered delimiter collision between %v and %v", joinedAddrs, splitAddrs)
		}

		macMut := validMAC[:len(validMAC)-1] + map[bool]string{true: "0", false: "1"}[validMAC[len(validMAC)-1] != '0']
		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, port, addrs, caWire, macMut), key, nonce, "192.168.1.99"); ok {
			rt.Fatalf("parseVerifiedOfferWithKey accepted tampered MAC")
		}
	})

	const code, nonce = "839-204", "0123456789abcdef0123456789abcdef"
	normCode, err := NormalizePairCode(code)
	if err != nil {
		t.Fatalf("NormalizePairCode: %v", err)
	}
	caFP := strings.Repeat("cd", 32)
	addrs := []string{"[::1]:48860", "192.168.1.10:48860"}
	key, err := remote.DiscoveryMACKey(normCode, nonce)
	if err != nil {
		t.Fatalf("DiscoveryMACKey: %v", err)
	}
	mac := remote.DiscoveryOfferMAC(key, nonce, caFP, 48860, addrs)
	raw, _ := json.Marshal(map[string]any{
		"magic": remote.DiscoveryMagic, "nonce": nonce, "hub_port": 48860,
		"hub_addrs": addrs, "ca_sha256": caFP, "mac": mac,
	})
	if res, ok := parseVerifiedOfferWithKey(raw, key, nonce, "192.168.1.10"); !ok || res.CASha256 != caFP {
		t.Fatalf("parseVerifiedOfferWithKey scrypt parity failed: ok=%v res=%+v", ok, res)
	}
}

func TestPropLANDiscoveryFiltersTUNVPNVirtualIfacesAndIPv4(t *testing.T) {
	requiredVirtualPrefixes := []string{
		"docker", "br-", "veth", "virbr", "cni", "flannel", "cali", "podman",
		"bridge", "vmenet", "vmnet", "vboxnet", "awdl", "llw",
		"tun", "utun", "wintun", "tailscale", "wg",
	}
	requiredVethTokens := []string{"wsl", "default switch", "dockernat", "nat"}
	physicalNames := []string{"en0", "en1", "eth0", "eth1", "wlan0", "Ethernet", "Wi-Fi", "enp3s0", "vEthernet (External Switch)", "vEthernet (LAN Bridged)"}

	isIgnoredIface := func(name string) bool {
		low := strings.ToLower(strings.TrimSpace(name))
		return pick(strings.HasPrefix(low, "vethernet"),
			slices.ContainsFunc(ignoredDiscoveryVEthernetTokens, func(tok string) bool { return strings.Contains(low, tok) }),
			slices.ContainsFunc(ignoredDiscoveryIfacePrefixes, func(pfx string) bool { return strings.HasPrefix(low, pfx) }))
	}

	mixCase := func(rt *rapid.T, label, s string) string {
		switch rapid.IntRange(0, 2).Draw(rt, label+"_case") {
		case 0:
			return strings.ToLower(s)
		case 1:
			return strings.ToUpper(s)
		default:
			if len(s) > 1 {
				return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
			}
			return s
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padR")

		prefix := rapid.SampledFrom(requiredVirtualPrefixes).Draw(rt, "vPrefix")
		suffix := rapid.StringMatching(`[0-9a-zA-Z._-]{0,8}`).Draw(rt, "vSuffix")
		vName := padL + mixCase(rt, "v", prefix+suffix) + padR
		if !isIgnoredIface(vName) {
			rt.Fatalf("ignoredDiscoveryIfacePrefixes failed to match %q", vName)
		}

		tok := rapid.SampledFrom(requiredVethTokens).Draw(rt, "vethTok")
		veName := padL + mixCase(rt, "ve", fmt.Sprintf("vEthernet (%s %d)", tok, rapid.IntRange(0, 9).Draw(rt, "veNum"))) + padR
		if !isIgnoredIface(veName) {
			rt.Fatalf("ignoredDiscoveryVEthernetTokens failed to match %q", veName)
		}

		phys := padL + rapid.SampledFrom(physicalNames).Draw(rt, "phys") + padR
		if isIgnoredIface(phys) {
			rt.Fatalf("physical interface %q was falsely filtered", phys)
		}
	})

	pairs := ActiveLANIPv4Broadcasts()
	seen := map[LANBroadcastPair]bool{}
	for _, pair := range pairs {
		if seen[pair] {
			t.Fatalf("duplicate broadcast pair %+v", pair)
		}
		seen[pair] = true
		ip4 := net.ParseIP(pair.LocalIP).To4()
		bcast := net.ParseIP(pair.Broadcast).To4()
		if ip4 == nil || bcast == nil {
			t.Fatalf("invalid IPv4 broadcast pair %+v", pair)
		}
		if ip4.IsLoopback() || ip4.IsUnspecified() || ip4.IsMulticast() || ip4.IsLinkLocalUnicast() || ip4.IsLinkLocalMulticast() || (ip4[0] == 198 && (ip4[1]&0xfe) == 18) {
			t.Fatalf("ActiveLANIPv4Broadcasts leaked filtered IP %s", pair.LocalIP)
		}
	}
}

func TestPropWindowsSystemToolResolvesSystem32ForWhoamiAndIcaclsOnly(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sidSuffix := rapid.StringMatching(`[0-9]{1,4}-[0-9]{1,4}-[0-9]{4,9}`).Draw(rt, "sidSfx")
		validSID := "S-1-5-" + sidSuffix
		targetPath := `C:\Users\test\` + rapid.StringMatching(`[a-zA-Z0-9._-]{1,16}`).Draw(rt, "leaf")
		isDir := rapid.Bool().Draw(rt, "isDir")

		argv, err := WindowsACLCommand(targetPath, validSID, isDir)
		if err != nil {
			rt.Fatalf("WindowsACLCommand(%q, %q, %v) failed: %v", targetPath, validSID, isDir, err)
		}
		wantPerm := "*" + validSID + ":F"
		if isDir {
			wantPerm = "*" + validSID + ":(OI)(CI)F"
		}
		if len(argv) != 5 || argv[0] != "icacls" || argv[1] != targetPath || argv[2] != "/inheritance:r" || argv[3] != "/grant:r" || argv[4] != wantPerm {
			rt.Fatalf("unexpected WindowsACLCommand argv=%v", argv)
		}

		badCtrl := rapid.SampledFrom([]string{"\r", "\n", "\x00"}).Draw(rt, "badCtrl")
		if _, err := WindowsACLCommand(targetPath+badCtrl, validSID, isDir); err == nil {
			rt.Fatalf("WindowsACLCommand accepted control char %q in path", badCtrl)
		}
		if _, err := WindowsACLCommand(targetPath, validSID+badCtrl, isDir); err == nil {
			rt.Fatalf("WindowsACLCommand accepted control char %q in sid", badCtrl)
		}
		if _, err := WindowsACLCommand(targetPath, "X-1-5-21", isDir); err == nil {
			rt.Fatalf("WindowsACLCommand accepted non-S- SID")
		}
		if _, err := WindowsACLCommand("", validSID, isDir); err == nil {
			rt.Fatalf("WindowsACLCommand accepted empty path")
		}

		user := rapid.StringMatching(`[A-Za-z0-9_\\-]{1,16}`).Draw(rt, "user")
		csv := fmt.Sprintf("\n  \"%s\", \"%s\" \r\n", user, validSID)
		parsedSID, err := ParseWindowsSIDOutput(csv)
		if err != nil || parsedSID != validSID {
			rt.Fatalf("ParseWindowsSIDOutput(%q) = (%q, %v), want (%q, nil)", csv, parsedSID, err, validSID)
		}
		badCSV := rapid.SampledFrom([]string{"", "   \r\n", "no-comma-line", `"host","NOT-A-SID"`}).Draw(rt, "badCSV")
		if _, err := ParseWindowsSIDOutput(badCSV); err == nil {
			rt.Fatalf("ParseWindowsSIDOutput(%q) unexpectedly succeeded", badCSV)
		}

		var calls [][]string
		cfg := savePairingConfig{
			goos: "windows",
			runner: func(_ context.Context, cmd []string) ([]byte, error) {
				calls = append(calls, slices.Clone(cmd))
				if len(cmd) > 0 && cmd[0] == "whoami" {
					return []byte(csv), nil
				}
				return []byte("ok"), nil
			},
		}
		if err := restrictWindowsACLTarget(context.Background(), &cfg, targetPath, isDir); err != nil {
			rt.Fatalf("restrictWindowsACLTarget first call: %v", err)
		}
		if len(calls) != 2 || calls[0][0] != "whoami" || calls[1][0] != "icacls" || cfg.sid != validSID {
			rt.Fatalf("unexpected first-call runner sequence: calls=%v sid=%q", calls, cfg.sid)
		}
		if err := restrictWindowsACLTarget(context.Background(), &cfg, targetPath, !isDir); err != nil {
			rt.Fatalf("restrictWindowsACLTarget second call: %v", err)
		}
		if len(calls) != 3 || calls[2][0] != "icacls" {
			rt.Fatalf("expected cached SID to skip whoami on second call, got calls=%v", calls)
		}
	})
}

func TestPropSystemdUnitWorkingDirectoryUnquotedAndExecStartEscaping(t *testing.T) {
	safePathCharGen := rapid.RuneFrom([]rune("abcXYZ019/_- .%$\"\\"))
	validStateDirGen := rapid.Custom(func(rt *rapid.T) string {
		body := rapid.StringOfN(safePathCharGen, 1, 24, 24).Draw(rt, "body")
		return "/" + body + "d"
	})
	validArgGen := rapid.Custom(func(rt *rapid.T) string {
		return rapid.StringOfN(rapid.RuneFrom([]rune("abcXYZ019/_- .%$\"\\=:")), 1, 24, 24).Draw(rt, "arg")
	})

	countLoneChar := func(s string, target byte) int {
		n := 0
		for i := 0; i < len(s); i++ {
			if s[i] == target {
				if i+1 < len(s) && s[i+1] == target {
					i++
					continue
				}
				n++
			}
		}
		return n
	}

	rapid.Check(t, func(rt *rapid.T) {
		stateDir := validStateDirGen.Draw(rt, "stateDir")
		argv := rapid.SliceOfN(validArgGen, 1, 6).Draw(rt, "argv")

		unit, err := RenderSystemdUnit(stateDir, argv)
		if err != nil {
			rt.Fatalf("RenderSystemdUnit rejected valid inputs stateDir=%q argv=%v: %v", stateDir, argv, err)
		}

		lines := strings.Split(strings.TrimSuffix(unit, "\n"), "\n")
		var workDirLine, execStartLine string
		workDirCount, execStartCount := 0, 0
		for _, line := range lines {
			if strings.HasPrefix(line, "WorkingDirectory=") {
				workDirLine = strings.TrimPrefix(line, "WorkingDirectory=")
				workDirCount++
			}
			if strings.HasPrefix(line, "ExecStart=") {
				execStartLine = strings.TrimPrefix(line, "ExecStart=")
				execStartCount++
			}
		}
		if workDirCount != 1 || execStartCount != 1 {
			rt.Fatalf("expected exactly 1 WorkingDirectory and 1 ExecStart, got wd=%d exec=%d", workDirCount, execStartCount)
		}
		if strings.HasPrefix(workDirLine, `"`) || !strings.HasPrefix(workDirLine, "/") {
			rt.Fatalf("WorkingDirectory improperly quoted or relative: %q", workDirLine)
		}
		if workDirLine != strings.ReplaceAll(stateDir, "%", "%%") {
			rt.Fatalf("WorkingDirectory = %q, want %q", workDirLine, strings.ReplaceAll(stateDir, "%", "%%"))
		}
		if countLoneChar(workDirLine, '%') != 0 {
			rt.Fatalf("WorkingDirectory contains unescaped %%: %q", workDirLine)
		}
		if countLoneChar(execStartLine, '%') != 0 {
			rt.Fatalf("ExecStart contains unescaped %%: %q", execStartLine)
		}

		expectedTokens := make([]string, len(argv))
		for i, arg := range argv {
			esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(arg)
			if i > 0 {
				esc = strings.ReplaceAll(esc, `$`, `$$`)
			}
			expectedTokens[i] = `"` + esc + `"`
		}
		if execStartLine != strings.Join(expectedTokens, " ") {
			rt.Fatalf("ExecStart = %q, want %q", execStartLine, strings.Join(expectedTokens, " "))
		}

		badStateDir := rapid.SampledFrom([]string{
			"",
			"relative/path",
			" /leading/space",
			"/trailing/space ",
			"/trailing/tab\t",
			"/has\nnewline",
			"/has\rcarriage",
			"/has\x00nul",
			"/has\x07bell",
			"/has\x7fdel",
		}).Draw(rt, "badStateDir")
		if _, err := RenderSystemdUnit(badStateDir, argv); err == nil {
			rt.Fatalf("RenderSystemdUnit accepted invalid stateDir %q", badStateDir)
		}

		badCtrl := rapid.SampledFrom([]string{"\r", "\n", "\x00"}).Draw(rt, "badCtrl")
		badArgv := append([]string(nil), argv...)
		badIdx := rapid.IntRange(0, len(badArgv)-1).Draw(rt, "badIdx")
		badArgv[badIdx] = badArgv[badIdx] + badCtrl + "ExecStartPre=/bin/evil"
		if _, err := RenderSystemdUnit(stateDir, badArgv); err == nil {
			rt.Fatalf("RenderSystemdUnit accepted control char %q in argv[%d]", badCtrl, badIdx)
		}
	})
}
