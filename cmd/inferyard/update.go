package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultUpdateManifestURL    = "https://updates.evolocal.ai/latest.json"
	defaultUpdateFallbackURL    = "https://api.github.com/repos/evolocal/inferyard/releases/latest"
	defaultUpdateR2DownloadBase = "https://updates.evolocal.ai/releases"
	defaultUpdateDownloadURL    = "https://github.com/evolocal/inferyard/releases/download"

	updateCheckTimeout    = 15 * time.Second
	updateDownloadTimeout = 120 * time.Second
	maxUpdateMetaBytes    = 4 << 20
	maxUpdateBinaryBytes  = 256 << 20
)

var (
	strictSemverRE  = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)$`)
	updateSHA256RE  = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(\S+)$`)
	supportedCLITgt = map[string]bool{
		"darwin/arm64": true, "darwin/amd64": true,
		"linux/amd64": true, "linux/arm64": true,
		"windows/amd64": true,
	}
	trustedUpdateHosts = map[string]bool{
		"updates.evolocal.ai": true, "api.github.com": true, "github.com": true,
		"objects.githubusercontent.com": true, "release-assets.githubusercontent.com": true,
		"github-releases.githubusercontent.com": true,
	}
)

type updateURLPolicy struct {
	hosts             map[string]bool
	allowLoopbackHTTP bool
}

func updateURLPolicyForOptions(opts updateOptions) updateURLPolicy {
	policy := updateURLPolicy{hosts: make(map[string]bool, len(trustedUpdateHosts)+5)}
	for h := range trustedUpdateHosts {
		policy.hosts[h] = true
	}
	for _, raw := range []string{opts.ManifestURL, opts.FallbackURL, opts.DownloadBase, opts.primaryDownloadBase, opts.fallbackDownloadBase} {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" || u.User != nil {
			continue
		}
		if host := strings.ToLower(u.Hostname()); host != "" {
			policy.hosts[host] = true
			if strings.EqualFold(u.Scheme, "http") && isLoopbackHost(host) {
				policy.allowLoopbackHTTP = true
			}
		}
	}
	return policy
}

func (p updateURLPolicy) allowsURL(raw string) bool {
	u, ok := parseValidUpdateURL(raw)
	if !ok {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if strings.EqualFold(u.Scheme, "http") && (!p.allowLoopbackHTTP || !isLoopbackHost(host)) {
		return false
	}
	return len(p.hosts) == 0 || p.hosts[host]
}

type cliSemver struct{ Major, Minor, Patch int }

func (v cliSemver) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

func parseStrictSemver(raw string) (cliSemver, bool) {
	m := strictSemverRE.FindStringSubmatch(strings.TrimPrefix(strings.TrimSpace(raw), "v"))
	if m == nil {
		return cliSemver{}, false
	}
	maj, e1 := strconv.Atoi(m[1])
	min, e2 := strconv.Atoi(m[2])
	pat, e3 := strconv.Atoi(m[3])
	if e1 != nil || e2 != nil || e3 != nil {
		return cliSemver{}, false
	}
	return cliSemver{maj, min, pat}, true
}

func parseCurrentCLISemver(raw string) (cliSemver, bool, bool) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if s == "" {
		return cliSemver{}, false, false
	}
	if base, build, ok := strings.Cut(s, "+"); ok {
		if build == "" || strings.ContainsAny(build, " \t\r\n") {
			return cliSemver{}, false, false
		}
		s = base
	}
	pre := false
	if base, p, ok := strings.Cut(s, "-"); ok {
		if p == "" || strings.ContainsAny(p, " \t\r\n") {
			return cliSemver{}, false, false
		}
		pre, s = true, base
	}
	sv, ok := parseStrictSemver(s)
	return sv, pre, ok
}

func compareCLISemver(a, b cliSemver) int {
	return cmp.Or(cmp.Compare(a.Major, b.Major), cmp.Compare(a.Minor, b.Minor), cmp.Compare(a.Patch, b.Patch))
}

type updateManifest struct {
	TagName    string               `json:"tag_name"`
	Name       string               `json:"name"`
	HTMLURL    string               `json:"html_url"`
	Draft      bool                 `json:"draft"`
	Prerelease bool                 `json:"prerelease"`
	Assets     []updateReleaseAsset `json:"assets"`
}

type updateReleaseAsset struct {
	Name                string `json:"name"`
	BrowserDownloadURL  string `json:"browser_download_url"`
	FallbackDownloadURL string `json:"fallback_download_url,omitempty"`
	Size                int64  `json:"size"`
}

type updatePlan struct {
	TargetVersion, AssetName, AssetURL, ChecksumsURL, FallbackAssetURL, FallbackChecksumsURL, ReleaseURL string
}

type updateResult struct {
	Status          string `json:"status"`
	ManagedBy       string `json:"managed_by"`
	CanSelfUpdate   bool   `json:"can_self_update"`
	CurrentVersion  string `json:"current_version"`
	TargetVersion   string `json:"target_version,omitempty"`
	UpdateAvailable bool   `json:"update_available,omitempty"`
	ExecutablePath  string `json:"executable_path,omitempty"`
	ResolvedPath    string `json:"resolved_path,omitempty"`
	AssetName       string `json:"asset_name,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	Message         string `json:"message,omitempty"`
	Error           string `json:"error,omitempty"`
}

type updateOptions struct {
	Check                                                           bool
	TargetVersion, ManifestURL, FallbackURL, DownloadBase           string
	GOOS, GOARCH, CurrentVersion                                    string
	Info                                                            installInfo
	HTTPClient                                                      *http.Client
	ApplyBinary                                                     func(targetPath string, payload []byte) error
	primaryDownloadBase, fallbackDownloadBase                       string
}

func runUpdate(args []string) int {
	const cmd = "update"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	checkFlag := fs.Bool("check", false, "check for updates without downloading or modifying the binary")
	versionFlag := fs.String("version", "", "install a specific version (X.Y.Z, leading 'v' optional)")
	manifestFlag := fs.String("manifest-url", defaultUpdateManifestURL, "release manifest URL (default: https://updates.evolocal.ai/latest.json)")
	downloadBaseFlag := fs.String("download-base", "", "override base URL hosting SHA256SUMS and release binaries")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{noFalse: []string{"check", "json"}}); !ok {
		return code
	}
	manifestURL := strings.TrimSpace(*manifestFlag)
	if !validateUpdateHTTPURL(manifestURL) {
		return emitArgumentError(cmd, "invalid --manifest-url: "+manifestURL)
	}
	downloadBase := strings.TrimSpace(*downloadBaseFlag)
	if downloadBase != "" && !validateUpdateHTTPURL(downloadBase) {
		return emitArgumentError(cmd, "invalid --download-base: "+downloadBase)
	}
	targetVer := strings.TrimSpace(*versionFlag)
	if targetVer != "" {
		if _, ok := parseStrictSemver(targetVer); !ok {
			return emitArgumentError(cmd, fmt.Sprintf("invalid --version %q (expected strict X.Y.Z)", targetVer))
		}
	}
	fallbackURL := defaultUpdateFallbackURL
	if flagWasSet(fs, "manifest-url") {
		fallbackURL = ""
	}
	res, exitCode := executeUpdate(context.Background(), updateOptions{
		Check: *checkFlag, TargetVersion: targetVer, ManifestURL: manifestURL, FallbackURL: fallbackURL,
		DownloadBase: downloadBase, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		CurrentVersion: effectiveVersion(), Info: detectCurrentInstallInfo(),
	})
	if *jsonFlag {
		if err := writeJSONLine(os.Stdout, res); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "encode update result: %v\n", err)
			return exitError
		}
		return exitCode
	}
	if exitCode == exitOK {
		_, _ = fmt.Fprintln(os.Stdout, res.Message)
	} else if res.Message != "" {
		_, _ = fmt.Fprintln(os.Stderr, res.Message)
	} else if res.Error != "" {
		_, _ = fmt.Fprintf(os.Stderr, "update failed: %s\n", res.Error)
	} else {
		_, _ = fmt.Fprintf(os.Stderr, "update exited with status %s\n", res.Status)
	}
	return exitCode
}

func executeUpdate(ctx context.Context, opts updateOptions) (updateResult, int) {
	opts.GOOS = cmp.Or(opts.GOOS, runtime.GOOS)
	opts.GOARCH = cmp.Or(opts.GOARCH, runtime.GOARCH)
	opts.ManifestURL = cmp.Or(opts.ManifestURL, defaultUpdateManifestURL)
	if opts.ApplyBinary == nil {
		opts.ApplyBinary = applySelfUpdateBinary
	}
	res := updateResult{
		ManagedBy: opts.Info.ManagedBy, CanSelfUpdate: opts.Info.ManagedBy == installOwnershipStandalone,
		CurrentVersion: strings.TrimPrefix(strings.TrimSpace(opts.CurrentVersion), "v"),
		ExecutablePath: opts.Info.ExecutablePath, ResolvedPath: opts.Info.ResolvedPath,
	}
	fail := func(msg string) (updateResult, int) {
		res.Status, res.Error = "error", msg
		return res, exitError
	}
	if !opts.Check {
		if opts.Info.ManagedBy == installOwnershipStudio {
			res.Status = "managed_by_studio"
			res.Message = "This inferyard CLI is bundled with InferYard Studio. Update it using InferYard Studio's built-in updater (Settings -> Updates)."
			return res, exitBlocked
		}
		if opts.Info.ManagedBy == installOwnershipDev {
			res.Status = "managed_by_dev"
			res.Message = "Refusing to self-update a development build. Rebuild from source or install a standalone release."
			return res, exitBlocked
		}
	}
	if !supportedCLITgt[opts.GOOS+"/"+opts.GOARCH] {
		return fail(fmt.Sprintf("unsupported platform %s/%s for CLI self-update", opts.GOOS, opts.GOARCH))
	}

	policy := updateURLPolicyForOptions(opts)
	plan, err := resolveUpdatePlan(ctx, wrapUpdateHTTPClient(opts.HTTPClient, updateCheckTimeout, policy), opts)
	if err != nil {
		return fail(err.Error())
	}
	res.TargetVersion, res.AssetName = plan.TargetVersion, plan.AssetName
	targetSemver, okTarget := parseStrictSemver(plan.TargetVersion)
	if !okTarget {
		return fail(fmt.Sprintf("invalid target release version %q", plan.TargetVersion))
	}
	currentSemver, currentPre, okCurrent := parseCurrentCLISemver(res.CurrentVersion)
	explicit := strings.TrimSpace(opts.TargetVersion) != ""
	if !okCurrent && !explicit {
		return fail(fmt.Sprintf("invalid current version %q", res.CurrentVersion))
	}
	if okCurrent {
		c := compareCLISemver(targetSemver, currentSemver)
		if (explicit && c == 0 && !currentPre) || (!explicit && ((currentPre && c < 0) || (!currentPre && c <= 0))) {
			res.Status = "up_to_date"
			res.Message = fmt.Sprintf("inferyard v%s is already up to date.", res.CurrentVersion)
			if opts.Info.ManagedBy == installOwnershipStudio {
				res.Message += " (Managed by InferYard Studio.)"
			}
			return res, exitOK
		}
	}

	res.UpdateAvailable = true
	if opts.Check {
		res.Status = "update_available"
		if opts.Info.ManagedBy == installOwnershipStudio {
			res.Message = fmt.Sprintf("Update available: v%s -> v%s. This CLI is bundled with InferYard Studio; update via InferYard Studio's built-in updater.", res.CurrentVersion, plan.TargetVersion)
		} else {
			res.Message = fmt.Sprintf("Update available: v%s -> v%s. Run `inferyard update` to install.", res.CurrentVersion, plan.TargetVersion)
		}
		return res, exitOK
	}
	if plan.ChecksumsURL == "" || plan.AssetURL == "" {
		return fail(fmt.Sprintf("release v%s is missing download URLs for %s or SHA256SUMS", plan.TargetVersion, plan.AssetName))
	}
	binBytes, actualHex, err := downloadAndVerifyUpdate(ctx, wrapUpdateHTTPClient(opts.HTTPClient, updateDownloadTimeout, policy), plan, res.CurrentVersion, policy)
	if err != nil {
		return fail(err.Error())
	}
	targetPath := cmp.Or(strings.TrimSpace(opts.Info.ResolvedPath), strings.TrimSpace(opts.Info.ExecutablePath))
	if targetPath == "" {
		return fail("unable to determine target executable path")
	}
	if err := opts.ApplyBinary(targetPath, binBytes); err != nil {
		return fail(err.Error())
	}
	res.Status, res.SHA256 = "updated", actualHex
	res.Message = fmt.Sprintf("Updated inferyard from v%s to v%s at %s.", res.CurrentVersion, plan.TargetVersion, targetPath)
	return res, exitOK
}

func downloadAndVerifyUpdate(ctx context.Context, client *http.Client, plan updatePlan, curVer string, policy updateURLPolicy) ([]byte, string, error) {
	sumsCache, failedSums, binCache := map[string]string{}, map[string]bool{}, map[string][]byte{}
	getSums := func(u string) (string, error) {
		if v, ok := sumsCache[u]; ok {
			return v, nil
		}
		raw, err := httpDownloadBytes(ctx, client, u, maxUpdateMetaBytes, curVer, policy)
		if err != nil {
			failedSums[u] = true
			return "", fmt.Errorf("download SHA256SUMS: %w", err)
		}
		h, err := parseSHA256SumsEntry(raw, plan.AssetName)
		if err != nil {
			failedSums[u] = true
			return "", err
		}
		sumsCache[u] = h
		return h, nil
	}
	getBin := func(u string) ([]byte, error) {
		if v, ok := binCache[u]; ok {
			return v, nil
		}
		raw, err := httpDownloadBytes(ctx, client, u, maxUpdateBinaryBytes, curVer, policy)
		if err != nil {
			return nil, fmt.Errorf("download %s: %w", plan.AssetName, err)
		}
		binCache[u] = raw
		return raw, nil
	}

	type pair struct{ sums, asset string }
	attempts := []pair{{plan.ChecksumsURL, plan.AssetURL}}
	if plan.FallbackAssetURL != "" {
		attempts = append(attempts, pair{plan.ChecksumsURL, plan.FallbackAssetURL})
	}
	if plan.FallbackChecksumsURL != "" {
		attempts = append(attempts, pair{plan.FallbackChecksumsURL, cmp.Or(plan.FallbackAssetURL, plan.AssetURL)})
	}
	var firstErr, lastErr error
	for _, a := range attempts {
		if failedSums[a.sums] {
			continue
		}
		expected, err := getSums(a.sums)
		if err == nil {
			if bin, bErr := getBin(a.asset); bErr != nil {
				err = bErr
			} else if actual, vErr := verifyBinarySHA256(bin, expected, plan.AssetName); vErr == nil {
				return bin, actual, nil
			} else {
				err = vErr
			}
		}
		if firstErr == nil {
			firstErr = err
		}
		lastErr = err
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			break
		}
	}
	if lastErr != nil && lastErr != firstErr {
		return nil, "", fmt.Errorf("%v (fallback %w)", firstErr, lastErr)
	}
	return nil, "", firstErr
}

func resolveUpdatePlan(ctx context.Context, client *http.Client, opts updateOptions) (updatePlan, error) {
	policy := updateURLPolicyForOptions(opts)
	primaryDL := cmp.Or(strings.TrimRight(strings.TrimSpace(opts.primaryDownloadBase), "/"), defaultUpdateR2DownloadBase)
	fallbackDL := cmp.Or(strings.TrimRight(strings.TrimSpace(opts.fallbackDownloadBase), "/"), defaultUpdateDownloadURL)
	if explicit := strings.TrimSpace(opts.TargetVersion); explicit != "" {
		sv, ok := parseStrictSemver(explicit)
		if !ok {
			return updatePlan{}, fmt.Errorf("invalid version %q", explicit)
		}
		ver := sv.String()
		asset := cliReleaseAssetName(ver, opts.GOOS, opts.GOARCH)
		if base := strings.TrimRight(strings.TrimSpace(opts.DownloadBase), "/"); base != "" {
			return updatePlan{TargetVersion: ver, AssetName: asset, AssetURL: base + "/" + asset, ChecksumsURL: base + "/SHA256SUMS"}, nil
		}
		pBase, fbBase := fmt.Sprintf("%s/v%s", primaryDL, ver), fmt.Sprintf("%s/v%s", fallbackDL, ver)
		plan := updatePlan{TargetVersion: ver, AssetName: asset, AssetURL: pBase + "/" + asset, ChecksumsURL: pBase + "/SHA256SUMS"}
		if fbBase != pBase {
			plan.FallbackAssetURL, plan.FallbackChecksumsURL = fbBase+"/"+asset, fbBase+"/SHA256SUMS"
		}
		return plan, nil
	}

	manifestURL := cmp.Or(strings.TrimSpace(opts.ManifestURL), defaultUpdateManifestURL)
	manifest, err := fetchUpdateManifest(ctx, client, manifestURL, opts.CurrentVersion, policy)
	if err != nil && strings.TrimSpace(opts.FallbackURL) != "" && !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
		if fb, fbErr := fetchUpdateManifest(ctx, client, opts.FallbackURL, opts.CurrentVersion, policy); fbErr == nil {
			manifest, err = fb, nil
		}
	}
	if err != nil {
		return updatePlan{}, err
	}
	sv, err := validateUpdateManifest(manifest)
	if err != nil {
		return updatePlan{}, err
	}
	ver := sv.String()
	assetName := cliReleaseAssetName(ver, opts.GOOS, opts.GOARCH)
	plan := updatePlan{TargetVersion: ver, AssetName: assetName, ReleaseURL: manifest.HTMLURL}
	if base := strings.TrimRight(strings.TrimSpace(opts.DownloadBase), "/"); base != "" {
		plan.AssetURL, plan.ChecksumsURL = base+"/"+assetName, base+"/SHA256SUMS"
		return plan, nil
	}
	for _, asset := range manifest.Assets {
		primaryURL := strings.TrimSpace(asset.BrowserDownloadURL)
		if !policy.allowsURL(primaryURL) {
			continue
		}
		fbURL := strings.TrimSpace(asset.FallbackDownloadURL)
		if !policy.allowsURL(fbURL) || fbURL == primaryURL {
			fbURL = ""
		}
		switch asset.Name {
		case assetName:
			plan.AssetURL, plan.FallbackAssetURL = primaryURL, fbURL
		case "SHA256SUMS":
			plan.ChecksumsURL, plan.FallbackChecksumsURL = primaryURL, fbURL
		}
	}
	if manifestURL == defaultUpdateManifestURL && strings.TrimSpace(opts.FallbackURL) != "" {
		fbBase := fmt.Sprintf("%s/v%s", fallbackDL, ver)
		if plan.AssetURL != "" && plan.FallbackAssetURL == "" && fbBase+"/"+assetName != plan.AssetURL {
			plan.FallbackAssetURL = fbBase + "/" + assetName
		}
		if plan.ChecksumsURL != "" && plan.FallbackChecksumsURL == "" && fbBase+"/SHA256SUMS" != plan.ChecksumsURL {
			plan.FallbackChecksumsURL = fbBase + "/SHA256SUMS"
		}
	}
	return plan, nil
}

func validateUpdateManifest(m updateManifest) (cliSemver, error) {
	if m.Draft || m.Prerelease {
		return cliSemver{}, fmt.Errorf("latest release %q is marked draft or prerelease", m.TagName)
	}
	sv, ok := parseStrictSemver(m.TagName)
	if !ok {
		return cliSemver{}, fmt.Errorf("invalid release tag %q in manifest", m.TagName)
	}
	return sv, nil
}

func fetchUpdateManifest(ctx context.Context, client *http.Client, rawURL, curVer string, policy updateURLPolicy) (updateManifest, error) {
	body, err := httpDownloadBytes(ctx, client, rawURL, maxUpdateMetaBytes, curVer, policy)
	if err != nil {
		return updateManifest{}, fmt.Errorf("fetch update manifest %s: %w", rawURL, err)
	}
	var m updateManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return updateManifest{}, fmt.Errorf("parse update manifest: %w", err)
	}
	if _, err := validateUpdateManifest(m); err != nil {
		return updateManifest{}, err
	}
	return m, nil
}

func httpDownloadBytes(ctx context.Context, client *http.Client, rawURL string, maxBytes int64, curVer string, policy updateURLPolicy) ([]byte, error) {
	if !policy.allowsURL(rawURL) {
		return nil, fmt.Errorf("invalid or untrusted URL %q", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	ua := "inferyard-cli"
	if v := strings.TrimSpace(curVer); v != "" {
		ua += "/" + v
	}
	req.Header.Set("User-Agent", ua)
	if parsed, pErr := url.Parse(rawURL); pErr == nil && strings.EqualFold(parsed.Hostname(), "api.github.com") {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds maximum allowed size (%d bytes)", maxBytes)
	}
	return data, nil
}

func parseSHA256SumsEntry(raw []byte, assetName string) (string, error) {
	if !utf8.Valid(raw) {
		return "", errors.New("SHA256SUMS is not valid UTF-8")
	}
	found := ""
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		m := updateSHA256RE.FindStringSubmatch(trimmed)
		if m == nil || strings.TrimPrefix(m[2], "./") != assetName {
			continue
		}
		digest := strings.ToLower(m[1])
		if found != "" && found != digest {
			return "", fmt.Errorf("conflicting SHA256SUMS entries for %s", assetName)
		}
		found = digest
	}
	if found == "" {
		return "", fmt.Errorf("missing SHA-256 entry for %s in SHA256SUMS", assetName)
	}
	return found, nil
}

func verifyBinarySHA256(payload []byte, expectedHex, assetName string) (string, error) {
	sum := sha256.Sum256(payload)
	actual, expected := hex.EncodeToString(sum[:]), strings.ToLower(strings.TrimSpace(expectedHex))
	if subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		return "", fmt.Errorf("SHA-256 checksum mismatch for %s (expected %s, got %s)", assetName, expected, actual)
	}
	return actual, nil
}

func cliReleaseAssetName(ver, goos, goarch string) string {
	if goos == "windows" {
		return fmt.Sprintf("inferyard-v%s-%s-%s.exe", ver, goos, goarch)
	}
	return fmt.Sprintf("inferyard-v%s-%s-%s", ver, goos, goarch)
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func parseValidUpdateURL(raw string) (*url.URL, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return nil, false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	s := strings.ToLower(u.Scheme)
	return u, s == "https" || s == "http"
}

func validateUpdateHTTPURL(raw string) bool {
	u, ok := parseValidUpdateURL(raw)
	return ok && (!strings.EqualFold(u.Scheme, "http") || isLoopbackHost(u.Hostname()))
}

func wrapUpdateHTTPClient(base *http.Client, timeout time.Duration, policy updateURLPolicy) *http.Client {
	copied := http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	if base != nil {
		copied = *base
	}
	prev := copied.CheckRedirect
	copied.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if prev != nil {
			if err := prev(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL == nil || !policy.allowsURL(req.URL.String()) {
			return fmt.Errorf("refusing redirect to untrusted URL %q", req.URL)
		}
		return nil
	}
	return &copied
}
