package remotenode

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"inferyard/studio/internal/remote"
)

const (
	officialPrimaryReleaseBaseURL       = "https://updates.evolocal.ai/releases"
	officialReleaseBaseURL              = "https://github.com/evolocal/inferyard/releases/download"
	maxUpgradeBinaryBytes         int64 = 256 * 1024 * 1024
	upgradeHTTPTimeout                  = 120 * time.Second
	maxUpgradeRedirects                 = 10
)

// SupportedInferyarddTargets lists all release (GOOS, GOARCH) pairs published for inferyardd.
var SupportedInferyarddTargets = [][2]string{{"darwin", "arm64"}, {"darwin", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}}

var (
	upgradeSemverRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	sha256LineRE    = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(\S+)$`)

	trustedUpgradeHosts = map[string]struct{}{
		"updates.evolocal.ai":                   {},
		"github.com":                            {},
		"api.github.com":                        {},
		"objects.githubusercontent.com":         {},
		"release-assets.githubusercontent.com":  {},
		"github-releases.githubusercontent.com": {},
	}
)

func parseUpgradeParams(raw json.RawMessage) (string, string, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(raw)
	if rpcErr != nil {
		return "", "", rpcErr
	}
	rawVer, ok := params["version"].(string)
	if !ok {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "invalid version"}
	}
	ver := strings.TrimPrefix(strings.TrimSpace(rawVer), "v")
	if !upgradeSemverRE.MatchString(ver) {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "invalid version"}
	}
	rawProxy := params["proxy_origin"]
	if rawProxy == nil {
		rawProxy = params["proxy"]
	}
	proxyOrigin, rpcErr := parseOptionalUpgradeProxy(rawProxy)
	if rpcErr != nil {
		return "", "", rpcErr
	}
	return ver, proxyOrigin, nil
}

func parseOptionalUpgradeProxy(raw any) (string, *remote.RPCError) {
	if raw == nil || raw == "" {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok || validateProxyOrigin(s) != nil {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid proxy_origin"}
	}
	parsed, err := url.Parse(s)
	if err != nil {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid proxy_origin"}
	}
	host := strings.ToLower(parsed.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := parsed.Port(); port != "" {
		host += ":" + port
	}
	return strings.ToLower(parsed.Scheme) + "://" + host, nil
}

func inferyarddBinaryName(goos string) string {
	if goos == "windows" {
		return "inferyardd.exe"
	}
	return "inferyardd"
}

func officialInferyarddAssetName(ver, goos, goarch string) string {
	if goos == "windows" {
		return fmt.Sprintf("inferyardd-v%s-%s-%s.exe", ver, goos, goarch)
	}
	return fmt.Sprintf("inferyardd-v%s-%s-%s", ver, goos, goarch)
}

type upgradeReleaseURLs struct {
	sumsURL string
	binURL  string
}

func officialInferyarddReleaseURLsForBase(baseURL, ver, assetName string) upgradeReleaseURLs {
	base := fmt.Sprintf("%s/v%s", baseURL, ver)
	return upgradeReleaseURLs{
		sumsURL: base + "/SHA256SUMS",
		binURL:  base + "/" + assetName,
	}
}

func officialInferyarddReleaseURLCandidates(ver, assetName string) []upgradeReleaseURLs {
	return []upgradeReleaseURLs{
		officialInferyarddReleaseURLsForBase(officialPrimaryReleaseBaseURL, ver, assetName),
		officialInferyarddReleaseURLsForBase(officialReleaseBaseURL, ver, assetName),
	}
}

func officialInferyarddReleaseURLs(ver, assetName string) (string, string) {
	primary := officialInferyarddReleaseURLsForBase(officialPrimaryReleaseBaseURL, ver, assetName)
	return primary.sumsURL, primary.binURL
}

func hasASCIIControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 32 || s[i] == 127 {
			return true
		}
	}
	return false
}

func validateTrustedUpgradeURL(rawURL string) (*url.URL, *remote.RPCError) {
	parsed, err := url.Parse(rawURL)
	if rawURL == "" || hasASCIIControlChars(rawURL) || err != nil {
		return nil, &remote.RPCError{Code: "untrusted_download_host", Message: "invalid download URL"}
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	hasUserinfo := parsed.User != nil || strings.Contains(parsed.Host, "@")
	_, trusted := trustedUpgradeHosts[host]
	if !strings.EqualFold(parsed.Scheme, "https") || hasUserinfo || !trusted {
		label := host
		if label == "" {
			label = "<empty>"
		}
		return nil, &remote.RPCError{Code: "untrusted_download_host", Message: "untrusted download host: " + label}
	}
	return parsed, nil
}

func checkTrustedUpgradeRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxUpgradeRedirects {
		return &remote.RPCError{Code: "cli_upgrade_failed", Message: "too many redirects"}
	}
	if _, rpcErr := validateTrustedUpgradeURL(req.URL.String()); rpcErr != nil {
		return rpcErr
	}
	return nil
}

func newTrustedUpgradeHTTPClient(proxyOrigin string, baseTransport *http.Transport) (*http.Client, *remote.RPCError) {
	if baseTransport == nil {
		baseTransport = http.DefaultTransport.(*http.Transport)
	}
	transport := baseTransport.Clone()
	transport.Proxy = http.ProxyFromEnvironment
	if proxyOrigin != "" {
		proxyURL, err := url.Parse(proxyOrigin)
		if err != nil {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "invalid proxy_origin"}
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	return &http.Client{Transport: transport, Timeout: upgradeHTTPTimeout, CheckRedirect: checkTrustedUpgradeRedirect}, nil
}

func fetchTrustedUpgradeBytes(ctx context.Context, rawURL, proxyOrigin string) ([]byte, error) {
	return fetchTrustedUpgradeBytesWithTransport(ctx, rawURL, proxyOrigin, nil)
}

func fetchTrustedUpgradeBytesWithTransport(ctx context.Context, rawURL, proxyOrigin string, baseTransport *http.Transport) ([]byte, error) {
	if _, rpcErr := validateTrustedUpgradeURL(rawURL); rpcErr != nil {
		return nil, rpcErr
	}
	client, rpcErr := newTrustedUpgradeHTTPClient(proxyOrigin, baseTransport)
	if rpcErr != nil {
		return nil, rpcErr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	req.Header.Set("User-Agent", "inferyardd")
	resp, err := client.Do(req)
	if err != nil {
		return nil, classifyUpgradeFetchError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Request != nil && resp.Request.URL != nil {
		if _, rpcErr := validateTrustedUpgradeURL(resp.Request.URL.String()); rpcErr != nil {
			return nil, rpcErr
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: fmt.Sprintf("download returned HTTP %d", resp.StatusCode)}
	}
	return readBoundedUpgradeBody(ctx, resp.Body)
}

func readBoundedUpgradeBody(ctx context.Context, body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxUpgradeBinaryBytes+1))
	if err != nil {
		return nil, classifyUpgradeFetchError(ctx, err)
	}
	if int64(len(data)) > maxUpgradeBinaryBytes {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: "downloaded runtime exceeds maximum allowed size"}
	}
	return data, nil
}

func classifyUpgradeFetchError(ctx context.Context, err error) *remote.RPCError {
	var rpcErr *remote.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	if ctx != nil && ctx.Err() != nil {
		return &remote.RPCError{Code: "cancelled", Message: "request cancelled"}
	}
	return &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
}

func parseUpgradeSHA256Sums(raw []byte, assetName string) (string, *remote.RPCError) {
	if !utf8.Valid(raw) {
		return "", &remote.RPCError{Code: "runtime_checksum_mismatch", Message: "SHA256SUMS is not valid UTF-8"}
	}
	found := ""
	for _, line := range strings.Split(string(raw), "\n") {
		digest, matched := matchSHA256Line(line, assetName)
		if !matched {
			continue
		}
		if found != "" && found != digest {
			return "", &remote.RPCError{Code: "runtime_checksum_mismatch", Message: "conflicting checksum entries for " + assetName}
		}
		found = digest
	}
	if found == "" {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: "checksum missing for " + assetName}
	}
	return found, nil
}

func matchSHA256Line(line, assetName string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", false
	}
	m := sha256LineRE.FindStringSubmatch(trimmed)
	if m == nil {
		return "", false
	}
	name := strings.TrimPrefix(m[2], "./")
	if name != assetName {
		return "", false
	}
	return strings.ToLower(m[1]), true
}

func verifyUpgradeSHA256(binBytes []byte, expectedHex, assetName string) *remote.RPCError {
	sum := sha256.Sum256(binBytes)
	actual := hex.EncodeToString(sum[:])
	expected := strings.ToLower(strings.TrimSpace(expectedHex))
	if subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		return &remote.RPCError{Code: "runtime_checksum_mismatch", Message: "SHA-256 mismatch for " + assetName}
	}
	return nil
}

func stageUpgradeBinary(stateDir, ver string, binBytes []byte) (string, *remote.RPCError) {
	if err := requireRealDir(stateDir); err != nil {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	binName := inferyarddBinaryName(runtime.GOOS)
	versionDir := filepath.Join(stateDir, "runtime", ver)
	destPath := filepath.Join(versionDir, binName)
	if rpcErr := verifyRuntimePathNoSymlinks(destPath, stateDir); rpcErr != nil {
		return "", rpcErr
	}
	if err := os.MkdirAll(versionDir, 0o700); err != nil {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	if rpcErr := verifyStagedDirSafety(versionDir, destPath, stateDir); rpcErr != nil {
		return "", rpcErr
	}
	if err := writeAtomicExecutable(versionDir, destPath, binName, binBytes); err != nil {
		return "", &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	return destPath, nil
}

func verifyRuntimePathNoSymlinks(destPath, stateDir string) *remote.RPCError {
	if checkNoSymlinkAncestors(destPath, stateDir, "runtime_symlink_refused") != nil {
		return &remote.RPCError{Code: "runtime_symlink_refused", Message: "runtime_symlink_refused"}
	}
	return nil
}

func verifyStagedDirSafety(versionDir, destPath, stateDir string) *remote.RPCError {
	if rpcErr := verifyRuntimePathNoSymlinks(destPath, stateDir); rpcErr != nil {
		return rpcErr
	}
	info, err := os.Lstat(versionDir)
	if err != nil || isLinkOrReparse(info) || !info.IsDir() {
		return &remote.RPCError{Code: "runtime_symlink_refused", Message: "runtime_symlink_refused"}
	}
	realState, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		return &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	realVer, err := filepath.EvalSymlinks(versionDir)
	if err != nil || !isPathStrictlyWithin(realVer, realState) {
		return &remote.RPCError{Code: "runtime_symlink_refused", Message: "runtime_symlink_refused"}
	}
	return nil
}

func writeAtomicExecutable(dir, destPath, binName string, data []byte) error {
	tmp, err := os.CreateTemp(dir, "."+binName+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := writeSyncAndChmodExecutable(tmp, tmpName, data); err != nil {
		return err
	}
	if isSymlinkPath(destPath) {
		return errors.New("runtime_symlink_refused")
	}
	if err := os.Rename(tmpName, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeSyncAndChmodExecutable(tmp *os.File, tmpName string, data []byte) error {
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpName, 0o700); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	return tmp.Close()
}

var userBinSymlinkSeq atomic.Uint64

func refreshUserBinEntryBestEffort(stateDir, stagedBin string, binBytes []byte, skipHostRefresh bool) {
	if runtime.GOOS == "windows" {
		refreshWindowsUserBinEntry(binBytes, skipHostRefresh)
		return
	}
	refreshPOSIXUserBinSymlink(stateDir, stagedBin)
}

func refreshPOSIXUserBinSymlink(stateDir, stagedBin string) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return
	}
	linkPath := filepath.Join(home, ".local", "bin", "inferyardd")
	info, err := os.Lstat(linkPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		return
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(linkPath), target)
	}
	runtimeDir := filepath.Join(stateDir, "runtime")
	if !isPathStrictlyWithin(resolvePathLikePython(target), resolvePathLikePython(runtimeDir)) {
		return
	}
	tmpLink := filepath.Join(filepath.Dir(linkPath), fmt.Sprintf(".inferyardd-%d-%d.tmp", os.Getpid(), userBinSymlinkSeq.Add(1)))
	if err := os.Symlink(stagedBin, tmpLink); err != nil {
		return
	}
	if err := os.Rename(tmpLink, linkPath); err != nil {
		_ = os.Remove(tmpLink)
	}
}

func refreshWindowsUserBinEntry(binBytes []byte, skipHostRefresh bool) {
	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if localAppData == "" {
		return
	}
	if skipHostRefresh && !isPathStrictlyWithin(resolvePathLikePython(localAppData), resolvePathLikePython(os.TempDir())) {
		return
	}
	destPath := filepath.Join(localAppData, "inferyard", "bin", "inferyardd.exe")
	dir := filepath.Dir(destPath)
	dirInfo, err := os.Lstat(dir)
	if err != nil || isLinkOrReparse(dirInfo) || !dirInfo.IsDir() {
		return
	}
	info, err := os.Lstat(destPath)
	if err != nil || isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return
	}
	_ = writeAtomicExecutable(dir, destPath, "inferyardd.exe", binBytes)
}
