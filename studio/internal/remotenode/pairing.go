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
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"inferyard/studio/internal/remote"
)

const (
	StateDirEnvVar            = "INFERYARD_NODE_STATE_DIR"
	configFileName            = "agent_config.json"
	caCertFileName            = "ca.pem"
	clientCertFileName        = "client.pem"
	clientKeyFileName         = "client.key"
	defaultJoinTimeout        = 120 * time.Second
	defaultJoinConnectTimeout = 5 * time.Second
	defaultJoinVerifyTimeout  = 15 * time.Second
	defaultDiscoveryTimeout   = 1800 * time.Millisecond
	defaultPairInfoTimeout    = 4 * time.Second
)

var (
	secretCredentialNames           = []string{caCertFileName, clientCertFileName, clientKeyFileName, configFileName}
	ignoredDiscoveryIfacePrefixes   = []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "cali", "podman", "bridge", "vmenet", "vmnet", "vboxnet", "awdl", "llw", "tun", "utun", "wintun", "tailscale", "wg"}
	ignoredDiscoveryVEthernetTokens = []string{"wsl", "default switch", "dockernat", "nat"}
)

type AgentConfig struct {
	SchemaVersion      int      `json:"schema_version"`
	NodeID             string   `json:"node_id"`
	DisplayName        string   `json:"display_name,omitempty"`
	HubAddrs           []string `json:"hub_addrs"`
	CASha256           string   `json:"ca_sha256"`
	CAFile             string   `json:"ca_file,omitempty"`
	ClientCertFile     string   `json:"client_cert_file,omitempty"`
	ClientKeyFile      string   `json:"client_key_file,omitempty"`
	AutostartMode      string   `json:"autostart_mode,omitempty"`
	AllowedTunnelPorts []int    `json:"allowed_tunnel_ports"`
	UVPath             string   `json:"uv_path,omitempty"`
}

type Credentials struct {
	StateDir  string
	Config    AgentConfig
	TLSConfig *tls.Config
	CAPEM     []byte
}

type PairingResponse struct {
	OK              bool     `json:"ok"`
	Decision        string   `json:"decision,omitempty"`
	Error           string   `json:"error,omitempty"`
	Message         string   `json:"message,omitempty"`
	NodeID          string   `json:"node_id"`
	DisplayName     string   `json:"display_name,omitempty"`
	CACertPEM       string   `json:"ca_cert_pem"`
	ClientCertPEM   string   `json:"client_cert_pem"`
	ClientKeyPEM    string   `json:"client_key_pem"`
	HubAddrs        []string `json:"hub_addrs"`
	CertSerial      string   `json:"cert_serial,omitempty"`
	CertFingerprint string   `json:"cert_fingerprint,omitempty"`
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

type JoinOptions struct {
	Code, CASha256, StateDir, SourceHint, CLIVersion, InferyarddBin string
	Hubs, DiscoverTargets                                           []string
	NoAutostart                                                     bool
	Timeout, ConnectTimeout, VerifyTimeout, DiscoverTimeout         time.Duration
	DiscoverPort                                                    int
	AutostartManager                                                *AutostartManager
	aclCfg                                                          savePairingConfig
}

type JoinResult struct {
	NodeID    string          `json:"node_id"`
	StateDir  string          `json:"state_dir"`
	HubAddrs  []string        `json:"hub_addrs"`
	Autostart AutostartResult `json:"autostart"`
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
	path := cmp.Or(strings.TrimSpace(explicit), strings.TrimSpace(os.Getenv(StateDirEnvVar)))
	if path == "" || path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home dir: %w", err)
		}
		switch {
		case path == "":
			path = filepath.Join(home, ".inferyard", "node")
		case path == "~":
			path = home
		default:
			path = filepath.Join(home, path[2:])
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve absolute state dir: %w", err)
	}
	return filepath.Clean(abs), nil
}

func NormalizePairCode(raw string) (string, error) {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '-' {
			return -1
		}
		return r
	}, raw)
	if len(cleaned) != 6 || strings.ContainsFunc(cleaned, func(r rune) bool { return r < '0' || r > '9' }) {
		return "", errors.New("pairing code must be 6 digits")
	}
	return cleaned, nil
}

func NormalizeFingerprint(raw string) (string, error) {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == ':' {
			return -1
		}
		return unicode.ToLower(r)
	}, raw)
	if len(cleaned) != 64 || !isHexString(cleaned) {
		return "", errors.New("CA fingerprint must be a SHA-256 hex value")
	}
	return cleaned, nil
}

func ParseHubAddr(raw string) (string, int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "://") || strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return "", 0, errors.New("hub must be host:port")
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil || host == "" {
		return "", 0, errors.New("hub must be host:port")
	}
	if portStr == "" || strings.ContainsFunc(portStr, func(r rune) bool { return r < '0' || r > '9' }) {
		return "", 0, errors.New("hub port must be an integer")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, errors.New("invalid hub address")
	}
	return host, port, nil
}

func NormalizeHubAddrsInput(values []string) ([]string, error) {
	return normalizeHubList(values, true)
}

func normalizeHubList(values []string, splitComma bool) ([]string, error) {
	var out []string
	for _, raw := range values {
		parts := []string{raw}
		if splitComma {
			parts = strings.Split(raw, ",")
		}
		for _, part := range parts {
			if !splitComma && strings.TrimSpace(part) == "" {
				continue
			}
			host, port, err := ParseHubAddr(part)
			if err != nil {
				return nil, err
			}
			out = append(out, net.JoinHostPort(host, strconv.Itoa(port)))
		}
	}
	if out = dedupeStrings(out); len(out) == 0 {
		return nil, errors.New("at least one hub address is required")
	}
	return out, nil
}

func verifyPeerCertChain(rawCerts [][]byte, roots *x509.CertPool, pinnedHex, dnsName string) error {
	if len(rawCerts) == 0 {
		return errors.New("server presented no certificates")
	}
	certs := make([]*x509.Certificate, len(rawCerts))
	for i, raw := range rawCerts {
		c, err := x509.ParseCertificate(raw)
		if err != nil {
			return fmt.Errorf("parse server certificate: %w", err)
		}
		certs[i] = c
	}
	inter, skipIdx := x509.NewCertPool(), -1
	if pinnedHex != "" {
		for i, c := range certs {
			d := sha256.Sum256(c.RawSubjectPublicKeyInfo)
			if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(d[:])), []byte(pinnedHex)) == 1 {
				skipIdx = i
				break
			}
		}
		if skipIdx < 0 {
			return errors.New("pinned CA SPKI fingerprint does not match peer certificate chain")
		}
		roots = x509.NewCertPool()
		roots.AddCert(certs[skipIdx])
	}
	for i, c := range certs {
		if i != 0 && i != skipIdx {
			inter.AddCert(c)
		}
	}
	_, err := certs[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: dnsName, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err
}

func BuildClientTLSConfig(caPEM, clientCertPEM, clientKeyPEM []byte) (*tls.Config, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("invalid CA certificate PEM")
	}
	clientCert, err := tls.X509KeyPair(clientCertPEM, clientKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("load client certificate keypair: %w", err)
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{clientCert}, InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyPeerCertChain(rawCerts, roots, "", "")
		},
	}, nil
}

func BuildPairingTLSConfig(serverHost, expectedCASHA256 string) (*tls.Config, error) {
	pinned, err := NormalizeFingerprint(expectedCASHA256)
	if err != nil {
		return nil, err
	}
	dnsName := strings.Trim(strings.TrimSpace(serverHost), "[]")
	if dnsName == "" {
		return nil, errors.New("server host is required")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, ServerName: dnsName, InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyPeerCertChain(rawCerts, nil, pinned, dnsName)
		},
	}, nil
}

func verifyCAPEMPin(caPEM []byte, expectedHex string) error {
	normalized, err := NormalizeFingerprint(expectedHex)
	if err != nil {
		return errors.New("invalid ca_sha256 fingerprint")
	}
	for rest := caPEM; len(rest) > 0; {
		block, next := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = next
		if block.Type == "CERTIFICATE" {
			if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
				d := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
				if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(d[:])), []byte(normalized)) == 1 {
					return nil
				}
			}
		}
	}
	return errors.New("ca.pem does not match ca_sha256 SPKI pin")
}

func requireRealDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat node state dir: %w", err)
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return errors.New("node state directory must be a real directory")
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
	resolved, err := ResolveStateDir(stateDir)
	if err != nil || requireRealDir(resolved) != nil {
		return nil, cmp.Or(err, errors.New("node state directory must be a real directory"))
	}
	files := make([][]byte, len(secretCredentialNames))
	for i, name := range secretCredentialNames {
		if files[i], err = readRegularNoSymlink(filepath.Join(resolved, name)); err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
	}
	var cfg AgentConfig
	if err := json.Unmarshal(files[3], &cfg); err != nil {
		return nil, fmt.Errorf("decode %s: %w", configFileName, err)
	}
	if cfg.SchemaVersion != 1 || strings.TrimSpace(cfg.NodeID) == "" {
		return nil, errors.New("invalid node agent config")
	}
	if cfg.HubAddrs, err = normalizeHubList(cfg.HubAddrs, false); err != nil {
		return nil, err
	}
	cfg.NodeID, cfg.CASha256, cfg.UVPath = strings.TrimSpace(cfg.NodeID), strings.TrimSpace(cfg.CASha256), strings.TrimSpace(cfg.UVPath)
	if cfg.CASha256 != "" {
		if err := verifyCAPEMPin(files[0], cfg.CASha256); err != nil {
			return nil, err
		}
	}
	tlsCfg, err := BuildClientTLSConfig(files[0], files[1], files[2])
	if err != nil {
		return nil, err
	}
	return &Credentials{StateDir: resolved, Config: cfg, TLSConfig: tlsCfg, CAPEM: files[0]}, nil
}

func defaultCommandRunner(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	exe := argv[0]
	if runtime.GOOS == "windows" {
		if low := strings.ToLower(strings.TrimSpace(exe)); low == "whoami" || low == "icacls" {
			if cand := filepath.Join(cmp.Or(strings.TrimSpace(os.Getenv("SystemRoot")), `C:\Windows`), "System32", low+".exe"); isPlainRegularFile(cand) {
				exe = cand
			}
		}
	}
	return exec.CommandContext(ctx, exe, argv[1:]...).Output()
}

func WindowsACLCommand(path, sid string, isDir bool) ([]string, error) {
	if !strings.HasPrefix(sid, "S-") || strings.ContainsAny(sid, "\r\n\x00") || path == "" || strings.ContainsAny(path, "\r\n\x00") {
		return nil, errors.New("invalid Windows SID or ACL path")
	}
	grant := "*" + sid + ":F"
	if isDir {
		grant = "*" + sid + ":(OI)(CI)F"
	}
	return []string{"icacls", path, "/inheritance:r", "/grant:r", grant}, nil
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
	if ctx == nil {
		ctx = context.Background()
	}
	runner := cfg.runner
	if runner == nil {
		runner = defaultCommandRunner
	}
	if cfg.sid == "" {
		qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := runner(qCtx, []string{"whoami", "/user", "/fo", "csv", "/nh"})
		cancel()
		if err != nil {
			return fmt.Errorf("query Windows user SID: %w", err)
		}
		if cfg.sid, err = ParseWindowsSIDOutput(string(out)); err != nil {
			return err
		}
	}
	argv, err := WindowsACLCommand(path, cfg.sid, isDir)
	if err != nil {
		return err
	}
	cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err = runner(cCtx, argv)
	return err
}

func SavePairing(stateDir string, resp PairingResponse, caSHA256, autostartMode string, cfgOpts ...savePairingConfig) (AgentConfig, error) {
	var acl savePairingConfig
	if len(cfgOpts) > 0 {
		acl = cfgOpts[0]
	}
	if strings.TrimSpace(resp.NodeID) == "" || resp.CACertPEM == "" || resp.ClientCertPEM == "" || resp.ClientKeyPEM == "" {
		return AgentConfig{}, errors.New("approved pairing response is missing credentials")
	}
	pinned, err := NormalizeFingerprint(caSHA256)
	if err != nil || verifyCAPEMPin([]byte(resp.CACertPEM), pinned) != nil {
		return AgentConfig{}, cmp.Or(err, errors.New("returned CA certificate does not match pinned SPKI"))
	}
	hubs, err := normalizeHubList(resp.HubAddrs, false)
	if err != nil {
		return AgentConfig{}, errors.New("approved pairing response is missing hub_addrs")
	}
	root, err := ResolveStateDir(stateDir)
	if err != nil {
		return AgentConfig{}, err
	}
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return AgentConfig{}, err
		}
	}
	if err := requireRealDir(root); err != nil {
		return AgentConfig{}, err
	}
	paths := make([]string, len(secretCredentialNames))
	for i, name := range secretCredentialNames {
		paths[i] = filepath.Join(root, name)
		if _, err := os.Lstat(paths[i]); err == nil {
			return AgentConfig{}, fmt.Errorf("node credentials already exist (%s): %w", name, os.ErrExist)
		} else if !errors.Is(err, os.ErrNotExist) {
			return AgentConfig{}, err
		}
	}
	agentCfg := AgentConfig{
		SchemaVersion: 1, NodeID: strings.TrimSpace(resp.NodeID), DisplayName: resp.DisplayName,
		HubAddrs: hubs, CASha256: pinned, CAFile: caCertFileName, ClientCertFile: clientCertFileName,
		ClientKeyFile: clientKeyFileName, AutostartMode: autostartMode, AllowedTunnelPorts: []int{},
	}
	if uvPath := strings.TrimSpace(os.Getenv("INFERYARD_UV")); filepath.IsAbs(uvPath) {
		agentCfg.UVPath = uvPath
	}
	cfgJSON, err := json.MarshalIndent(agentCfg, "", "  ")
	if err != nil {
		return AgentConfig{}, err
	}
	ctx := context.Background()
	applyACL := func(p string, isDir bool) error {
		if acl.goos == "windows" {
			return restrictWindowsACLTarget(ctx, &acl, p, isDir)
		}
		if acl.goos == "" {
			return restrictPlatformACL(ctx, p, isDir, &acl)
		}
		return nil
	}
	rollback := func(e error) (AgentConfig, error) {
		for _, p := range paths {
			_ = os.Remove(p)
		}
		return AgentConfig{}, e
	}
	if applyACL(root, true) != nil {
		return rollback(errors.New("failed to restrict state directory ACL"))
	}
	contents := [][]byte{[]byte(resp.CACertPEM), []byte(resp.ClientCertPEM), []byte(resp.ClientKeyPEM), append(cfgJSON, '\n')}
	for i, path := range paths {
		if err := writeAtomicPrivateFile(path, contents[i], 0o600); err != nil {
			return rollback(err)
		}
		if applyACL(path, false) != nil {
			return rollback(errors.New("failed to restrict credential file ACL"))
		}
	}
	return agentCfg, nil
}

func removeCredentialFiles(stateDir string) {
	if root, err := ResolveStateDir(stateDir); err == nil && requireRealDir(root) == nil {
		for _, name := range secretCredentialNames {
			if p := filepath.Join(root, name); !isSymlinkPath(p) {
				_ = os.Remove(p)
			}
		}
	}
}

// --- Zero-IP Join, LAN UDP discovery & HTTP /pair-info ---

func Join(ctx context.Context, opts JoinOptions) (JoinResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	fail := func(reason string, msg string, err error) (JoinResult, error) {
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return JoinResult{}, &PairingError{Reason: reason, Message: msg, Err: err}
	}
	code, err := NormalizePairCode(opts.Code)
	if err != nil {
		return fail("invalid_pair_code", "", err)
	}
	stateDir, err := ResolveStateDir(opts.StateDir)
	if err != nil {
		return fail("invalid_state_dir", "", err)
	}
	candidates, pinnedCA, sourceHint, err := resolveJoinCandidates(ctx, code, opts)
	if err != nil {
		return JoinResult{}, err
	}
	cliVer, autoMode := cmp.Or(strings.TrimSpace(opts.CLIVersion), defaultCLIVersion), "none"
	if !opts.NoAutostart {
		autoMode = runtime.GOOS
	}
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
		if ctx.Err() != nil {
			return fail("pairing_connection_failed", "", ctx.Err())
		}
		if r, pErr := pairAtHub(ctx, hubAddr, hello, pinnedCA, timeout, connectTimeout); pErr == nil {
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
	if pairedHub == "" {
		enc, _ := json.Marshal(errs)
		return fail("pairing_connection_failed", string(enc), nil)
	}
	if resp.Decision == string(remote.PairingReject) || !resp.OK {
		return fail("pair_rejected", cmp.Or(strings.TrimSpace(resp.Message), strings.TrimSpace(resp.Error), "pairing rejected"), nil)
	}
	if resp.Decision != string(remote.PairingApprove) {
		return fail("pairing_response_invalid", "", nil)
	}
	cfg, err := SavePairing(stateDir, resp, pinnedCA, autoMode, opts.aclCfg)
	if err != nil {
		reason := "pairing_save_failed"
		if errors.Is(err, os.ErrExist) {
			reason = "credentials_exist"
		}
		return fail(reason, "", err)
	}
	creds, err := LoadCredentials(stateDir)
	if err != nil {
		removeCredentialFiles(stateDir)
		return fail("paired_hub_verification_failed", "", err)
	}
	var lastErr error
	verified := false
	for _, target := range dedupeStrings(append(append([]string{pairedHub}, candidates...), cfg.HubAddrs...)) {
		if lastErr = verifyPairedHubControlV2(ctx, creds, target, cliVer, durationOr(opts.VerifyTimeout, defaultJoinVerifyTimeout)); lastErr == nil {
			verified = true
			break
		}
	}
	if !verified {
		removeCredentialFiles(stateDir)
		return fail("paired_hub_verification_failed", cmp.Or(lastErr, errors.New("paired hub verification failed")).Error(), lastErr)
	}
	result := JoinResult{NodeID: cfg.NodeID, StateDir: stateDir, HubAddrs: cfg.HubAddrs, Autostart: AutostartResult{Mode: "none"}}
	if !opts.NoAutostart {
		binPath := strings.TrimSpace(opts.InferyarddBin)
		if binPath == "" {
			exe, exeErr := os.Executable()
			if exeErr != nil {
				return fail("autostart_install_failed", "", exeErr)
			}
			binPath = filepath.Clean(exe)
		}
		mgr := opts.AutostartManager
		if mgr == nil {
			mgr = NewAutostartManager(stateDir)
		}
		res, err := mgr.Install(ctx, AutostartInstallOptions{Activate: true, Command: []string{binPath, "node", "connect", "--state-dir", stateDir}})
		if err != nil || WriteAutostartMarker(stateDir, res) != nil {
			return fail("autostart_install_failed", cmp.Or(err, errors.New("write autostart marker failed")).Error(), err)
		}
		result.Autostart = res
	}
	return result, nil
}

func resolveJoinCandidates(ctx context.Context, code string, opts JoinOptions) ([]string, string, string, error) {
	if len(opts.Hubs) == 0 {
		discovered, err := DiscoverHubLAN(ctx, code, DiscoverOptions{Port: opts.DiscoverPort, Timeout: opts.DiscoverTimeout, Targets: opts.DiscoverTargets})
		if err != nil {
			return nil, "", "", &PairingError{Reason: "hub_discovery_timeout", Message: "no active InferYard Studio pairing session found on LAN", Err: err}
		}
		candidates, err := NormalizeHubAddrsInput(discovered.HubAddrs)
		if err != nil {
			return nil, "", "", &PairingError{Reason: "pairing_response_invalid", Message: err.Error(), Err: err}
		}
		pinnedCA := discovered.CASha256
		if explicit := strings.TrimSpace(opts.CASha256); explicit != "" {
			if pinnedCA, err = NormalizeFingerprint(explicit); err != nil {
				return nil, "", "", &PairingError{Reason: "invalid_ca_sha256", Message: err.Error(), Err: err}
			}
		}
		return candidates, pinnedCA, cmp.Or(opts.SourceHint, "LAN"), nil
	}
	candidates, err := NormalizeHubAddrsInput(opts.Hubs)
	if err != nil {
		return nil, "", "", &PairingError{Reason: "invalid_hub", Message: err.Error(), Err: err}
	}
	pinnedCA := strings.TrimSpace(opts.CASha256)
	if pinnedCA == "" {
		negotiated, err := FetchPairInfo(ctx, candidates, code, defaultPairInfoTimeout)
		if err != nil {
			return nil, "", "", &PairingError{Reason: "pairing_connection_failed", Message: "unable to negotiate pairing session with hub", Err: err}
		}
		if candidates, err = NormalizeHubAddrsInput(negotiated.HubAddrs); err != nil {
			return nil, "", "", &PairingError{Reason: "pairing_response_invalid", Message: err.Error(), Err: err}
		}
		pinnedCA = negotiated.CASha256
	} else if pinnedCA, err = NormalizeFingerprint(pinnedCA); err != nil {
		return nil, "", "", &PairingError{Reason: "invalid_ca_sha256", Message: err.Error(), Err: err}
	}
	return candidates, pinnedCA, opts.SourceHint, nil
}

func pairAtHub(ctx context.Context, hubAddr string, hello map[string]any, pinnedCA string, timeout, connectTimeout time.Duration) (PairingResponse, error) {
	host, _, err := ParseHubAddr(hubAddr)
	if err != nil {
		return PairingResponse{}, &PairingError{Reason: "pairing_connection_failed", Message: err.Error(), Err: err}
	}
	tlsCfg, err := BuildPairingTLSConfig(host, pinnedCA)
	if err != nil {
		return PairingResponse{}, &PairingError{Reason: "pairing_connection_failed", Message: err.Error(), Err: err}
	}
	dialTimeout := min(timeout, connectTimeout)
	dialCtx, cancelDial := context.WithTimeout(ctx, dialTimeout)
	defer cancelDial()
	rawConn, err := (&tls.Dialer{NetDialer: &net.Dialer{Timeout: dialTimeout}, Config: tlsCfg}).DialContext(dialCtx, "tcp", hubAddr)
	if err != nil {
		return PairingResponse{}, &PairingError{Reason: "pairing_connection_failed", Message: err.Error(), Err: err}
	}
	tlsConn := rawConn.(*tls.Conn)
	stopWatch := watchContextCloseConn(ctx, tlsConn)
	defer func() { stopWatch(); _ = tlsConn.Close() }()
	payload, err := json.Marshal(hello)
	if err != nil || len(payload)+1 > remote.MaxControlLineBytes {
		return PairingResponse{}, &PairingError{Reason: "pairing_connection_failed", Message: "invalid pairing hello"}
	}
	_ = tlsConn.SetWriteDeadline(time.Now().Add(dialTimeout))
	if _, err := tlsConn.Write(append(append([]byte(remote.HandshakePairPrefix+"\n"), payload...), '\n')); err != nil {
		return PairingResponse{}, &PairingError{Reason: "pairing_connection_failed", Message: err.Error(), Err: err}
	}
	_ = tlsConn.SetWriteDeadline(time.Time{})
	_ = tlsConn.SetReadDeadline(time.Now().Add(timeout))
	line, rErr := bufio.NewReaderSize(io.LimitReader(tlsConn, remote.MaxControlLineBytes+1), 16*1024).ReadBytes('\n')
	if rErr != nil || len(line) > remote.MaxControlLineBytes {
		return PairingResponse{}, &PairingError{Reason: "pairing_response_invalid", Message: "invalid pairing response", Err: rErr}
	}
	var resp PairingResponse
	if trimmed := bytes.TrimSpace(line); len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &resp) != nil {
		return PairingResponse{}, &PairingError{Reason: "pairing_response_invalid"}
	}
	return resp, nil
}

func verifyPairedHubControlV2(ctx context.Context, creds *Credentials, target, cliVersion string, timeout time.Duration) error {
	tCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := remote.DialControlV2(tCtx, target, creds.TLSConfig)
	if err != nil {
		return err
	}
	stopWatch := watchContextCloseConn(tCtx, conn)
	defer func() { stopWatch(); _ = conn.Close() }()
	if deadline, ok := tCtx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	hostname, _ := os.Hostname()
	hwJSON, _ := json.Marshal(map[string]any{"logical_cpus": runtime.NumCPU()})
	helloData, err := json.Marshal(remote.ControlV2Hello{
		NodePeerInfo: remote.NodePeerInfo{
			NodeID: creds.Config.NodeID, Hostname: hostname, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Platform: runtime.GOOS + "/" + runtime.GOARCH, CLIVersion: cliVersion, HardwareSummary: string(hwJSON), Transport: "mtls",
		},
		ProtocolVersion: remote.ProtocolVersionV2, VerifyOnly: true,
	})
	if err != nil || remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FrameHello, Data: helloData}) != nil ||
		remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FramePing}) != nil {
		return cmp.Or(err, errors.New("write control v2 verify hello/ping failed"))
	}
	reader := bufio.NewReaderSize(conn, 16*1024)
	for range 8 {
		frame, err := remote.ReadControlV2Frame(reader)
		if err != nil {
			return err
		}
		if frame.Type == remote.ControlV2FramePong {
			return nil
		}
	}
	return errors.New("missing control v2 pong")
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
	return DiscoveryResult{HubAddrs: dedupeStrings(append(ordered, offer.HubAddrs...)), CASha256: caSHA256}, true
}

func DiscoverHubLAN(ctx context.Context, code string, opts DiscoverOptions) (DiscoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	norm, err := NormalizePairCode(code)
	if err != nil {
		return DiscoveryResult{}, err
	}
	nonce, key, err := newDiscoveryNonceAndKey(norm)
	if err != nil {
		return DiscoveryResult{}, err
	}
	packet, _ := json.Marshal(map[string]string{"magic": remote.DiscoveryMagic, "nonce": nonce, "mac": remote.DiscoveryProbeMAC(key, nonce)})
	port, timeout := cmp.Or(opts.Port, remote.DefaultHubPort), durationOr(opts.Timeout, defaultDiscoveryTimeout)
	sockets := openDiscoverySockets(ctx, port, opts.Targets)
	if len(sockets) == 0 {
		return DiscoveryResult{}, errors.New("no UDP discovery sockets available")
	}
	discCtx, cancel := context.WithTimeout(ctx, max(200*time.Millisecond, timeout))
	defer cancel()
	stop, foundCh := make(chan struct{}), make(chan DiscoveryResult, 1)
	var wg sync.WaitGroup
	for _, entry := range sockets {
		c := entry.conn
		wg.Go(func() {
			buf := make([]byte, 4096)
			for {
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
			return res, nil
		case <-discCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	select {
	case res := <-foundCh:
		return res, nil
	default:
		return DiscoveryResult{}, errors.New("hub discovery timed out")
	}
}

func FetchPairInfo(ctx context.Context, hubs []string, code string, timeout time.Duration) (DiscoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normCode, err := NormalizePairCode(code)
	if err != nil {
		return DiscoveryResult{}, err
	}
	normHubs, err := NormalizeHubAddrsInput(hubs)
	if err != nil {
		return DiscoveryResult{}, err
	}
	timeout = durationOr(timeout, defaultPairInfoTimeout)
	if udpRes, udpErr := DiscoverHubLAN(ctx, normCode, DiscoverOptions{Timeout: min(450*time.Millisecond, timeout), Targets: normHubs}); udpErr == nil {
		return DiscoveryResult{HubAddrs: dedupeStrings(append(append([]string(nil), normHubs...), udpRes.HubAddrs...)), CASha256: udpRes.CASha256}, nil
	}
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: timeout}).DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tryHub := func(rawHub string) (DiscoveryResult, bool) {
		host, _, err := ParseHubAddr(rawHub)
		if ctx.Err() != nil || err != nil {
			return DiscoveryResult{}, false
		}
		nonce, key, err := newDiscoveryNonceAndKey(normCode)
		if err != nil {
			return DiscoveryResult{}, false
		}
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
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		if rErr == nil && resp.StatusCode == http.StatusOK {
			if verified, ok := parseVerifiedOfferWithKey(body, key, nonce, host); ok {
				return DiscoveryResult{HubAddrs: dedupeStrings(append([]string{rawHub}, verified.HubAddrs...)), CASha256: verified.CASha256}, true
			}
		}
		return DiscoveryResult{}, false
	}
	for _, rawHub := range normHubs {
		if res, ok := tryHub(rawHub); ok {
			return res, nil
		}
	}
	return DiscoveryResult{}, errors.New("unable to negotiate pairing session with hub")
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
	seen, pairs := map[LANBroadcastPair]struct{}{}, []LANBroadcastPair{}
	for _, iface := range rawIfaces {
		low := strings.ToLower(strings.TrimSpace(iface.Name))
		virt := slices.ContainsFunc(ignoredDiscoveryIfacePrefixes, func(p string) bool { return strings.HasPrefix(low, p) })
		if strings.HasPrefix(low, "vethernet") {
			virt = slices.ContainsFunc(ignoredDiscoveryVEthernetTokens, func(t string) bool { return strings.Contains(low, t) })
		}
		if iface.Flags&net.FlagUp == 0 || virt {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsUnspecified() || ip4.IsMulticast() || ip4.IsLinkLocalUnicast() || ip4.IsLinkLocalMulticast() || (ip4[0] == 198 && (ip4[1]&0xfe) == 18) {
				continue
			}
			m := ipNet.Mask
			if len(m) == net.IPv6len {
				m = m[12:16]
			}
			if ones, bits := net.IPMask(m).Size(); len(m) != net.IPv4len || bits != 32 || ones >= 31 {
				continue
			}
			pair := LANBroadcastPair{LocalIP: ip4.String(), Broadcast: net.IP{ip4[0] | ^m[0], ip4[1] | ^m[1], ip4[2] | ^m[2], ip4[3] | ^m[3]}.String()}
			if _, dup := seen[pair]; !dup {
				seen[pair] = struct{}{}
				pairs = append(pairs, pair)
			}
		}
	}
	return pairs
}

func openDiscoverySockets(ctx context.Context, port int, explicitTargets []string) []discoverySocketEntry {
	resolve := func(raws []string) []*net.UDPAddr {
		seen, out := map[string]struct{}{}, make([]*net.UDPAddr, 0, len(raws))
		for _, raw := range raws {
			if a, err := net.ResolveUDPAddr("udp4", raw); err == nil && a.IP != nil && a.Port >= 1 && a.Port <= 65535 {
				if _, dup := seen[a.String()]; !dup {
					seen[a.String()] = struct{}{}
					out = append(out, a)
				}
			}
		}
		return out
	}
	var lanPairs []LANBroadcastPair
	portStr, targets := strconv.Itoa(port), explicitTargets
	if len(targets) == 0 {
		lanPairs = ActiveLANIPv4Broadcasts()
		for _, p := range lanPairs {
			targets = append(targets, net.JoinHostPort(p.Broadcast, portStr))
		}
		targets = dedupeStrings(append(targets, net.JoinHostPort(remote.DiscoveryMulticastAddr, portStr), net.JoinHostPort("255.255.255.255", portStr), net.JoinHostPort("127.0.0.1", portStr)))
	}
	var entries []discoverySocketEntry
	if conn, err := openDiscoveryUDPSocket(ctx, "0.0.0.0"); err == nil {
		entries = append(entries, discoverySocketEntry{conn: conn, dests: resolve(targets)})
	}
	for _, pair := range lanPairs {
		if conn, err := openDiscoveryUDPSocket(ctx, pair.LocalIP); err == nil {
			entries = append(entries, discoverySocketEntry{conn: conn, dests: resolve(dedupeStrings([]string{
				net.JoinHostPort(pair.Broadcast, portStr), net.JoinHostPort(remote.DiscoveryMulticastAddr, portStr), net.JoinHostPort("255.255.255.255", portStr),
			}))})
		}
	}
	return entries
}
