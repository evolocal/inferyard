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
		"updates.evolocal.ai":                   true,
		"api.github.com":                        true,
		"github.com":                            true,
		"objects.githubusercontent.com":         true,
		"release-assets.githubusercontent.com":  true,
		"github-releases.githubusercontent.com": true,
	}
)

type updateURLPolicy struct {
	hosts             map[string]bool
	allowLoopbackHTTP bool
}

func defaultUpdateURLPolicy() updateURLPolicy {
	hosts := make(map[string]bool, len(trustedUpdateHosts))
	for h := range trustedUpdateHosts {
		hosts[h] = true
	}
	return updateURLPolicy{hosts: hosts}
}

func updateURLPolicyForOptions(opts updateOptions) updateURLPolicy {
	policy := defaultUpdateURLPolicy()
	for _, raw := range []string{opts.ManifestURL, opts.FallbackURL, opts.DownloadBase, opts.primaryDownloadBase, opts.fallbackDownloadBase} {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" || u.User != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if host != "" {
			policy.hosts[host] = true
		}
		if strings.EqualFold(u.Scheme, "http") && isLoopbackHost(host) {
			policy.allowLoopbackHTTP = true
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
	scheme := strings.ToLower(u.Scheme)
	if scheme == "http" && (!p.allowLoopbackHTTP || !isLoopbackHost(host)) {
		return false
	}
	if len(p.hosts) > 0 && !p.hosts[host] {
		return false
	}
	return true
}

type cliSemver struct{ Major, Minor, Patch int }

func parseStrictSemver(raw string) (cliSemver, bool) {
	m := strictSemverRE.FindStringSubmatch(strings.TrimPrefix(strings.TrimSpace(raw), "v"))
	if m == nil {
		return cliSemver{}, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	pat, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return cliSemver{}, false
	}
	return cliSemver{Major: maj, Minor: min, Patch: pat}, true
}

func parseCurrentCLISemver(raw string) (ver cliSemver, prerelease bool, ok bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if trimmed == "" {
		return cliSemver{}, false, false
	}
	if base, build, hasBuild := strings.Cut(trimmed, "+"); hasBuild {
		if build == "" || strings.ContainsAny(build, " \t\r\n") {
			return cliSemver{}, false, false
		}
		trimmed = base
	}
	if base, pre, hasPre := strings.Cut(trimmed, "-"); hasPre {
		if pre == "" || strings.ContainsAny(pre, " \t\r\n") {
			return cliSemver{}, false, false
		}
		prerelease, trimmed = true, base
	}
	ver, ok = parseStrictSemver(trimmed)
	return ver, prerelease, ok
}

func (v cliSemver) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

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
	Check                bool
	TargetVersion        string
	ManifestURL          string
	FallbackURL          string
	DownloadBase         string
	GOOS                 string
	GOARCH               string
	CurrentVersion       string
	Info                 installInfo
	HTTPClient           *http.Client
	ApplyBinary          func(targetPath string, payload []byte) error
	primaryDownloadBase  string
	fallbackDownloadBase string
}

func runUpdate(args []string) int {
	const cmd = "update"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	checkFlag := fs.Bool("check", false, "check for updates without downloading or modifying the binary")
	versionFlag := fs.String("version", "", "install a specific version (X.Y.Z, leading 'v' optional)")
	manifestFlag := fs.String("manifest-url", defaultUpdateManifestURL, "release manifest URL (default: https://updates.evolocal.ai/latest.json)")
	downloadBaseFlag := fs.String("download-base", "", "override base URL hosting SHA256SUMS and release binaries")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")

	if code, ok := parseFlagSet(fs, cmd, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError(cmd, "unexpected positional arguments")
	}
	if code, ok := rejectExplicitFalseFlags(fs, cmd, boolFlagCheck{"check", checkFlag}, boolFlagCheck{"json", jsonFlag}); !ok {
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
		Check:          *checkFlag,
		TargetVersion:  targetVer,
		ManifestURL:    manifestURL,
		FallbackURL:    fallbackURL,
		DownloadBase:   downloadBase,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: effectiveVersion(),
		Info:           detectCurrentInstallInfo(),
	})

	if *jsonFlag {
		if err := writeJSONLine(os.Stdout, res); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "encode update result: %v\n", err)
			return exitError
		}
		return exitCode
	}
	writeUpdateTextResult(os.Stdout, os.Stderr, res, exitCode)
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
		ManagedBy:      opts.Info.ManagedBy,
		CanSelfUpdate:  opts.Info.ManagedBy == installOwnershipStandalone,
		CurrentVersion: strings.TrimPrefix(strings.TrimSpace(opts.CurrentVersion), "v"),
		ExecutablePath: opts.Info.ExecutablePath,
		ResolvedPath:   opts.Info.ResolvedPath,
	}
	fail := func(msg string) (updateResult, int) {
		res.Status, res.Error = "error", msg
		return res, exitError
	}

	if !opts.Check {
		switch opts.Info.ManagedBy {
		case installOwnershipStudio:
			res.Status = "managed_by_studio"
			res.Message = "This inferyard CLI is bundled with InferYard Studio. Update it using InferYard Studio's built-in updater (Settings -> Updates)."
			return res, exitBlocked
		case installOwnershipDev:
			res.Status = "managed_by_dev"
			res.Message = "Refusing to self-update a development build. Rebuild from source or install a standalone release."
			return res, exitBlocked
		}
	}
	if !supportedCLITgt[opts.GOOS+"/"+opts.GOARCH] {
		return fail(fmt.Sprintf("unsupported platform %s/%s for CLI self-update", opts.GOOS, opts.GOARCH))
	}

	policy := updateURLPolicyForOptions(opts)
	checkClient := wrapUpdateHTTPClient(opts.HTTPClient, updateCheckTimeout, policy)
	plan, err := resolveUpdatePlan(ctx, checkClient, opts)
	if err != nil {
		return fail(err.Error())
	}
	res.TargetVersion, res.AssetName = plan.TargetVersion, plan.AssetName

	targetSemver, okTarget := parseStrictSemver(plan.TargetVersion)
	if !okTarget {
		return fail(fmt.Sprintf("invalid target release version %q", plan.TargetVersion))
	}
	currentSemver, currentPre, okCurrent := parseCurrentCLISemver(res.CurrentVersion)
	explicitVersion := strings.TrimSpace(opts.TargetVersion) != ""
	if !okCurrent && !explicitVersion {
		return fail(fmt.Sprintf("invalid current version %q", res.CurrentVersion))
	}
	upToDate := false
	if okCurrent {
		c := compareCLISemver(targetSemver, currentSemver)
		if explicitVersion {
			upToDate = c == 0 && !currentPre
		} else if currentPre {
			upToDate = c < 0
		} else {
			upToDate = c <= 0
		}
	}
	if upToDate {
		res.Status = "up_to_date"
		res.Message = fmt.Sprintf("inferyard v%s is already up to date.", res.CurrentVersion)
		if opts.Info.ManagedBy == installOwnershipStudio {
			res.Message += " (Managed by InferYard Studio.)"
		}
		return res, exitOK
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

	dlClient := wrapUpdateHTTPClient(opts.HTTPClient, updateDownloadTimeout, policy)
	binBytes, actualHex, err := downloadAndVerifyUpdate(ctx, dlClient, plan, res.CurrentVersion, policy)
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
	fetchSums := func(rawURL string) (string, error) {
		sumsBytes, err := httpDownloadBytes(ctx, client, rawURL, maxUpdateMetaBytes, curVer, policy)
		if err != nil {
			return "", fmt.Errorf("download SHA256SUMS: %w", err)
		}
		return parseSHA256SumsEntry(sumsBytes, plan.AssetName)
	}
	fetchBin := func(rawURL string) ([]byte, error) {
		binBytes, err := httpDownloadBytes(ctx, client, rawURL, maxUpdateBinaryBytes, curVer, policy)
		if err != nil {
			return nil, fmt.Errorf("download %s: %w", plan.AssetName, err)
		}
		return binBytes, nil
	}
	isCanceled := func(err error) bool {
		return errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
	}

	expectedHex, sumsErr := fetchSums(plan.ChecksumsURL)
	if sumsErr == nil {
		binBytes, binErr := fetchBin(plan.AssetURL)
		if binErr == nil {
			actualHex, verifyErr := verifyBinarySHA256(binBytes, expectedHex, plan.AssetName)
			if verifyErr == nil {
				return binBytes, actualHex, nil
			}
			if isCanceled(verifyErr) || (plan.FallbackAssetURL == "" && plan.FallbackChecksumsURL == "") {
				return nil, "", verifyErr
			}
			return retryDownloadWithFallback(fetchSums, fetchBin, isCanceled, plan, expectedHex, binBytes, true, verifyErr)
		}
		if isCanceled(binErr) || (plan.FallbackAssetURL == "" && plan.FallbackChecksumsURL == "") {
			return nil, "", binErr
		}
		return retryDownloadWithFallback(fetchSums, fetchBin, isCanceled, plan, expectedHex, nil, false, binErr)
	}

	if isCanceled(sumsErr) || plan.FallbackChecksumsURL == "" {
		return nil, "", sumsErr
	}
	fbExpectedHex, fbSumsErr := fetchSums(plan.FallbackChecksumsURL)
	if fbSumsErr != nil {
		return nil, "", fmt.Errorf("%v (fallback %w)", sumsErr, fbSumsErr)
	}
	fbAssetURL := cmp.Or(plan.FallbackAssetURL, plan.AssetURL)
	fbBinBytes, fbBinErr := fetchBin(fbAssetURL)
	if fbBinErr != nil {
		return nil, "", fmt.Errorf("%v (fallback %w)", sumsErr, fbBinErr)
	}
	actualHex, verifyErr := verifyBinarySHA256(fbBinBytes, fbExpectedHex, plan.AssetName)
	if verifyErr != nil {
		return nil, "", fmt.Errorf("%v (fallback %w)", sumsErr, verifyErr)
	}
	return fbBinBytes, actualHex, nil
}

func retryDownloadWithFallback(
	fetchSums func(string) (string, error),
	fetchBin func(string) ([]byte, error),
	isCanceled func(error) bool,
	plan updatePlan,
	primaryExpectedHex string,
	primaryBinBytes []byte,
	hasPrimaryBin bool,
	primaryErr error,
) ([]byte, string, error) {
	if plan.FallbackAssetURL != "" {
		fbBinBytes, fbBinErr := fetchBin(plan.FallbackAssetURL)
		if fbBinErr != nil {
			return nil, "", fmt.Errorf("%v (fallback %w)", primaryErr, fbBinErr)
		}
		actualHex, verifyErr := verifyBinarySHA256(fbBinBytes, primaryExpectedHex, plan.AssetName)
		if verifyErr == nil {
			return fbBinBytes, actualHex, nil
		}
		if isCanceled(verifyErr) || plan.FallbackChecksumsURL == "" {
			return nil, "", fmt.Errorf("%v (fallback %w)", primaryErr, verifyErr)
		}
		fbExpectedHex, fbSumsErr := fetchSums(plan.FallbackChecksumsURL)
		if fbSumsErr != nil {
			return nil, "", fmt.Errorf("%v (fallback %w)", primaryErr, fbSumsErr)
		}
		actualHex, verifyErr = verifyBinarySHA256(fbBinBytes, fbExpectedHex, plan.AssetName)
		if verifyErr != nil {
			return nil, "", fmt.Errorf("%v (fallback %w)", primaryErr, verifyErr)
		}
		return fbBinBytes, actualHex, nil
	}

	if !hasPrimaryBin || plan.FallbackChecksumsURL == "" {
		return nil, "", primaryErr
	}
	fbExpectedHex, fbSumsErr := fetchSums(plan.FallbackChecksumsURL)
	if fbSumsErr != nil {
		return nil, "", fmt.Errorf("%v (fallback %w)", primaryErr, fbSumsErr)
	}
	actualHex, verifyErr := verifyBinarySHA256(primaryBinBytes, fbExpectedHex, plan.AssetName)
	if verifyErr != nil {
		return nil, "", fmt.Errorf("%v (fallback %w)", primaryErr, verifyErr)
	}
	return primaryBinBytes, actualHex, nil
}

func resolveUpdatePlan(ctx context.Context, client *http.Client, opts updateOptions) (updatePlan, error) {
	primaryDownloadBase := strings.TrimRight(strings.TrimSpace(opts.primaryDownloadBase), "/")
	if primaryDownloadBase == "" {
		primaryDownloadBase = defaultUpdateR2DownloadBase
	}
	fallbackDownloadBase := strings.TrimRight(strings.TrimSpace(opts.fallbackDownloadBase), "/")
	if fallbackDownloadBase == "" {
		fallbackDownloadBase = defaultUpdateDownloadURL
	}

	if explicit := strings.TrimSpace(opts.TargetVersion); explicit != "" {
		sv, ok := parseStrictSemver(explicit)
		if !ok {
			return updatePlan{}, fmt.Errorf("invalid version %q", explicit)
		}
		ver := sv.String()
		asset := cliReleaseAssetName(ver, opts.GOOS, opts.GOARCH)
		if base := strings.TrimRight(strings.TrimSpace(opts.DownloadBase), "/"); base != "" {
			return updatePlan{
				TargetVersion: ver,
				AssetName:     asset,
				AssetURL:      base + "/" + asset,
				ChecksumsURL:  base + "/SHA256SUMS",
			}, nil
		}
		primaryBase := fmt.Sprintf("%s/v%s", primaryDownloadBase, ver)
		fallbackBase := fmt.Sprintf("%s/v%s", fallbackDownloadBase, ver)
		plan := updatePlan{
			TargetVersion: ver,
			AssetName:     asset,
			AssetURL:      primaryBase + "/" + asset,
			ChecksumsURL:  primaryBase + "/SHA256SUMS",
		}
		if fallbackBase != primaryBase {
			plan.FallbackAssetURL = fallbackBase + "/" + asset
			plan.FallbackChecksumsURL = fallbackBase + "/SHA256SUMS"
		}
		return plan, nil
	}

	policy := updateURLPolicyForOptions(opts)
	manifestURL := cmp.Or(strings.TrimSpace(opts.ManifestURL), defaultUpdateManifestURL)
	manifest, err := fetchUpdateManifest(ctx, client, manifestURL, opts.CurrentVersion, policy)
	if err != nil && strings.TrimSpace(opts.FallbackURL) != "" && !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
		if fbManifest, fbErr := fetchUpdateManifest(ctx, client, opts.FallbackURL, opts.CurrentVersion, policy); fbErr == nil {
			manifest, err = fbManifest, nil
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
		fallbackURL := strings.TrimSpace(asset.FallbackDownloadURL)
		if !policy.allowsURL(fallbackURL) || fallbackURL == primaryURL {
			fallbackURL = ""
		}
		switch asset.Name {
		case assetName:
			plan.AssetURL = primaryURL
			plan.FallbackAssetURL = fallbackURL
		case "SHA256SUMS":
			plan.ChecksumsURL = primaryURL
			plan.FallbackChecksumsURL = fallbackURL
		}
	}
	if manifestURL == defaultUpdateManifestURL && strings.TrimSpace(opts.FallbackURL) != "" {
		fallbackBase := fmt.Sprintf("%s/v%s", fallbackDownloadBase, ver)
		if plan.AssetURL != "" && plan.FallbackAssetURL == "" {
			if synth := fallbackBase + "/" + assetName; synth != plan.AssetURL {
				plan.FallbackAssetURL = synth
			}
		}
		if plan.ChecksumsURL != "" && plan.FallbackChecksumsURL == "" {
			if synth := fallbackBase + "/SHA256SUMS"; synth != plan.ChecksumsURL {
				plan.FallbackChecksumsURL = synth
			}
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
	actual := hex.EncodeToString(sum[:])
	expected := strings.ToLower(strings.TrimSpace(expectedHex))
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
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, false
	}
	return u, true
}

func validateUpdateHTTPURL(raw string) bool {
	u, ok := parseValidUpdateURL(raw)
	if !ok {
		return false
	}
	if strings.EqualFold(u.Scheme, "http") {
		return isLoopbackHost(u.Hostname())
	}
	return true
}

func updateRedirectCheck(policy updateURLPolicy, prev func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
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
}

func wrapUpdateHTTPClient(base *http.Client, timeout time.Duration, policy updateURLPolicy) *http.Client {
	if base == nil {
		return &http.Client{
			Timeout:       timeout,
			Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment},
			CheckRedirect: updateRedirectCheck(policy, nil),
		}
	}
	copied := *base
	copied.CheckRedirect = updateRedirectCheck(policy, copied.CheckRedirect)
	return &copied
}

func newUpdateHTTPClient(timeout time.Duration) *http.Client {
	return wrapUpdateHTTPClient(nil, timeout, defaultUpdateURLPolicy())
}

func writeUpdateTextResult(out, errOut io.Writer, res updateResult, code int) {
	if code == exitOK {
		_, _ = fmt.Fprintln(out, res.Message)
		return
	}
	if res.Message != "" {
		_, _ = fmt.Fprintln(errOut, res.Message)
		return
	}
	if res.Error != "" {
		_, _ = fmt.Fprintf(errOut, "update failed: %s\n", res.Error)
		return
	}
	_, _ = fmt.Fprintf(errOut, "update exited with status %s\n", res.Status)
}
