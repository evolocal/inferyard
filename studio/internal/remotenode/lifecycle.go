// Package remotenode implements the Go remote node agent speaking InferYard
// Control v2 and Tunnel v1 over TLS 1.3 mTLS.
package remotenode

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

const (
	StateDirEnvVar                      = "INFERYARD_NODE_STATE_DIR"
	configFileName                      = "agent_config.json"
	caCertFileName                      = "ca.pem"
	clientCertFileName                  = "client.pem"
	clientKeyFileName                   = "client.key"
	defaultJoinTimeout                  = 120 * time.Second
	defaultJoinConnectTimeout           = 5 * time.Second
	defaultJoinVerifyTimeout            = 15 * time.Second
	defaultDiscoveryTimeout             = 1800 * time.Millisecond
	defaultPairInfoTimeout              = 4 * time.Second
	LaunchAgentLabel                    = "io.inferyard.agent"
	LaunchAgentFilename                 = "io.inferyard.agent.plist"
	SystemdUnitFilename                 = "inferyard-agent.service"
	FallbackScriptFilename              = "start-agent.sh"
	WindowsRunKeyDefault                = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	WindowsRunValue                     = "InferYardAgent"
	AutostartMarkerFilename             = "autostart.json"
	AgentPIDFilename                    = "agent.pid"
	WindowsRunKeyEnvVar                 = "INFERYARD_WINDOWS_RUN_KEY"
	AutostartNoSpawnEnvVar              = "INFERYARD_AUTOSTART_NO_SPAWN"
	officialPrimaryReleaseBaseURL       = "https://updates.evolocal.ai/releases"
	officialReleaseBaseURL              = "https://github.com/evolocal/inferyard/releases/download"
	maxUpgradeBinaryBytes         int64 = 256 * 1024 * 1024
	upgradeDownloadTimeout              = 8 * time.Minute
	upgradeResponseHeaderTimeout        = 30 * time.Second
)

// SupportedInferyarddTargets lists all release (GOOS, GOARCH) pairs published for inferyardd.
var SupportedInferyarddTargets = [][2]string{
	{"darwin", "arm64"},
	{"darwin", "amd64"},
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"windows", "amd64"},
}

var (
	secretCredentialNames           = []string{caCertFileName, clientCertFileName, clientKeyFileName, configFileName}
	ignoredDiscoveryIfacePrefixes   = []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "cali", "podman", "bridge", "vmenet", "vmnet", "vboxnet", "awdl", "llw", "tun", "utun", "wintun", "tailscale", "wg"}
	ignoredDiscoveryVEthernetTokens = []string{"wsl", "default switch", "dockernat", "nat"}
	upgradeSemverRE                 = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	sha256LineRE                    = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(\S+)$`)
	trustedUpgradeHosts             = map[string]struct{}{
		"updates.evolocal.ai": {}, "github.com": {}, "api.github.com": {},
		"objects.githubusercontent.com": {}, "release-assets.githubusercontent.com": {}, "github-releases.githubusercontent.com": {},
	}
	userBinSymlinkSeq atomic.Uint64
)

type AgentConfig struct {
	SchemaVersion      int                      `json:"schema_version"`
	NodeID             string                   `json:"node_id"`
	DisplayName        string                   `json:"display_name,omitempty"`
	HubAddrs           []string                 `json:"hub_addrs"`
	HubSNI             string                   `json:"hub_sni,omitempty"`
	TSNet              *remote.TSNetRouteConfig `json:"tsnet,omitempty"`
	CASha256           string                   `json:"ca_sha256"`
	CAFile             string                   `json:"ca_file,omitempty"`
	ClientCertFile     string                   `json:"client_cert_file,omitempty"`
	ClientKeyFile      string                   `json:"client_key_file,omitempty"`
	AutostartMode      string                   `json:"autostart_mode,omitempty"`
	AllowedTunnelPorts []int                    `json:"allowed_tunnel_ports"`
	UVPath             string                   `json:"uv_path,omitempty"`
}

type Credentials struct {
	StateDir  string
	Config    AgentConfig
	TLSConfig *tls.Config
	CAPEM     []byte
}

type PairingResponse struct {
	OK              bool                     `json:"ok"`
	Decision        string                   `json:"decision,omitempty"`
	Error           string                   `json:"error,omitempty"`
	Message         string                   `json:"message,omitempty"`
	NodeID          string                   `json:"node_id"`
	DisplayName     string                   `json:"display_name,omitempty"`
	CACertPEM       string                   `json:"ca_cert_pem"`
	ClientCertPEM   string                   `json:"client_cert_pem"`
	ClientKeyPEM    string                   `json:"client_key_pem"`
	HubAddrs        []string                 `json:"hub_addrs"`
	HubSNI          string                   `json:"hub_sni,omitempty"`
	TSNet           *remote.TSNetRouteConfig `json:"tsnet,omitempty"`
	CertSerial      string                   `json:"cert_serial,omitempty"`
	CertFingerprint string                   `json:"cert_fingerprint,omitempty"`
}

type CommandRunner func(ctx context.Context, argv []string) ([]byte, error)
type savePairingConfig struct {
	runner    CommandRunner
	sid, goos string
}
type PairingError struct {
	Reason, Message string
	Err             error
}

func (e *PairingError) Error() string {
	if e == nil {
		return ""
	}
	return cmp.Or(e.Message, e.Reason)
}
func (e *PairingError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func pairErr(reason, msg string, err error) error {
	if msg == "" && err != nil {
		msg = err.Error()
	}
	return &PairingError{Reason: reason, Message: msg, Err: err}
}
func checkPair(err error, reason, msg string) {
	if err != nil {
		panic(bail{pairErr(reason, msg, err)})
	}
}

type JoinOptions struct {
	Code, CASha256, StateDir, SourceHint, CLIVersion, InferyarddBin string
	Hubs, DiscoverTargets                                           []string
	UseTSNet                                                        bool
	TSNetControlURL, TSNetHostname                                  string
	TSNetFactory                                                    remote.TSNetBackendFactory
	OnTSNetAuthURL                                                  func(authURL string)
	NoAutostart                                                     bool
	Timeout, ConnectTimeout, VerifyTimeout, DiscoverTimeout         time.Duration
	DiscoverPort                                                    int
	AutostartManager                                                *AutostartManager
	aclCfg                                                          savePairingConfig
}

type JoinResult struct {
	NodeID        string          `json:"node_id"`
	StateDir      string          `json:"state_dir"`
	HubAddrs      []string        `json:"hub_addrs"`
	TSNetHubAddrs []string        `json:"tsnet_hub_addrs,omitempty"`
	Autostart     AutostartResult `json:"autostart"`
}

type DiscoverOptions struct {
	Port    int
	Timeout time.Duration
	Targets []string
}
type DiscoveryResult struct {
	HubAddrs []string
	CASha256 string
}
type LANBroadcastPair struct{ LocalIP, Broadcast string }

func ResolveStateDir(explicit string) (string, error) {
	return catchVal(func() string {
		path := cmp.Or(strings.TrimSpace(explicit), strings.TrimSpace(os.Getenv(StateDirEnvVar)))
		switch {
		case path == "":
			path = filepath.Join(must(os.UserHomeDir()), ".inferyard", "node")
		case path == "~":
			path = must(os.UserHomeDir())
		case strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`):
			path = filepath.Join(must(os.UserHomeDir()), path[2:])
		}
		return filepath.Clean(must(filepath.Abs(path)))
	})
}

func stripChars(raw string, drop rune, lower bool) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == drop {
			return -1
		}
		return pick(lower, unicode.ToLower(r), r)
	}, raw)
}

func NormalizePairCode(raw string) (string, error) {
	if c := stripChars(raw, '-', false); len(c) == 6 && !strings.ContainsFunc(c, func(r rune) bool { return r < '0' || r > '9' }) {
		return c, nil
	}
	return "", errors.New("pairing code must be 6 digits")
}

func NormalizeFingerprint(raw string) (string, error) {
	if c := stripChars(raw, ':', true); len(c) == 64 && isHexString(c) {
		return c, nil
	}
	return "", errors.New("CA fingerprint must be a SHA-256 hex value")
}

func ParseHubAddr(raw string) (string, int, error) {
	trimmed := strings.TrimSpace(raw)
	host, portStr, err := net.SplitHostPort(trimmed)
	if trimmed == "" || strings.Contains(trimmed, "://") || strings.ContainsFunc(trimmed, unicode.IsSpace) || err != nil || host == "" {
		return "", 0, errors.New("hub must be host:port")
	}
	if portStr == "" || strings.ContainsFunc(portStr, func(r rune) bool { return r < '0' || r > '9' }) {
		return "", 0, errors.New("hub port must be an integer")
	}
	if port, err := strconv.Atoi(portStr); err == nil && port >= 1 && port <= 65535 {
		return host, port, nil
	}
	return "", 0, errors.New("invalid hub address")
}

func NormalizeHubAddrsInput(values []string) ([]string, error) { return normalizeHubList(values, true) }

func normalizeHubList(values []string, splitComma bool) ([]string, error) {
	return catchVal(func() []string {
		var out []string
		for _, raw := range values {
			for _, part := range pick(splitComma, strings.Split(raw, ","), []string{raw}) {
				if !splitComma && strings.TrimSpace(part) == "" {
					continue
				}
				host, port, err := ParseHubAddr(part)
				check(err)
				out = append(out, net.JoinHostPort(host, strconv.Itoa(port)))
			}
		}
		out = dedupe(out)
		mustErr(len(out) > 0, "at least one hub address is required")
		return out
	})
}

func matchesSPKIPin(cert *x509.Certificate, pinnedHex string) bool {
	d := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return subtle.ConstantTimeCompare([]byte(hex.EncodeToString(d[:])), []byte(pinnedHex)) == 1
}

func verifyPeerCertChain(rawCerts [][]byte, roots *x509.CertPool, pinnedHex, dnsName string) error {
	return catchErr(func() {
		mustErr(len(rawCerts) > 0, "server presented no certificates")
		certs := mapSlice(rawCerts, func(raw []byte) *x509.Certificate { return must(x509.ParseCertificate(raw)) })
		inter, skipIdx := x509.NewCertPool(), -1
		if pinnedHex != "" {
			skipIdx = slices.IndexFunc(certs, func(c *x509.Certificate) bool { return matchesSPKIPin(c, pinnedHex) })
			mustErr(skipIdx >= 0, "pinned CA SPKI fingerprint does not match peer certificate chain")
			roots = x509.NewCertPool()
			roots.AddCert(certs[skipIdx])
		}
		for i, c := range certs {
			if i != 0 && i != skipIdx {
				inter.AddCert(c)
			}
		}
		must(certs[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: dnsName, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}))
	})
}

func BuildClientTLSConfig(caPEM, clientCertPEM, clientKeyPEM []byte) (*tls.Config, error) {
	return catchVal(func() *tls.Config {
		roots := x509.NewCertPool()
		mustErr(roots.AppendCertsFromPEM(caPEM), "invalid CA certificate PEM")
		return &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{must(tls.X509KeyPair(clientCertPEM, clientKeyPEM))}, InsecureSkipVerify: true,
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error { return verifyPeerCertChain(raw, roots, "", "") },
		}
	})
}

func BuildPairingTLSConfig(serverHost, expectedCASHA256 string) (*tls.Config, error) {
	return catchVal(func() *tls.Config {
		pinned, dnsName := must(NormalizeFingerprint(expectedCASHA256)), strings.Trim(strings.TrimSpace(serverHost), "[]")
		mustErr(dnsName != "", "server host is required")
		return &tls.Config{
			MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, ServerName: dnsName, InsecureSkipVerify: true,
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				return verifyPeerCertChain(raw, nil, pinned, dnsName)
			},
		}
	})
}

func verifyCAPEMPin(caPEM []byte, expectedHex string) error {
	normalized, err := NormalizeFingerprint(expectedHex)
	if err != nil {
		return errors.New("invalid ca_sha256 fingerprint")
	}
	for block, rest := pem.Decode(caPEM); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == "CERTIFICATE" {
			if cert, err := x509.ParseCertificate(block.Bytes); err == nil && matchesSPKIPin(cert, normalized) {
				return nil
			}
		}
	}
	return errors.New("ca.pem does not match ca_sha256 SPKI pin")
}

func requireRealDir(path string) error {
	if info, err := os.Lstat(path); err != nil || isLinkOrReparse(info) || !info.IsDir() {
		return cmp.Or(err, errors.New("node state directory must be a real directory"))
	}
	return nil
}

func readRegularNoSymlink(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular non-symlink file", filepath.Base(path))
	}
	return os.ReadFile(path)
}

func LoadCredentials(stateDir string) (*Credentials, error) {
	return catchVal(func() *Credentials {
		resolved := must(ResolveStateDir(stateDir))
		check(requireRealDir(resolved))
		files := mapSlice(secretCredentialNames, func(name string) []byte { return must(readRegularNoSymlink(filepath.Join(resolved, name))) })
		var cfg AgentConfig
		check(json.Unmarshal(files[3], &cfg))
		mustErr(cfg.SchemaVersion == 1 && strings.TrimSpace(cfg.NodeID) != "", "invalid node agent config")
		cfg.HubAddrs = must(normalizeOptionalHubList(cfg.HubAddrs, false))
		if cfg.TSNet != nil && cfg.TSNet.Enabled {
			cfg.TSNet.HubAddrs = must(normalizeOptionalHubList(cfg.TSNet.HubAddrs, false))
			cfg.TSNet.ControlURL = must(remote.NormalizeTSNetControlURL(cfg.TSNet.ControlURL))
			mustErr(len(cfg.TSNet.HubAddrs) > 0, "tsnet route requires at least one hub address")
		}
		mustErr(len(cfg.HubAddrs) > 0 || (cfg.TSNet != nil && cfg.TSNet.Enabled && len(cfg.TSNet.HubAddrs) > 0), "at least one hub address is required")
		cfg.NodeID, cfg.CASha256, cfg.UVPath, cfg.HubSNI = strings.TrimSpace(cfg.NodeID), strings.TrimSpace(cfg.CASha256), strings.TrimSpace(cfg.UVPath), strings.TrimSpace(cfg.HubSNI)
		if cfg.CASha256 != "" {
			check(verifyCAPEMPin(files[0], cfg.CASha256))
		}
		return &Credentials{StateDir: resolved, Config: cfg, TLSConfig: must(BuildClientTLSConfigWithSNI(files[0], files[1], files[2], cfg.HubSNI)), CAPEM: files[0]}
	})
}

func defaultCommandRunner(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	exe := argv[0]
	if runtime.GOOS == "windows" {
		if low := strings.ToLower(strings.TrimSpace(exe)); low == "whoami" || low == "icacls" {
			if cand := filepath.Join(cmp.Or(strings.TrimSpace(os.Getenv("SystemRoot")), `C:\Windows`), "System32", low+".exe"); isPlainRegularFile(cand) {
				exe = cand
			}
		}
	}
	return exec.CommandContext(ctxOrBg(ctx), exe, argv[1:]...).Output()
}

func WindowsACLCommand(path, sid string, isDir bool) ([]string, error) {
	if !strings.HasPrefix(sid, "S-") || strings.ContainsAny(sid, "\r\n\x00") || path == "" || strings.ContainsAny(path, "\r\n\x00") {
		return nil, errors.New("invalid Windows SID or ACL path")
	}
	return []string{"icacls", path, "/inheritance:r", "/grant:r", "*" + sid + pick(isDir, ":(OI)(CI)F", ":F")}, nil
}

func ParseWindowsSIDOutput(raw string) (string, error) {
	for _, line := range strings.Split(raw, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			if parts := strings.Split(trimmed, ","); len(parts) >= 2 {
				if sid := strings.Trim(strings.TrimSpace(parts[1]), `"`); strings.HasPrefix(sid, "S-") && !strings.ContainsAny(sid, "\r\n\x00") {
					return sid, nil
				}
			}
			break
		}
	}
	return "", errors.New("Windows user SID unavailable")
}

func restrictWindowsACLTarget(ctx context.Context, cfg *savePairingConfig, path string, isDir bool) error {
	return catchErr(func() {
		ctx, runner := ctxOrBg(ctx), pick(cfg.runner != nil, cfg.runner, defaultCommandRunner)
		if cfg.sid == "" {
			qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			out, err := runner(qCtx, []string{"whoami", "/user", "/fo", "csv", "/nh"})
			cancel()
			check(err)
			cfg.sid = must(ParseWindowsSIDOutput(string(out)))
		}
		cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		must(runner(cCtx, must(WindowsACLCommand(path, cfg.sid, isDir))))
	})
}

func SavePairing(stateDir string, resp PairingResponse, caSHA256, autostartMode string, cfgOpts ...savePairingConfig) (AgentConfig, error) {
	return catchVal(func() AgentConfig {
		var acl savePairingConfig
		if len(cfgOpts) > 0 {
			acl = cfgOpts[0]
		}
		mustErr(strings.TrimSpace(resp.NodeID) != "" && resp.CACertPEM != "" && resp.ClientCertPEM != "" && resp.ClientKeyPEM != "", "approved pairing response is missing credentials")
		pinned := must(NormalizeFingerprint(caSHA256))
		mustErr(verifyCAPEMPin([]byte(resp.CACertPEM), pinned) == nil, "returned CA certificate does not match pinned SPKI")
		hubs, hErr := normalizeOptionalHubList(resp.HubAddrs, false)
		check(hErr)
		var tsCfg *remote.TSNetRouteConfig
		if resp.TSNet != nil && resp.TSNet.Enabled {
			tsHubs := must(normalizeOptionalHubList(resp.TSNet.HubAddrs, false))
			tsCtrl := must(remote.NormalizeTSNetControlURL(resp.TSNet.ControlURL))
			if len(tsHubs) > 0 {
				tsCfg = &remote.TSNetRouteConfig{Enabled: true, HubAddrs: tsHubs, ControlURL: tsCtrl}
			}
		}
		mustErr(len(hubs) > 0 || tsCfg != nil, "approved pairing response is missing hub_addrs")
		if hubs == nil {
			hubs = []string{}
		}
		root := must(ResolveStateDir(stateDir))
		if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
			check(os.MkdirAll(root, 0o700))
		}
		check(requireRealDir(root))
		paths := mapSlice(secretCredentialNames, func(name string) string {
			p := filepath.Join(root, name)
			if _, err := os.Lstat(p); err == nil {
				check(fmt.Errorf("node credentials already exist (%s): %w", name, os.ErrExist))
			} else if !errors.Is(err, os.ErrNotExist) {
				check(err)
			}
			return p
		})
		agentCfg := AgentConfig{
			SchemaVersion: 1, NodeID: strings.TrimSpace(resp.NodeID), DisplayName: resp.DisplayName,
			HubAddrs: hubs, HubSNI: strings.TrimSpace(resp.HubSNI), TSNet: tsCfg,
			CASha256: pinned, CAFile: caCertFileName, ClientCertFile: clientCertFileName,
			ClientKeyFile: clientKeyFileName, AutostartMode: autostartMode, AllowedTunnelPorts: []int{},
		}
		if uvPath := strings.TrimSpace(os.Getenv("INFERYARD_UV")); filepath.IsAbs(uvPath) {
			agentCfg.UVPath = uvPath
		}
		cfgJSON := must(json.MarshalIndent(agentCfg, "", "  "))
		applyACL := func(p string, isDir bool) error {
			switch acl.goos {
			case "windows":
				return restrictWindowsACLTarget(context.Background(), &acl, p, isDir)
			case "":
				return restrictPlatformACL(context.Background(), p, isDir, &acl)
			}
			return nil
		}
		committed := false
		defer func() {
			if !committed {
				for _, p := range paths {
					_ = os.Remove(p)
				}
			}
		}()
		mustErr(applyACL(root, true) == nil, "failed to restrict state directory ACL")
		contents := [][]byte{[]byte(resp.CACertPEM), []byte(resp.ClientCertPEM), []byte(resp.ClientKeyPEM), append(cfgJSON, '\n')}
		for i, p := range paths {
			check(writeAtomicPrivateFile(p, contents[i], 0o600))
			mustErr(applyACL(p, false) == nil, "failed to restrict credential file ACL")
		}
		committed = true
		return agentCfg
	})
}

// --- Zero-IP Join, LAN UDP discovery & HTTP /pair-info ---

func Join(ctx context.Context, opts JoinOptions) (JoinResult, error) {
	return catchVal(func() JoinResult {
		ctx = ctxOrBg(ctx)
		code, err := NormalizePairCode(opts.Code)
		checkPair(err, "invalid_pair_code", "")
		stateDir, err := ResolveStateDir(opts.StateDir)
		checkPair(err, "invalid_state_dir", "")
		var candidates []string
		pinnedCA, sourceHint := strings.TrimSpace(opts.CASha256), opts.SourceHint
		var tsSess *nodeTSNetSession
		var dialFn dialFunc
		if opts.UseTSNet {
			if len(opts.Hubs) == 0 {
				check(pairErr("invalid_hub", "--tsnet pairing requires --hub <tailscale-ip:port>", nil))
			}
			candidates, err = NormalizeHubAddrsInput(opts.Hubs)
			checkPair(err, "invalid_hub", "")
			if pinnedCA == "" {
				check(pairErr("invalid_ca_sha256", "--tsnet pairing requires --ca-sha256", nil))
			}
			pinnedCA, err = NormalizeFingerprint(pinnedCA)
			checkPair(err, "invalid_ca_sha256", "")
			sourceHint = cmp.Or(sourceHint, "Tailscale")
			tsSess, err = startNodeTSNet(ctx, stateDir, opts.TSNetHostname, opts.TSNetControlURL, opts.TSNetFactory, opts.OnTSNetAuthURL)
			checkPair(err, "tsnet_start_failed", "")
			defer func() { _ = tsSess.Close() }()
			waitCtx, cancelWait := context.WithTimeout(ctx, durationOr(opts.Timeout, defaultJoinTimeout))
			waitErr := tsSess.WaitConnected(waitCtx)
			cancelWait()
			if waitErr != nil {
				if errors.Is(waitErr, context.DeadlineExceeded) || errors.Is(waitErr, context.Canceled) {
					checkPair(waitErr, "tsnet_login_timeout", "timed out waiting for embedded Tailscale connection")
				}
				checkPair(waitErr, "tsnet_login_failed", "")
			}
			dialFn = tsSess.Dial
		} else if len(opts.Hubs) == 0 {
			disc, dErr := DiscoverHubLAN(ctx, code, DiscoverOptions{Port: opts.DiscoverPort, Timeout: opts.DiscoverTimeout, Targets: opts.DiscoverTargets})
			checkPair(dErr, "hub_discovery_timeout", "no active InferYard Studio pairing session found on LAN")
			candidates, err = NormalizeHubAddrsInput(disc.HubAddrs)
			checkPair(err, "pairing_response_invalid", "")
			pinnedCA, sourceHint = cmp.Or(pinnedCA, disc.CASha256), cmp.Or(sourceHint, "LAN")
		} else {
			candidates, err = NormalizeHubAddrsInput(opts.Hubs)
			checkPair(err, "invalid_hub", "")
			if pinnedCA == "" {
				neg, nErr := FetchPairInfo(ctx, candidates, code, defaultPairInfoTimeout)
				checkPair(nErr, "pairing_connection_failed", "unable to negotiate pairing session with hub")
				candidates, err = NormalizeHubAddrsInput(neg.HubAddrs)
				checkPair(err, "pairing_response_invalid", "")
				pinnedCA = neg.CASha256
			}
		}
		if strings.TrimSpace(opts.CASha256) != "" {
			pinnedCA, err = NormalizeFingerprint(pinnedCA)
			checkPair(err, "invalid_ca_sha256", "")
		}
		cliVer, autoMode := cmp.Or(strings.TrimSpace(opts.CLIVersion), defaultCLIVersion), pick(opts.NoAutostart, "none", runtime.GOOS)
		hostname, _ := os.Hostname()
		hwJSON, _ := json.Marshal(map[string]any{"logical_cpus": runtime.NumCPU()})
		hello := map[string]any{
			"code": code, "hostname": hostname, "os": runtime.GOOS, "arch": runtime.GOARCH,
			"platform": runtime.GOOS + "/" + runtime.GOARCH, "cli_version": cliVer, "hardware_summary": string(hwJSON),
			"device_snapshot": map[string]any{"logical_cpus": runtime.NumCPU(), "os": runtime.GOOS, "arch": runtime.GOARCH},
			"autostart_mode":  autoMode, "source_hint": sourceHint,
		}
		timeout, connectTimeout := durationOr(opts.Timeout, defaultJoinTimeout), durationOr(opts.ConnectTimeout, defaultJoinConnectTimeout)
		var resp PairingResponse
		var pairedHub string
		var errs []map[string]string
		for _, hubAddr := range candidates {
			checkPair(ctx.Err(), "pairing_connection_failed", "")
			if r, pErr := pairAtHubWithDialer(ctx, dialFn, hubAddr, hello, pinnedCA, timeout, connectTimeout); pErr == nil {
				resp, pairedHub = r, hubAddr
				break
			} else {
				reason := "pairing_connection_failed"
				if pe, ok := errors.AsType[*PairingError](pErr); ok && pe.Reason != "" {
					reason = pe.Reason
				}
				errs = append(errs, map[string]string{"hub": hubAddr, "reason": reason})
			}
		}
		switch {
		case pairedHub == "":
			enc, _ := json.Marshal(errs)
			check(pairErr("pairing_connection_failed", string(enc), nil))
		case resp.Decision == string(remote.PairingReject) || !resp.OK:
			check(pairErr("pair_rejected", cmp.Or(strings.TrimSpace(resp.Message), strings.TrimSpace(resp.Error), "pairing rejected"), nil))
		case resp.Decision != string(remote.PairingApprove):
			check(pairErr("pairing_response_invalid", "", nil))
		}
		if opts.UseTSNet {
			tsHubs := dedupe(append([]string{pairedHub}, candidates...))
			if resp.TSNet != nil && len(resp.TSNet.HubAddrs) > 0 {
				tsHubs = dedupe(append(tsHubs, resp.TSNet.HubAddrs...))
			}
			ctrlURL := opts.TSNetControlURL
			if resp.TSNet != nil && resp.TSNet.ControlURL != "" {
				ctrlURL = resp.TSNet.ControlURL
			}
			resp.TSNet = &remote.TSNetRouteConfig{Enabled: true, HubAddrs: tsHubs, ControlURL: ctrlURL}
		}
		cfg, err := SavePairing(stateDir, resp, pinnedCA, autoMode, opts.aclCfg)
		checkPair(err, pick(errors.Is(err, os.ErrExist), "credentials_exist", "pairing_save_failed"), "")
		creds, lastErr := LoadCredentials(stateDir)
		verified := false
		if lastErr == nil {
			verifyTargets := dedupe(append(append([]string{pairedHub}, candidates...), cfg.HubAddrs...))
			if opts.UseTSNet && cfg.TSNet != nil {
				verifyTargets = dedupe(append(append([]string{pairedHub}, cfg.TSNet.HubAddrs...), verifyTargets...))
			}
			for _, target := range verifyTargets {
				if lastErr = verifyPairedHubControlV2WithDialer(ctx, dialFn, creds, target, cliVer, string(hwJSON), durationOr(opts.VerifyTimeout, defaultJoinVerifyTimeout)); lastErr == nil {
					verified = true
					break
				}
			}
		}
		if !verified {
			if root, rErr := ResolveStateDir(stateDir); rErr == nil && requireRealDir(root) == nil {
				for _, name := range secretCredentialNames {
					if p := filepath.Join(root, name); !isSymlinkPath(p) {
						_ = os.Remove(p)
					}
				}
			}
			check(pairErr("paired_hub_verification_failed", cmp.Or(lastErr, errors.New("paired hub verification failed")).Error(), lastErr))
		}
		if tsSess != nil {
			_ = tsSess.Close()
		}
		var tsAddrsOut []string
		if cfg.TSNet != nil && cfg.TSNet.Enabled {
			tsAddrsOut = cfg.TSNet.HubAddrs
		}
		result := JoinResult{NodeID: cfg.NodeID, StateDir: stateDir, HubAddrs: cfg.HubAddrs, TSNetHubAddrs: tsAddrsOut, Autostart: AutostartResult{Mode: "none"}}
		if !opts.NoAutostart {
			binPath := strings.TrimSpace(opts.InferyarddBin)
			if binPath == "" {
				exe, eErr := os.Executable()
				checkPair(eErr, "autostart_install_failed", "")
				binPath = filepath.Clean(exe)
			}
			res, iErr := cmp.Or(opts.AutostartManager, NewAutostartManager(stateDir)).Install(ctx, AutostartInstallOptions{Activate: true, Command: []string{binPath, "node", "connect", "--state-dir", stateDir}})
			checkPair(iErr, "autostart_install_failed", "")
			checkPair(WriteAutostartMarker(stateDir, res), "autostart_install_failed", "write autostart marker failed")
			result.Autostart = res
		}
		return result
	})
}

func pairAtHubWithDialer(ctx context.Context, dialFn dialFunc, hubAddr string, hello map[string]any, pinnedCA string, timeout, connectTimeout time.Duration) (PairingResponse, error) {
	return catchVal(func() PairingResponse {
		host, _, err := ParseHubAddr(hubAddr)
		checkPair(err, "pairing_connection_failed", "")
		tlsCfg, err := pairingTLSConfigForTarget(host, pinnedCA)
		checkPair(err, "pairing_connection_failed", "")
		dialTimeout := min(timeout, connectTimeout)
		dialCtx, cancelDial := context.WithTimeout(ctx, dialTimeout)
		defer cancelDial()
		var raw net.Conn
		if dialFn != nil {
			raw, err = dialFn(dialCtx, "tcp", hubAddr)
		} else {
			raw, err = (&net.Dialer{Timeout: dialTimeout}).DialContext(dialCtx, "tcp", hubAddr)
		}
		checkPair(err, "pairing_connection_failed", "")
		tlsConn := tls.Client(raw, tlsCfg)
		_ = tlsConn.SetDeadline(time.Now().Add(dialTimeout))
		if hErr := tlsConn.HandshakeContext(dialCtx); hErr != nil {
			_ = tlsConn.Close()
			checkPair(hErr, "pairing_connection_failed", "")
		}
		_ = tlsConn.SetDeadline(time.Time{})
		stopWatch := watchContextCloseConn(ctx, tlsConn)
		defer func() { stopWatch(); _ = tlsConn.Close() }()
		payload, err := json.Marshal(hello)
		if err != nil || len(payload)+1 > remote.MaxControlLineBytes {
			check(pairErr("pairing_connection_failed", "invalid pairing hello", err))
		}
		_ = tlsConn.SetWriteDeadline(time.Now().Add(dialTimeout))
		_, wErr := tlsConn.Write(append(append([]byte(remote.HandshakePairPrefix+"\n"), payload...), '\n'))
		checkPair(wErr, "pairing_connection_failed", "")
		_ = tlsConn.SetWriteDeadline(time.Time{})
		_ = tlsConn.SetReadDeadline(time.Now().Add(timeout))
		line, rErr := bufio.NewReaderSize(io.LimitReader(tlsConn, remote.MaxControlLineBytes+1), 16*1024).ReadBytes('\n')
		var resp PairingResponse
		if trimmed := bytes.TrimSpace(line); rErr != nil || len(line) > remote.MaxControlLineBytes || len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &resp) != nil {
			check(pairErr("pairing_response_invalid", "invalid pairing response", rErr))
		}
		return resp
	})
}

func verifyPairedHubControlV2WithDialer(ctx context.Context, dialFn dialFunc, creds *Credentials, target, cliVersion, hwJSON string, timeout time.Duration) error {
	return catchErr(func() {
		tCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		conn := must(remote.DialControlV2WithDialer(tCtx, dialFn, target, creds.TLSConfig))
		stopWatch := watchContextCloseConn(tCtx, conn)
		defer func() { stopWatch(); _ = conn.Close() }()
		if deadline, ok := tCtx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		hostname, _ := os.Hostname()
		helloData := must(json.Marshal(remote.ControlV2Hello{
			NodePeerInfo: remote.NodePeerInfo{
				NodeID: creds.Config.NodeID, Hostname: hostname, OS: runtime.GOOS, Arch: runtime.GOARCH,
				Platform: runtime.GOOS + "/" + runtime.GOARCH, CLIVersion: cliVersion, HardwareSummary: hwJSON, Transport: "mtls",
			},
			ProtocolVersion: remote.ProtocolVersionV2, VerifyOnly: true,
		}))
		check(remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FrameHello, Data: helloData}))
		check(remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FramePing}))
		reader := bufio.NewReaderSize(conn, 16*1024)
		for range 8 {
			if must(remote.ReadControlV2Frame(reader)).Type == remote.ControlV2FramePong {
				return
			}
		}
		mustErr(false, "missing control v2 pong")
	})
}

func newDiscoveryNonceAndKey(normCode string) (string, []byte, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, err
	}
	nonce := hex.EncodeToString(raw[:])
	key, err := remote.DiscoveryMACKey(normCode, nonce)
	return nonce, key, err
}

func parseVerifiedOfferWithKey(raw, key []byte, nonce, senderHost string) (DiscoveryResult, bool) {
	var offer struct {
		Magic    string   `json:"magic"`
		Nonce    string   `json:"nonce"`
		HubPort  int      `json:"hub_port"`
		HubAddrs []string `json:"hub_addrs"`
		CASha256 string   `json:"ca_sha256"`
		MAC      string   `json:"mac"`
	}
	if json.Unmarshal(raw, &offer) != nil || offer.Magic != remote.DiscoveryMagic || offer.Nonce != nonce || len(offer.HubAddrs) == 0 || slices.Contains(offer.HubAddrs, "") {
		return DiscoveryResult{}, false
	}
	caSHA256, err := NormalizeFingerprint(offer.CASha256)
	if err != nil || subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(offer.MAC))), []byte(remote.DiscoveryOfferMAC(key, nonce, caSHA256, offer.HubPort, offer.HubAddrs))) != 1 {
		return DiscoveryResult{}, false
	}
	var ordered []string
	if senderHost != "" && offer.HubPort >= 1 && offer.HubPort <= 65535 {
		ordered = append(ordered, net.JoinHostPort(senderHost, strconv.Itoa(offer.HubPort)))
	}
	return DiscoveryResult{HubAddrs: dedupe(append(ordered, offer.HubAddrs...)), CASha256: caSHA256}, true
}

func DiscoverHubLAN(ctx context.Context, code string, opts DiscoverOptions) (DiscoveryResult, error) {
	return catchVal(func() DiscoveryResult {
		ctx = ctxOrBg(ctx)
		nonce, key, err := newDiscoveryNonceAndKey(must(NormalizePairCode(code)))
		check(err)
		packet, _ := json.Marshal(map[string]string{"magic": remote.DiscoveryMagic, "nonce": nonce, "mac": remote.DiscoveryProbeMAC(key, nonce)})
		port, timeout := cmp.Or(opts.Port, remote.DefaultHubPort), durationOr(opts.Timeout, defaultDiscoveryTimeout)
		sockets := openDiscoverySockets(ctx, port, opts.Targets)
		mustErr(len(sockets) > 0, "no UDP discovery sockets available")
		discCtx, cancel := context.WithTimeout(ctx, max(200*time.Millisecond, timeout))
		defer cancel()
		stop, foundCh := make(chan struct{}), make(chan DiscoveryResult, 1)
		var wg sync.WaitGroup
		for _, entry := range sockets {
			c := entry.conn
			wg.Go(func() {
				for buf := make([]byte, 4096); ; {
					n, rAddr, rErr := c.ReadFrom(buf)
					if rErr != nil {
						if ne, ok := errors.AsType[net.Error](rErr); isClosedChan(stop) || errors.Is(rErr, net.ErrClosed) || (ok && ne.Timeout()) {
							return
						}
						continue
					}
					sender := ""
					if ua, ok := rAddr.(*net.UDPAddr); ok && ua.IP != nil {
						sender = ua.IP.String()
					} else if rAddr != nil {
						sender, _, _ = net.SplitHostPort(rAddr.String())
					}
					if res, ok := parseVerifiedOfferWithKey(buf[:n], key, nonce, sender); ok {
						select {
						case foundCh <- res:
						default:
						}
						return
					}
				}
			})
		}
		defer func() {
			close(stop)
			for _, e := range sockets {
				_ = e.conn.Close()
			}
			wg.Wait()
		}()
		for range 3 {
			if discCtx.Err() != nil {
				break
			}
			for _, e := range sockets {
				for _, dst := range e.dests {
					_, _ = e.conn.WriteTo(packet, dst)
				}
			}
			timer := time.NewTimer(max(150*time.Millisecond, timeout/3))
			select {
			case res := <-foundCh:
				timer.Stop()
				return res
			case <-discCtx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}
		select {
		case res := <-foundCh:
			return res
		default:
			mustErr(false, "hub discovery timed out")
			return DiscoveryResult{}
		}
	})
}

func FetchPairInfo(ctx context.Context, hubs []string, code string, timeout time.Duration) (DiscoveryResult, error) {
	return catchVal(func() DiscoveryResult {
		ctx, normCode, normHubs := ctxOrBg(ctx), must(NormalizePairCode(code)), must(NormalizeHubAddrsInput(hubs))
		timeout = durationOr(timeout, defaultPairInfoTimeout)
		if udpRes, err := DiscoverHubLAN(ctx, normCode, DiscoverOptions{Timeout: min(450*time.Millisecond, timeout), Targets: normHubs}); err == nil {
			return DiscoveryResult{HubAddrs: dedupe(append(slices.Clone(normHubs), udpRes.HubAddrs...)), CASha256: udpRes.CASha256}
		}
		transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: timeout}).DialContext}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		for _, rawHub := range normHubs {
			host, _, hErr := ParseHubAddr(rawHub)
			nonce, key, kErr := newDiscoveryNonceAndKey(normCode)
			if ctx.Err() != nil || hErr != nil || kErr != nil {
				continue
			}
			if verified, ok := func() (DiscoveryResult, bool) {
				reqCtx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				q := url.Values{"nonce": {nonce}, "mac": {remote.DiscoveryProbeMAC(key, nonce)}}.Encode()
				req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("http://%s/pair-info?%s", rawHub, q), nil)
				if err != nil {
					return DiscoveryResult{}, false
				}
				resp, err := client.Do(req)
				if err != nil {
					return DiscoveryResult{}, false
				}
				defer func() { _ = resp.Body.Close() }()
				if body, bErr := io.ReadAll(io.LimitReader(resp.Body, 8192)); bErr == nil && resp.StatusCode == http.StatusOK {
					return parseVerifiedOfferWithKey(body, key, nonce, host)
				}
				return DiscoveryResult{}, false
			}(); ok {
				return DiscoveryResult{HubAddrs: dedupe(append([]string{rawHub}, verified.HubAddrs...)), CASha256: verified.CASha256}
			}
		}
		mustErr(false, "unable to negotiate pairing session with hub")
		return DiscoveryResult{}
	})
}

type discoverySocketEntry struct {
	conn  net.PacketConn
	dests []*net.UDPAddr
}

func ActiveLANIPv4Broadcasts() []LANBroadcastPair {
	rawIfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var pairs []LANBroadcastPair
	for _, iface := range rawIfaces {
		low := strings.ToLower(strings.TrimSpace(iface.Name))
		virt := pick(strings.HasPrefix(low, "vethernet"),
			slices.ContainsFunc(ignoredDiscoveryVEthernetTokens, func(t string) bool { return strings.Contains(low, t) }),
			slices.ContainsFunc(ignoredDiscoveryIfacePrefixes, func(p string) bool { return strings.HasPrefix(low, p) }))
		if iface.Flags&net.FlagUp == 0 || virt {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4, m := ipNet.IP.To4(), ipNet.Mask
			if len(m) == net.IPv6len {
				m = m[12:16]
			}
			ones, bits := net.IPMask(m).Size()
			if ip4 != nil && !ip4.IsLoopback() && !ip4.IsUnspecified() && !ip4.IsMulticast() && !ip4.IsLinkLocalUnicast() && !ip4.IsLinkLocalMulticast() && !(ip4[0] == 198 && (ip4[1]&0xfe) == 18) && len(m) == net.IPv4len && bits == 32 && ones < 31 {
				pairs = append(pairs, LANBroadcastPair{LocalIP: ip4.String(), Broadcast: net.IP{ip4[0] | ^m[0], ip4[1] | ^m[1], ip4[2] | ^m[2], ip4[3] | ^m[3]}.String()})
			}
		}
	}
	return dedupe(pairs)
}

func openDiscoverySockets(ctx context.Context, port int, explicitTargets []string) []discoverySocketEntry {
	var entries []discoverySocketEntry
	addSocket := func(bindIP string, raws []string) {
		conn, err := openDiscoveryUDPSocket(ctx, bindIP)
		if err != nil {
			return
		}
		var dests []*net.UDPAddr
		for _, raw := range dedupe(raws) {
			if a, err := net.ResolveUDPAddr("udp4", raw); err == nil && a.IP != nil && a.Port >= 1 && a.Port <= 65535 {
				dests = append(dests, a)
			}
		}
		entries = append(entries, discoverySocketEntry{conn: conn, dests: dests})
	}
	var lanPairs []LANBroadcastPair
	portStr, targets := strconv.Itoa(port), explicitTargets
	if len(targets) == 0 {
		lanPairs = ActiveLANIPv4Broadcasts()
		for _, p := range lanPairs {
			targets = append(targets, net.JoinHostPort(p.Broadcast, portStr))
		}
		targets = append(targets, net.JoinHostPort(remote.DiscoveryMulticastAddr, portStr), net.JoinHostPort("255.255.255.255", portStr), net.JoinHostPort("127.0.0.1", portStr))
	}
	addSocket("0.0.0.0", targets)
	for _, pair := range lanPairs {
		addSocket(pair.LocalIP, []string{net.JoinHostPort(pair.Broadcast, portStr), net.JoinHostPort(remote.DiscoveryMulticastAddr, portStr), net.JoinHostPort("255.255.255.255", portStr)})
	}
	return entries
}

// --- Autostart management ---

type AutostartInstallOptions struct {
	Activate bool
	Command  []string
	NoSpawn  bool
}

type AutostartResult struct {
	Mode    string   `json:"mode"`
	Path    string   `json:"path,omitempty"`
	Key     string   `json:"key,omitempty"`
	Value   string   `json:"value,omitempty"`
	Command []string `json:"command,omitempty"`
	PID     *int     `json:"pid,omitempty"`
}

type AutostartUninstallResult struct {
	Removed bool   `json:"removed"`
	Path    string `json:"path,omitempty"`
}

type AutostartManager struct {
	StateDir, GOOS, RegistryKey string
	Runner                      CommandRunner
	Directories                 map[string]string
	Spawner                     func(stateDir string, command []string) (int, error)
	UID                         *int
	HasSystemd                  *bool
}

func NewAutostartManager(stateDir string) *AutostartManager {
	return &AutostartManager{StateDir: stateDir, GOOS: runtime.GOOS}
}
func (m *AutostartManager) targetOS() string {
	return cmp.Or(strings.ToLower(strings.TrimSpace(m.GOOS)), runtime.GOOS)
}
func (m *AutostartManager) targetUID() int { return pick(m.UID != nil, deref(m.UID), currentUID()) }
func resolveWindowsRunKey(explicit string) string {
	return cmp.Or(strings.TrimSpace(explicit), strings.TrimSpace(os.Getenv(WindowsRunKeyEnvVar)), WindowsRunKeyDefault)
}

func WriteAutostartMarker(stateDir string, result AutostartResult) error {
	return catchErr(func() {
		resolved := must(ResolveStateDir(stateDir))
		check(os.MkdirAll(resolved, 0o700))
		check(setConfigKVJSON(nil, resolved, kvKeyAutostart, result))
	})
}

func readAutostartMarkerMap(ref *agentDBRef, stateDir string) (map[string]any, bool) {
	raw, ok := getConfigKV(ref, stateDir, kvKeyAutostart)
	var doc map[string]any
	return doc, ok && json.Unmarshal([]byte(raw), &doc) == nil && len(doc) > 0
}

func (m *AutostartManager) runCommand(ctx context.Context, argv []string) error {
	cCtx, cancel := context.WithTimeout(ctxOrBg(ctx), 30*time.Second)
	defer cancel()
	_, err := pick(m.Runner != nil, m.Runner, defaultCommandRunner)(cCtx, argv)
	return err
}

func (m *AutostartManager) autostartPaths(stateDir string) (plist, unit, script string) {
	goos := m.targetOS()
	home, hErr := os.UserHomeDir()
	if d := strings.TrimSpace(m.Directories["launch_agents"]); d != "" {
		plist = filepath.Join(d, LaunchAgentFilename)
	} else if hErr == nil {
		plist = filepath.Join(home, "Library", "LaunchAgents", LaunchAgentFilename)
	} else if goos == "darwin" {
		check(hErr)
	}
	sdDir := strings.TrimSpace(m.Directories["systemd"])
	if sdDir == "" {
		xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
		if xdg == "" && goos == "linux" {
			check(hErr)
		}
		sdDir = filepath.Join(cmp.Or(xdg, filepath.Join(home, ".config")), "systemd", "user")
	}
	return plist, filepath.Join(sdDir, SystemdUnitFilename), filepath.Join(cmp.Or(strings.TrimSpace(m.Directories["fallback"]), stateDir), FallbackScriptFilename)
}

func (m *AutostartManager) Install(ctx context.Context, opts AutostartInstallOptions) (AutostartResult, error) {
	return catchVal(func() AutostartResult {
		stateDir := must(ResolveStateDir(m.StateDir))
		check(os.MkdirAll(stateDir, 0o700))
		argv := reqAutostartCommand(stateDir, opts.Command)
		plistPath, servicePath, scriptPath := m.autostartPaths(stateDir)
		writeFile := func(p string, data []byte, dm, fm os.FileMode) {
			check(os.MkdirAll(filepath.Dir(p), dm))
			check(writeAtomicPrivateFile(p, data, fm))
		}
		switch m.targetOS() {
		case "darwin":
			writeFile(plistPath, must(RenderLaunchAgentPlist(stateDir, argv)), 0o755, 0o644)
			if opts.Activate {
				domain := fmt.Sprintf("gui/%d", m.targetUID())
				_ = m.runCommand(ctx, []string{"launchctl", "bootout", domain, plistPath})
				check(m.runCommand(ctx, []string{"launchctl", "bootstrap", domain, plistPath}))
			}
			return AutostartResult{Mode: "launch_agent", Path: plistPath}
		case "linux":
			hasSD := (m.HasSystemd != nil && *m.HasSystemd) || (m.HasSystemd == nil && (strings.TrimSpace(m.Directories["systemd"]) != "" || (len(m.Directories) == 0 && isExistingDir("/run/systemd/system") && func() bool { _, e := exec.LookPath("systemctl"); return e == nil }())))
			if hasSD {
				writeFile(servicePath, []byte(must(RenderSystemdUnit(stateDir, argv))), 0o755, 0o644)
				if !opts.Activate {
					return AutostartResult{Mode: "systemd_user", Path: servicePath}
				}
				unitName, sdErr := filepath.Base(servicePath), error(nil)
				for _, cmd := range [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", unitName}, {"systemctl", "--user", "restart", unitName}} {
					if sdErr = m.runCommand(ctx, cmd); sdErr != nil {
						break
					}
				}
				if sdErr == nil {
					return AutostartResult{Mode: "systemd_user", Path: servicePath}
				}
				if len(m.Directories) > 0 {
					check(sdErr)
				}
				_ = os.Remove(servicePath)
			}
			writeFile(scriptPath, []byte(must(RenderFallbackScript(stateDir, argv))), 0o700, 0o700)
			if opts.Activate {
				stopBackgroundAgentPID(ctx, stateDir)
				check(m.runCommand(ctx, []string{scriptPath}))
			}
			return AutostartResult{Mode: "background_script", Path: scriptPath}
		case "windows":
			key := resolveWindowsRunKey(m.RegistryKey)
			regCmd := must(WindowsRunCommand(stateDir, key, argv))
			var pid int
			if opts.Activate {
				check(m.runCommand(ctx, regCmd))
				if !opts.NoSpawn && os.Getenv(AutostartNoSpawnEnvVar) != "1" {
					if m.Spawner != nil {
						pid = must(m.Spawner(stateDir, argv))
					} else if m.Runner == nil && runtime.GOOS == "windows" {
						stopBackgroundAgentPID(ctx, stateDir)
						pid = must(startWindowsBackgroundAgent(stateDir, argv))
					}
				}
			}
			return AutostartResult{Mode: "registry_run", Key: key, Value: WindowsRunValue, Command: regCmd, PID: pick[*int](pid > 0, &pid, nil)}
		}
		mustErr(false, "unsupported autostart platform")
		return AutostartResult{}
	})
}

func (m *AutostartManager) Uninstall(ctx context.Context, activate bool) (AutostartUninstallResult, error) {
	return catchVal(func() AutostartUninstallResult {
		stateDir := must(ResolveStateDir(m.StateDir))
		plistPath, servicePath, scriptPath := m.autostartPaths(stateDir)
		var manifestPath string
		switch m.targetOS() {
		case "darwin":
			manifestPath = plistPath
			if _, err := os.Lstat(manifestPath); activate && err == nil {
				_ = m.runCommand(ctx, []string{"launchctl", "bootout", fmt.Sprintf("gui/%d", m.targetUID()), manifestPath})
			}
			_ = os.Remove(manifestPath)
		case "linux":
			manifestPath = servicePath
			if activate {
				if _, err := os.Lstat(servicePath); err == nil {
					_ = m.runCommand(ctx, []string{"systemctl", "--user", "disable", "--now", filepath.Base(servicePath)})
				}
				stopBackgroundAgentPID(ctx, stateDir)
			}
			_ = os.Remove(servicePath)
			_ = os.Remove(scriptPath)
		case "windows":
			if activate {
				_ = m.runCommand(ctx, []string{"reg", "delete", resolveWindowsRunKey(m.RegistryKey), "/v", WindowsRunValue, "/f"})
				if runtime.GOOS == "windows" {
					stopBackgroundAgentPID(ctx, stateDir)
				} else {
					_ = os.Remove(filepath.Join(stateDir, AgentPIDFilename))
				}
			}
		default:
			mustErr(false, "unsupported autostart platform")
		}
		_ = execDBWrite(nil, stateDir, false, `DELETE FROM agent_config_kv WHERE key = ?;`, kvKeyAutostart)
		_ = os.Remove(filepath.Join(stateDir, AutostartMarkerFilename))
		return AutostartUninstallResult{Removed: true, Path: manifestPath}
	})
}

func readAgentPIDIdentity(pidPath string) (proctree.Identity, bool) {
	var doc struct {
		PID        int64 `json:"pid"`
		StartTicks int64 `json:"start_ticks"`
	}
	if raw, err := readRegularNoSymlink(pidPath); err == nil && json.Unmarshal(raw, &doc) == nil && doc.PID > 1 && doc.PID != int64(os.Getpid()) && doc.StartTicks > 0 {
		return proctree.Identity{PID: doc.PID, StartTicks: doc.StartTicks}, true
	}
	return proctree.Identity{}, false
}

func stopBackgroundAgentPID(ctx context.Context, stateDir string) {
	pidPath := filepath.Join(stateDir, AgentPIDFilename)
	if id, ok := readAgentPIDIdentity(pidPath); ok {
		_ = NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir}).terminateVerifiedProcess(ctx, id.PID, id.StartTicks, 2*time.Second, nil)
	}
	_ = os.Remove(pidPath)
}

func reqAutostartCommand(stateDir string, command []string) []string {
	if len(command) == 0 {
		command = []string{filepath.Clean(must(os.Executable())), "node", "connect", "--state-dir", stateDir}
	}
	for _, arg := range command {
		mustErr(arg != "" && !strings.ContainsRune(arg, 0), "invalid autostart command")
	}
	return slices.Clone(command)
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func RenderLaunchAgentPlist(stateDir string, command []string) ([]byte, error) {
	return catchVal(func() []byte {
		mustErr(stateDir != "" && !strings.ContainsRune(stateDir, 0), "invalid state directory for launch agent")
		args := strings.Join(mapSlice(reqAutostartCommand(stateDir, command), func(arg string) string { return "\t\t<string>" + xmlEsc(arg) + "</string>\n" }), "")
		logPath := xmlEsc(filepath.Join(stateDir, "agent.log"))
		return []byte(fmt.Sprintf("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n<dict>\n\t<key>Label</key>\n\t<string>%s</string>\n\t<key>ProgramArguments</key>\n\t<array>\n%s\t</array>\n\t<key>RunAtLoad</key>\n\t<true/>\n\t<key>KeepAlive</key>\n\t<true/>\n\t<key>ProcessType</key>\n\t<string>Background</string>\n\t<key>StandardOutPath</key>\n\t<string>%s</string>\n\t<key>StandardErrorPath</key>\n\t<string>%s</string>\n</dict>\n</plist>\n",
			xmlEsc(LaunchAgentLabel), args, logPath, logPath))
	})
}

func RenderSystemdUnit(stateDir string, command []string) (string, error) {
	return catchVal(func() string {
		argv := reqAutostartCommand(stateDir, command)
		mustErr(stateDir != "" && !strings.ContainsFunc(stateDir, func(r rune) bool { return r < 0x20 || r == 0x7f }) && strings.TrimSpace(stateDir) == stateDir && strings.HasPrefix(stateDir, "/"), "invalid systemd WorkingDirectory")
		quoted := make([]string, len(argv))
		for i, arg := range argv {
			mustErr(!strings.ContainsAny(arg, "\r\n\x00"), "invalid systemd ExecStart argument")
			esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(arg)
			quoted[i] = `"` + pick(i > 0, strings.ReplaceAll(esc, `$`, `$$`), esc) + `"`
		}
		return "[Unit]\nDescription=InferYard Node Agent\nAfter=network-online.target\n\n[Service]\nType=simple\nKillMode=process\nExecStart=" +
			strings.Join(quoted, " ") + "\nRestart=on-failure\nRestartSec=5\nWorkingDirectory=" + strings.ReplaceAll(stateDir, `%`, `%%`) + "\n\n[Install]\nWantedBy=default.target\n"
	})
}

func posixShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.ContainsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("_@%+=:,./-", r))
	}) {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

const fallbackScriptTemplate = `#!/bin/sh
set -eu
PID_FILE=%s
LOG_FILE=%s
_read_ticks() { case "${1:-}" in ''|*[!0-9]*) return 1;; esac; [ -r "/proc/$1/stat" ] || return 1; LC_ALL=C awk '{s=(NR==1?$0:s"\n"$0)} END{i=length(s);while(i>0&&substr(s,i,1)!=")")i--;if(i<=0)exit 1;n=split(substr(s,i+1),f);if(n<20||f[1]=="Z"||f[1]=="X"||f[20]!~/^[1-9][0-9]*$/)exit 1;print f[20]}' "/proc/$1/stat" 2>/dev/null; }
if [ ! -L "$PID_FILE" ] && [ -f "$PID_FILE" ]; then
  OLD_ID=$(LC_ALL=C awk '{s=s $0} END{p="";t="";if(match(s,/"pid"[ \t\r\n]*:[ \t\r\n]*[1-9][0-9]*[ \t\r\n]*[,}]/)){v=substr(s,RSTART,RLENGTH);sub(/^.*:[ \t\r\n]*/,"",v);sub(/[ \t\r\n]*[,}]$/,"",v);p=v}if(match(s,/"start_ticks"[ \t\r\n]*:[ \t\r\n]*[1-9][0-9]*[ \t\r\n]*[,}]/)){v=substr(s,RSTART,RLENGTH);sub(/^.*:[ \t\r\n]*/,"",v);sub(/[ \t\r\n]*[,}]$/,"",v);t=v}if(p!=""&&p+0>1&&t!="")print p,t}' "$PID_FILE" 2>/dev/null || true)
  if [ -n "$OLD_ID" ]; then LIVE_TICKS=$(_read_ticks "${OLD_ID%%%% *}" 2>/dev/null || true); [ -n "$LIVE_TICKS" ] && [ "$LIVE_TICKS" = "${OLD_ID#* }" ] && exit 0; fi
fi
nohup %s >> "$LOG_FILE" 2>&1 </dev/null &
CHILD_PID=$!; CHILD_TICKS=$(_read_ticks "$CHILD_PID" 2>/dev/null || true)
case "$CHILD_TICKS" in ''|0|*[!0-9]*) ;; *) if [ ! -L "$PID_FILE" ]; then umask 077; TMP_PID="${PID_FILE}.tmp.$$"; printf '{"pid":%%s,"start_ticks":%%s}\n' "$CHILD_PID" "$CHILD_TICKS" > "$TMP_PID"; mv -f "$TMP_PID" "$PID_FILE" || { rm -f "$TMP_PID"; exit 1; }; fi ;; esac
`

func RenderFallbackScript(stateDir string, command []string) (string, error) {
	return catchVal(func() string {
		return fmt.Sprintf(fallbackScriptTemplate, posixShellQuote(filepath.Join(stateDir, AgentPIDFilename)), posixShellQuote(filepath.Join(stateDir, "agent.log")), strings.Join(mapSlice(reqAutostartCommand(stateDir, command), posixShellQuote), " "))
	})
}

func WindowsRunCommand(stateDir, registryKey string, command []string) ([]string, error) {
	return catchVal(func() []string {
		argv, key := reqAutostartCommand(stateDir, command), resolveWindowsRunKey(registryKey)
		mustErr(!strings.ContainsAny(key, "\r\n\x00"), "invalid Windows registry key")
		parts := mapSlice(argv, func(arg string) string {
			if arg != "" && !strings.ContainsAny(arg, " \t\"") {
				return arg
			}
			var b strings.Builder
			b.WriteByte('"')
			for j, bs := 0, 0; ; j++ {
				if j == len(arg) {
					return b.String() + strings.Repeat(`\`, bs*2) + `"`
				}
				if arg[j] == '\\' {
					bs++
				} else {
					b.WriteString(strings.Repeat(`\`, pick(arg[j] == '"', bs*2+1, bs)))
					b.WriteByte(arg[j])
					bs = 0
				}
			}
		})
		return []string{"reg", "add", key, "/v", WindowsRunValue, "/t", "REG_SZ", "/d", strings.Join(parts, " "), "/f"}
	})
}

// --- Single-hop self-upgrade & autostart handoff ---

type pendingAutostartHandoff struct{ mode, path string }

func (a *Agent) LastUpgradedProcess() (int64, int64) {
	return a.upgradedPID.Load(), a.upgradedStartTicks.Load()
}
func (a *Agent) rejectIfUpgrading() *remote.RPCError {
	return withLockVal(&a.upgradeMu, func() *remote.RPCError {
		return pick[*remote.RPCError](a.upgrading, rpcErr("upgrade_in_progress", "upgrade already in progress"), nil)
	})
}
func (a *Agent) reqPrepGuard(counter *int, fn func() any) any {
	withLock(&a.upgradeMu, func() {
		assertRPC(!a.upgrading, "upgrade_in_progress", "upgrade already in progress")
		if counter != nil {
			*counter++
		}
	})
	if counter != nil {
		defer withLock(&a.upgradeMu, func() { *counter = max(*counter-1, 0) })
	}
	return fn()
}

func (a *Agent) handleNodeCLIUpgrade(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	return catchRPC(func() any {
		params := mustRPC(decodeRPCParamsObject(rawParams))
		rawVer, ok := params["version"].(string)
		ver := strings.TrimPrefix(strings.TrimSpace(rawVer), "v")
		assertRPC(ok && upgradeSemverRE.MatchString(ver), "", "invalid version")
		proxyOrigin := reqProxyOrigin(params, []string{"proxy_origin", "proxy"}, true, "invalid proxy_origin")
		withLock(&a.upgradeMu, func() {
			assertRPC(a.jobsPreparing == 0 && !a.hasActiveJobs(), "run_active", "cannot upgrade while a benchmark job is active")
			assertRPC(a.downloadsPreparing == 0 && (a.downloads == nil || !a.downloads.HasActive()), "run_active", "cannot upgrade while a download is active")
			assertRPC(!a.upgrading, "upgrade_in_progress", "upgrade already in progress")
			a.upgrading, a.pendingHandoff = true, nil
		})
		endUpgrade, succeeded := func() { withLock(&a.upgradeMu, func() { a.upgrading, a.pendingHandoff = false, nil }) }, false
		defer func() {
			if !succeeded {
				endUpgrade()
			}
		}()
		binBytes := a.reqVerifiedUpgradeBinary(ctx, ver, proxyOrigin)
		stagedBin := mustRPC(stageUpgradeBinary(a.creds.StateDir, ver, binBytes))
		refreshUserBinEntryBestEffort(a.creds.StateDir, stagedBin, binBytes, a.opts.UpgradeSkipHostRefresh)
		args := []string{"node", "connect", "--state-dir", a.creds.StateDir}
		if len(a.opts.HubAddrs) > 0 {
			for _, addr := range a.hubAddrs {
				args = append(args, "--hub", addr)
			}
		}
		a.refreshAutostartAndRecordHandoff(ctx, stagedBin, args)
		cmd := exec.Command(stagedBin, args...)
		cmd.Env, cmd.Stdin = os.Environ(), nil
		configureDetachedUpgradeCmd(cmd)
		if err := cmd.Start(); err != nil {
			checkRPC(rpcErr("cli_upgrade_failed", err.Error()))
		}
		pid := int64(cmd.Process.Pid)
		ticks, _ := proctree.StartTicks(pid)
		a.upgradedPID.Store(pid)
		a.upgradedStartTicks.Store(max(ticks, 0))
		go func() {
			_ = cmd.Wait()
			if !a.superseded.Load() {
				endUpgrade()
			}
		}()
		succeeded = true
		return map[string]any{"state": "restarting", "version": ver}
	})
}

func (a *Agent) reqVerifiedUpgradeBinary(ctx context.Context, ver, proxyOrigin string) []byte {
	assetName := fmt.Sprintf("inferyardd-v%s-%s-%s%s", ver, runtime.GOOS, runtime.GOARCH, pick(runtime.GOOS == "windows", ".exe", ""))
	fetcher := pick(a.opts.UpgradeFetcher != nil, a.opts.UpgradeFetcher, fetchTrustedUpgradeBytes)
	fetch := func(rawURL string) ([]byte, *remote.RPCError) {
		if err := validateTrustedUpgradeURL(rawURL); err != nil {
			return nil, err
		}
		data, err := fetcher(ctx, rawURL, proxyOrigin)
		if err != nil {
			if re, ok := errors.AsType[*remote.RPCError](err); ok {
				return nil, re
			}
			return nil, pick(ctx != nil && ctx.Err() != nil, cancelledRPCError(), rpcErr("cli_upgrade_failed", sanitizeUpgradeFetchError(err)))
		}
		return data, pick[*remote.RPCError](int64(len(data)) > maxUpgradeBinaryBytes, rpcErr("cli_upgrade_failed", "downloaded runtime exceeds maximum allowed size"), nil)
	}
	var primaryErr, lastErr *remote.RPCError
	for i, baseURL := range []string{officialPrimaryReleaseBaseURL, officialReleaseBaseURL} {
		checkCtxRPC(ctx)
		base := fmt.Sprintf("%s/v%s", baseURL, ver)
		if sumsBytes, err := fetch(base + "/SHA256SUMS"); err != nil {
			lastErr = err
		} else if expected, err := parseUpgradeSHA256Sums(sumsBytes, assetName); err != nil {
			lastErr = err
		} else if binBytes, err := fetch(base + "/" + assetName); err != nil {
			lastErr = err
		} else if sum := sha256.Sum256(binBytes); subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(expected)) != 1 {
			lastErr = rpcErr("runtime_checksum_mismatch", "SHA-256 mismatch for "+assetName)
		} else {
			return binBytes
		}
		if i == 0 {
			primaryErr = lastErr
		}
		if lastErr.Code == "cancelled" || (ctx != nil && ctx.Err() != nil) {
			break
		}
	}
	if primaryErr != nil && lastErr != nil && primaryErr != lastErr && lastErr.Code != "cancelled" {
		code := pick(lastErr.Code != "runtime_checksum_mismatch" && primaryErr.Code == "runtime_checksum_mismatch", primaryErr.Code, lastErr.Code)
		lastErr = rpcErr(code, fmt.Sprintf("primary mirror: %s; fallback: %s", primaryErr.Message, lastErr.Message))
	}
	checkRPC(lastErr)
	return nil
}

func sanitizeUpgradeFetchError(err error) string {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		host := "<url>"
		if parsed, perr := url.Parse(strings.TrimSpace(ue.URL)); perr == nil && parsed.Host != "" {
			host = parsed.Host
		}
		if ue.Err != nil {
			return fmt.Sprintf("%s %s: %s", cmp.Or(ue.Op, "Get"), host, sanitizeUpgradeFetchError(ue.Err))
		}
		return fmt.Sprintf("%s %s", cmp.Or(ue.Op, "Get"), host)
	}
	return err.Error()
}

func validateTrustedUpgradeURL(rawURL string) *remote.RPCError {
	parsed, err := url.Parse(rawURL)
	if rawURL == "" || strings.ContainsFunc(rawURL, func(r rune) bool { return r < 32 || r == 127 }) || err != nil {
		return rpcErr("untrusted_download_host", "invalid download URL")
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if _, trusted := trustedUpgradeHosts[host]; !strings.EqualFold(parsed.Scheme, "https") || parsed.User != nil || strings.Contains(parsed.Host, "@") || !trusted {
		return rpcErr("untrusted_download_host", "untrusted download host: "+cmp.Or(host, "<empty>"))
	}
	return nil
}

func fetchTrustedUpgradeBytes(ctx context.Context, rawURL, proxyOrigin string) ([]byte, error) {
	return catchVal(func() []byte {
		checkRPC(validateTrustedUpgradeURL(rawURL))
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyFromEnvironment
		transport.ResponseHeaderTimeout = upgradeResponseHeaderTimeout
		if proxyOrigin != "" {
			proxyURL, err := url.Parse(proxyOrigin)
			assertRPC(err == nil, "", "invalid proxy_origin")
			transport.Proxy = http.ProxyURL(proxyURL)
		}
		client := &http.Client{
			Transport: transport, Timeout: upgradeDownloadTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return rpcErr("cli_upgrade_failed", "too many redirects")
				}
				if rErr := validateTrustedUpgradeURL(req.URL.String()); rErr != nil {
					return rErr
				}
				return nil
			},
		}
		req := must(http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil))
		req.Header.Set("User-Agent", "inferyardd")
		resp := must(client.Do(req))
		defer func() { _ = resp.Body.Close() }()
		if resp.Request != nil && resp.Request.URL != nil {
			checkRPC(validateTrustedUpgradeURL(resp.Request.URL.String()))
		}
		assertRPC(resp.StatusCode == http.StatusOK, "cli_upgrade_failed", fmt.Sprintf("download returned HTTP %d", resp.StatusCode))
		return must(io.ReadAll(io.LimitReader(resp.Body, maxUpgradeBinaryBytes+1)))
	})
}

func parseUpgradeSHA256Sums(raw []byte, assetName string) (string, *remote.RPCError) {
	if !utf8.Valid(raw) {
		return "", rpcErr("runtime_checksum_mismatch", "SHA256SUMS is not valid UTF-8")
	}
	found := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			if m := sha256LineRE.FindStringSubmatch(trimmed); m != nil && strings.TrimPrefix(m[2], "./") == assetName {
				if digest := strings.ToLower(m[1]); found != "" && found != digest {
					return "", rpcErr("runtime_checksum_mismatch", "conflicting checksum entries for "+assetName)
				} else {
					found = digest
				}
			}
		}
	}
	return found, pick[*remote.RPCError](found == "", rpcErr("cli_upgrade_failed", "checksum missing for "+assetName), nil)
}

func stageUpgradeBinary(stateDir, ver string, binBytes []byte) (string, *remote.RPCError) {
	return catchRPC(func() string {
		failUpgrade := func(err error) {
			if err != nil {
				checkRPC(rpcErr("cli_upgrade_failed", err.Error()))
			}
		}
		failUpgrade(requireRealDir(stateDir))
		versionDir := filepath.Join(stateDir, "runtime", ver)
		destPath := filepath.Join(versionDir, pick(runtime.GOOS == "windows", "inferyardd.exe", "inferyardd"))
		assertRPC(checkNoSymlinkAncestors(destPath, stateDir, "runtime_symlink_refused") == nil, "runtime_symlink_refused", "runtime_symlink_refused")
		failUpgrade(os.MkdirAll(versionDir, 0o700))
		info, err := os.Lstat(versionDir)
		realState, errS := filepath.EvalSymlinks(stateDir)
		realVer, errV := filepath.EvalSymlinks(versionDir)
		assertRPC(err == nil && !isLinkOrReparse(info) && info.IsDir() && errS == nil && errV == nil && isPathStrictlyWithin(realVer, realState) &&
			checkNoSymlinkAncestors(destPath, stateDir, "runtime_symlink_refused") == nil && !isSymlinkPath(destPath), "runtime_symlink_refused", "runtime_symlink_refused")
		failUpgrade(writeAtomicPrivateFile(destPath, binBytes, 0o700))
		return destPath
	})
}

func refreshUserBinEntryBestEffort(stateDir, stagedBin string, binBytes []byte, skipHostRefresh bool) {
	if runtime.GOOS == "windows" {
		localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		if localAppData == "" || (skipHostRefresh && !isPathStrictlyWithin(resolvePathLikePython(localAppData), resolvePathLikePython(os.TempDir()))) {
			return
		}
		destPath := filepath.Join(localAppData, "inferyard", "bin", "inferyardd.exe")
		if dInfo, err := os.Lstat(filepath.Dir(destPath)); err == nil && !isLinkOrReparse(dInfo) && dInfo.IsDir() && isPlainRegularFile(destPath) {
			_ = writeAtomicPrivateFile(destPath, binBytes, 0o700)
		}
		return
	}
	home, err := os.UserHomeDir()
	linkPath := filepath.Join(home, ".local", "bin", "inferyardd")
	info, sErr := os.Lstat(linkPath)
	target, rErr := os.Readlink(linkPath)
	if err != nil || strings.TrimSpace(home) == "" || sErr != nil || info.Mode()&os.ModeSymlink == 0 || rErr != nil {
		return
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(linkPath), target)
	}
	if isPathStrictlyWithin(resolvePathLikePython(target), resolvePathLikePython(filepath.Join(stateDir, "runtime"))) {
		tmpLink := filepath.Join(filepath.Dir(linkPath), fmt.Sprintf(".inferyardd-%d-%d.tmp", os.Getpid(), userBinSymlinkSeq.Add(1)))
		if os.Symlink(stagedBin, tmpLink) == nil && os.Rename(tmpLink, linkPath) != nil {
			_ = os.Remove(tmpLink)
		}
	}
}

func (a *Agent) refreshAutostartAndRecordHandoff(ctx context.Context, stagedBin string, args []string) {
	if !a.opts.UpgradeSkipHostRefresh && a.autostartInstalled() {
		rCtx, cancel := context.WithTimeout(ctxOrBg(ctx), 15*time.Second)
		mgr := cmp.Or(a.opts.AutostartRefreshManager, NewAutostartManager(a.creds.StateDir))
		if res, err := mgr.Install(rCtx, AutostartInstallOptions{Activate: mgr.targetOS() == "windows", Command: append([]string{stagedBin}, args...), NoSpawn: true}); err == nil {
			_ = WriteAutostartMarker(a.creds.StateDir, res)
		}
		cancel()
	}
	var handoff *pendingAutostartHandoff
	if doc, ok := readAutostartMarkerMap(a.dbRef, a.creds.StateDir); ok {
		mode, p := trimField(doc, "mode"), trimField(doc, "path")
		if u := filepath.Base(p); p != "" && !strings.ContainsAny(p, "\r\n\x00") && ((mode == "launch_agent" && isPlainRegularFile(p)) ||
			(mode == "systemd_user" && u != "" && u != "." && u != ".." && u != string(filepath.Separator) && !strings.HasPrefix(u, "-"))) {
			handoff = &pendingAutostartHandoff{mode: mode, path: p}
		}
	}
	withLock(&a.upgradeMu, func() { a.pendingHandoff = handoff })
}

func (a *Agent) finalizeUpgradeAutostartHandoff() {
	handoff := withLockVal(&a.upgradeMu, func() *pendingAutostartHandoff { h := a.pendingHandoff; a.pendingHandoff = nil; return h })
	if handoff == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	hasRunner := a.opts.AutostartHandoffRunner != nil
	runCmd := func(argv []string, detached bool) error {
		if hasRunner {
			return a.opts.AutostartHandoffRunner(ctx, argv)
		}
		if detached {
			cmd := exec.Command(argv[0], argv[1:]...)
			configureDetachedUpgradeCmd(cmd)
			return cmd.Start()
		}
		return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
	}
	switch handoff.mode {
	case "launch_agent":
		if (runtime.GOOS == "darwin" || hasRunner) && runCmd([]string{"plutil", "-lint", handoff.path}, false) == nil {
			uid, q := os.Getuid(), posixShellQuote(handoff.path)
			_ = runCmd([]string{"/bin/sh", "-c", fmt.Sprintf("trap '' TERM HUP; launchctl bootout gui/%d %s >/dev/null 2>&1 || true; launchctl bootstrap gui/%d %s", uid, q, uid, q)}, true)
		}
	case "systemd_user":
		if (runtime.GOOS == "linux" || hasRunner) && runCmd([]string{"systemctl", "--user", "daemon-reload"}, false) == nil {
			_ = runCmd([]string{"systemctl", "--user", "restart", filepath.Base(handoff.path)}, true)
		}
	}
}
