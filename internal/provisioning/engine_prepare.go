package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const (
	engineSourceDefinition, engineSourceParser      = "remote_engine_source.v1", "remote-engine-source-parser.v1"
	engineAcquireIncomplete, engineChecksumMismatch = "engine_acquire_incomplete", "engine_checksum_mismatch"
	pinnedWinVersionPattern                         = `\b10743\b.*\badfffbe(?:41)?\b`
)

var (
	engineHostRE                  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	pinnedWinRelease              = initPinnedWinRelease()
	pinnedWinArchives             = initPinnedWinArchives()
	supportedRuntimeProfiles      = map[string]string{pinnedWinRelease + "-win-cpu-x64": "cpu", pinnedWinRelease + "-win-cuda-12.4-x64": "cuda"}
	loadProfileFn, queryVersionFn = loadRuntimeProfile, queryEngineVersion
)

func initPinnedWinRelease() string {
	_, rel := enginecatalog.Embedded().MustTrack("llama-cpp-prism-win")
	return rel.Version
}

func initPinnedWinArchives() map[string]struct {
	name   string
	bytes  int64
	sha256 string
} {
	cat := enginecatalog.Embedded()
	_, rel := cat.MustTrack("llama-cpp-prism-win")
	cpuBuild, _ := rel.FindBuild("windows/amd64", "cpu")
	cudaBuild, _ := rel.FindBuild("windows/amd64", "cuda")
	cpuArt, _ := cpuBuild.PrimaryArtifact()
	cudaArt, _ := cudaBuild.PrimaryArtifact()
	rtArt := cat.MustRuntime("windows-cuda-12.4-cudart")
	return map[string]struct {
		name   string
		bytes  int64
		sha256 string
	}{
		"cpu":     {cpuArt.Filename, cpuArt.Bytes, cpuArt.SHA256},
		"cuda":    {cudaArt.Filename, cudaArt.Bytes, cudaArt.SHA256},
		"runtime": {rtArt.Filename, rtArt.Bytes, rtArt.SHA256},
	}
}

type (
	engineSource         struct{ URL, Filename string }
	EngineAcquireOptions struct {
		Source, OutDir, ProxyOrigin string
		Resume                      bool
		Timeout                     time.Duration
		ProgressStream              io.Writer
		OnProgress                  ProgressCallback
		Emitter                     *ProgressEmitter
		Client                      *HTTPClient
	}
	EnginePrepareOptions struct {
		Source, OutDir, ExpectedSHA256, Profile, ProxyOrigin string
		RuntimeSources                                       []RuntimeSourceSpec
		RuntimeURLs, RuntimeExpectedSHA256                   []string
		Resume                                               bool
		Timeout                                              time.Duration
		ProgressStream                                       io.Writer
		OnProgress                                           ProgressCallback
		Emitter                                              *ProgressEmitter
		Client                                               *HTTPClient
	}
	stagedEngineArchives struct {
		stagingDir, archivePath, engineSHA string
		runtimePaths                       []string
		runtimeRecords                     []map[string]any
		engineBytes                        int64
	}
	RuntimePrepareOptions struct{ Profile, Archive, RuntimeArchive, OutDir string }
	runtimeProfileArchive struct {
		Role, Name, SHA256 string
		SourceURL          string `json:"source_url"`
		Bytes              int64
	}
	runtimeProfileMember struct {
		Role, Path, SHA256 string
		Bytes              int64
	}
	loadedRuntimeProfile struct {
		raw                                                                                map[string]any
		profile, mode, engineRelease, engineBinary, runtimeLibraryManifest, versionPattern string
		versionTimeoutSeconds                                                              int64
		archives                                                                           []runtimeProfileArchive
		members                                                                            []runtimeProfileMember
	}
)

func parseEngineSource(rawURL string) (engineSource, error) {
	scheme, rest, hasSep := strings.Cut(rawURL, "://")
	netloc, tail, hasSlash := strings.Cut(rest, "/")
	host := strings.ToLower(netloc)
	if rawURL == "" || !isCleanASCIIURLText(rawURL) || strings.ContainsAny(rawURL, "?#@") || !hasSep || !strings.EqualFold(scheme, "https") || !hasSlash || strings.Contains(host, ":") || !engineHostRE.MatchString(host) {
		return engineSource{}, prepErr("invalid_engine_source")
	}
	var last string
	for part := range strings.SplitSeq(tail, "/") {
		dec, err := url.PathUnescape(part)
		if err != nil || !utf8.ValidString(dec) || !isSafeURLPathSegment(dec) {
			return engineSource{}, prepErr("invalid_engine_source")
		}
		last = dec
	}
	return engineSource{"https://" + host + "/" + tail, last}, nil
}
func validateSHA256(value string) (string, error) {
	return value, errIf(value != "" && !sha256RE.MatchString(value), "invalid_input")
}
func resolveEngineEmitter(emitter *ProgressEmitter, stream io.Writer, cb ProgressCallback) *ProgressEmitter {
	return cmp.Or(emitter, NewProgressEmitter(stream, cb))
}
func isSharedLibFilename(n string) bool {
	return strings.HasPrefix(n, "lib") && (strings.HasSuffix(n, ".so") || strings.Contains(n, ".so."))
}
func AcquireEngine(ctx context.Context, opts EngineAcquireOptions) (map[string]any, error) {
	err := proctree.ContextErr(ctx)
	source := tryGet(&err, func() (engineSource, error) { return parseEngineSource(opts.Source) })
	timeout := tryGet(&err, func() (time.Duration, error) {
		return resolveTimeoutProxy(opts.ProxyOrigin, opts.Timeout, defaultTransferTimeout, "invalid_engine_source")
	})
	if !opts.Resume && err == nil {
		if _, e := validateNewPath(opts.OutDir, nil); e != nil {
			err = pick[error](isPrepErr(e), e, mapPreflightOSErr(e))
		}
	}
	client, closeClient := tryGet2(&err, func() (*HTTPClient, func(), error) {
		return acquireHTTPClient(opts.Client, opts.ProxyOrigin, "", false, timeout)
	})
	if err != nil {
		return nil, err
	}
	defer closeClient()
	temp := source.Filename + ".part"
	outPath, err := openOutputDirectoryChecked(opts.OutDir, opts.Resume, map[string]bool{temp: true}, map[string]bool{source.Filename: true})
	if err != nil {
		return nil, err
	}
	emitter := resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress)
	dlRes, err := downloadFile(ctx, downloadFileOpts{URL: source.URL, DestPath: filepath.Join(outPath, temp), ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: timeout, Emitter: emitter, Client: client, IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch})
	if err == nil {
		emitter.Emit("preparing", dlRes.Bytes, &dlRes.Bytes, nil, nil, nil, "", false)
		err = PublishFile(outPath, temp, source.Filename)
	}
	if err != nil {
		if !opts.Resume {
			cleanupParts(outPath, temp)
		}
		return nil, err
	}
	return map[string]any{"out": outPath, "engine": filepath.Join(outPath, source.Filename), "bytes": dlRes.Bytes, "sha256": dlRes.SHA256, "ready_to_run": false, "model_requests_sent": 0}, nil
}
func stageEngineArchives(ctx context.Context, source engineSource, outPath, expectedSHA string, specs []runtimeArchiveSpec, client *HTTPClient, emitter *ProgressEmitter, combinedTotal *int64, timeout time.Duration, proxyOrigin string, resume bool) (_ *stagedEngineArchives, retErr error) {
	useFileTotal, partName := len(specs) == 0, source.Filename+".part"
	rtParts := runtimePartNames(partName, specs)
	var resumeDir, stagingDir string
	var err error
	defer func() {
		if retErr != nil && stagingDir != "" {
			_ = os.RemoveAll(stagingDir)
		}
	}()
	if resume {
		allowed := stringSet(append([]string{partName}, rtParts...)...)
		finals := stringSet("engine-prepare.json", "runtime-receipt.json", "installation.json", ManagedEngineReceiptName, source.Filename)
		for bin := range platforms.EngineBinaryNames {
			finals[bin] = true
		}
		if resumeDir, err = openOutputDirectoryChecked(outPath, true, allowed, finals); err != nil {
			return nil, err
		}
	} else if stagingDir, err = os.MkdirTemp(filepath.Dir(outPath), ".engine-prepare-*"); err != nil {
		return nil, diskErr(err)
	}
	type job struct {
		url, rel, part, sha string
		size                *int64
	}
	jobs := []job{{source.URL, "engine/" + source.Filename, partName, expectedSHA, nil}}
	for i, s := range specs {
		jobs = append(jobs, job{s.source.URL, fmt.Sprintf("runtime_%02d/%s", i, s.source.Filename), rtParts[i], s.expectedSHA256, s.knownBytes})
	}
	results, agg := make([]downloadFileResult, len(jobs)), &multiFileProgressAggregator{emitter: emitter, combinedTotal: combinedTotal, inFlight: map[int]int64{}}
	if err = runBoundedConcurrent(ctx, engineArchiveConcurrency, len(jobs), func(dlCtx context.Context, idx int) error {
		j, dest := jobs[idx], filepath.Join(resumeDir, jobs[idx].part)
		if resumeDir == "" {
			dest = filepath.Join(stagingDir, filepath.FromSlash(j.rel))
			if err := mkdirDisk(filepath.Dir(dest)); err != nil {
				return err
			}
		}
		var res downloadFileResult
		var err error
		if cachedRes, hit := loadCachedEngineArchive(j.url, j.sha, path.Base(j.rel), dest, j.size); hit {
			res = cachedRes
		} else {
			res, err = downloadFile(dlCtx, downloadFileOpts{URL: j.url, DestPath: dest, ExpectedSHA256: j.sha, ExpectedSize: j.size, ProxyOrigin: proxyOrigin, Resume: resume, Timeout: timeout, Emitter: pick(len(jobs) > 1, agg.workerEmitter(idx), emitter), Client: client, IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch, CombinedTotal: combinedTotal, UseFileTotal: &useFileTotal})
			if err == nil && j.sha != "" && res.SHA256 != "" {
				storeCachedEngineArchive(res.SHA256, path.Base(j.rel), dest)
			}
		}
		results[idx] = res
		if err == nil && len(jobs) > 1 {
			agg.finish(idx, res.Bytes)
		}
		return err
	}); err != nil {
		if prep, ok := errors.AsType[*PreparationError](err); resumeDir != "" && ok && prep.Reason == engineChecksumMismatch {
			_ = os.Remove(resumeDir)
		}
		return nil, err
	}
	if resumeDir != "" {
		if stagingDir, err = os.MkdirTemp(filepath.Dir(outPath), ".engine-prepare-*"); err != nil {
			return nil, diskErr(err)
		}
		for _, j := range jobs {
			dest := filepath.Join(stagingDir, filepath.FromSlash(j.rel))
			tryDo(&err, func() error { return mkdirDisk(filepath.Dir(dest)) })
			tryDo(&err, func() error { return wrapDiskErr(renamePathWithRetry(filepath.Join(resumeDir, j.part), dest, false)) })
		}
		tryDo(&err, func() error { return wrapDiskErr(os.Remove(resumeDir)) })
		if err != nil {
			return nil, err
		}
	}
	rtPaths, rtRecs := make([]string, len(specs)), make([]map[string]any, len(specs))
	for i, s := range specs {
		rtPaths[i], rtRecs[i] = filepath.Join(stagingDir, filepath.FromSlash(jobs[i+1].rel)), map[string]any{"source_url": s.source.URL, "bytes": results[i+1].Bytes, "sha256": results[i+1].SHA256}
	}
	return &stagedEngineArchives{stagingDir, filepath.Join(stagingDir, filepath.FromSlash(jobs[0].rel)), results[0].SHA256, rtPaths, rtRecs, results[0].Bytes}, nil
}
func PrepareEngine(ctx context.Context, opts EnginePrepareOptions) (map[string]any, error) {
	err := proctree.ContextErr(ctx)
	source := tryGet(&err, func() (engineSource, error) { return parseEngineSource(opts.Source) })
	expectedSHA := tryGet(&err, func() (string, error) { return validateSHA256(opts.ExpectedSHA256) })
	runtimeSpecs := tryGet(&err, func() ([]runtimeArchiveSpec, error) {
		return parseRuntimeSpecs(source.URL, opts.Profile != "", opts.RuntimeSources, opts.RuntimeURLs, opts.RuntimeExpectedSHA256)
	})
	timeout := tryGet(&err, func() (time.Duration, error) {
		return resolveTimeoutProxy(opts.ProxyOrigin, opts.Timeout, defaultTransferTimeout, "invalid_engine_source")
	})
	failIf(&err, opts.OutDir == "", "invalid_input")
	outPath := ""
	if err == nil {
		if opts.Resume {
			_, outPath, err = resolveTargetDir(opts.OutDir, false)
		} else {
			outPath, err = validateNewPath(opts.OutDir, nil)
		}
		if err != nil && !isPrepErr(err) {
			err = NewPrepError("io_error", 4, FailureDetails("prepare", classifyOSError(err)))
		}
	}
	var profileInfo *loadedRuntimeProfile
	var kind string
	if opts.Profile != "" && err == nil {
		tryDo(&err, func() error { return requirePlatformOnly(PlatformPair{"Windows", "x64"}) })
		profileInfo, _ = tryGet2(&err, func() (*loadedRuntimeProfile, string, error) { return loadProfileFn(opts.Profile) })
		tryDo(&err, func() error { return checkWindowsProfileMode(profileInfo, len(runtimeSpecs) > 0) })
		if err == nil && profileInfo != nil {
			for _, a := range profileInfo.archives {
				if (a.Role == "engine" && expectedSHA != "" && expectedSHA != a.SHA256) ||
					(a.Role == "runtime" && len(runtimeSpecs) > 0 && runtimeSpecs[0].expectedSHA256 != "" && runtimeSpecs[0].expectedSHA256 != a.SHA256) {
					err = dlErr(engineChecksumMismatch, "verify", engineChecksumMismatch)
					break
				}
			}
		}
	} else if err == nil {
		switch low := strings.ToLower(source.Filename); {
		case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
			kind = "tar_gz"
		case strings.HasSuffix(low, ".zip"):
			kind = "zip"
		case strings.HasSuffix(low, ".7z") || strings.HasSuffix(low, ".7z.001"):
			kind = "sevenzip"
		case platforms.EngineBinaryNames[strings.ToLower(source.Filename)]:
			kind = "binary"
		default:
			err = prepErr("engine_binary_missing")
		}
	}
	client, closeClient := tryGet2(&err, func() (*HTTPClient, func(), error) {
		return acquireHTTPClient(opts.Client, opts.ProxyOrigin, "", false, timeout)
	})
	if err != nil {
		return nil, err
	}
	defer closeClient()
	emitter, effSHA, effSpecs := resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress), expectedSHA, slices.Clone(runtimeSpecs)
	var combinedTotal *int64
	if profileInfo != nil {
		var sum int64
		for _, a := range profileInfo.archives {
			sum += a.Bytes
			if a.Role == "engine" && effSHA == "" {
				effSHA = a.SHA256
			} else if a.Role == "runtime" && len(effSpecs) > 0 && effSpecs[0].expectedSHA256 == "" {
				effSpecs[0].expectedSHA256, effSpecs[0].knownBytes = a.SHA256, ptr(a.Bytes)
			}
		}
		combinedTotal = &sum
	} else if engKnown := knownArchiveBytes(source.URL); len(effSpecs) > 0 && engKnown != nil && *engKnown > 0 {
		tot, ok := *engKnown, true
		for _, s := range effSpecs {
			if s.knownBytes == nil || *s.knownBytes <= 0 {
				ok = false
				break
			}
			tot += *s.knownBytes
		}
		combinedTotal = pick(ok, &tot, nil)
	}
	staged, err := stageEngineArchives(ctx, source, outPath, pick(opts.Resume, effSHA, expectedSHA), effSpecs, client, emitter, combinedTotal, timeout, opts.ProxyOrigin, opts.Resume)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staged.stagingDir)
	totalBytes := staged.engineBytes
	for _, rec := range staged.runtimeRecords {
		if b, ok := rec["bytes"].(int64); ok {
			totalBytes += b
		}
	}
	if opts.Profile != "" {
		emitter.Emit("extracting", totalBytes, &totalBytes, nil, nil, nil, "", false)
		rtArchive, verified := "", map[string]fileRecordDoc{"engine": {staged.archivePath, staged.engineBytes, staged.engineSHA}}
		if len(staged.runtimePaths) > 0 {
			rtArchive = staged.runtimePaths[0]
			if len(staged.runtimeRecords) > 0 {
				rtBytes, _ := staged.runtimeRecords[0]["bytes"].(int64)
				verified["runtime"] = fileRecordDoc{rtArchive, rtBytes, strVal(staged.runtimeRecords[0], "sha256")}
			}
		}
		winDetails, err := prepareWindowsRuntime(ctx, RuntimePrepareOptions{opts.Profile, staged.archivePath, rtArchive, outPath}, verified, func(stagedOut, finalOut string) error {
			emitter.Emit("preparing", totalBytes, &totalBytes, nil, nil, nil, "", false)
			if err := proctree.ContextErr(ctx); err != nil {
				return err
			}
			rel := ""
			if profileInfo != nil {
				rel = profileInfo.engineRelease
			}
			_, err := writeManagedEngineReceipt(stagedOut, managedEngineReceiptOpts{Family: "llama-cpp", InstallMode: ManagedBinaryInstallMode, Version: inferManagedVersion("", rel, source.URL, nil, nil, filepath.Base(finalOut)), SourceURL: source.URL})
			return err
		})
		if err != nil {
			return nil, err
		}
		winDetails["bytes"], winDetails["sha256"], winDetails["runtime_receipt"], winDetails["source_record"] = staged.engineBytes, staged.engineSHA, winDetails["receipt"], nil
		return winDetails, nil
	}
	if kind != "binary" || len(staged.runtimePaths) > 0 {
		emitter.Emit("extracting", totalBytes, &totalBytes, nil, nil, nil, "", false)
	}
	err = proctree.ContextErr(ctx)
	stagedOut, engineRel := filepath.Join(staged.stagingDir, "output"), source.Filename
	if kind != "binary" && err == nil {
		isSplashRuntime := false
		err = extractArchive(ctx, staged.archivePath, stagedOut, kind, archiveExtractOpts{
			stripRoot:  stripSplashSingleRootDir,
			isReserved: func(s string) bool { return engineReservedBasenames[foldCase(path.Base(s))] },
			validate: func(files map[string]bool) error {
				keys := slices.Collect(maps.Keys(files))
				if isSplashRuntimeFiles(files) {
					isSplashRuntime = true
					if !files["splash"] {
						keys = append(keys, "splash")
					}
				}
				var vErr error
				engineRel, vErr = selectEngineBinary(keys)
				return vErr
			},
			postStage: func(publishDir string) error {
				if !isSplashRuntime {
					return nil
				}
				return writeSplashWrapper(publishDir)
			},
		})
	}
	root := tryGet(&err, func() (*os.Root, error) { return openRootDir(stagedOut, kind == "binary") })
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if kind == "binary" {
		if f, e := os.Open(staged.archivePath); e != nil {
			return nil, e
		} else {
			_, err = rootWriteStream(root, stagedOut, source.Filename, f)
			_ = f.Close()
		}
	}
	if err == nil && len(staged.runtimePaths) > 0 {
		err = installRuntimeSharedLibs(ctx, staged.runtimePaths, root, stagedOut, engineRel)
	}
	if err != nil {
		return nil, err
	}
	stagedEngine := filepath.Join(stagedOut, filepath.FromSlash(engineRel))
	emitter.Emit("preparing", totalBytes, &totalBytes, nil, nil, nil, "", false)
	if runtime.GOOS != "windows" {
		err = wrapDiskErr(os.Chmod(stagedEngine, 0o755))
	}
	inferredFam, _ := engine.InferFamilyFromBinary(stagedEngine)
	isNInfer := inferredFam == "ninfer" || ninferLegacyBinaryNames[strings.ToLower(filepath.Base(stagedEngine))]
	family := cmp.Or(inferredFam, pick(isNInfer, "ninfer", "llama-cpp"))
	if err == nil && isNInfer {
		err = finalizeNInferBundle(root, stagedOut, stagedEngine, outPath)
	}
	details := map[string]any{"out": outPath, "engine": filepath.Join(outPath, filepath.FromSlash(engineRel)), "source_record": filepath.Join(outPath, "engine-prepare.json"), "bytes": staged.engineBytes, "sha256": staged.engineSHA, "runtime_receipt": nil, "ready_to_run": false, "model_requests_sent": 0}
	doc := map[string]any{"kind": "engine_prepare.v1", "schema_version": evidence.SchemaVersion, "definition": engineSourceDefinition, "parser": engineSourceParser, "source_url": source.URL, "retrieved_at": utcNowISO()}
	maps.Copy(doc, details)
	setIf(doc, family != "llama-cpp", "family", family)
	setIf(doc, len(staged.runtimeRecords) > 0, "runtime_archives", staged.runtimeRecords)
	if err == nil {
		_, err = rootWriteJSON(root, stagedOut, "engine-prepare.json", doc)
	}
	if err != nil {
		return nil, err
	}
	_ = root.Close()
	releaseVer := cmp.Or(readReleaseJSONVersion(stagedOut), readBuildInfoJSONVersion(filepath.Dir(stagedEngine)))
	if _, err = writeManagedEngineReceipt(stagedOut, managedEngineReceiptOpts{Family: family, InstallMode: ManagedBinaryInstallMode, Version: inferManagedVersion(family, releaseVer, source.URL, nil, nil, filepath.Base(outPath)), SourceURL: source.URL}); err == nil {
		if err = proctree.ContextErr(ctx); err == nil {
			err = publishStagedDirectory(stagedOut, outPath)
		}
	}
	return details, err
}
func readReleaseJSONVersion(dir string) string {
	doc := readJSONMap(filepath.Join(dir, "release.json"), false)
	if doc == nil {
		return ""
	}
	return trimVal(doc, "version")
}
func readBuildInfoJSONVersion(dir string) string {
	doc := readJSONMap(filepath.Join(dir, "BUILD-INFO.json"), false)
	if doc == nil {
		return ""
	}
	return trimVal(doc, "version")
}
func installRuntimeSharedLibs(ctx context.Context, archivePaths []string, root *os.Root, baseDir, engineRel string) error {
	parent, seen, written := path.Dir(engineRel), map[string]string{}, map[string]bool{}
	relFor := func(name string) string { return pick(parent == "." || parent == "", name, parent+"/"+name) }
	record := func(base, sig string) error {
		if prev, ok := seen[base]; ok && prev != sig {
			return prepErr("runtime_library_collision")
		}
		seen[base] = sig
		return nil
	}
	writeReg := func(base string, size int64, r io.Reader) error {
		if err := proctree.ContextErr(ctx); err != nil {
			return err
		}
		if err := record(base, fmt.Sprintf("f:%d", size)); err != nil || written[base] {
			return err
		}
		rel := relFor(base)
		dest := filepath.Join(baseDir, filepath.FromSlash(rel))
		if _, err := os.Lstat(dest); err == nil {
			return prepErr("runtime_library_collision")
		}
		if _, err := rootWriteStream(root, baseDir, rel, ctxReader{ctx, r}); err != nil {
			return err
		}
		if runtime.GOOS != "windows" {
			if err := os.Chmod(dest, 0o755); err != nil {
				return err
			}
		}
		written[base] = true
		return nil
	}
	for _, ap := range archivePaths {
		if err := proctree.ContextErr(ctx); err != nil {
			return err
		}
		low, found := strings.ToLower(filepath.Base(ap)), 0
		switch {
		case strings.HasSuffix(low, ".whl") || strings.HasSuffix(low, ".zip"):
			zr, entries, err := openZipEntries(ap, "engine_unpack_failed")
			if err != nil {
				return err
			}
			for _, name := range slices.Sorted(maps.Keys(entries)) {
				if base := path.Base(name); isSharedLibFilename(base) {
					found++
					rc, err := entries[name].Open()
					if err == nil {
						err = writeReg(base, int64(entries[name].UncompressedSize64), rc)
						_ = rc.Close()
					} else {
						err = prepErr("engine_unpack_failed")
					}
					if err != nil {
						_ = zr.Close()
						return err
					}
				}
			}
			_ = zr.Close()
		case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
			var pendingLinks [][2]string
			if err := walkTarGz(ctx, ap, func(hdr *tar.Header, tr *tar.Reader) error {
				if hdr.Typeflag == tar.TypeDir {
					return nil
				}
				safeName, skip, err := normalizeTarName(hdr.Name, false)
				if err != nil || skip {
					return err
				}
				base := path.Base(safeName)
				if hdr.Typeflag == tar.TypeSymlink {
					if err := validateTarLink(safeName, hdr.Linkname); err != nil {
						return err
					}
					if isSharedLibFilename(base) && !strings.Contains(hdr.Linkname, "/") {
						target := path.Base(hdr.Linkname)
						if err := record(base, "s:"+target); err != nil {
							return err
						}
						pendingLinks, found = append(pendingLinks, [2]string{base, target}), found+1
					}
				} else if (hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA) && isSharedLibFilename(base) {
					found++
					return writeReg(base, hdr.Size, tr)
				}
				return nil
			}); err != nil {
				return err
			}
			for _, pl := range pendingLinks {
				if !written[pl[0]] {
					rel := relFor(pl[0])
					if _, err := root.Lstat(rel); err == nil {
						return prepErr("runtime_library_collision")
					}
					if err := root.Symlink(pl[1], rel); err != nil {
						return err
					}
					written[pl[0]] = true
				}
			}
		default:
			return prepErr("engine_unpack_failed")
		}
		if found == 0 {
			return prepErr("runtime_asset_mismatch")
		}
	}
	return nil
}
func finalizeNInferBundle(root *os.Root, stagedOut, stagedEngine, finalOut string) error {
	cudaDirs, engineDir := []string{filepath.Join(stagedOut, "runtime", "cuda")}, filepath.Dir(stagedEngine)
	for _, e := range mustReadDir(stagedOut) {
		child := filepath.Join(stagedOut, e.Name())
		cudaDirs = appendIf(cudaDirs, isRegularDir(child), filepath.Join(child, "runtime", "cuda"))
	}
	for _, cudaDir := range cudaDirs {
		if !isRegularDir(cudaDir) {
			continue
		}
		for _, ent := range mustReadDir(cudaDir) {
			low, src, dst := strings.ToLower(ent.Name()), filepath.Join(cudaDir, ent.Name()), filepath.Join(engineDir, ent.Name())
			if info, lErr := os.Lstat(src); (strings.HasSuffix(low, ".dll") || strings.Contains(low, ".so")) && lErr == nil && !isSymlinkOrNonRegular(info) {
				if _, err := os.Stat(dst); err != nil {
					data, err := os.ReadFile(src)
					if err != nil {
						return err
					}
					if err := os.WriteFile(dst, data, info.Mode().Perm()); err != nil {
						return err
					}
				}
			}
		}
	}
	resolvedCWD, err := evidence.ResolvePathStrict(engineDir)
	inst := tryGet(&err, func() (map[string]any, error) {
		return buildRuntimeInstallation("ninfer", stagedEngine, resolvedCWD, "", []string{resolvedCWD})
	})
	if err == nil && finalOut != "" {
		if stagedRoot, rErr := evidence.ResolvePathStrict(stagedOut); rErr != nil {
			err = rErr
		} else {
			remap := func(raw string) string {
				if fileio.IsWithinRoot(raw, stagedRoot) {
					if rel, err := filepath.Rel(stagedRoot, raw); err == nil {
						return pick(rel == ".", finalOut, filepath.Join(finalOut, rel))
					}
				}
				return raw
			}
			for _, k := range []string{"executable", "working_directory"} {
				if s, ok := inst[k].(string); ok {
					inst[k] = remap(s)
				}
			}
			if rr, ok := inst["runtime_roots"].([]any); ok {
				for i, item := range rr {
					if s, ok := item.(string); ok {
						rr[i] = remap(s)
					}
				}
			}
		}
	}
	if err == nil {
		_, err = rootWriteJSON(root, stagedOut, "installation.json", inst)
	}
	return err
}
func profileOutputFiles(members []runtimeProfileMember) (string, string, map[string]string, map[string]runtimeProfileMember, error) {
	server := ""
	for _, m := range members {
		if m.Role == "engine" && path.Base(m.Path) == "llama-server.exe" {
			if server != "" {
				return "", "", nil, nil, prepErr("runtime_asset_mismatch")
			}
			server = "engine/" + m.Path
		}
	}
	if server == "" {
		return "", "", nil, nil, prepErr("runtime_asset_mismatch")
	}
	parent, result, folded := path.Dir(server), map[string]runtimeProfileMember{}, map[string]string{}
	for _, m := range members {
		targets := appendIf([]string{m.Role + "/" + m.Path}, m.Role == "runtime" && strings.EqualFold(path.Ext(m.Path), ".dll"), path.Join(parent, path.Base(m.Path)))
		for _, target := range targets {
			key := foldCase(target)
			if (folded[key] != "" && folded[key] != target) || (result[target].SHA256 != "" && (result[target].SHA256 != m.SHA256 || result[target].Bytes != m.Bytes)) {
				return "", "", nil, nil, prepErr("runtime_library_collision")
			}
			folded[key], result[target] = target, m
		}
	}
	libs := map[string]string{}
	for p, m := range result {
		if path.Dir(p) == parent && (p == server || strings.HasSuffix(strings.ToLower(p), ".dll")) {
			libs[path.Base(p)] = m.SHA256
		}
	}
	return server, path.Join(parent, "engine-sha256.json"), libs, result, nil
}
func loadRuntimeProfile(name string) (*loadedRuntimeProfile, string, error) {
	mode, ok := supportedRuntimeProfiles[name]
	if !ok {
		return nil, "", prepErr("unsupported_runtime_profile")
	}
	raw, err := communityResourceBytes("profile/" + name + ".json")
	if err != nil || !utf8.Valid(raw) {
		return nil, "", prepErr4("package_resource_invalid")
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	obj, ok := parsed.(map[string]any)
	var doc struct {
		Profile, Mode string
		EngineRelease string                  `json:"engine_release"`
		VersionPat    string                  `json:"version_pattern"`
		VersionTO     int64                   `json:"version_timeout_seconds"`
		Archives      []runtimeProfileArchive `json:"archives"`
		Members       []runtimeProfileMember  `json:"members"`
	}
	if err != nil || !ok || json.Unmarshal(raw, &doc) != nil || doc.Profile != name || doc.Mode != mode || len(doc.Archives) == 0 || len(doc.Members) == 0 ||
		slices.ContainsFunc(doc.Members, func(m runtimeProfileMember) bool {
			_, e := SafeArchiveMember(m.Path, false)
			return e != nil
		}) {
		return nil, "", prepErr4("package_resource_invalid")
	}
	server, manifest, _, _, err := profileOutputFiles(doc.Members)
	if err != nil {
		return nil, "", prepErr4("package_resource_invalid")
	}
	return &loadedRuntimeProfile{obj, name, mode, cmp.Or(doc.EngineRelease, pinnedWinRelease), server, manifest, cmp.Or(doc.VersionPat, pinnedWinVersionPattern), max(int64(10), doc.VersionTO), doc.Archives, doc.Members}, evidence.SHA256Bytes(raw), nil
}
func checkWindowsProfileMode(profile *loadedRuntimeProfile, hasRuntime bool) error {
	return errIf((profile.mode == "cuda" && !hasRuntime) || (profile.mode == "cpu" && hasRuntime), pick(profile.mode == "cpu", "runtime_archive_forbidden", "runtime_archive_required"))
}
func queryEngineVersion(ctx context.Context, enginePath, pattern string, timeout time.Duration) (map[string]any, error) {
	runCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, enginePath, "--version")
	cmd.Dir, cmd.WaitDelay = filepath.Dir(enginePath), 200*time.Millisecond
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	if err := cmd.Run(); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		d := map[string]any{}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			d["exit_code"], d["timed_out"] = nil, true
		} else if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			d["exit_code"] = exitErr.ExitCode()
		} else {
			return nil, err
		}
		setNonEmpty(d, "stderr_tail", redaction.SanitizeBytes(errBuf.Bytes(), 512, false))
		return nil, NewPrepError("engine_version_query_failed", 4, d)
	}
	stdout, stderr := strings.ToValidUTF8(outBuf.String(), "\ufffd"), strings.ToValidUTF8(errBuf.String(), "\ufffd")
	if re, err := regexp.Compile(pattern); err != nil || !re.MatchString(stdout+stderr) {
		return nil, prepErr("unsupported_engine_build_requires_adapter_validation")
	}
	return map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": stdout, "stderr": stderr}, nil
}
func PrepareRuntime(ctx context.Context, opts RuntimePrepareOptions) (map[string]any, error) {
	return prepareWindowsRuntime(ctx, opts, nil, nil)
}
func prepareWindowsRuntime(ctx context.Context, opts RuntimePrepareOptions, verified map[string]fileRecordDoc, onStaged func(stagedOut, finalOut string) error) (map[string]any, error) {
	err := proctree.ContextErr(ctx)
	tryDo(&err, func() error { return requirePlatformOnly(PlatformPair{"Windows", "x64"}) })
	finalOut := tryGet(&err, func() (string, error) {
		return validateNewPath(opts.OutDir, []string{opts.Archive, opts.RuntimeArchive})
	})
	profile, digest := tryGet2(&err, func() (*loadedRuntimeProfile, string, error) { return loadProfileFn(opts.Profile) })
	tryDo(&err, func() error { return checkWindowsProfileMode(profile, opts.RuntimeArchive != "") })
	stageRoot := tryGet(&err, func() (string, error) {
		s, e := os.MkdirTemp(filepath.Dir(finalOut), ".engine-prepare-*")
		return s, wrapDiskErr(e)
	})
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageRoot)
	stagedDir, sources := filepath.Join(stageRoot, filepath.Base(finalOut)), map[string]string{"engine": opts.Archive, "runtime": opts.RuntimeArchive}
	opened, entriesByRole := make(map[string]*zip.ReadCloser, len(profile.archives)), make(map[string]map[string]*zip.File, len(profile.archives))
	defer func() {
		for _, zr := range opened {
			_ = zr.Close()
		}
	}()
	for _, a := range profile.archives {
		src, rec := sources[a.Role], fileRecordDoc{}
		if pre, ok := verified[a.Role]; ok && pre.SHA256 != "" && pre.Path == src {
			if st, err := statFileRecord(src); err != nil {
				return nil, err
			} else if st.Bytes == pre.Bytes {
				rec = fileRecordDoc{st.Path, st.Bytes, pre.SHA256}
			}
		}
		if rec.SHA256 == "" {
			if rec, err = hashFileRecord(ctx, src); err != nil {
				return nil, err
			}
		}
		if rec.Bytes != a.Bytes || rec.SHA256 != a.SHA256 {
			return nil, prepErr("archive_identity_mismatch")
		}
		zr, entries, err := openZipEntries(src, "unsafe_archive_entry")
		if err != nil {
			return nil, err
		}
		opened[a.Role], entriesByRole[a.Role] = zr, entries
		expected := 0
		for _, m := range profile.members {
			if m.Role == a.Role {
				expected++
				if zf, ok := entries[m.Path]; !ok || zf.UncompressedSize64 != uint64(m.Bytes) {
					return nil, prepErr("runtime_asset_mismatch")
				}
			}
		}
		if len(entries) != expected {
			return nil, prepErr("runtime_asset_mismatch")
		}
	}
	root, err := openRootDir(stagedDir, true)
	_, manifest, libs, finalFiles, pErr := profileOutputFiles(profile.members)
	if err = cmp.Or(err, pErr); err != nil {
		if root != nil {
			_ = root.Close()
		}
		return nil, err
	}
	defer root.Close()
	for _, rel := range slices.Sorted(maps.Keys(finalFiles)) {
		if err := proctree.ContextErr(ctx); err != nil {
			return nil, err
		}
		m := finalFiles[rel]
		rc, err := entriesByRole[m.Role][m.Path].Open()
		if err != nil {
			return nil, prepErr("unsafe_archive_entry")
		}
		f, oErr := rootOpenNewFile(root, rel)
		if oErr != nil {
			_ = rc.Close()
			return nil, oErr
		}
		h := sha256.New()
		n, cErr := copyWithBuf(io.MultiWriter(f, h), io.LimitReader(ctxReader{ctx, rc}, m.Bytes+1))
		_ = rc.Close()
		if err := cmp.Or(cErr, f.Close(), errIf(n != m.Bytes || hex.EncodeToString(h.Sum(nil)) != m.SHA256, "runtime_asset_mismatch")); err != nil {
			return nil, err
		}
	}
	_, err = rootWriteJSON(root, stagedDir, manifest, libs)
	version := tryGet(&err, func() (map[string]any, error) {
		return queryVersionFn(ctx, filepath.Join(stagedDir, filepath.FromSlash(profile.engineBinary)), profile.versionPattern, time.Duration(profile.versionTimeoutSeconds)*time.Second)
	})
	engineSHA := libs[path.Base(profile.engineBinary)]
	receipt := map[string]any{"kind": "community_runtime_receipt.v1", "schema_version": evidence.SchemaVersion, "profile_sha256": digest, "engine_sha256": engineSHA, "version": version, "model_requests_sent": 0, "ready_to_run": false}
	for _, k := range []string{"profile", "platform", "architecture", "mode", "engine_release", "archives", "engine_binary", "runtime_library_manifest", "libraries"} {
		receipt[k] = profile.raw[k]
	}
	if err == nil {
		_, err = rootWriteJSON(root, stagedDir, "runtime-receipt.json", receipt)
	}
	if err != nil {
		return nil, err
	}
	_ = root.Close()
	if onStaged != nil {
		err = onStaged(stagedDir, finalOut)
	}
	if err = cmp.Or(err, proctree.ContextErr(ctx)); err == nil {
		err = publishStagedDirectory(stagedDir, finalOut)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"out": finalOut, "model_requests_sent": 0, "ready_to_run": false, "profile": profile.profile, "mode": profile.mode, "engine": filepath.Join(finalOut, filepath.FromSlash(profile.engineBinary)), "engine_sha256": engineSHA, "runtime_library_manifest": filepath.Join(finalOut, filepath.FromSlash(manifest)), "receipt": filepath.Join(finalOut, "runtime-receipt.json")}, nil
}
