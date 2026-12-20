package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const (
	engineSourceDefinition  = "remote_engine_source.v1"
	engineSourceParser      = "remote-engine-source-parser.v1"
	engineAcquireIncomplete = "engine_acquire_incomplete"
	engineChecksumMismatch  = "engine_checksum_mismatch"
)

var engineHostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

type engineSource struct{ URL, Filename string }

func parseEngineSource(rawURL string) (engineSource, error) {
	if rawURL == "" || !isCleanASCIIURLText(rawURL) || strings.ContainsAny(rawURL, "?#@") {
		return engineSource{}, NewPrepError("invalid_engine_source", 2, nil)
	}
	scheme, rest, hasSep := strings.Cut(rawURL, "://")
	netloc, tail, hasSlash := strings.Cut(rest, "/")
	host := strings.ToLower(netloc)
	if !hasSep || !strings.EqualFold(scheme, "https") || !hasSlash || strings.Contains(host, ":") || !engineHostRE.MatchString(host) {
		return engineSource{}, NewPrepError("invalid_engine_source", 2, nil)
	}
	var last string
	for part := range strings.SplitSeq(tail, "/") {
		dec, err := url.PathUnescape(part)
		if err != nil || !utf8.ValidString(dec) || !isSafeURLPathSegment(dec) {
			return engineSource{}, NewPrepError("invalid_engine_source", 2, nil)
		}
		last = dec
	}
	return engineSource{"https://" + host + "/" + tail, last}, nil
}

func validateSHA256(value string) (string, error) {
	if value != "" && !sha256RE.MatchString(value) {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	return value, nil
}

type EngineAcquireOptions struct {
	Source, OutDir, ProxyOrigin string
	Resume                      bool
	Timeout                     time.Duration
	ProgressStream              io.Writer
	OnProgress                  ProgressCallback
	Emitter                     *ProgressEmitter
	Client                      *HTTPClient
}

type EnginePrepareOptions struct {
	Source, OutDir, ExpectedSHA256, Profile string
	RuntimeSources                          []RuntimeSourceSpec
	RuntimeURLs, RuntimeExpectedSHA256      []string
	ProxyOrigin                             string
	Resume                                  bool
	Timeout                                 time.Duration
	ProgressStream                          io.Writer
	OnProgress                              ProgressCallback
	Emitter                                 *ProgressEmitter
	Client                                  *HTTPClient
}

func resolveEngineEmitter(emitter *ProgressEmitter, stream io.Writer, cb ProgressCallback) *ProgressEmitter {
	if emitter != nil {
		return emitter
	}
	return NewProgressEmitter(stream, cb)
}

func AcquireEngine(ctx context.Context, opts EngineAcquireOptions) (map[string]any, error) {
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	source, err := parseEngineSource(opts.Source)
	if err != nil {
		return nil, err
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	timeout := opts.Timeout
	if timeout < 0 {
		return nil, NewPrepError("invalid_engine_source", 2, nil)
	}
	if timeout == 0 {
		timeout = defaultTransferTimeout
	}
	if !opts.Resume {
		if _, err := validateNewPath(opts.OutDir, nil); err != nil {
			if _, ok := errors.AsType[*PreparationError](err); ok {
				return nil, err
			}
			return nil, mapPreflightOSErr(err)
		}
	}
	client := opts.Client
	if client == nil {
		if client, err = newHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return nil, err
		}
		defer client.CloseIdleConnections()
	}
	temp := source.Filename + ".part"
	outPath, err := openOutputDirectoryChecked(opts.OutDir, opts.Resume, map[string]bool{temp: true}, map[string]bool{source.Filename: true})
	if err != nil {
		return nil, err
	}
	emitter := resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress)
	dlRes, err := downloadFile(ctx, downloadFileOpts{
		URL: source.URL, DestPath: filepath.Join(outPath, temp), ProxyOrigin: opts.ProxyOrigin,
		Resume: opts.Resume, Timeout: timeout, Emitter: emitter, Client: client,
		IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
	})
	if err != nil {
		if !opts.Resume {
			cleanupParts(outPath, temp)
		}
		return nil, err
	}
	emitter.Emit("preparing", dlRes.Bytes, &dlRes.Bytes, nil, nil, nil, "", false)
	if err := PublishFile(outPath, temp, source.Filename); err != nil {
		if !opts.Resume {
			cleanupParts(outPath, temp)
		}
		return nil, err
	}
	return map[string]any{"out": outPath, "engine": filepath.Join(outPath, source.Filename), "bytes": dlRes.Bytes, "sha256": dlRes.SHA256, "ready_to_run": false, "model_requests_sent": 0}, nil
}

type stagedEngineArchives struct {
	stagingDir, archivePath, engineSHA string
	runtimePaths                       []string
	runtimeRecords                     []map[string]any
	engineBytes                        int64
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
		allowed := map[string]bool{partName: true}
		for _, n := range rtParts {
			allowed[n] = true
		}
		finals := map[string]bool{
			"engine-prepare.json": true, "runtime-receipt.json": true, "installation.json": true, ManagedEngineReceiptName: true,
			source.Filename: true, "llama-server": true, "llama-server.exe": true, "ninfer-kvmem-server": true, "ninfer-kvmem-server.exe": true, "ninfer-serve": true, "ninfer-serve.exe": true,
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
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return diskErr(err)
			}
		}
		em := emitter
		if len(jobs) > 1 {
			em = agg.workerEmitter(idx)
		}
		res, err := downloadFile(dlCtx, downloadFileOpts{
			URL: j.url, DestPath: dest, ExpectedSHA256: j.sha, ExpectedSize: j.size, ProxyOrigin: proxyOrigin, Resume: resume,
			Timeout: timeout, Emitter: em, Client: client, IncompleteReason: engineAcquireIncomplete,
			ChecksumMismatchReason: engineChecksumMismatch, CombinedTotal: combinedTotal, UseFileTotal: &useFileTotal,
		})
		results[idx] = res
		if err == nil && len(jobs) > 1 {
			agg.finish(idx, res.Bytes)
		}
		return err
	}); err != nil {
		if resumeDir != "" {
			if prep, ok := errors.AsType[*PreparationError](err); ok && prep.Reason == engineChecksumMismatch {
				_ = os.Remove(resumeDir)
			}
		}
		return nil, err
	}
	rtRecs := make([]map[string]any, len(specs))
	for i, s := range specs {
		rtRecs[i] = map[string]any{"source_url": s.source.URL, "bytes": results[i+1].Bytes, "sha256": results[i+1].SHA256}
	}
	if resumeDir != "" {
		if stagingDir, err = os.MkdirTemp(filepath.Dir(outPath), ".engine-prepare-*"); err != nil {
			return nil, diskErr(err)
		}
		for _, j := range jobs {
			dest := filepath.Join(stagingDir, filepath.FromSlash(j.rel))
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return nil, diskErr(err)
			}
			if err := renamePathWithRetry(filepath.Join(resumeDir, j.part), dest, false); err != nil {
				return nil, diskErr(err)
			}
		}
		if err := os.Remove(resumeDir); err != nil {
			return nil, diskErr(err)
		}
	}
	rtPaths := make([]string, len(specs))
	for i := range specs {
		rtPaths[i] = filepath.Join(stagingDir, filepath.FromSlash(jobs[i+1].rel))
	}
	return &stagedEngineArchives{stagingDir, filepath.Join(stagingDir, filepath.FromSlash(jobs[0].rel)), results[0].SHA256, rtPaths, rtRecs, results[0].Bytes}, nil
}

func PrepareEngine(ctx context.Context, opts EnginePrepareOptions) (map[string]any, error) {
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	source, err := parseEngineSource(opts.Source)
	if err != nil {
		return nil, err
	}
	expectedSHA, err := validateSHA256(opts.ExpectedSHA256)
	if err != nil {
		return nil, err
	}
	runtimeSpecs, err := parseRuntimeSpecs(source.URL, opts.Profile != "", opts.RuntimeSources, opts.RuntimeURLs, opts.RuntimeExpectedSHA256)
	if err != nil {
		return nil, err
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	timeout := opts.Timeout
	if timeout < 0 {
		return nil, NewPrepError("invalid_engine_source", 2, nil)
	}
	if timeout == 0 {
		timeout = defaultTransferTimeout
	}
	if opts.OutDir == "" {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	var outPath string
	if opts.Resume {
		_, outPath, err = resolveTargetDir(opts.OutDir, false)
	} else {
		outPath, err = validateNewPath(opts.OutDir, nil)
	}
	if err != nil {
		if _, ok := errors.AsType[*PreparationError](err); ok {
			return nil, err
		}
		return nil, NewPrepError("io_error", 4, FailureDetails("prepare", classifyOSError(err)))
	}
	var profileInfo *loadedRuntimeProfile
	var kind string
	if opts.Profile != "" {
		profileInfo, err = validateEngineProfile(opts.Profile, runtimeSpecs, expectedSHA)
	} else {
		kind, err = engineArchiveKind(source.Filename)
	}
	if err != nil {
		return nil, err
	}
	client := opts.Client
	if client == nil {
		if client, err = newHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return nil, err
		}
		defer client.CloseIdleConnections()
	}
	emitter := resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress)
	effSHA, effSpecs := expectedSHA, append([]runtimeArchiveSpec(nil), runtimeSpecs...)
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
	} else if len(effSpecs) > 0 {
		if engKnown := knownArchiveBytes(source.URL); engKnown != nil && *engKnown > 0 {
			tot, ok := *engKnown, true
			for _, s := range effSpecs {
				if s.knownBytes == nil || *s.knownBytes <= 0 {
					ok = false
					break
				}
				tot += *s.knownBytes
			}
			if ok {
				combinedTotal = &tot
			}
		}
	}
	stageSHA := expectedSHA
	if opts.Resume {
		stageSHA = effSHA
	}
	staged, err := stageEngineArchives(ctx, source, outPath, stageSHA, effSpecs, client, emitter, combinedTotal, timeout, opts.ProxyOrigin, opts.Resume)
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
		return finalizeWindowsProfileEngine(ctx, source, outPath, opts.Profile, profileInfo, staged, totalBytes, emitter)
	}
	if kind != "binary" || len(staged.runtimePaths) > 0 {
		emitter.Emit("extracting", totalBytes, &totalBytes, nil, nil, nil, "", false)
	}
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	stagedOut, engineRel := filepath.Join(staged.stagingDir, "output"), source.Filename
	if kind != "binary" {
		if engineRel, err = extractEngineArchive(ctx, staged.archivePath, stagedOut, kind); err != nil {
			return nil, err
		}
	}
	root, err := openRootDir(stagedOut, kind == "binary")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if kind == "binary" {
		f, oErr := os.Open(staged.archivePath)
		if oErr != nil {
			return nil, oErr
		}
		_, wErr := rootWriteStream(root, stagedOut, source.Filename, f)
		_ = f.Close()
		if wErr != nil {
			return nil, wErr
		}
	}
	if len(staged.runtimePaths) > 0 {
		if err := installRuntimeSharedLibs(ctx, staged.runtimePaths, root, stagedOut, engineRel); err != nil {
			return nil, err
		}
	}
	stagedEngine := filepath.Join(stagedOut, filepath.FromSlash(engineRel))
	emitter.Emit("preparing", totalBytes, &totalBytes, nil, nil, nil, "", false)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(stagedEngine, 0o755); err != nil {
			return nil, diskErr(err)
		}
	}
	isNInfer := ninferBinaryNames[strings.ToLower(filepath.Base(stagedEngine))]
	if isNInfer {
		if err := finalizeNInferBundle(root, stagedOut, stagedEngine, outPath); err != nil {
			return nil, err
		}
	}
	details := map[string]any{
		"out": outPath, "engine": filepath.Join(outPath, filepath.FromSlash(engineRel)),
		"source_record": filepath.Join(outPath, "engine-prepare.json"), "bytes": staged.engineBytes,
		"sha256": staged.engineSHA, "runtime_receipt": nil, "ready_to_run": false, "model_requests_sent": 0,
	}
	doc := map[string]any{"kind": "engine_prepare.v1", "schema_version": evidence.SchemaVersion, "definition": engineSourceDefinition, "parser": engineSourceParser, "source_url": source.URL, "retrieved_at": utcNowISO()}
	for k, v := range details {
		doc[k] = v
	}
	family := "llama-cpp"
	if isNInfer {
		family, doc["family"] = "ninfer", "ninfer"
	}
	if len(staged.runtimeRecords) > 0 {
		doc["runtime_archives"] = staged.runtimeRecords
	}
	if _, err := rootWriteJSON(root, stagedOut, "engine-prepare.json", doc); err != nil {
		return nil, err
	}
	_ = root.Close()
	if _, err := writeManagedEngineReceipt(stagedOut, managedEngineReceiptOpts{
		Family: family, InstallMode: ManagedBinaryInstallMode,
		Version: inferManagedVersion("", "", source.URL, nil, nil, filepath.Base(outPath)), SourceURL: source.URL,
	}); err != nil {
		return nil, err
	}
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	return details, publishStagedDirectory(stagedOut, outPath)
}

func isSharedLibFilename(n string) bool {
	return strings.HasPrefix(n, "lib") && (strings.HasSuffix(n, ".so") || strings.Contains(n, ".so."))
}

func installRuntimeSharedLibs(ctx context.Context, archivePaths []string, root *os.Root, baseDir, engineRel string) error {
	parent, seen, written := path.Dir(engineRel), map[string]string{}, map[string]bool{}
	relFor := func(name string) string {
		if parent == "." || parent == "" {
			return name
		}
		return parent + "/" + name
	}
	record := func(base, sig string) error {
		if prev, ok := seen[base]; ok && prev != sig {
			return NewPrepError("runtime_library_collision", 2, nil)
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
			return NewPrepError("runtime_library_collision", 2, nil)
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
		if strings.HasSuffix(low, ".whl") || strings.HasSuffix(low, ".zip") {
			if err := func() error {
				zr, err := zip.OpenReader(ap)
				if err != nil {
					return NewPrepError("engine_unpack_failed", 2, nil)
				}
				defer zr.Close()
				entries, err := zipEntries(&zr.Reader)
				if err != nil {
					return err
				}
				names := make([]string, 0, len(entries))
				for n := range entries {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, name := range names {
					if base := path.Base(name); isSharedLibFilename(base) {
						found++
						rc, err := entries[name].Open()
						if err != nil {
							return NewPrepError("engine_unpack_failed", 2, nil)
						}
						wErr := writeReg(base, int64(entries[name].UncompressedSize64), rc)
						_ = rc.Close()
						if wErr != nil {
							return wErr
						}
					}
				}
				return nil
			}(); err != nil {
				return err
			}
		} else if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") {
			f, gz, tr, err := openTarGz(ap)
			if err != nil {
				return err
			}
			var pendingLinks [][2]string
			tErr := func() error {
				defer func() { _ = gz.Close(); _ = f.Close() }()
				for {
					if err := proctree.ContextErr(ctx); err != nil {
						return err
					}
					hdr, rErr := tr.Next()
					if errors.Is(rErr, io.EOF) {
						break
					}
					if rErr != nil {
						return NewPrepError("engine_unpack_failed", 2, nil)
					}
					if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeDir {
						continue
					}
					safeName, skip, err := normalizeTarName(hdr.Name, false)
					if err != nil || skip {
						if err != nil {
							return err
						}
						continue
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
						if err := writeReg(base, hdr.Size, tr); err != nil {
							return err
						}
					}
				}
				for _, pl := range pendingLinks {
					if !written[pl[0]] {
						rel := relFor(pl[0])
						if _, err := root.Lstat(rel); err == nil {
							return NewPrepError("runtime_library_collision", 2, nil)
						}
						if err := root.Symlink(pl[1], rel); err != nil {
							return err
						}
						written[pl[0]] = true
					}
				}
				return nil
			}()
			if tErr != nil {
				return tErr
			}
		} else {
			return NewPrepError("engine_unpack_failed", 2, nil)
		}
		if found == 0 {
			return NewPrepError("runtime_asset_mismatch", 2, nil)
		}
	}
	return nil
}

func finalizeNInferBundle(root *os.Root, stagedOut, stagedEngine, finalOut string) error {
	cudaDirs, engineDir := []string{filepath.Join(stagedOut, "runtime", "cuda")}, filepath.Dir(stagedEngine)
	for _, e := range mustReadDir(stagedOut) {
		if child := filepath.Join(stagedOut, e.Name()); isRegularDir(child) {
			cudaDirs = append(cudaDirs, filepath.Join(child, "runtime", "cuda"))
		}
	}
	for _, cudaDir := range cudaDirs {
		if !isRegularDir(cudaDir) {
			continue
		}
		for _, ent := range mustReadDir(cudaDir) {
			if low := strings.ToLower(ent.Name()); !strings.HasSuffix(low, ".dll") && !strings.Contains(low, ".so") {
				continue
			}
			src, dst := filepath.Join(cudaDir, ent.Name()), filepath.Join(engineDir, ent.Name())
			if info, lErr := os.Lstat(src); lErr == nil && !isSymlinkOrNonRegular(info) {
				if _, err := os.Stat(dst); err != nil {
					if data, err := os.ReadFile(src); err != nil || os.WriteFile(dst, data, info.Mode().Perm()) != nil {
						return err
					}
				}
			}
		}
	}
	resolvedCWD, err := evidence.ResolvePathStrict(engineDir)
	if err != nil {
		return err
	}
	inst, err := buildRuntimeInstallation("ninfer", stagedEngine, resolvedCWD, "", []string{resolvedCWD})
	if err != nil {
		return err
	}
	if finalOut != "" {
		stagedRoot, err := evidence.ResolvePathStrict(stagedOut)
		if err != nil {
			return err
		}
		remap := func(raw string) string {
			if fileio.IsWithinRoot(raw, stagedRoot) {
				if rel, err := filepath.Rel(stagedRoot, raw); err == nil {
					if rel == "." {
						return finalOut
					}
					return filepath.Join(finalOut, rel)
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
	_, err = rootWriteJSON(root, stagedOut, "installation.json", inst)
	return err
}

const (
	pinnedWinRelease        = "prism-b10743-adfffbe"
	pinnedWinBaseURL        = "https://github.com/PrismML-Eng/llama.cpp/releases/download/" + pinnedWinRelease + "/"
	pinnedWinVersionPattern = `\b10743\b.*\badfffbe(?:41)?\b`
)

var (
	pinnedWinArchives = map[string]struct {
		name   string
		bytes  int64
		sha256 string
	}{
		"cpu":     {"llama-" + pinnedWinRelease + "-bin-win-cpu-x64.zip", 19441568, "d0b3016c9cc4bc1385de68be034adee570277ba952dd94292ba3888b7f18cc44"},
		"cuda":    {"llama-" + pinnedWinRelease + "-bin-win-cuda-12.4-x64.zip", 257322810, "1b849f713bee42fda258de83770cd422e8f48dd631ce370eb0641f6458c69d87"},
		"runtime": {"cudart-llama-bin-win-cuda-12.4-x64.zip", 391443627, "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6"},
	}
	supportedRuntimeProfiles = map[string]string{
		pinnedWinRelease + "-win-cpu-x64":       "cpu",
		pinnedWinRelease + "-win-cuda-12.4-x64": "cuda",
	}
	loadProfileFn  = loadRuntimeProfile
	queryVersionFn = queryEngineVersion
)

type RuntimePrepareOptions struct{ Profile, Archive, RuntimeArchive, OutDir string }
type runtimeProfileArchive struct {
	Role, Name, SHA256 string
	SourceURL          string `json:"source_url"`
	Bytes              int64
}
type runtimeProfileMember struct {
	Role, Path, SHA256 string
	Bytes              int64
}
type loadedRuntimeProfile struct {
	raw                                                                                map[string]any
	profile, mode, engineRelease, engineBinary, runtimeLibraryManifest, versionPattern string
	versionTimeoutSeconds                                                              int64
	archives                                                                           []runtimeProfileArchive
	members                                                                            []runtimeProfileMember
}

func profileOutputFiles(members []runtimeProfileMember) (string, string, map[string]string, map[string]runtimeProfileMember, error) {
	server := ""
	for _, m := range members {
		if m.Role == "engine" && path.Base(m.Path) == "llama-server.exe" {
			if server != "" {
				return "", "", nil, nil, NewPrepError("runtime_asset_mismatch", 2, nil)
			}
			server = "engine/" + m.Path
		}
	}
	if server == "" {
		return "", "", nil, nil, NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	parent, result, folded := path.Dir(server), map[string]runtimeProfileMember{}, map[string]string{}
	for _, m := range members {
		targets := []string{m.Role + "/" + m.Path}
		if m.Role == "runtime" && strings.EqualFold(path.Ext(m.Path), ".dll") {
			targets = append(targets, path.Join(parent, path.Base(m.Path)))
		}
		for _, target := range targets {
			key := foldCase(target)
			if (folded[key] != "" && folded[key] != target) || (result[target].SHA256 != "" && (result[target].SHA256 != m.SHA256 || result[target].Bytes != m.Bytes)) {
				return "", "", nil, nil, NewPrepError("runtime_library_collision", 2, nil)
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
		return nil, "", NewPrepError("unsupported_runtime_profile", 2, nil)
	}
	raw, err := communityResourceBytes("profile/" + name + ".json")
	if err != nil || !utf8.Valid(raw) {
		return nil, "", NewPrepError("package_resource_invalid", 4, nil)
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
	if err != nil || !ok || json.Unmarshal(raw, &doc) != nil || doc.Profile != name || doc.Mode != mode || len(doc.Archives) == 0 || len(doc.Members) == 0 {
		return nil, "", NewPrepError("package_resource_invalid", 4, nil)
	}
	for _, m := range doc.Members {
		if _, err := SafeArchiveMember(m.Path, false); err != nil {
			return nil, "", NewPrepError("package_resource_invalid", 4, nil)
		}
	}
	server, manifest, _, _, err := profileOutputFiles(doc.Members)
	if err != nil {
		return nil, "", NewPrepError("package_resource_invalid", 4, nil)
	}
	return &loadedRuntimeProfile{obj, name, mode, firstNonEmpty(doc.EngineRelease, pinnedWinRelease), server, manifest, firstNonEmpty(doc.VersionPat, pinnedWinVersionPattern), max(int64(10), doc.VersionTO), doc.Archives, doc.Members}, evidence.SHA256Bytes(raw), nil
}

func validateEngineProfile(profileName string, runtimeSpecs []runtimeArchiveSpec, expectedSHA string) (*loadedRuntimeProfile, error) {
	if _, err := requirePlatformFn(PlatformPair{"Windows", "x64"}); err != nil {
		return nil, err
	}
	profile, _, err := loadProfileFn(profileName)
	if err != nil {
		return nil, err
	}
	if profile.mode == "cuda" && len(runtimeSpecs) == 0 {
		return nil, NewPrepError("runtime_archive_required", 2, nil)
	}
	if profile.mode == "cpu" && len(runtimeSpecs) > 0 {
		return nil, NewPrepError("runtime_archive_forbidden", 2, nil)
	}
	for _, a := range profile.archives {
		if (a.Role == "engine" && expectedSHA != "" && expectedSHA != a.SHA256) ||
			(a.Role == "runtime" && len(runtimeSpecs) > 0 && runtimeSpecs[0].expectedSHA256 != "" && runtimeSpecs[0].expectedSHA256 != a.SHA256) {
			return nil, NewPrepError(engineChecksumMismatch, 2, FailureDetails("verify", engineChecksumMismatch))
		}
	}
	return profile, nil
}

func queryEngineVersion(ctx context.Context, enginePath, pattern string, timeout time.Duration) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, enginePath, "--version")
	cmd.Dir, cmd.WaitDelay = filepath.Dir(enginePath), 200*time.Millisecond
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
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
		if tail := redaction.SanitizeBytes(errBuf.Bytes(), 512, false); tail != "" {
			d["stderr_tail"] = tail
		}
		return nil, NewPrepError("engine_version_query_failed", 4, d)
	}
	stdout, stderr := strings.ToValidUTF8(outBuf.String(), "\ufffd"), strings.ToValidUTF8(errBuf.String(), "\ufffd")
	if re, err := regexp.Compile(pattern); err != nil || !re.MatchString(stdout+stderr) {
		return nil, NewPrepError("unsupported_engine_build_requires_adapter_validation", 2, nil)
	}
	return map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": stdout, "stderr": stderr}, nil
}

func PrepareRuntime(ctx context.Context, opts RuntimePrepareOptions) (map[string]any, error) {
	return prepareWindowsRuntime(ctx, opts, nil, nil)
}

func prepareWindowsRuntime(ctx context.Context, opts RuntimePrepareOptions, verified map[string]fileRecordDoc, onStaged func(stagedOut, finalOut string) error) (map[string]any, error) {
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	if _, err := requirePlatformFn(PlatformPair{"Windows", "x64"}); err != nil {
		return nil, err
	}
	finalOut, err := validateNewPath(opts.OutDir, []string{opts.Archive, opts.RuntimeArchive})
	if err != nil {
		return nil, err
	}
	profile, digest, err := loadProfileFn(opts.Profile)
	if err != nil {
		return nil, err
	}
	if (profile.mode == "cuda" && opts.RuntimeArchive == "") || (profile.mode == "cpu" && opts.RuntimeArchive != "") {
		reason := "runtime_archive_required"
		if profile.mode == "cpu" {
			reason = "runtime_archive_forbidden"
		}
		return nil, NewPrepError(reason, 2, nil)
	}
	stageRoot, err := os.MkdirTemp(filepath.Dir(finalOut), ".engine-prepare-*")
	if err != nil {
		return nil, diskErr(err)
	}
	defer os.RemoveAll(stageRoot)
	stagedDir := filepath.Join(stageRoot, filepath.Base(finalOut))
	sources := map[string]string{"engine": opts.Archive, "runtime": opts.RuntimeArchive}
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
			return nil, NewPrepError("archive_identity_mismatch", 2, nil)
		}
		zr, err := zip.OpenReader(src)
		if err != nil {
			return nil, NewPrepError("unsafe_archive_entry", 2, nil)
		}
		opened[a.Role] = zr
		entries, err := zipEntries(&zr.Reader)
		if err != nil {
			return nil, err
		}
		expected := 0
		for _, m := range profile.members {
			if m.Role == a.Role {
				expected++
				if zf, ok := entries[m.Path]; !ok || zf.UncompressedSize64 != uint64(m.Bytes) {
					return nil, NewPrepError("runtime_asset_mismatch", 2, nil)
				}
			}
		}
		if len(entries) != expected {
			return nil, NewPrepError("runtime_asset_mismatch", 2, nil)
		}
		entriesByRole[a.Role] = entries
	}
	root, err := openRootDir(stagedDir, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	_, manifest, libs, finalFiles, err := profileOutputFiles(profile.members)
	if err != nil {
		return nil, err
	}
	rels := make([]string, 0, len(finalFiles))
	for rel := range finalFiles {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if err := proctree.ContextErr(ctx); err != nil {
			return nil, err
		}
		m := finalFiles[rel]
		rc, err := entriesByRole[m.Role][m.Path].Open()
		if err != nil {
			return nil, NewPrepError("unsafe_archive_entry", 2, nil)
		}
		_, cErr := rootCopyVerified(root, stagedDir, rel, ctxReader{ctx, rc}, m.Bytes, m.SHA256)
		_ = rc.Close()
		if cErr != nil {
			return nil, cErr
		}
	}
	if _, err := rootWriteJSON(root, stagedDir, manifest, libs); err != nil {
		return nil, err
	}
	version, err := queryVersionFn(ctx, filepath.Join(stagedDir, filepath.FromSlash(profile.engineBinary)), profile.versionPattern, time.Duration(profile.versionTimeoutSeconds)*time.Second)
	if err != nil {
		return nil, err
	}
	engineSHA := libs[path.Base(profile.engineBinary)]
	receipt := map[string]any{"kind": "community_runtime_receipt.v1", "schema_version": evidence.SchemaVersion, "profile_sha256": digest, "engine_sha256": engineSHA, "version": version, "model_requests_sent": 0, "ready_to_run": false}
	for _, k := range []string{"profile", "platform", "architecture", "mode", "engine_release", "archives", "engine_binary", "runtime_library_manifest", "libraries"} {
		receipt[k] = profile.raw[k]
	}
	if _, err := rootWriteJSON(root, stagedDir, "runtime-receipt.json", receipt); err != nil {
		return nil, err
	}
	_ = root.Close()
	if onStaged != nil {
		if err := onStaged(stagedDir, finalOut); err != nil {
			return nil, err
		}
	}
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	if err := publishStagedDirectory(stagedDir, finalOut); err != nil {
		return nil, err
	}
	return map[string]any{
		"out": finalOut, "model_requests_sent": 0, "ready_to_run": false, "profile": profile.profile, "mode": profile.mode,
		"engine": filepath.Join(finalOut, filepath.FromSlash(profile.engineBinary)), "engine_sha256": engineSHA,
		"runtime_library_manifest": filepath.Join(finalOut, filepath.FromSlash(manifest)), "receipt": filepath.Join(finalOut, "runtime-receipt.json"),
	}, nil
}

func finalizeWindowsProfileEngine(ctx context.Context, source engineSource, outPath, profileName string, profileInfo *loadedRuntimeProfile, staged *stagedEngineArchives, totalBytes int64, emitter *ProgressEmitter) (map[string]any, error) {
	emitter.Emit("extracting", totalBytes, &totalBytes, nil, nil, nil, "", false)
	rtArchive, verified := "", map[string]fileRecordDoc{"engine": {staged.archivePath, staged.engineBytes, staged.engineSHA}}
	if len(staged.runtimePaths) > 0 {
		rtArchive = staged.runtimePaths[0]
		if len(staged.runtimeRecords) > 0 {
			rtBytes, _ := staged.runtimeRecords[0]["bytes"].(int64)
			rtSHA, _ := staged.runtimeRecords[0]["sha256"].(string)
			verified["runtime"] = fileRecordDoc{rtArchive, rtBytes, rtSHA}
		}
	}
	winDetails, err := prepareWindowsRuntime(ctx, RuntimePrepareOptions{profileName, staged.archivePath, rtArchive, outPath}, verified, func(stagedOut, finalOut string) error {
		emitter.Emit("preparing", totalBytes, &totalBytes, nil, nil, nil, "", false)
		if err := proctree.ContextErr(ctx); err != nil {
			return err
		}
		rel := ""
		if profileInfo != nil {
			rel = profileInfo.engineRelease
		}
		_, err := writeManagedEngineReceipt(stagedOut, managedEngineReceiptOpts{
			Family: "llama-cpp", InstallMode: ManagedBinaryInstallMode,
			Version: inferManagedVersion("", rel, source.URL, nil, nil, filepath.Base(finalOut)), SourceURL: source.URL,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	winDetails["bytes"], winDetails["sha256"], winDetails["runtime_receipt"], winDetails["source_record"] = staged.engineBytes, staged.engineSHA, winDetails["receipt"], nil
	return winDetails, nil
}
