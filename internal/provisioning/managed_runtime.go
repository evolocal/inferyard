package provisioning

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	ManagedEngineReceiptName = ".inferyard-managed-engine.json"
	ManagedEngineDefinition  = "inferyard-managed-engine.v1"
	ManagedVenvInstallMode   = "managed_venv"
	ManagedBinaryInstallMode = "binary"
	SetupLogName             = ".inferyard-setup.log"
	InstallationFileName     = "installation.json"
	RuntimeReceiptName       = ".inferyard-runtime.json"
	ConfigDirName            = ".inferyard-config"
	maxManagedReceiptBytes   = 1 << 20
)

var (
	receiptReleaseTagRE  = regexp.MustCompile(`(?i)/releases/download/([^/?#]+)/`)
	receiptPrismVerRE    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(prism-b\d{3,6}(?:-[0-9a-f]{6,40})?)(?:$|[^a-z0-9])`)
	receiptBuildVerRE    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(b\d{3,6})(?:$|[^a-z0-9])`)
	receiptSemverRE      = regexp.MustCompile(`(?:^|[^a-z0-9])v?(\d+\.\d+\.\d+(?:[.+_-][0-9A-Za-z]+)*)(?:$|[^a-z0-9])`)
	receiptPkgPinRE      = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+)(?:\[[^\]]*\])?\s*==\s*([0-9A-Za-z._+-]+)`)
	receiptWheelNameRE   = regexp.MustCompile(`^([A-Za-z0-9_]+)-([0-9][0-9A-Za-z._+-]*?)-`)
	managedVenvFamilies  = map[string]string{"mlx-lm": "mlx-lm", "vllm": "vllm", "omlx": "omlx"}
	managedReservedNames = map[string]bool{
		strings.ToLower(SetupLogName): true, strings.ToLower(InstallationFileName): true,
		strings.ToLower(RuntimeReceiptName): true, strings.ToLower(ConfigDirName): true,
	}
)

type managedEngineReceiptOpts struct {
	Family, InstallMode, Version, ReleaseID, BuildID, SourceURL, InstalledAt string
}

func ptr[T any](v T) *T { return &v }

func sanitizeReceiptSourceURL(raw string) string {
	text := strings.TrimSpace(raw)
	u, err := url.Parse(text)
	if text == "" || err != nil {
		return text
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if (scheme != "http" && scheme != "https") || host == "" {
		return text
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		if _, ok := parsePortSpec(p); ok {
			host += ":" + p
		}
	}
	return scheme + "://" + host + u.EscapedPath()
}

func matchesManagedFamilyDist(distName, family string) bool {
	fam := strings.ToLower(strings.TrimSpace(family))
	return fam == "" || managedVenvFamilies[fam] == "" || strings.ReplaceAll(strings.ToLower(strings.TrimSpace(distName)), "-", "_") == strings.ReplaceAll(fam, "-", "_")
}

func wheelBaseName(wheel string) string {
	w := strings.TrimSpace(wheel)
	if u, err := url.Parse(w); err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		return path.Base(u.Path)
	}
	return filepath.Base(w)
}

func wheelMatchesManagedFamily(wheel, family string) bool {
	m := receiptWheelNameRE.FindStringSubmatch(wheelBaseName(wheel))
	return strings.TrimSpace(wheel) != "" && len(m) > 2 && matchesManagedFamilyDist(m[1], family)
}

func inferManagedVersion(family, explicit, sourceURL string, packages, wheelURLs []string, fallbackName string) string {
	if t := strings.TrimSpace(explicit); t != "" {
		return t
	}
	matchVer := func(s string) string {
		for _, re := range []*regexp.Regexp{receiptPrismVerRE, receiptBuildVerRE, receiptSemverRE} {
			if m := re.FindStringSubmatch(s); len(m) > 1 {
				return m[1]
			}
		}
		return ""
	}
	if strings.TrimSpace(sourceURL) != "" {
		clean := sanitizeReceiptSourceURL(sourceURL)
		if m := receiptReleaseTagRE.FindStringSubmatch(clean); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
			return strings.TrimSpace(m[1])
		}
		if v := matchVer(clean); v != "" {
			return v
		}
	}
	for _, w := range wheelURLs {
		if m := receiptWheelNameRE.FindStringSubmatch(wheelBaseName(w)); len(m) > 2 && matchesManagedFamilyDist(m[1], family) {
			return m[2]
		}
	}
	for _, pkg := range packages {
		if m := receiptPkgPinRE.FindStringSubmatch(pkg); len(m) > 2 && matchesManagedFamilyDist(m[1], family) {
			return m[2]
		}
	}
	return matchVer(strings.TrimSpace(fallbackName))
}

func ReadManagedEngineReceipt(installDir string) map[string]any {
	target := filepath.Join(installDir, ManagedEngineReceiptName)
	if info, err := os.Lstat(target); err != nil || isSymlinkOrNonRegular(info) || info.Size() > maxManagedReceiptBytes {
		return nil
	}
	doc := readJSONMap(target, false)
	fam, _ := doc["family"].(string)
	mode, _ := doc["install_mode"].(string)
	if doc == nil || doc["definition"] != ManagedEngineDefinition || strings.TrimSpace(fam) == "" || strings.TrimSpace(mode) == "" {
		return nil
	}
	return doc
}

func writeManagedEngineReceipt(installDir string, opts managedEngineReceiptOpts) (string, error) {
	family, installMode := strings.TrimSpace(opts.Family), strings.TrimSpace(opts.InstallMode)
	if family == "" || installMode == "" {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	target := filepath.Join(installDir, ManagedEngineReceiptName)
	for _, p := range []string{installDir, target} {
		if info, err := os.Lstat(p); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return "", NewPrepError("unsafe_output_path", 2, nil)
		}
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return "", diskErr(err)
	}
	raw, err := marshalIndentedJSON(map[string]any{
		"definition": ManagedEngineDefinition, "family": family, "version": strings.TrimSpace(opts.Version),
		"release_id": strings.TrimSpace(opts.ReleaseID), "build_id": strings.TrimSpace(opts.BuildID),
		"install_mode": installMode, "source_url": sanitizeReceiptSourceURL(opts.SourceURL),
		"installed_at": firstNonEmpty(strings.TrimSpace(opts.InstalledAt), time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")),
	})
	if err != nil || atomicWriteFile(target, raw) != nil {
		return "", diskErr(err)
	}
	return target, nil
}

func findVenvDistInfos(venvDir, family string) []string {
	pkg := managedVenvFamilies[strings.ToLower(strings.TrimSpace(family))]
	if pkg == "" || !isRegularDir(venvDir) {
		return nil
	}
	sites := []string{filepath.Join(venvDir, "Lib", "site-packages")}
	for _, ent := range mustReadDir(filepath.Join(venvDir, "lib")) {
		if strings.HasPrefix(ent.Name(), "python") {
			sites = append(sites, filepath.Join(venvDir, "lib", ent.Name(), "site-packages"))
		}
	}
	pfxU, pfxD := strings.ReplaceAll(pkg, "-", "_")+"-", pkg+"-"
	var found []string
	for _, site := range sites {
		for _, ent := range mustReadDir(site) {
			if n := ent.Name(); !strings.HasPrefix(n, ".") && strings.HasSuffix(n, ".dist-info") {
				if st := strings.ToLower(strings.TrimSuffix(n, ".dist-info")); strings.HasPrefix(st, pfxU) || strings.HasPrefix(st, pfxD) {
					found = append(found, filepath.Join(site, n))
				}
			}
		}
	}
	sort.Strings(found)
	return found
}

func readVenvPackageVersion(venvDir, family string) string {
	for _, distInfo := range findVenvDistInfos(venvDir, family) {
		for _, name := range []string{"METADATA", "PKG-INFO"} {
			if raw, err := os.ReadFile(filepath.Join(distInfo, name)); err == nil && len(raw) > 0 {
				for line := range strings.SplitSeq(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
					if line == "" {
						break
					}
					if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "version") && strings.TrimSpace(v) != "" {
						return strings.TrimSpace(v)
					}
				}
				break
			}
		}
	}
	return ""
}

func managedDefaultDataPath(explicit, fallback string) string {
	if explicit == "" {
		return fallback
	}
	if exp, err := expandUserPath(explicit); err == nil {
		if abs, err := evidence.AbsolutePreserveLinks(exp); err == nil {
			return abs
		}
	}
	return explicit
}

func managedResolveArchiveSource(source, defaultURL string, strictKind bool) (*engineSource, string, string, error) {
	raw := firstNonEmpty(source, defaultURL)
	if strings.TrimSpace(raw) == "" {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	kindOf := func(fn string) (string, error) {
		low := strings.ToLower(fn)
		if strings.HasSuffix(low, ".zip") {
			return "zip", nil
		}
		if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") || !strictKind {
			return "tar_gz", nil
		}
		return "", NewPrepError("invalid_engine_source", 2, nil)
	}
	if strings.Contains(raw, "://") {
		parsed, err := parseEngineSource(raw)
		if err != nil {
			return nil, "", "", err
		}
		kind, err := kindOf(parsed.Filename)
		return &parsed, "", kind, err
	}
	expanded, err := expandUserPath(raw)
	if err != nil || !fileio.IsRegularFile(expanded) {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	resolved, err := evidence.ResolvePathStrict(expanded)
	if err != nil {
		return nil, "", "", NewPrepError("invalid_engine_source", 2, nil)
	}
	kind, err := kindOf(filepath.Base(resolved))
	return nil, resolved, kind, err
}

func managedStageArchiveFile(
	ctx context.Context, stagingDir string, remote *engineSource, localPath, expectedSHA string,
	timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
	stage string, step, stepTotal int, dlDetail, localDetail string, localReported *int64,
) (string, int64, string, error) {
	if localPath != "" {
		size, digest, err := hashRegularFile(localPath)
		if err != nil {
			return "", 0, "", diskErr(err)
		}
		if expectedSHA != "" && digest != expectedSHA {
			return "", 0, "", NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
		}
		if localDetail != "" && emitter != nil {
			rep := size
			if localReported != nil {
				rep = *localReported
			}
			emitter.Emit(stage, rep, &rep, &step, &stepTotal, ptr(100.0), localDetail, true)
		}
		return localPath, size, digest, nil
	}
	dst := filepath.Join(stagingDir, remote.Filename)
	res, err := downloadFile(ctx, downloadFileOpts{
		URL: remote.URL, DestPath: dst, ExpectedSHA256: expectedSHA, ProxyOrigin: proxyOrigin,
		Timeout: timeout, Stage: stage, VerifyStage: stage, Detail: dlDetail,
		Step: &step, StepTotal: &stepTotal, Emitter: emitter, Client: client,
		IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
	})
	if err != nil {
		return "", 0, "", err
	}
	return dst, res.Bytes, res.SHA256, nil
}

type managedRuntimeStageOpts struct {
	outDir, extractDir, receiptDef, sourceID string
	remote                                   *engineSource
	localArchive, kind, expectedSHA          string
	resume, resumePartInOut, strictReuse     bool
	timeout                                  time.Duration
	proxyOrigin                              string
	client                                   *HTTPClient
	emitter                                  *ProgressEmitter
	dlDetail, unpackDetail                   string
	reportedBytes                            *int64
	receiptReady                             func(map[string]any) bool
	extractOpts                              archiveExtractOpts
}

func stageManagedRuntimeArchive(ctx context.Context, o managedRuntimeStageOpts) (bool, string, map[string]any, error) {
	if err := os.MkdirAll(filepath.Dir(o.extractDir), 0o755); err != nil {
		return false, "", nil, diskErr(err)
	}
	var receipt map[string]any
	if o.resume && fileio.ExistsLstat(o.outDir) {
		if !isRegularDir(o.outDir) {
			return false, "", nil, NewPrepError("output_exists", 2, nil)
		}
		if m := readStrictJSONMap(filepath.Join(o.outDir, RuntimeReceiptName)); m != nil && m["definition"] == o.receiptDef {
			receipt = m
		}
	}
	tryReuse := func(digest string, requireReceipt bool) (bool, error) {
		if !o.resume || !fileio.ExistsLstat(o.outDir) {
			return false, nil
		}
		if receipt == nil {
			if requireReceipt {
				return false, NewPrepError("output_exists", 2, nil)
			}
			return false, nil
		}
		if receipt["source"] != o.sourceID || !o.receiptReady(receipt) {
			if o.strictReuse {
				return false, NewPrepError("output_exists", 2, nil)
			}
			return false, nil
		}
		if digest != "" && receipt["archive_sha256"] != digest {
			if o.strictReuse {
				return false, NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
			}
			return false, nil
		}
		if !o.strictReuse && digest == "" {
			return false, nil
		}
		o.emitter.Emit("downloading_runtime", 0, nil, ptr(2), ptr(4), ptr(100.0), "reusing extracted runtime", true)
		return true, nil
	}
	staging, err := os.MkdirTemp(filepath.Dir(o.outDir), ".runtime-prepare-")
	if err != nil {
		return false, "", nil, diskErr(err)
	}
	defer os.RemoveAll(staging)
	var archivePath, digest string
	var size int64
	if o.localArchive != "" {
		if archivePath, size, digest, err = managedStageArchiveFile(ctx, staging, nil, o.localArchive, o.expectedSHA, o.timeout, o.proxyOrigin, o.client, o.emitter, "downloading_runtime", 2, 4, "", "", nil); err != nil {
			return false, "", nil, err
		}
		if reused, err := tryReuse(digest, o.strictReuse); err != nil || reused {
			return reused, digest, receipt, err
		}
		rep := size
		if o.reportedBytes != nil {
			rep = *o.reportedBytes
		}
		o.emitter.Emit("downloading_runtime", rep, &rep, ptr(2), ptr(4), ptr(100.0), "extracting local archive", true)
	} else {
		if reused, err := tryReuse(o.expectedSHA, false); err != nil || reused {
			rd, _ := receipt["archive_sha256"].(string)
			return reused, rd, receipt, err
		}
		o.emitter.Emit("downloading_runtime", 0, nil, ptr(2), ptr(4), nil, o.dlDetail, true)
		archivePath = filepath.Join(staging, o.remote.Filename)
		if o.resume && o.resumePartInOut {
			partName := o.remote.Filename + ".part"
			partDir, err := openOutputDirectoryChecked(o.outDir, true, map[string]bool{partName: true}, map[string]bool{"setup.py": true, "polystrata.py": true, InstallationFileName: true, RuntimeReceiptName: true})
			if err != nil {
				return false, "", nil, err
			}
			dlRes, err := downloadFile(ctx, downloadFileOpts{
				URL: o.remote.URL, DestPath: filepath.Join(partDir, partName), ExpectedSHA256: o.expectedSHA, ProxyOrigin: o.proxyOrigin,
				Resume: true, Timeout: o.timeout, Stage: "downloading_runtime", VerifyStage: "downloading_runtime", Detail: o.dlDetail,
				Step: ptr(2), StepTotal: ptr(4), Emitter: o.emitter, Client: o.client, IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
			})
			if err != nil {
				if pe, ok := errors.AsType[*PreparationError](err); ok && pe.Reason == engineChecksumMismatch {
					_ = os.Remove(partDir)
				}
				return false, "", nil, err
			}
			if err := os.Rename(filepath.Join(partDir, partName), archivePath); err != nil {
				return false, "", nil, diskErr(err)
			}
			_ = os.Remove(partDir)
			size, digest = dlRes.Bytes, dlRes.SHA256
		} else if _, size, digest, err = managedStageArchiveFile(ctx, staging, o.remote, "", o.expectedSHA, o.timeout, o.proxyOrigin, o.client, o.emitter, "downloading_runtime", 2, 4, o.dlDetail, "", nil); err != nil {
			return false, "", nil, err
		}
		rep := size
		if o.reportedBytes != nil {
			rep = *o.reportedBytes
		}
		o.emitter.Emit("downloading_runtime", rep, &rep, ptr(2), ptr(4), ptr(100.0), o.unpackDetail, true)
	}
	if fileio.ExistsLstat(o.extractDir) {
		return false, "", nil, NewPrepError("output_exists", 2, nil)
	}
	if err := extractArchive(ctx, archivePath, o.extractDir, o.kind, o.extractOpts); err != nil {
		return false, "", nil, err
	}
	return false, digest, receipt, nil
}

func managedWriteInstallationFile(target string, payload map[string]any, resume bool) (string, error) {
	validated, err := config.ValidateInstallationDeclaration(payload)
	if err != nil {
		return "", NewPrepError(err.Error(), 2, nil)
	}
	absTarget, err := evidence.AbsolutePreserveLinks(target)
	if err != nil {
		return "", diskErr(err)
	}
	if fileio.ExistsLstat(absTarget) && (!resume || !fileio.IsRegularNonSymlink(absTarget)) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	parent, err := evidence.ResolvePath(filepath.Dir(absTarget))
	if err != nil || os.MkdirAll(parent, 0o755) != nil {
		return "", diskErr(err)
	}
	parentStrict, err := evidence.ResolvePathStrict(parent)
	if err != nil {
		return "", diskErr(err)
	}
	finalPath := filepath.Join(parentStrict, filepath.Base(absTarget))
	raw, err := marshalIndentedJSON(validated)
	if err != nil {
		return "", diskErr(err)
	}
	if err := evidence.AtomicBytesWithOverwrite(finalPath, raw, resume); err != nil {
		if !resume && fileio.ExistsLstat(finalPath) {
			return "", NewPrepError("output_exists", 2, nil)
		}
		return "", diskErr(err)
	}
	if res, err := evidence.ResolvePathStrict(finalPath); err == nil {
		return res, nil
	}
	return finalPath, nil
}

func buildRuntimeInstallation(family, executable, workingDir, dataDir string, candidateDirs []string) (map[string]any, error) {
	seen, roots := map[string]bool{}, []any{}
	for _, d := range candidateDirs {
		if fileio.IsDir(d) && !fileio.IsLinkedPath(d) && !fileio.IsLinkedPath(filepath.Dir(d)) {
			if res, err := evidence.ResolvePathStrict(d); err == nil && !seen[res] {
				seen[res], roots = true, append(roots, res)
			}
		}
	}
	if parentRes, err := evidence.ResolvePathStrict(filepath.Dir(executable)); err == nil && filepath.IsAbs(executable) {
		executable = filepath.Join(parentRes, filepath.Base(executable))
	}
	payload := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "definition": "local-engine-installation.v1",
		"family": family, "executable": filepath.Clean(executable), "working_directory": workingDir,
		"runtime_roots": roots, "environment": map[string]any{},
	}
	if dataDir != "" {
		payload["data_dir"] = filepath.Clean(dataDir)
	}
	return config.ValidateInstallationDeclaration(payload)
}

const (
	StrataPinnedRelease                  = "v0.2.26"
	StrataPinnedFeed                     = "https://github.com/Niko1221/Strata/releases/download/v0.2.26"
	StrataRuntimeReceiptDefinition       = "strata-runtime.v1"
	strataMinDiskHeadroom          int64 = 2 * 1024 * 1024 * 1024
	strataSignCheckTimeout               = 120 * time.Second
	strataEnsureShapePy                  = "import sys\nfrom strata_control import shape_engine\nexe = shape_engine.ensure(sys.argv[1], sys.argv[2], components=sys.argv[3], emit=lambda message: None)\nprint(exe or '')\n"
)

type strataTerminalSpec struct {
	filename, sha256 string
	bytes            int64
}

var (
	strataTerminalArchives = map[string]strataTerminalSpec{
		"darwin/arm64":  {"strata-control-0.1.74-macos-arm64.tar.gz", "2af3bf02d75b07cbc6f9ec0cea8fac41ffafb486ee0f50b91d7567affb8b1bc9", 43619808},
		"linux/amd64":   {"strata-control-0.1.74.1-linux-x86_64.tar.gz", "62de4006570bc270df2aae22432e78506812d99f9cfd2062d8d7d6798b12f7bd", 96458643},
		"windows/amd64": {"strata-control-0.1.74.1-windows-x86_64.zip", "ffc4848e65bacccc64487d9a1e0db330e5406edf2dfc8371828b916585f8cc68", 63424306},
	}
	strataTerminalVersionRE = regexp.MustCompile(`^strata-control-(\d+(?:\.\d+)+)-[a-z0-9_-]+\.(?:tar\.gz|zip)$`)
	strataReleaseVersionRE  = regexp.MustCompile(`^v?\d+(?:\.\d+)+$`)
)

type StrataPrepareOptions struct {
	OutDir, DataDir, TerminalSource, ExpectedSHA256 string
	FeedURL, ReleaseVersion, TerminalVersion        string
	SkipEngine, Resume                              bool
	ProxyOrigin                                     string
	Timeout                                         time.Duration
	Emitter                                         *ProgressEmitter
	Client                                          *HTTPClient
	PlatformInfo                                    *[2]string
	DiskFreeFn                                      func(string) (int64, error)
	SignRunner                                      func(context.Context, []string) (int, string, error)
}

func defaultStrataTerminal(platformKey string) (string, strataTerminalSpec, bool) {
	spec, ok := strataTerminalArchives[platformKey]
	if !ok {
		return "", strataTerminalSpec{}, false
	}
	return StrataPinnedFeed + "/" + spec.filename, spec, true
}

func strataErr(stage, reason, out string) *PreparationError {
	d := FailureDetails(stage, reason)
	if clean := sanitizePolystrataLogLine(strings.TrimSpace(out)); clean != "" {
		d["detail"] = clean[max(0, len(clean)-300):]
	}
	return NewPrepError(reason, 2, d)
}

func strataCheckFeed(ctx context.Context, terminalPath, feedURL string, timeout time.Duration, proxyOrigin string, runner func(context.Context, []string) (int, string, error)) error {
	names := []string{"strata"}
	if fileio.IsWindowsRuntime() {
		names = []string{"strata.cmd", "strata.exe", "strata"}
	}
	binary := ""
	for _, n := range names {
		if cand := filepath.Join(terminalPath, "bin", n); fileio.IsRegularFile(cand) {
			binary = cand
			break
		}
	}
	if binary == "" {
		return strataErr("verifying", "strata_terminal_invalid", "")
	}
	cmdArgs := []string{binary, "update", "--check", "--no-engine", "--feed", feedURL}
	var rc int
	var outText string
	var err error
	if runner != nil {
		if rc, outText, err = runner(ctx, cmdArgs); err != nil {
			return strataErr("verifying", "strata_feed_check_failed", "")
		}
	} else {
		env, err := applySubprocessProxyEnv(os.Environ(), proxyOrigin, feedURL)
		if err != nil {
			return err
		}
		var stdout, stderr string
		if rc, stdout, stderr, err = runManagedCmd(ctx, cmdArgs, "", env, min(timeout, strataSignCheckTimeout), nil, nil, false, true); err != nil {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			return strataErr("verifying", "strata_feed_check_failed", "")
		}
		outText = firstNonEmpty(stderr, stdout)
	}
	if rc != 0 {
		return strataErr("verifying", "strata_feed_signature_invalid", outText)
	}
	return nil
}

func strataLinkCurrent(outPath, termVer, system string) {
	if fileio.IsWindowsRuntime() || system == "Windows" {
		return
	}
	link, staged := filepath.Join(outPath, "terminal", "current"), filepath.Join(outPath, "terminal", ".current-"+strconv.Itoa(os.Getpid()))
	_ = os.Remove(staged)
	if os.Symlink(termVer, staged) == nil && os.Rename(staged, link) != nil {
		_ = os.Remove(staged)
	}
}

func buildStrataInstallation(executable, workingDir, dataDir, system string) (map[string]any, error) {
	cwdRes, err := evidence.ResolvePathStrict(workingDir)
	if err != nil || !fileio.IsDir(cwdRes) {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	dirs := []string{
		filepath.Join(cwdRes, "serve"), filepath.Join(cwdRes, "terminal", "serve"), filepath.Join(cwdRes, "terminal", "tools"),
		filepath.Join(cwdRes, "terminal", "strata_control"), filepath.Join(cwdRes, "terminal", "strata_cli"),
	}
	if vc := filepath.Dir(filepath.Dir(executable)); executable != "" && fileio.IsRegularFile(filepath.Join(vc, "pyvenv.cfg")) {
		dirs = append(dirs, vc)
	}
	if term := config.VersionedTerminal(cwdRes); term != "" {
		for _, n := range []string{"serve", "tools", "strata_control", "strata_cli", "python"} {
			dirs = append(dirs, filepath.Join(term, n))
		}
	}
	return buildRuntimeInstallation("strata", executable, workingDir, dataDir, append(dirs, config.Q4LiteEngineDirs(cwdRes, system)...))
}

func PrepareStrata(ctx context.Context, opts StrataPrepareOptions) (map[string]any, error) {
	expectedSHA, err := validateSHA256(opts.ExpectedSHA256)
	if err != nil {
		return nil, err
	}
	sys, arch := psNormalizePlatform(opts.PlatformInfo)
	if arch == "x64" {
		arch = "amd64"
	}
	platformKey := strings.ToLower(sys) + "/" + arch
	system := map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[strings.ToLower(sys)]
	pinnedURL, pinnedSpec, supported := defaultStrataTerminal(platformKey)
	if !supported {
		return nil, NewPrepError("local_engine_platform_unsupported", 2, FailureDetails("preflight", "local_engine_platform_unsupported"))
	}
	remote, localArchive, kind, err := managedResolveArchiveSource(opts.TerminalSource, pinnedURL, false)
	if err != nil {
		return nil, err
	}
	feedURL := strings.TrimRight(firstNonEmpty(opts.FeedURL, StrataPinnedFeed), "/")
	if !strings.HasPrefix(feedURL, "https://") {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	releaseVer := opts.ReleaseVersion
	if remote != nil && remote.URL == pinnedURL {
		if expectedSHA != "" && expectedSHA != pinnedSpec.sha256 {
			return nil, NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
		}
		expectedSHA, releaseVer = pinnedSpec.sha256, firstNonEmpty(releaseVer, StrataPinnedRelease)
	} else if remote != nil && expectedSHA == "" {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	sourceName := filepath.Base(localArchive)
	if remote != nil {
		sourceName = remote.Filename
	}
	termVer := opts.TerminalVersion
	if termVer == "" {
		if m := strataTerminalVersionRE.FindStringSubmatch(strings.ToLower(sourceName)); len(m) == 2 {
			termVer = m[1]
		}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 1800 * time.Second
	}
	if termVer == "" || (releaseVer != "" && !strataReleaseVersionRE.MatchString(releaseVer)) || timeout < 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	outPath, err := psResolveOutputPath(opts.OutDir, opts.Resume, nil, true, true, false)
	if err != nil {
		return nil, err
	}
	dataPath := managedDefaultDataPath(opts.DataDir, filepath.Join(filepath.Dir(outPath), "Strata-data"))
	archiveBytes := pinnedSpec.bytes
	if localArchive != "" {
		if st, err := os.Stat(localArchive); err == nil {
			archiveBytes = st.Size()
		}
	}
	opts.Emitter.Emit("preflight", 0, nil, ptr(1), ptr(4), nil, "checking prerequisites", true)
	if free, _ := psDiskFreeAndDev(outPath, opts.DiskFreeFn); free != nil {
		if req := archiveBytes*4 + strataMinDiskHeadroom; *free < req {
			return nil, psRaisePreflightBlockers([]map[string]any{psDiskBlocker(*free, req, "")})
		}
	}
	sourceID := "local:" + localArchive
	if remote != nil {
		sourceID = remote.URL
	}
	terminalPath := filepath.Join(outPath, "terminal", termVer)
	reused, archiveDigest, receipt, err := stageManagedRuntimeArchive(ctx, managedRuntimeStageOpts{
		outDir: outPath, extractDir: terminalPath, receiptDef: StrataRuntimeReceiptDefinition, sourceID: sourceID,
		remote: remote, localArchive: localArchive, kind: kind, expectedSHA: expectedSHA, resume: opts.Resume,
		timeout: timeout, proxyOrigin: opts.ProxyOrigin, client: opts.Client, emitter: opts.Emitter,
		dlDetail: "downloading Strata Terminal", unpackDetail: "unpacking Strata Terminal", reportedBytes: &archiveBytes,
		receiptReady: func(r map[string]any) bool {
			return r["terminal_version"] == termVer && fileio.IsDir(terminalPath) && fileio.IsRegularFile(filepath.Join(terminalPath, "serve", "server.py"))
		},
		extractOpts: archiveExtractOpts{
			stripRoot:  func(names []string) string { return stripSingleRootDir(names, "setup.py", "terminal/setup.py") },
			isReserved: func(n string) bool { return managedReservedNames[strings.ToLower(n)] },
			validate: func(e map[string]bool) error {
				if (e["bin/strata"] || e["bin/strata.exe"] || e["bin/strata.cmd"]) && e["serve/server.py"] {
					return nil
				}
				return NewPrepError("strata_terminal_invalid", 2, nil)
			},
			postStage: func(publishDir string) error {
				return strataCheckFeed(ctx, publishDir, feedURL, timeout, opts.ProxyOrigin, opts.SignRunner)
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if !reused {
		strataLinkCurrent(outPath, termVer, system)
	}
	effRelease := releaseVer
	if effRelease == "" && reused && receipt != nil {
		effRelease, _ = receipt["release_version"].(string)
	}
	receiptPath := filepath.Join(outPath, RuntimeReceiptName)
	if fileio.ExistsLstat(receiptPath) && (fileio.IsLinkedPath(receiptPath) || !opts.Resume) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	receiptRaw, err := marshalIndentedJSON(map[string]any{
		"definition": StrataRuntimeReceiptDefinition, "source": sourceID, "archive_sha256": archiveDigest,
		"feed": feedURL, "release_version": effRelease, "terminal_version": termVer,
	})
	if err != nil || os.WriteFile(receiptPath, receiptRaw, 0o600) != nil {
		return nil, NewPrepError("io_error", 4, FailureDetails("disk_write", "io_error"))
	}
	_ = os.Chmod(receiptPath, 0o600)

	pyExec := pickVenvPython(filepath.Join(terminalPath, "python"), "", system)
	if pyExec == "" {
		return nil, strataErr("verifying", "strata_terminal_invalid", "")
	}
	engineComponent := ""
	if !opts.SkipEngine {
		opts.Emitter.Emit("setup_engine", 0, nil, ptr(3), ptr(4), nil, "installing Strata engine component", true)
		components := filepath.Join(outPath, "components")
		if err := os.MkdirAll(components, 0o755); err != nil {
			return nil, diskErr(err)
		}
		env, err := applySubprocessProxyEnv(os.Environ(), opts.ProxyOrigin, feedURL)
		if err != nil {
			return nil, err
		}
		rc, stdout, stderr, runErr := runManagedCmd(ctx, []string{pyExec, "-c", strataEnsureShapePy, "q4_lite", feedURL, components}, terminalPath, append(env, "STRATA_COMPONENTS_DIR="+components, "PYTHONPATH="+terminalPath), timeout, nil, nil, false, true)
		if runErr != nil {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if _, ok := errors.AsType[*PreparationError](runErr); ok {
				return nil, runErr
			}
			return nil, strataErr("setup_engine", "strata_engine_install_failed", "")
		}
		if rc != 0 {
			return nil, strataErr("setup_engine", "strata_engine_install_failed", firstNonEmpty(stdout, stderr))
		}
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		exe := strings.TrimSpace(lines[len(lines)-1])
		resolved, rErr := evidence.ResolvePathStrict(exe)
		if exe == "" || rErr != nil {
			return nil, strataErr("setup_engine", "strata_engine_install_failed", firstNonEmpty(exe, firstNonEmpty(stdout, stderr)))
		}
		engineComponent = filepath.Dir(resolved)
	}
	if fileio.ExistsLstat(dataPath) && !isRegularDir(dataPath) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		return nil, diskErr(err)
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), nil, "verifying Strata Terminal", true)
	instMap, err := buildStrataInstallation(pyExec, outPath, dataPath, system)
	if err != nil {
		return nil, NewPrepError(err.Error(), 2, FailureDetails("verifying", err.Error()))
	}
	instPath, err := managedWriteInstallationFile(filepath.Join(outPath, InstallationFileName), instMap, opts.Resume)
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), ptr(100.0), "Strata Terminal verified", true)
	return map[string]any{
		"out": outPath, "data_dir": dataPath, "installation_path": instPath, "installation": instMap,
		"version": nilIfEmpty(effRelease), "terminal_version": termVer, "engine_only": true, "resumed": reused,
		"engine_component": nilIfEmpty(engineComponent), "ready_to_run": engineComponent != "", "model_requests_sent": 0,
	}, nil
}
