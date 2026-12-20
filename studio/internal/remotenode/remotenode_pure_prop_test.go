package remotenode

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
	"pgregory.net/rapid"
)

type propFakeFileInfo struct {
	name string
	dir  bool
}

func (f propFakeFileInfo) Name() string       { return f.name }
func (f propFakeFileInfo) Size() int64        { return 128 }
func (f propFakeFileInfo) Mode() fs.FileMode  { if f.dir { return fs.ModeDir | 0o755 }; return 0o755 }
func (f propFakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f propFakeFileInfo) IsDir() bool        { return f.dir }
func (f propFakeFileInfo) Sys() any           { return nil }

// TestPropRemotenodeDiscoveryOfferMACAndFirstPort covers INF-696-studio-remotenode-05:
// parseVerifiedOfferWithKey accepts offers signed by discoveryOfferMACWithKey and rejects every
// port/CA/delimiter/bit mutation; firstHubAddrPort extracts exact port in [1,65535] or returns 0.
func TestPropRemotenodeDiscoveryOfferMACAndFirstPort(t *testing.T) {
	hex64Gen := rapid.StringMatching(`[0-9a-f]{64}`)
	nonceGen := rapid.StringMatching(`[0-9a-f]{32}`)

	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "key")
		nonce := nonceGen.Draw(rt, "nonce")
		caLower := hex64Gen.Draw(rt, "caLower")
		port := rapid.IntRange(1, 65535).Draw(rt, "port")
		altPort := rapid.IntRange(1, 65535).Filter(func(p int) bool { return p != port }).Draw(rt, "altPort")

		// Format caSHA256 with optional uppercase/colons/whitespace for verification canonicalization.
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

		// 1. firstHubAddrPort extracts exact port from addrs[0] (IPv4, IPv6, hostname) or 0 on invalid/empty.
		_, p0Str, _ := net.SplitHostPort(addrs[0])
		wantP0, _ := strconv.Atoi(p0Str)
		if got := firstHubAddrPort(addrs); got != wantP0 {
			rt.Fatalf("firstHubAddrPort(%v) = %d, want %d", addrs, got, wantP0)
		}
		badAddr := rapid.SampledFrom([]string{"", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:abc", "[::1]:-1"}).Draw(rt, "badAddr")
		if got := firstHubAddrPort([]string{badAddr}); got != 0 {
			rt.Fatalf("firstHubAddrPort([%q]) = %d, want 0", badAddr, got)
		}
		if got := firstHubAddrPort(nil); got != 0 {
			rt.Fatalf("firstHubAddrPort(nil) = %d, want 0", got)
		}

		// 2. Valid signed offer verifies via parseVerifiedOfferWithKey.
		validMAC := discoveryOfferMACWithKey(key, nonce, caLower, port, addrs)
		encodeOffer := func(oNonce string, oPort int, oAddrs []string, oCA, oMAC string) []byte {
			raw, _ := json.Marshal(discoveryOfferMsg{
				Magic:    remote.DiscoveryMagic,
				Nonce:    oNonce,
				HubPort:  oPort,
				HubAddrs: oAddrs,
				CASha256: oCA,
				MAC:      oMAC,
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

		// 3. Port tampering ALWAYS rejected.
		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, altPort, addrs, caWire, validMAC), key, nonce, "192.168.1.99"); ok {
			rt.Fatalf("parseVerifiedOfferWithKey accepted tampered HubPort %d != %d", altPort, port)
		}

		// 4. CASha256 1-char mutation ALWAYS rejected.
		caMut := caLower[:63] + map[bool]string{true: "0", false: "1"}[caLower[63] != '0']
		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, port, addrs, caMut, validMAC), key, nonce, "192.168.1.99"); ok {
			rt.Fatalf("parseVerifiedOfferWithKey accepted mutated CASha256")
		}

		// 5. Delimiter-shifting across HubAddrs boundaries ALWAYS rejected.
		a := rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "a")
		b := rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "b")
		delim := rapid.SampledFrom([]string{",", ":"}).Draw(rt, "delim")
		joinedAddrs := []string{a + delim + b}
		splitAddrs := []string{a, b}
		joinedMAC := discoveryOfferMACWithKey(key, nonce, caLower, port, joinedAddrs)
		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, port, splitAddrs, caLower, joinedMAC), key, nonce, ""); ok {
			rt.Fatalf("parseVerifiedOfferWithKey suffered delimiter collision between %v and %v", joinedAddrs, splitAddrs)
		}

		// 6. 1-bit MAC tamper ALWAYS rejected.
		macMut := validMAC[:len(validMAC)-1] + map[bool]string{true: "0", false: "1"}[validMAC[len(validMAC)-1] != '0']
		if _, ok := parseVerifiedOfferWithKey(encodeOffer(nonce, port, addrs, caWire, macMut), key, nonce, "192.168.1.99"); ok {
			rt.Fatalf("parseVerifiedOfferWithKey accepted tampered MAC")
		}
	})

	// Bounded scrypt parity check on DiscoveryOfferMAC.
	const code, nonce = "839-204", "0123456789abcdef0123456789abcdef"
	caFP := strings.Repeat("cd", 32)
	addrs := []string{"[::1]:48860", "192.168.1.10:48860"}
	gotMAC, err := DiscoveryOfferMAC(code, nonce, caFP, addrs)
	if err != nil {
		t.Fatalf("DiscoveryOfferMAC: %v", err)
	}
	key, err := discoveryMACKey(code, nonce)
	if err != nil {
		t.Fatalf("discoveryMACKey: %v", err)
	}
	wantMAC := discoveryOfferMACWithKey(key, nonce, caFP, 48860, addrs)
	if gotMAC != wantMAC {
		t.Fatalf("DiscoveryOfferMAC = %q, want %q", gotMAC, wantMAC)
	}
}

// TestPropFallbackContextSpeedBackendAndNGLAlignment covers INF-CORE-07ef6ad5-02:
// resolveFallbackBackendAndNGL returns only (metal,99)/(cuda,999)/(cpu,0), maps unknown/unsupported modes
// to (cpu,0), downgrades to cpu whenever bundled ggml libs omit the requested GPU mode, and preserves GPU
// offload when statically linked (no bundled libs) or matching backend lib is present.
func TestPropFallbackContextSpeedBackendAndNGLAlignment(t *testing.T) {
	baseDir := t.TempDir()
	// Pre-create reusable fixture engine directories per (system, libSet).
	makeFixture := func(name string, files ...string) string {
		dir := filepath.Join(baseDir, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		exe := filepath.Join(dir, "llama-server")
		if err := os.WriteFile(exe, []byte("stub"), 0o700); err != nil {
			t.Fatalf("write exe: %v", err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("lib"), 0o600); err != nil {
				t.Fatalf("write lib %s: %v", f, err)
			}
		}
		return exe
	}

	fixtures := map[string]map[string]string{
		"Darwin": {
			"none":       makeFixture("darwin-none"),
			"cpu_only":   makeFixture("darwin-cpu", "libggml-cpu.dylib"),
			"metal_only": makeFixture("darwin-metal", "libggml-metal.dylib"),
			"cpu_metal":  makeFixture("darwin-both", "libggml-cpu.dylib", "libggml-metal.dylib"),
		},
		"Linux": {
			"none":      makeFixture("linux-none"),
			"cpu_only":  makeFixture("linux-cpu", "libggml-cpu.so"),
			"cuda_only": makeFixture("linux-cuda", "libggml-cuda.so"),
			"cpu_cuda":  makeFixture("linux-both", "libggml-cpu.so", "libggml-cuda.so"),
		},
		"Windows": {
			"none":      makeFixture("win-none"),
			"cpu_only":  makeFixture("win-cpu", "ggml-cpu.dll"),
			"cuda_only": makeFixture("win-cuda", "ggml-cuda.dll"),
			"cpu_cuda":  makeFixture("win-both", "ggml-cpu.dll", "ggml-cuda.dll"),
		},
	}

	modeGen := rapid.OneOf(
		rapid.SampledFrom([]string{"metal", "cuda", "cpu", "hip", "", "  metal ", "  cuda\t", "vulkan", "METAL", "CUDA"}),
		rapid.StringMatching(`[a-zA-Z0-9_-]{0,10}`),
	)

	rapid.Check(t, func(rt *rapid.T) {
		system := rapid.SampledFrom([]string{"Darwin", "Linux", "Windows"}).Draw(rt, "system")
		sysFixtures := fixtures[system]
		var libVariant string
		if system == "Darwin" {
			libVariant = rapid.SampledFrom([]string{"none", "cpu_only", "metal_only", "cpu_metal"}).Draw(rt, "darwinLib")
		} else {
			libVariant = rapid.SampledFrom([]string{"none", "cpu_only", "cuda_only", "cpu_cuda"}).Draw(rt, "gpuLib")
		}
		enginePath := sysFixtures[libVariant]
		selectedMode := modeGen.Draw(rt, "selectedMode")

		gotMode, gotNGL := resolveFallbackBackendAndNGL(selectedMode, enginePath, system)

		// 1. Output is ALWAYS in the exact allowed triple set.
		validPair := (gotMode == "metal" && gotNGL == "99") ||
			(gotMode == "cuda" && gotNGL == "999") ||
			(gotMode == "cpu" && gotNGL == "0")
		if !validPair {
			rt.Fatalf("invalid output pair (%q, %q) for mode=%q sys=%s libs=%s", gotMode, gotNGL, selectedMode, system, libVariant)
		}

		trimmed := strings.TrimSpace(selectedMode)
		wantMode := "cpu"
		if trimmed == "metal" || trimmed == "cuda" {
			wantMode = trimmed
		}
		if libVariant != "none" {
			hasMetal := system == "Darwin" && (libVariant == "metal_only" || libVariant == "cpu_metal")
			hasCUDA := system != "Darwin" && (libVariant == "cuda_only" || libVariant == "cpu_cuda")
			if wantMode == "metal" && !hasMetal {
				wantMode = "cpu"
			}
			if wantMode == "cuda" && !hasCUDA {
				wantMode = "cpu"
			}
		}
		wantNGL := map[string]string{"metal": "99", "cuda": "999", "cpu": "0"}[wantMode]

		if gotMode != wantMode || gotNGL != wantNGL {
			rt.Fatalf("resolveFallbackBackendAndNGL(%q, %s, %s) = (%q, %q), want (%q, %q)",
				selectedMode, libVariant, system, gotMode, gotNGL, wantMode, wantNGL)
		}
	})
}

// TestPropLANDiscoveryFiltersTUNVPNVirtualIfacesAndIPv4 covers INF-CORE-4f9f2886-01:
// isVirtualBridgeInterface filters all TUN/VPN/virtual-bridge prefixed names and virtual vEthernet switches
// regardless of casing/whitespace while keeping physical LAN interfaces; isFilteredDiscoveryIPv4 filters
// non-IPv4, unspecified, loopback, link-local, multicast, and 198.18.0.0/15 TUN fake-IP ranges while allowing RFC1918 LAN IPs.
func TestPropLANDiscoveryFiltersTUNVPNVirtualIfacesAndIPv4(t *testing.T) {
	virtualPrefixes := []string{
		"docker", "br-", "veth", "virbr", "cni", "flannel", "cali", "podman",
		"bridge", "vmenet", "vmnet", "vboxnet", "awdl", "llw",
		"tun", "utun", "wintun", "tailscale", "wg",
	}
	vethTokens := []string{"wsl", "default switch", "dockernat", "nat"}
	physicalNames := []string{"en0", "en1", "eth0", "eth1", "wlan0", "Ethernet", "Wi-Fi", "enp3s0", "vEthernet (External Switch)", "vEthernet (LAN Bridged)"}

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

		// 1. Virtual/TUN/VPN prefixes MUST be filtered.
		prefix := rapid.SampledFrom(virtualPrefixes).Draw(rt, "vPrefix")
		suffix := rapid.StringMatching(`[0-9a-zA-Z._-]{0,8}`).Draw(rt, "vSuffix")
		vName := padL + mixCase(rt, "v", prefix+suffix) + padR
		if !isVirtualBridgeInterface(vName) {
			rt.Fatalf("isVirtualBridgeInterface(%q) = false, want true", vName)
		}

		// 2. Virtual vEthernet switches MUST be filtered.
		tok := rapid.SampledFrom(vethTokens).Draw(rt, "vethTok")
		veName := padL + mixCase(rt, "ve", fmt.Sprintf("vEthernet (%s %d)", tok, rapid.IntRange(0, 9).Draw(rt, "veNum"))) + padR
		if !isVirtualBridgeInterface(veName) {
			rt.Fatalf("isVirtualBridgeInterface(%q) = false, want true", veName)
		}

		// 3. Physical LAN interfaces MUST NOT be filtered.
		phys := padL + rapid.SampledFrom(physicalNames).Draw(rt, "phys") + padR
		if isVirtualBridgeInterface(phys) {
			rt.Fatalf("isVirtualBridgeInterface(%q) = true, want false", phys)
		}

		// 4. Filtered IP addresses (nil, IPv6, unspecified, loopback, link-local, multicast, 198.18.0.0/15).
		var badIP net.IP
		switch rapid.IntRange(0, 6).Draw(rt, "badIPKind") {
		case 0:
			badIP = nil
		case 1:
			badIP = net.ParseIP("fe80::1")
		case 2:
			badIP = net.IPv4(0, 0, 0, 0)
		case 3:
			badIP = net.IPv4(127, byte(rapid.IntRange(0, 255).Draw(rt, "loB")), byte(rapid.IntRange(0, 255).Draw(rt, "loC")), byte(rapid.IntRange(1, 254).Draw(rt, "loD")))
		case 4:
			badIP = net.IPv4(169, 254, byte(rapid.IntRange(0, 255).Draw(rt, "llC")), byte(rapid.IntRange(1, 254).Draw(rt, "llD")))
		case 5:
			badIP = net.IPv4(byte(rapid.IntRange(224, 239).Draw(rt, "mcA")), byte(rapid.IntRange(0, 255).Draw(rt, "mcB")), 0, 1)
		default:
			badIP = net.IPv4(198, byte(rapid.IntRange(18, 19).Draw(rt, "bmB")), byte(rapid.IntRange(0, 255).Draw(rt, "bmC")), byte(rapid.IntRange(1, 254).Draw(rt, "bmD")))
		}
		if !isFilteredDiscoveryIPv4(badIP) {
			rt.Fatalf("isFilteredDiscoveryIPv4(%v) = false, want true", badIP)
		}

		// 5. Regular RFC1918 unicast LAN IPv4 addresses MUST NOT be filtered.
		var lanIP net.IP
		switch rapid.IntRange(0, 2).Draw(rt, "lanKind") {
		case 0:
			lanIP = net.IPv4(10, byte(rapid.IntRange(0, 255).Draw(rt, "a1")), byte(rapid.IntRange(0, 255).Draw(rt, "a2")), byte(rapid.IntRange(1, 254).Draw(rt, "a3")))
		case 1:
			lanIP = net.IPv4(172, byte(rapid.IntRange(16, 31).Draw(rt, "b1")), byte(rapid.IntRange(0, 255).Draw(rt, "b2")), byte(rapid.IntRange(1, 254).Draw(rt, "b3")))
		default:
			lanIP = net.IPv4(192, 168, byte(rapid.IntRange(0, 255).Draw(rt, "c2")), byte(rapid.IntRange(1, 254).Draw(rt, "c3")))
		}
		if isFilteredDiscoveryIPv4(lanIP) {
			rt.Fatalf("isFilteredDiscoveryIPv4(%v) = true, want false", lanIP)
		}
	})
}

// TestPropWindowsSystemToolResolvesSystem32ForWhoamiAndIcaclsOnly covers INF-SBE-10b7cb90-01:
// resolveWindowsSystemToolForRoot resolves only whoami/icacls to <root>/System32/<tool>.exe when stat reports
// a regular file (defaulting root to C:\Windows when empty), and returns every other tool or missing/dir stat verbatim.
func TestPropWindowsSystemToolResolvesSystem32ForWhoamiAndIcaclsOnly(t *testing.T) {
	toolGen := rapid.OneOf(
		rapid.SampledFrom([]string{
			"whoami", "WHOAMI", "  WhoAmI\t", "icacls", "ICACLS", " Icacls ",
			"whoami.exe", "icacls.exe", "cmd", "powershell", "reg", "git", "", "   ",
		}),
		rapid.StringMatching(`[a-zA-Z0-9._-]{1,16}`),
	)
	rootGen := rapid.SampledFrom([]string{"", "   ", `C:\Windows`, `D:\WINNT`, "  /custom/winroot  "})

	rapid.Check(t, func(rt *rapid.T) {
		name := toolGen.Draw(rt, "name")
		sysRoot := rootGen.Draw(rt, "sysRoot")
		statMode := rapid.IntRange(0, 3).Draw(rt, "statMode")

		var statFn func(string) (os.FileInfo, error)
		var statCalledWith string
		switch statMode {
		case 0:
			statFn = func(p string) (os.FileInfo, error) {
				statCalledWith = p
				return propFakeFileInfo{name: filepath.Base(p), dir: false}, nil
			}
		case 1:
			statFn = func(p string) (os.FileInfo, error) {
				statCalledWith = p
				return propFakeFileInfo{name: filepath.Base(p), dir: true}, nil
			}
		case 2:
			statFn = func(p string) (os.FileInfo, error) {
				statCalledWith = p
				return nil, os.ErrNotExist
			}
		default:
			statFn = nil
		}

		got := resolveWindowsSystemToolForRoot(name, sysRoot, statFn)
		lower := strings.ToLower(strings.TrimSpace(name))
		if lower != "whoami" && lower != "icacls" {
			if got != name {
				rt.Fatalf("non-system tool %q was rewritten to %q", name, got)
			}
			if statCalledWith != "" {
				rt.Fatalf("stat was unexpectedly called for non-system tool %q", name)
			}
			return
		}

		effRoot := strings.TrimSpace(sysRoot)
		if effRoot == "" {
			effRoot = `C:\Windows`
		}
		wantCandidate := filepath.Join(effRoot, "System32", lower+".exe")
		if statMode == 0 {
			if got != wantCandidate {
				rt.Fatalf("resolveWindowsSystemToolForRoot(%q, %q, regularFile) = %q, want %q", name, sysRoot, got, wantCandidate)
			}
			if statCalledWith != wantCandidate {
				rt.Fatalf("stat checked %q, want %q", statCalledWith, wantCandidate)
			}
		} else {
			if got != name {
				rt.Fatalf("resolveWindowsSystemToolForRoot(%q, %q, statMode=%d) = %q, want fallback %q", name, sysRoot, statMode, got, name)
			}
		}
	})
}

// TestPropSystemdUnitWorkingDirectoryUnquotedAndExecStartEscaping covers INF-SBE-7d8509a6-01:
// RenderSystemdUnit rejects invalid stateDir/argv (control chars, relative/padded WorkingDirectory, CR/LF/NUL),
// emits an unquoted WorkingDirectory=, escapes '%' -> '%%' everywhere, escapes '$' -> '$$' in argv[1:] only,
// and prevents directive line injection.
func TestPropSystemdUnitWorkingDirectoryUnquotedAndExecStartEscaping(t *testing.T) {
	safePathCharGen := rapid.RuneFrom([]rune("abcXYZ019/_- .%$\"\\"))
	validStateDirGen := rapid.Custom(func(rt *rapid.T) string {
		body := rapid.StringOfN(safePathCharGen, 1, 24, 24).Draw(rt, "body")
		// Ensure non-space final char so TrimSpace(val) == val.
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

		// Parse rendered lines and verify fixed line count (zero directive injection).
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
		// WorkingDirectory MUST NOT be wrapped in double quotes and must escape every '%' to '%%'.
		if strings.HasPrefix(workDirLine, `"`) || !strings.HasPrefix(workDirLine, "/") {
			rt.Fatalf("WorkingDirectory improperly quoted or relative: %q", workDirLine)
		}
		if workDirLine != strings.ReplaceAll(stateDir, "%", "%%") {
			rt.Fatalf("WorkingDirectory = %q, want %q", workDirLine, strings.ReplaceAll(stateDir, "%", "%%"))
		}
		if countLoneChar(workDirLine, '%') != 0 {
			rt.Fatalf("WorkingDirectory contains unescaped %%: %q", workDirLine)
		}

		// Check systemdQuote directly on argv[0] (no '$' doubling) vs argv[1..] ('$' -> '$$') and '%' -> '%%'.
		for i, arg := range argv {
			q, qErr := systemdQuote(arg, "arg", i > 0)
			if qErr != nil {
				rt.Fatalf("systemdQuote(%q) err=%v", arg, qErr)
			}
			if countLoneChar(q, '%') != 0 {
				rt.Fatalf("systemdQuote(%q) left unescaped %%: %q", arg, q)
			}
			if i == 0 {
				if strings.Count(q, "$") != strings.Count(arg, "$") {
					rt.Fatalf("argv[0] unexpectedly doubled '$': arg=%q quoted=%q", arg, q)
				}
			} else {
				if strings.Count(q, "$") != 2*strings.Count(arg, "$") || countLoneChar(q, '$') != 0 {
					rt.Fatalf("argv[%d] failed to double '$': arg=%q quoted=%q", i, arg, q)
				}
			}
		}
		if countLoneChar(execStartLine, '%') != 0 {
			rt.Fatalf("ExecStart contains unescaped %%: %q", execStartLine)
		}

		// Invalid stateDir cases MUST be rejected.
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
		if _, err := systemdPathValue(badStateDir, "WorkingDirectory"); err == nil {
			rt.Fatalf("systemdPathValue accepted invalid path %q", badStateDir)
		}
		if _, err := RenderSystemdUnit(badStateDir, argv); err == nil {
			rt.Fatalf("RenderSystemdUnit accepted invalid stateDir %q", badStateDir)
		}

		// Invalid argv containing \r, \n, or \x00 MUST be rejected.
		badCtrl := rapid.SampledFrom([]string{"\r", "\n", "\x00"}).Draw(rt, "badCtrl")
		badArgv := append([]string(nil), argv...)
		badIdx := rapid.IntRange(0, len(badArgv)-1).Draw(rt, "badIdx")
		badArgv[badIdx] = badArgv[badIdx] + badCtrl + "ExecStartPre=/bin/evil"
		if _, err := RenderSystemdUnit(stateDir, badArgv); err == nil {
			rt.Fatalf("RenderSystemdUnit accepted control char %q in argv[%d]", badCtrl, badIdx)
		}
	})
}
