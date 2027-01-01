package provisioning

import (
	"cmp"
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
	"inferyard/internal/engine"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/supervisor/proctree"
)

const (
	ManagedEngineReceiptName, ManagedEngineDefinition      = ".inferyard-managed-engine.json", "inferyard-managed-engine.v1"
	ManagedVenvInstallMode, ManagedBinaryInstallMode       = "managed_venv", "binary"
	SetupLogName, InstallationFileName, RuntimeReceiptName = ".inferyard-setup.log", "installation.json", ".inferyard-runtime.json"
	ConfigDirName, maxManagedReceiptBytes                  = ".inferyard-config", 1 << 20
	StrataRuntimeReceiptDefinition                         = "strata-runtime.v1"
	strataMinDiskHeadroom                            int64 = 2 * 1024 * 1024 * 1024
	strataSignCheckTimeout                                 = 120 * time.Second
	strataEnsureShapePy                                    = "import sys\nfrom strata_control import shape_engine\nexe = shape_engine.ensure(sys.argv[1], sys.argv[2], components=sys.argv[3], emit=lambda message: None)\nprint(exe or '')\n"
)

var StrataPinnedFeed string

func init() {
	_, rel := enginecatalog.Embedded().MustTrack("strata")
	StrataPinnedFeed = strings.TrimRight(rel.FeedBaseURL, "/")
}

type (
	managedEngineReceiptOpts struct {
		Family, InstallMode, Version, ReleaseID, BuildID, SourceURL, InstalledAt string
	}
	managedRuntimeStageOpts struct {
		outDir, extractDir, receiptDef, sourceID, localArchive, kind, expectedSHA, proxyOrigin, dlDetail, unpackDetail string
		remote                                                                                                         *engineSource
		resume, resumePartInOut, strictReuse                                                                           bool
		timeout                                                                                                        time.Duration
		client                                                                                                         *HTTPClient
		emitter                                                                                                        *ProgressEmitter
		reportedBytes                                                                                                  *int64
		receiptReady                                                                                                   func(map[string]any) bool
		extractOpts                                                                                                    archiveExtractOpts
	}
	strataTerminalSpec struct {
		filename, sha256, releaseVersion string
		bytes                            int64
	}
	StrataPrepareOptions struct {
		OutDir, DataDir, TerminalSource, ExpectedSHA256, FeedURL, ReleaseVersion, TerminalVersion, ProxyOrigin string
		SkipEngine, Resume                                                                                     bool
		Timeout                                                                                                time.Duration
		Emitter                                                                                                *ProgressEmitter
		Client                                                                                                 *HTTPClient
		PlatformInfo                                                                                           *[2]string
		DiskFreeFn                                                                                             func(string) (int64, error)
		SignRunner                                                                                             func(context.Context, []string) (int, string, error)
	}
)

var (
	receiptReleaseTagRE, receiptPrismVerRE          = regexp.MustCompile(`(?i)/releases/download/([^/?#]+)/`), regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(prism-b\d{3,6}(?:-[0-9a-f]{6,40})?)(?:$|[^a-z0-9])`)
	receiptBuildVerRE, receiptSemverRE              = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(b\d{3,6})(?:$|[^a-z0-9])`), regexp.MustCompile(`(?:^|[^a-z0-9])v?(\d+\.\d+\.\d+(?:[.+_-][0-9A-Za-z]+)*)(?:$|[^a-z0-9])`)
	receiptPkgPinRE, receiptWheelNameRE             = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+)(?:\[[^\]]*\])?\s*==\s*([0-9A-Za-z._+-]+)`), regexp.MustCompile(`^([A-Za-z0-9_]+)-([0-9][0-9A-Za-z._+-]*?)-`)
	strataTerminalVersionRE, strataReleaseVersionRE = regexp.MustCompile(`^strata-control-(\d+(?:\.\d+)+)-[a-z0-9_-]+\.(?:tar\.gz|zip)$`), regexp.MustCompile(`^v?\d+(?:\.\d+)+$`)
	managedReservedNames                            = stringSet(strings.ToLower(SetupLogName), strings.ToLower(InstallationFileName), strings.ToLower(RuntimeReceiptName), strings.ToLower(ConfigDirName))
)

func managedVenvPackage(family string) string {
	fam := normLower(family)
	if !engine.Has(fam) {
		return ""
	}
	upd, ok := engine.UpdateSpecOf(fam)
	if !ok || upd.Strategy != engine.UpdateStrategyManagedVenv {
		return ""
	}
	return upd.VenvPackage
}

func ptr[T any](v T) *T { return &v }
func derefOr[T any](p *T, fallback T) T {
	if p != nil {
		return *p
	}
	return fallback
}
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
	_, ok := parsePortSpec(u.Port())
	return scheme + "://" + formatHostPort(host, pick(ok, u.Port(), "")) + u.EscapedPath()
}
func matchesManagedFamilyDist(distName, family string) bool {
	fam := normLower(family)
	pkg := managedVenvPackage(fam)
	return fam == "" || pkg == "" || strings.ReplaceAll(normLower(distName), "-", "_") == strings.ReplaceAll(pkg, "-", "_")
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
	return pick(doc != nil && doc["definition"] == ManagedEngineDefinition && trimVal(doc, "family") != "" && trimVal(doc, "install_mode") != "", doc, nil)
}
func writeManagedEngineReceipt(installDir string, opts managedEngineReceiptOpts) (string, error) {
	family, installMode := strings.TrimSpace(opts.Family), strings.TrimSpace(opts.InstallMode)
	if family == "" || installMode == "" {
		return "", prepErr("invalid_input")
	}
	target := filepath.Join(installDir, ManagedEngineReceiptName)
	for _, p := range []string{installDir, target} {
		if info, err := os.Lstat(p); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return "", prepErr("unsafe_output_path")
		}
	}
	err := mkdirDisk(installDir)
	tryDo(&err, func() error {
		return wrapDiskErr(writeJSONAtomic(target, map[string]any{"definition": ManagedEngineDefinition, "family": family, "version": strings.TrimSpace(opts.Version), "release_id": strings.TrimSpace(opts.ReleaseID), "build_id": strings.TrimSpace(opts.BuildID), "install_mode": installMode, "source_url": sanitizeReceiptSourceURL(opts.SourceURL), "installed_at": cmp.Or(strings.TrimSpace(opts.InstalledAt), time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"))}))
	})
	return target, err
}
func findVenvDistInfos(venvDir, family string) []string {
	pkg := managedVenvPackage(family)
	if pkg == "" || !isRegularDir(venvDir) {
		return nil
	}
	sites := []string{filepath.Join(venvDir, "Lib", "site-packages")}
	for _, ent := range mustReadDir(filepath.Join(venvDir, "lib")) {
		sites = appendIf(sites, strings.HasPrefix(ent.Name(), "python"), filepath.Join(venvDir, "lib", ent.Name(), "site-packages"))
	}
	pfxU, pfxD := strings.ReplaceAll(pkg, "-", "_")+"-", pkg+"-"
	var found []string
	for _, site := range sites {
		for _, ent := range mustReadDir(site) {
			if n := ent.Name(); !strings.HasPrefix(n, ".") && strings.HasSuffix(n, ".dist-info") {
				st := strings.ToLower(strings.TrimSuffix(n, ".dist-info"))
				found = appendIf(found, strings.HasPrefix(st, pfxU) || strings.HasPrefix(st, pfxD), filepath.Join(site, n))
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
	raw := cmp.Or(source, defaultURL)
	if strings.TrimSpace(raw) == "" {
		return nil, "", "", prepErr("invalid_engine_source")
	}
	kindOf := func(fn string) (string, error) {
		switch low := strings.ToLower(fn); {
		case strings.HasSuffix(low, ".zip"):
			return "zip", nil
		case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") || !strictKind:
			return "tar_gz", nil
		default:
			return "", prepErr("invalid_engine_source")
		}
	}
	if strings.Contains(raw, "://") {
		parsed, err := parseEngineSource(raw)
		if err != nil {
			return nil, "", "", err
		}
		kind, err := kindOf(parsed.Filename)
		return &parsed, "", kind, err
	}
	expanded, e1 := expandUserPath(raw)
	resolved, e2 := evidence.ResolvePathStrict(expanded)
	if e1 != nil || !fileio.IsRegularFile(expanded) || e2 != nil {
		return nil, "", "", prepErr("invalid_engine_source")
	}
	kind, err := kindOf(filepath.Base(resolved))
	return nil, resolved, kind, err
}
func managedStageArchiveFile(ctx context.Context, stagingDir string, remote *engineSource, localPath, expectedSHA string, timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter, stage string, step, stepTotal int, dlDetail, localDetail string, localReported *int64) (string, int64, string, error) {
	if localPath != "" {
		size, digest, err := hashRegularFile(localPath)
		if err != nil {
			return "", 0, "", diskErr(err)
		}
		if expectedSHA != "" && digest != expectedSHA {
			return "", 0, "", dlErr(engineChecksumMismatch, "verify", engineChecksumMismatch)
		}
		if localDetail != "" && emitter != nil {
			rep := derefOr(localReported, size)
			emitter.Emit(stage, rep, &rep, &step, &stepTotal, ptr(100.0), localDetail, true)
		}
		return localPath, size, digest, nil
	}
	dst := filepath.Join(stagingDir, remote.Filename)
	res, err := downloadFile(ctx, downloadFileOpts{URL: remote.URL, DestPath: dst, ExpectedSHA256: expectedSHA, ProxyOrigin: proxyOrigin, Timeout: timeout, Stage: stage, VerifyStage: stage, Detail: dlDetail, Step: &step, StepTotal: &stepTotal, Emitter: emitter, Client: client, IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch})
	return dst, res.Bytes, res.SHA256, err
}
func cleanupEmptyCreatedDirs(extractParent, outDir string, extractParentExisted, outExisted bool) {
	if !extractParentExisted {
		parentStop := filepath.Dir(outDir)
		for cur := filepath.Clean(extractParent); cur != parentStop && cur != outDir && cur != filepath.Dir(cur); cur = filepath.Dir(cur) {
			if os.Remove(cur) != nil {
				break
			}
		}
	}
	if !outExisted {
		_ = os.Remove(outDir)
	}
}
func stageManagedRuntimeArchive(ctx context.Context, o managedRuntimeStageOpts) (bool, string, map[string]any, error) {
	if err := mkdirDisk(filepath.Dir(o.outDir)); err != nil {
		return false, "", nil, err
	}
	var receipt map[string]any
	if o.resume && fileio.ExistsLstat(o.outDir) {
		if !isRegularDir(o.outDir) {
			return false, "", nil, prepErr("output_exists")
		}
		if m := readStrictJSONMap(filepath.Join(o.outDir, RuntimeReceiptName)); m != nil && m["definition"] == o.receiptDef {
			receipt = m
		}
	}
	tryReuse := func(digest string, requireReceipt bool) (bool, error) {
		if !o.resume || !fileio.ExistsLstat(o.outDir) {
			return false, nil
		}
		if receipt == nil || receipt["source"] != o.sourceID || !o.receiptReady(receipt) {
			return false, errIf((receipt == nil && requireReceipt) || (receipt != nil && o.strictReuse), "output_exists")
		}
		if (digest != "" && receipt["archive_sha256"] != digest) || (!o.strictReuse && digest == "") {
			return false, pick[error](digest != "" && o.strictReuse, dlErr(engineChecksumMismatch, "verify", engineChecksumMismatch), nil)
		}
		o.emitter.Emit("downloading_runtime", 0, nil, ptr(2), ptr(4), ptr(100.0), "reusing extracted runtime", true)
		return true, nil
	}
	staging, err := os.MkdirTemp(filepath.Dir(o.outDir), ".runtime-prepare-")
	if err != nil {
		return false, "", nil, diskErr(err)
	}
	defer os.RemoveAll(staging)
	var archivePath, digest, doneDetail string
	var size int64
	if o.localArchive != "" {
		if archivePath, size, digest, err = managedStageArchiveFile(ctx, staging, nil, o.localArchive, o.expectedSHA, o.timeout, o.proxyOrigin, o.client, o.emitter, "downloading_runtime", 2, 4, "", "", nil); err != nil {
			return false, "", nil, err
		}
		if reused, err := tryReuse(digest, o.strictReuse); err != nil || reused {
			return reused, digest, receipt, err
		}
		doneDetail = "extracting local archive"
	} else {
		if reused, err := tryReuse(o.expectedSHA, false); err != nil || reused {
			return reused, strVal(receipt, "archive_sha256"), receipt, err
		}
		o.emitter.Emit("downloading_runtime", 0, nil, ptr(2), ptr(4), nil, o.dlDetail, true)
		archivePath, doneDetail = filepath.Join(staging, o.remote.Filename), o.unpackDetail
		if o.resume && o.resumePartInOut {
			partName := o.remote.Filename + ".part"
			partDir, err := openOutputDirectoryChecked(o.outDir, true, map[string]bool{partName: true}, stringSet("setup.py", "polystrata.py", InstallationFileName, RuntimeReceiptName))
			if err != nil {
				return false, "", nil, err
			}
			dlRes, err := downloadFile(ctx, downloadFileOpts{URL: o.remote.URL, DestPath: filepath.Join(partDir, partName), ExpectedSHA256: o.expectedSHA, ProxyOrigin: o.proxyOrigin, Resume: true, Timeout: o.timeout, Stage: "downloading_runtime", VerifyStage: "downloading_runtime", Detail: o.dlDetail, Step: ptr(2), StepTotal: ptr(4), Emitter: o.emitter, Client: o.client, IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch})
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
	}
	rep := derefOr(o.reportedBytes, size)
	o.emitter.Emit("downloading_runtime", rep, &rep, ptr(2), ptr(4), ptr(100.0), doneDetail, true)
	if fileio.ExistsLstat(o.extractDir) {
		return false, "", nil, prepErr("output_exists")
	}
	extractParent, outExisted := filepath.Dir(o.extractDir), fileio.ExistsLstat(o.outDir)
	extractParentExisted := fileio.ExistsLstat(extractParent)
	if err := mkdirDisk(extractParent); err != nil {
		cleanupEmptyCreatedDirs(extractParent, o.outDir, extractParentExisted, outExisted)
		return false, "", nil, err
	}
	err = extractArchive(ctx, archivePath, o.extractDir, o.kind, o.extractOpts)
	if err != nil {
		cleanupEmptyCreatedDirs(extractParent, o.outDir, extractParentExisted, outExisted)
	}
	return false, digest, receipt, err
}
func managedWriteInstallationFile(target string, payload map[string]any, resume bool) (string, error) {
	validated, err := config.ValidateInstallationDeclaration(payload)
	if err != nil {
		return "", prepErr(err.Error())
	}
	absTarget, err := evidence.AbsolutePreserveLinks(target)
	if err != nil {
		return "", diskErr(err)
	}
	if fileio.ExistsLstat(absTarget) && (!resume || !fileio.IsRegularNonSymlink(absTarget)) {
		return "", prepErr("output_exists")
	}
	parent := tryGet(&err, func() (string, error) { return evidence.ResolvePath(filepath.Dir(absTarget)) })
	tryDo(&err, func() error { return os.MkdirAll(parent, 0o755) })
	parentStrict := tryGet(&err, func() (string, error) { return evidence.ResolvePathStrict(parent) })
	raw := tryGet(&err, func() ([]byte, error) { return marshalIndentedJSON(validated) })
	if err != nil {
		return "", diskErr(err)
	}
	finalPath := filepath.Join(parentStrict, filepath.Base(absTarget))
	if err := evidence.AtomicBytesWithOverwrite(finalPath, raw, resume); err != nil {
		return "", pick[error](!resume && fileio.ExistsLstat(finalPath), prepErr("output_exists"), diskErr(err))
	}
	res, _ := evidence.ResolvePathStrict(finalPath)
	return cmp.Or(res, finalPath), nil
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
	payload := map[string]any{"schema_version": int64(evidence.SchemaVersion), "definition": "local-engine-installation.v1", "family": family, "executable": filepath.Clean(executable), "working_directory": workingDir, "runtime_roots": roots, "environment": map[string]any{}}
	setIf(payload, dataDir != "", "data_dir", filepath.Clean(dataDir))
	return config.ValidateInstallationDeclaration(payload)
}
func defaultStrataTerminal(platformKey string) (string, strataTerminalSpec, bool) {
	_, rel, ok := enginecatalog.Active().Track("strata")
	if !ok {
		return "", strataTerminalSpec{}, false
	}
	b, found := rel.FindBuild(platformKey, "")
	if !found {
		return "", strataTerminalSpec{}, false
	}
	art, hasArt := b.PrimaryArtifact()
	if !hasArt {
		return "", strataTerminalSpec{}, false
	}
	return art.URL, strataTerminalSpec{filename: art.Filename, sha256: art.SHA256, releaseVersion: rel.Version, bytes: art.Bytes}, true
}
func strataErr(stage, reason, out string) *PreparationError {
	return stageErr(reason, stage, reason, tailLog(out, 300), "", 2, nil)
}
func classifyStrataFeedCheckFailure(outText string) string {
	low := strings.ToLower(outText)
	if strings.Contains(low, "replayed feed") || (strings.Contains(low, "replay") && strings.Contains(low, "feed")) {
		return "strata_feed_replayed"
	}
	if strings.Contains(low, "signature") || strings.Contains(low, "ed25519") || strings.Contains(low, "public key") || strings.Contains(low, "untrusted") {
		return "strata_feed_signature_invalid"
	}
	return "strata_feed_check_failed"
}
func strataCheckFeed(ctx context.Context, terminalPath, feedURL string, timeout time.Duration, proxyOrigin string, runner func(context.Context, []string) (int, string, error)) error {
	binary := ""
	for _, n := range pick(fileio.IsWindowsRuntime(), []string{"strata.cmd", "strata.exe", "strata"}, []string{"strata"}) {
		if cand := filepath.Join(terminalPath, "bin", n); fileio.IsRegularFile(cand) {
			binary = cand
			break
		}
	}
	if binary == "" {
		return strataErr("downloading_runtime", "strata_terminal_invalid", "")
	}
	cmdArgs := []string{binary, "update", "--check", "--no-engine", "--feed", feedURL}
	rc, outText := 0, ""
	if runner != nil {
		var err error
		if rc, outText, err = runner(ctx, cmdArgs); err != nil {
			return strataErr("downloading_runtime", "strata_feed_check_failed", "")
		}
	} else {
		env, err := applySubprocessProxyEnv(os.Environ(), proxyOrigin, feedURL)
		if err != nil {
			return err
		}
		var stdout, stderr string
		if rc, stdout, stderr, err = runManagedCmd(ctx, cmdArgs, "", env, min(timeout, strataSignCheckTimeout), nil, nil, false, true); err != nil {
			return cmp.Or(proctree.ContextErr(ctx), error(strataErr("downloading_runtime", "strata_feed_check_failed", "")))
		}
		se, so := strings.TrimSpace(stderr), strings.TrimSpace(stdout)
		outText = pick(se != "" && so != "", se+"\n"+so, cmp.Or(se, so))
	}
	if rc != 0 {
		return strataErr("downloading_runtime", classifyStrataFeedCheckFailure(outText), outText)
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
func PrepareStrata(ctx context.Context, opts StrataPrepareOptions) (map[string]any, error) {
	expectedSHA, err := validateSHA256(opts.ExpectedSHA256)
	sys, arch := psNormalizePlatform(opts.PlatformInfo)
	platformKey := strings.ToLower(sys) + "/" + pick(arch == "x64", "amd64", arch)
	system := map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[strings.ToLower(sys)]
	pinnedURL, pinnedSpec, supported := defaultStrataTerminal(platformKey)
	if err == nil && !supported {
		err = dlErr("local_engine_platform_unsupported", "preflight", "local_engine_platform_unsupported")
	}
	remote, localArchive, kind := tryGet3(&err, func() (*engineSource, string, string, error) {
		return managedResolveArchiveSource(opts.TerminalSource, pinnedURL, false)
	})
	feedURL := strings.TrimRight(cmp.Or(opts.FeedURL, StrataPinnedFeed), "/")
	failIf(&err, !strings.HasPrefix(feedURL, "https://"), "invalid_input")
	releaseVer := opts.ReleaseVersion
	if err == nil && remote != nil {
		if remote.URL == pinnedURL {
			if expectedSHA != "" && expectedSHA != pinnedSpec.sha256 {
				err = dlErr(engineChecksumMismatch, "verify", engineChecksumMismatch)
			} else {
				expectedSHA, releaseVer = pinnedSpec.sha256, cmp.Or(releaseVer, pinnedSpec.releaseVersion)
			}
		} else if expectedSHA == "" {
			err = prepErr("invalid_input")
		}
	}
	timeout := tryGet(&err, func() (time.Duration, error) {
		return resolveTimeoutProxy(opts.ProxyOrigin, opts.Timeout, 1800*time.Second, "invalid_input")
	})
	sourceName, sourceID := filepath.Base(localArchive), "local:"+localArchive
	if remote != nil {
		sourceName, sourceID = remote.Filename, remote.URL
	}
	termVer := opts.TerminalVersion
	if m := strataTerminalVersionRE.FindStringSubmatch(strings.ToLower(sourceName)); termVer == "" && len(m) == 2 {
		termVer = m[1]
	}
	failIf(&err, termVer == "" || (releaseVer != "" && !strataReleaseVersionRE.MatchString(releaseVer)), "invalid_input")
	outPath := tryGet(&err, func() (string, error) { return psResolveOutputPath(opts.OutDir, opts.Resume, nil, true, true, false) })
	if err != nil {
		return nil, err
	}
	dataPath, archiveBytes := managedDefaultDataPath(opts.DataDir, filepath.Join(filepath.Dir(outPath), "Strata-data")), pinnedSpec.bytes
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
	terminalPath := filepath.Join(outPath, "terminal", termVer)
	reused, archiveDigest, receipt, err := stageManagedRuntimeArchive(ctx, managedRuntimeStageOpts{
		outDir: outPath, extractDir: terminalPath, receiptDef: StrataRuntimeReceiptDefinition, sourceID: sourceID, remote: remote, localArchive: localArchive, kind: kind, expectedSHA: expectedSHA,
		resume: opts.Resume, timeout: timeout, proxyOrigin: opts.ProxyOrigin, client: opts.Client, emitter: opts.Emitter, dlDetail: "downloading Strata Terminal", unpackDetail: "unpacking Strata Terminal", reportedBytes: &archiveBytes,
		receiptReady: func(r map[string]any) bool {
			return r["terminal_version"] == termVer && fileio.IsDir(terminalPath) && fileio.IsRegularFile(filepath.Join(terminalPath, "serve", "server.py"))
		},
		extractOpts: archiveExtractOpts{
			stripRoot:          func(names []string) string { return stripSingleRootDir(names, "setup.py", "terminal/setup.py") },
			isReserved:         func(n string) bool { return managedReservedNames[strings.ToLower(n)] },
			allowCaseSensitive: true,
			validate: func(e map[string]bool) error {
				return errIf(!((e["bin/strata"] || e["bin/strata.exe"] || e["bin/strata.cmd"]) && e["serve/server.py"]), "strata_terminal_invalid")
			},
			postStage: func(publishDir string) error {
				return strataCheckFeed(ctx, publishDir, feedURL, timeout, opts.ProxyOrigin, opts.SignRunner)
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if reused {
		if err := strataCheckFeed(ctx, terminalPath, feedURL, timeout, opts.ProxyOrigin, opts.SignRunner); err != nil {
			return nil, err
		}
	} else {
		strataLinkCurrent(outPath, termVer, system)
	}
	effRelease := cmp.Or(releaseVer, pick(reused && receipt != nil, strVal(receipt, "release_version"), ""))
	receiptPath := filepath.Join(outPath, RuntimeReceiptName)
	failIf(&err, fileio.ExistsLstat(receiptPath) && (fileio.IsLinkedPath(receiptPath) || !opts.Resume), "output_exists")
	tryDo(&err, func() error {
		return writeRuntimeReceipt(receiptPath, map[string]any{"definition": StrataRuntimeReceiptDefinition, "source": sourceID, "archive_sha256": archiveDigest, "feed": feedURL, "release_version": effRelease, "terminal_version": termVer})
	})
	if err != nil {
		return nil, err
	}
	pyExec := pickVenvPython(filepath.Join(terminalPath, "python"), "", system)
	if pyExec == "" {
		return nil, strataErr("downloading_runtime", "strata_terminal_invalid", "")
	}
	engineComponent := ""
	if !opts.SkipEngine {
		opts.Emitter.Emit("setup_engine", 0, nil, ptr(3), ptr(4), nil, "installing Strata engine component", true)
		components := filepath.Join(outPath, "components")
		err = mkdirDisk(components)
		env := tryGet(&err, func() ([]string, error) { return applySubprocessProxyEnv(os.Environ(), opts.ProxyOrigin, feedURL) })
		if err != nil {
			return nil, err
		}
		rc, stdout, stderr, runErr := runManagedCmd(ctx, []string{pyExec, "-c", strataEnsureShapePy, "q4_lite", feedURL, components}, terminalPath, append(env, "STRATA_COMPONENTS_DIR="+components, "PYTHONPATH="+terminalPath), timeout, nil, nil, false, true)
		if runErr != nil {
			return nil, cmp.Or(proctree.ContextErr(ctx), pick[error](isPrepErr(runErr), runErr, strataErr("setup_engine", "strata_engine_install_failed", "")))
		}
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		exe := strings.TrimSpace(lines[len(lines)-1])
		resolved, rErr := evidence.ResolvePathStrict(exe)
		if rc != 0 || exe == "" || rErr != nil {
			return nil, strataErr("setup_engine", "strata_engine_install_failed", cmp.Or(pick(rc != 0, stdout, exe), stdout, stderr))
		}
		engineComponent = filepath.Dir(resolved)
		ensureStrataOptionalShape(ctx, pyExec, "glimmer", feedURL, components, terminalPath, env, timeout)
	}
	failIf(&err, fileio.ExistsLstat(dataPath) && !isRegularDir(dataPath), "invalid_input")
	if tryDo(&err, func() error { return mkdirDisk(dataPath) }); err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), nil, "verifying Strata Terminal", true)
	cwdRes, cErr := evidence.ResolvePathStrict(outPath)
	var instMap map[string]any
	if cErr != nil || !fileio.IsDir(cwdRes) {
		err = dlErr("local_engine_cwd_invalid", "verifying", "local_engine_cwd_invalid")
	} else {
		dirs := []string{filepath.Join(cwdRes, "serve"), filepath.Join(cwdRes, "terminal", "serve"), filepath.Join(cwdRes, "terminal", "tools"), filepath.Join(cwdRes, "terminal", "strata_control"), filepath.Join(cwdRes, "terminal", "strata_cli")}
		vc := filepath.Dir(filepath.Dir(pyExec))
		dirs = appendIf(dirs, fileio.IsRegularFile(filepath.Join(vc, "pyvenv.cfg")), vc)
		if term := config.VersionedTerminal(cwdRes); term != "" {
			for _, n := range []string{"serve", "tools", "strata_control", "strata_cli", "python"} {
				dirs = append(dirs, filepath.Join(term, n))
			}
		}
		if instMap, err = buildRuntimeInstallation("strata", pyExec, outPath, dataPath, append(dirs, config.StrataEngineDirs(cwdRes, system)...)); err != nil {
			err = dlErr(err.Error(), "verifying", err.Error())
		}
	}
	instPath := tryGet(&err, func() (string, error) {
		return managedWriteInstallationFile(filepath.Join(outPath, InstallationFileName), instMap, opts.Resume)
	})
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), ptr(100.0), "Strata Terminal verified", true)
	return map[string]any{"out": outPath, "data_dir": dataPath, "installation_path": instPath, "installation": instMap, "version": nilIfEmpty(effRelease), "terminal_version": termVer, "engine_only": true, "resumed": reused, "engine_component": nilIfEmpty(engineComponent), "ready_to_run": engineComponent != "", "model_requests_sent": 0}, nil
}
