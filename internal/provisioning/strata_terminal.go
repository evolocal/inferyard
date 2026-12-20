package provisioning

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/enginekit/fsutil"
	"inferyard/internal/enginekit/proc"
	"inferyard/internal/engines"
	"inferyard/internal/platforms"
)

// StrataTerminalSpec describes one pinned official Strata Terminal archive.
type StrataTerminalSpec struct {
	Filename string
	SHA256   string
	Bytes    int64
}

// StrataTerminalArchives maps normalized "<os>/<arch>" keys to pinned v0.2.26 archives.
var StrataTerminalArchives = map[string]StrataTerminalSpec{
	"darwin/arm64":  {Filename: "strata-control-0.1.74-macos-arm64.tar.gz", SHA256: "2af3bf02d75b07cbc6f9ec0cea8fac41ffafb486ee0f50b91d7567affb8b1bc9", Bytes: 43619808},
	"linux/amd64":   {Filename: "strata-control-0.1.74.1-linux-x86_64.tar.gz", SHA256: "62de4006570bc270df2aae22432e78506812d99f9cfd2062d8d7d6798b12f7bd", Bytes: 96458643},
	"windows/amd64": {Filename: "strata-control-0.1.74.1-windows-x86_64.zip", SHA256: "ffc4848e65bacccc64487c9a1e0db330e5406edf2dfc8371828b916585f8cc68", Bytes: 63424306},
}

// StrataPrepareOptions configures PrepareStrata (`engine prepare-strata`).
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

var (
	strataTerminalVersionRE = regexp.MustCompile(`^strata-control-(\d+(?:\.\d+)+)-[a-z0-9_-]+\.(?:tar\.gz|zip)$`)
	strataReleaseVersionRE  = regexp.MustCompile(`^v?\d+(?:\.\d+)+$`)
)

// DefaultStrataTerminal returns the pinned download URL and metadata for platformKey.
func DefaultStrataTerminal(platformKey string) (string, StrataTerminalSpec, bool) {
	spec, ok := StrataTerminalArchives[platformKey]
	if !ok {
		return "", StrataTerminalSpec{}, false
	}
	return StrataPinnedFeed + "/" + spec.Filename, spec, true
}

// ParseStrataTerminalVersion extracts the version from a Strata Terminal archive filename.
func ParseStrataTerminalVersion(filename string) (string, bool) {
	m := strataTerminalVersionRE.FindStringSubmatch(strings.ToLower(filename))
	if len(m) != 2 {
		return "", false
	}
	return m[1], true
}

func strataPlatformKey(info *[2]string) string {
	sys, mach := NativePlatform().System, NativePlatform().Arch
	if info != nil {
		sys, mach = info[0], info[1]
	}
	arch := strings.ToLower(mach)
	if arch == "x86_64" || arch == "x64" || arch == "amd64" {
		arch = "amd64"
	} else if arch == "aarch64" || arch == "arm64" {
		arch = "arm64"
	}
	return strings.ToLower(sys) + "/" + arch
}

func strataSystemName(platformKey string) string {
	return map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[strings.SplitN(platformKey, "/", 2)[0]]
}

func hasStrataTerminalLayout(entries map[string]bool) bool {
	return (entries["bin/strata"] || entries["bin/strata.exe"] || entries["bin/strata.cmd"]) && entries["serve/server.py"]
}

// PrepareStrata implements `engine prepare-strata` with 1:1 parity against Python strata_terminal.py.
func PrepareStrata(ctx context.Context, opts StrataPrepareOptions) (map[string]any, error) {
	expectedSHA, err := ValidateSHA256(opts.ExpectedSHA256)
	if err != nil {
		return nil, err
	}
	platformKey := strataPlatformKey(opts.PlatformInfo)
	system := strataSystemName(platformKey)
	pinnedURL, pinnedSpec, supported := DefaultStrataTerminal(platformKey)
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
		if expectedSHA != "" && expectedSHA != pinnedSpec.SHA256 {
			return nil, NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
		}
		expectedSHA, releaseVer = pinnedSpec.SHA256, firstNonEmpty(releaseVer, StrataPinnedRelease)
	} else if remote != nil && expectedSHA == "" {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	sourceName := filepath.Base(localArchive)
	if remote != nil {
		sourceName = remote.Filename
	}
	termVer := opts.TerminalVersion
	if termVer == "" {
		termVer, _ = ParseStrataTerminalVersion(sourceName)
	}
	if termVer == "" || (releaseVer != "" && !strataReleaseVersionRE.MatchString(releaseVer)) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 1800 * time.Second
	}
	if timeout < 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	outPath, err := managedResolveOutputPath(opts.OutDir, opts.Resume, nil, "preflight", true, true, false)
	if err != nil {
		return nil, err
	}
	dataPath := managedDefaultDataPath(opts.DataDir, filepath.Join(filepath.Dir(outPath), "Strata-data"))
	archiveBytes := pinnedSpec.Bytes
	if localArchive != "" {
		if st, sErr := os.Stat(localArchive); sErr == nil {
			archiveBytes = st.Size()
		}
	}
	s1, s2, s3, s4, totalSteps := 1, 2, 3, 4, 4
	opts.Emitter.Emit("preflight", 0, nil, &s1, &totalSteps, nil, "checking prerequisites", true)
	if free, ok := managedDiskFreeBytes(outPath, opts.DiskFreeFn); ok {
		if req := archiveBytes*4 + StrataMinDiskHeadroom; free < req {
			return nil, managedRaisePreflightBlockers([]map[string]any{
				managedDiskBlocker("polystrata_disk_insufficient", free, req, fmt.Sprintf("Insufficient disk space: %.1f GiB free, %.1f GiB required.", float64(free)/float64(platforms.GIB), float64(req)/float64(platforms.GIB))),
			})
		}
	}
	sourceID := "local:" + localArchive
	if remote != nil {
		sourceID = remote.URL
	}
	var receipt map[string]any
	if opts.Resume && fsutil.ExistsLstat(outPath) {
		receipt = strataReadReceipt(outPath)
	}
	terminalPath := filepath.Join(outPath, "terminal", termVer)
	canReuse := receipt != nil && receipt["source"] == sourceID && receipt["terminal_version"] == termVer &&
		fsutil.IsDir(terminalPath) && fsutil.IsRegularFile(filepath.Join(terminalPath, "serve", "server.py"))
	localDigest := ""
	var localSize int64
	if canReuse && localArchive != "" && expectedSHA == "" {
		localSize, localDigest, _ = hashRegularFile(localArchive)
	}
	wantDigest := firstNonEmpty(expectedSHA, localDigest)
	reused := canReuse && wantDigest != "" && receipt["archive_sha256"] == wantDigest

	var archiveDigest string
	if reused {
		pct := 100.0
		opts.Emitter.Emit("downloading_runtime", 0, nil, &s2, &totalSteps, &pct, "reusing extracted runtime", true)
		archiveDigest, _ = receipt["archive_sha256"].(string)
	} else {
		opts.Emitter.Emit("downloading_runtime", 0, nil, &s2, &totalSteps, nil, "downloading Strata Terminal", true)
		if archiveDigest, err = strataAcquireTerminal(ctx, outPath, remote, localArchive, kind, expectedSHA, localDigest, localSize, archiveBytes, termVer, system, feedURL, timeout, opts); err != nil {
			return nil, err
		}
	}
	effRelease := releaseVer
	if effRelease == "" && reused && receipt != nil {
		effRelease, _ = receipt["release_version"].(string)
	}
	if err := strataWriteReceipt(filepath.Join(outPath, RuntimeReceiptName), map[string]any{
		"definition": StrataRuntimeReceiptDefinition, "source": sourceID,
		"archive_sha256": archiveDigest, "feed": feedURL,
		"release_version": effRelease, "terminal_version": termVer,
	}, opts.Resume); err != nil {
		return nil, err
	}
	pyExec := managedPickVenvPython(filepath.Join(terminalPath, "python"), "", system)
	if pyExec == "" {
		return nil, strataErr("verifying", "strata_terminal_invalid", "")
	}
	engineComponent := ""
	if !opts.SkipEngine {
		opts.Emitter.Emit("setup_engine", 0, nil, &s3, &totalSteps, nil, "installing Strata engine component", true)
		if engineComponent, err = strataInstallShapeEngine(ctx, outPath, terminalPath, pyExec, feedURL, timeout, opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	if fsutil.ExistsLstat(dataPath) && (fsutil.IsLinkedPath(dataPath) || !fsutil.IsDir(dataPath)) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		return nil, diskErr(err)
	}
	opts.Emitter.Emit("verifying", 0, nil, &s4, &totalSteps, nil, "verifying Strata Terminal", true)
	instPath, instMap, err := strataBuildAndWriteInstallation(ctx, outPath, pyExec, dataPath, system, opts)
	if err != nil {
		return nil, err
	}
	pct := 100.0
	opts.Emitter.Emit("verifying", 0, nil, &s4, &totalSteps, &pct, "Strata Terminal verified", true)
	var verVal, compVal any
	if effRelease != "" {
		verVal = effRelease
	}
	if engineComponent != "" {
		compVal = engineComponent
	}
	return map[string]any{
		"out": outPath, "data_dir": dataPath, "installation_path": instPath, "installation": instMap,
		"version": verVal, "terminal_version": termVer, "engine_only": true, "resumed": reused,
		"engine_component": compVal, "ready_to_run": engineComponent != "", "model_requests_sent": 0,
	}, nil
}

func strataAcquireTerminal(
	ctx context.Context, outPath string, remote *EngineSource, localArchive, kind, expectedSHA, knownLocalDigest string,
	knownLocalSize, archiveBytes int64, termVer, system, feedURL string, timeout time.Duration, opts StrataPrepareOptions,
) (string, error) {
	staging, err := os.MkdirTemp(filepath.Dir(outPath), ".strata-prepare-")
	if err != nil {
		return "", diskErr(err)
	}
	defer os.RemoveAll(staging)
	archivePath, _, digest, err := managedStageArchiveFileWithDigest(
		ctx, staging, remote, localArchive, expectedSHA, knownLocalDigest, knownLocalSize, timeout, opts.ProxyOrigin, opts.Client, opts.Emitter,
		"downloading_runtime", 2, 4, "downloading Strata Terminal", "extracting local archive", &archiveBytes,
	)
	if err != nil {
		return "", err
	}
	if localArchive == "" && opts.Emitter != nil {
		s2, st, pct := 2, 4, 100.0
		opts.Emitter.Emit("downloading_runtime", archiveBytes, &archiveBytes, &s2, &st, &pct, "unpacking Strata Terminal", true)
	}
	final := filepath.Join(outPath, "terminal", termVer)
	if fsutil.ExistsLstat(final) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	if err := os.MkdirAll(filepath.Join(outPath, "terminal"), 0o755); err != nil {
		return "", diskErr(err)
	}
	termStage, err := os.MkdirTemp(filepath.Join(outPath, "terminal"), ".strata-terminal-")
	if err != nil {
		return "", diskErr(err)
	}
	defer os.RemoveAll(termStage)
	extracted := filepath.Join(termStage, "extracted")
	stripFn := func(names []string) string { return managedStripSingleRoot(names, "setup.py", "terminal/setup.py") }
	isReserved := func(n string) bool { return managedReservedNames[strings.ToLower(n)] }
	validate := func(entries map[string]bool) error {
		if !hasStrataTerminalLayout(entries) {
			return NewPrepError("strata_terminal_invalid", 2, nil)
		}
		return nil
	}
	if kind == "tar_gz" {
		err = managedExtractSafeTar(ctx, archivePath, extracted, stripFn, isReserved, validate, nil)
	} else {
		err = managedExtractSafeZip(ctx, archivePath, extracted, stripFn, isReserved, validate, nil)
	}
	if err != nil {
		return "", err
	}
	if err := strataCheckFeed(ctx, extracted, feedURL, timeout, opts.ProxyOrigin, opts.SignRunner); err != nil {
		return "", err
	}
	if err := proc.ContextErr(ctx); err != nil {
		return "", err
	}
	if err := PublishStagedDirectory(extracted, final); err != nil {
		return "", err
	}
	strataLinkCurrent(outPath, termVer, system)
	return digest, nil
}

func strataBuildAndWriteInstallation(ctx context.Context, outPath, pyExec, dataPath, system string, opts StrataPrepareOptions) (string, map[string]any, error) {
	instTarget := filepath.Join(outPath, InstallationFileName)
	if !opts.SkipEngine && !opts.Resume && opts.PlatformInfo == nil && len(config.FindStrataEngineBinaries(outPath, system, "")) > 0 {
		execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{
			Family: "strata", Executable: pyExec, OutPath: instTarget,
			WorkingDirectory: outPath, DataDir: dataPath,
		})
		if err == nil && execRes != nil && execRes.ExitCode == 0 {
			written, _ := execRes.Details["out"].(string)
			instMap, _ := execRes.Details["installation"].(map[string]any)
			return written, instMap, nil
		}
	}
	instMap, err := buildStrataInstallation(pyExec, outPath, dataPath, system)
	if err != nil {
		return "", nil, NewPrepError(err.Error(), 2, FailureDetails("verifying", err.Error()))
	}
	instPath, err := managedWriteInstallationFile(instTarget, instMap, opts.Resume)
	if err != nil {
		return "", nil, err
	}
	return instPath, instMap, nil
}
