package provisioning

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"inferyard/internal/evidence"
)

// EnginePrepareOptions configures PrepareEngine (`engine prepare`).
type EnginePrepareOptions struct {
	Source                string
	OutDir                string
	ExpectedSHA256        string
	Profile               string
	RuntimeSources        []RuntimeSourceSpec
	RuntimeURLs           []string
	RuntimeExpectedSHA256 []string
	ProxyOrigin           string
	Resume                bool
	Timeout               time.Duration // default 1800s (30m)
	ProgressStream        io.Writer
	OnProgress            ProgressCallback
	Emitter               *ProgressEmitter
	Client                *HTTPClient
}

type stagedEngineArchives struct {
	stagingDir     string
	archivePath    string
	runtimePaths   []string
	runtimeRecords []map[string]any
	engineBytes    int64
	engineSHA      string
}

func moveResumedPartsToStage(
	outPath, resumeDir, engineFilename, partName string, specs []runtimeArchiveSpec, rtPartNames []string,
) (string, string, []string, error) {
	stagingDir, err := os.MkdirTemp(filepath.Dir(outPath), ".engine-prepare-*")
	if err != nil {
		return "", "", nil, diskErr(err)
	}
	fail := func(e error) (string, string, []string, error) {
		_ = os.RemoveAll(stagingDir)
		return "", "", nil, diskErr(e)
	}
	archivePath := filepath.Join(stagingDir, "engine", engineFilename)
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
		return fail(err)
	}
	if err := renamePathWithRetry(filepath.Join(resumeDir, partName), archivePath, false); err != nil {
		return fail(err)
	}
	runtimePaths := make([]string, 0, len(specs))
	for idx, spec := range specs {
		rtPath := filepath.Join(stagingDir, fmt.Sprintf("runtime_%02d", idx), spec.source.Filename)
		if err := os.MkdirAll(filepath.Dir(rtPath), 0o755); err != nil {
			return fail(err)
		}
		if err := renamePathWithRetry(filepath.Join(resumeDir, rtPartNames[idx]), rtPath, false); err != nil {
			return fail(err)
		}
		runtimePaths = append(runtimePaths, rtPath)
	}
	if err := os.Remove(resumeDir); err != nil {
		return fail(err)
	}
	return stagingDir, archivePath, runtimePaths, nil
}

func stageEngineArchives(
	ctx context.Context, source EngineSource, outPath, expectedSHA string,
	specs []runtimeArchiveSpec, client *HTTPClient, emitter *ProgressEmitter,
	combinedTotal *int64, timeout time.Duration, proxyOrigin string, resume bool,
) (*stagedEngineArchives, error) {
	useFileTotal := len(specs) == 0
	partName := source.Filename + ".part"
	rtPartNames := runtimePartNames(partName, specs)

	var resumeDir, stagingDir string
	if resume {
		allowed := map[string]bool{partName: true}
		for _, n := range rtPartNames {
			allowed[n] = true
		}
		finals := map[string]bool{
			"engine-prepare.json": true, "runtime-receipt.json": true, "installation.json": true,
			ManagedEngineReceiptName: true, source.Filename: true,
			"llama-server": true, "llama-server.exe": true,
			"ninfer-kvmem-server": true, "ninfer-kvmem-server.exe": true,
			"ninfer-serve": true, "ninfer-serve.exe": true,
		}
		var err error
		if resumeDir, err = openOutputDirectoryChecked(outPath, true, allowed, finals); err != nil {
			return nil, err
		}
	} else {
		var err error
		if stagingDir, err = os.MkdirTemp(filepath.Dir(outPath), ".engine-prepare-*"); err != nil {
			return nil, diskErr(err)
		}
	}
	cleanupOnErr := func(err error) {
		if resumeDir != "" {
			if prep, ok := errors.AsType[*PreparationError](err); ok && prep.Reason == engineChecksumMismatch {
				_ = os.Remove(resumeDir)
			}
		}
		if stagingDir != "" {
			_ = os.RemoveAll(stagingDir)
		}
	}

	fetch := func(dlCtx context.Context, rawURL, relDest, part string, expectedSize *int64, expectedDigest string, baseOffset int64, itemEmitter *ProgressEmitter) (DownloadFileResult, error) {
		destPath := filepath.Join(resumeDir, part)
		if resumeDir == "" {
			destPath = filepath.Join(stagingDir, filepath.FromSlash(relDest))
			if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
				return DownloadFileResult{}, diskErr(err)
			}
		}
		return DownloadFile(dlCtx, DownloadFileOptions{
			URL: rawURL, DestPath: destPath, ExpectedSHA256: expectedDigest,
			ExpectedSize: expectedSize, ProxyOrigin: proxyOrigin, Resume: resume,
			Timeout: timeout, Emitter: itemEmitter, Client: client,
			IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
			BaseOffset: baseOffset, CombinedTotal: combinedTotal, UseFileTotal: &useFileTotal,
		})
	}

	var engRes DownloadFileResult
	runtimeRecords := make([]map[string]any, 0, len(specs))
	if len(specs) == 0 {
		var err error
		engRes, err = fetch(ctx, source.DownloadURL(), "engine/"+source.Filename, partName, nil, expectedSHA, 0, emitter)
		if err != nil {
			cleanupOnErr(err)
			return nil, err
		}
	} else {
		type archiveJob struct {
			rawURL, relDest, part, expectedDigest string
			expectedSize                          *int64
		}
		jobs := make([]archiveJob, 0, 1+len(specs))
		jobs = append(jobs, archiveJob{
			rawURL: source.DownloadURL(), relDest: "engine/" + source.Filename,
			part: partName, expectedDigest: expectedSHA,
		})
		for idx, spec := range specs {
			jobs = append(jobs, archiveJob{
				rawURL: spec.source.DownloadURL(), relDest: fmt.Sprintf("runtime_%02d/%s", idx, spec.source.Filename),
				part: rtPartNames[idx], expectedSize: spec.knownBytes, expectedDigest: spec.expectedSHA256,
			})
		}
		results := make([]DownloadFileResult, len(jobs))
		agg := newMultiFileProgressAggregator(emitter, 0, combinedTotal)
		if err := runBoundedConcurrent(ctx, engineArchiveConcurrency, len(jobs), func(dlCtx context.Context, idx int) error {
			job := jobs[idx]
			res, dErr := fetch(dlCtx, job.rawURL, job.relDest, job.part, job.expectedSize, job.expectedDigest, 0, agg.workerEmitter(idx))
			if dErr != nil {
				return dErr
			}
			agg.finish(idx, res.Bytes)
			results[idx] = res
			return nil
		}); err != nil {
			cleanupOnErr(err)
			return nil, err
		}
		engRes = results[0]
		for idx, spec := range specs {
			rtRes := results[idx+1]
			runtimeRecords = append(runtimeRecords, map[string]any{
				"source_url": spec.source.URL, "bytes": rtRes.Bytes, "sha256": rtRes.SHA256,
			})
		}
	}

	var archivePath string
	var runtimePaths []string
	if resumeDir != "" {
		var mErr error
		if stagingDir, archivePath, runtimePaths, mErr = moveResumedPartsToStage(
			outPath, resumeDir, source.Filename, partName, specs, rtPartNames,
		); mErr != nil {
			return nil, mErr
		}
	} else {
		archivePath = filepath.Join(stagingDir, "engine", source.Filename)
		for idx, spec := range specs {
			runtimePaths = append(runtimePaths, filepath.Join(stagingDir, fmt.Sprintf("runtime_%02d", idx), spec.source.Filename))
		}
	}
	return &stagedEngineArchives{
		stagingDir: stagingDir, archivePath: archivePath, runtimePaths: runtimePaths,
		runtimeRecords: runtimeRecords, engineBytes: engRes.Bytes, engineSHA: engRes.SHA256,
	}, nil
}

// PrepareEngine downloads, verifies, unpacks, and atomically publishes an engine directory.
func PrepareEngine(ctx context.Context, opts EnginePrepareOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	source, err := ParseEngineSource(opts.Source)
	if err != nil {
		return nil, err
	}
	expectedSHA, err := ValidateSHA256(opts.ExpectedSHA256)
	if err != nil {
		return nil, err
	}
	var rawRuntimeSources, rawRuntimeURLs, rawRuntimeSHAs any
	if len(opts.RuntimeSources) > 0 {
		rawRuntimeSources = opts.RuntimeSources
	}
	if len(opts.RuntimeURLs) > 0 {
		rawRuntimeURLs = opts.RuntimeURLs
	}
	if len(opts.RuntimeExpectedSHA256) > 0 {
		rawRuntimeSHAs = opts.RuntimeExpectedSHA256
	}
	runtimeSpecs, err := normalizeRuntimeSpecsInternal(source.URL, opts.Profile != "", rawRuntimeURLs, rawRuntimeSHAs, rawRuntimeSources)
	if err != nil {
		return nil, err
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	timeout, err := resolveEngineTimeout(opts.Timeout)
	if err != nil {
		return nil, err
	}
	outPath, err := resolvePrepareOutputPath(opts.OutDir, opts.Resume)
	if err != nil {
		return nil, err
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
		if client, err = NewHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return nil, err
		}
		defer client.CloseIdleConnections()
	}
	emitter := resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress)

	effectiveSHA, effectiveSpecs := expectedSHA, append([]runtimeArchiveSpec(nil), runtimeSpecs...)
	var combinedTotal *int64
	if profileInfo != nil {
		byRole := map[string]runtimeProfileArchive{}
		var sum int64
		for _, a := range profileInfo.archives {
			byRole[a.role] = a
			sum += a.bytes
		}
		combinedTotal = &sum
		if effectiveSHA == "" {
			effectiveSHA = byRole["engine"].sha256
		}
		if len(effectiveSpecs) > 0 && effectiveSpecs[0].expectedSHA256 == "" {
			if rtArch, ok := byRole["runtime"]; ok {
				b := rtArch.bytes
				effectiveSpecs[0].expectedSHA256, effectiveSpecs[0].knownBytes = rtArch.sha256, &b
			}
		}
	} else if len(effectiveSpecs) > 0 {
		combinedTotal = resolveCombinedTotal(knownArchiveBytes(source.URL), effectiveSpecs)
	}
	stageSHA := expectedSHA
	if opts.Resume {
		stageSHA = effectiveSHA
	}
	staged, err := stageEngineArchives(
		ctx, source, outPath, stageSHA, effectiveSpecs, client, emitter, combinedTotal, timeout, opts.ProxyOrigin, opts.Resume,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(staged.stagingDir) }()
	return finalizePreparedEngine(ctx, source, outPath, kind, opts.Profile, profileInfo, staged, emitter)
}

func finalizePreparedEngine(
	ctx context.Context, source EngineSource, outPath, kind, profileName string,
	profileInfo *loadedRuntimeProfile, staged *stagedEngineArchives, emitter *ProgressEmitter,
) (map[string]any, error) {
	totalBytes := staged.engineBytes
	for _, rec := range staged.runtimeRecords {
		if b, ok := rec["bytes"].(int64); ok {
			totalBytes += b
		}
	}
	if profileName != "" {
		return finalizeWindowsProfileEngine(ctx, source, outPath, profileName, profileInfo, staged, totalBytes, emitter)
	}

	if kind == "tar_gz" || kind == "zip" || len(staged.runtimePaths) > 0 {
		emitter.Emit("extracting", totalBytes, &totalBytes, nil, nil, nil, "", false)
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	stagedOut := filepath.Join(staged.stagingDir, "output")
	var engineRel string
	var err error
	switch kind {
	case "tar_gz":
		engineRel, err = ExtractEngineTar(ctx, staged.archivePath, stagedOut)
	case "zip":
		engineRel, err = ExtractEngineZip(ctx, staged.archivePath, stagedOut)
	default:
		engineRel, err = InstallEngineBinary(staged.archivePath, source.Filename, stagedOut)
	}
	if err != nil {
		return nil, err
	}
	outHandle, err := openAnchoredDir(stagedOut, false)
	if err != nil {
		return nil, err
	}
	defer outHandle.close()

	if len(staged.runtimePaths) > 0 {
		if _, err := installRuntimeSharedLibsFromArchives(ctx, staged.runtimePaths, outHandle, engineRel); err != nil {
			return nil, err
		}
	}
	stagedEngine := filepath.Join(outHandle.path, filepath.FromSlash(engineRel))
	emitter.Emit("preparing", totalBytes, &totalBytes, nil, nil, nil, "", false)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(stagedEngine, 0o755); err != nil {
			return nil, diskErr(err)
		}
	}
	isNInfer := isNInferBinaryName(filepath.Base(stagedEngine))
	if isNInfer {
		if err := finalizeNInferBundle(outHandle, stagedEngine, outPath); err != nil {
			return nil, err
		}
	}
	details := map[string]any{
		"out": outPath, "engine": filepath.Join(outPath, filepath.FromSlash(engineRel)),
		"source_record": filepath.Join(outPath, "engine-prepare.json"),
		"bytes":         staged.engineBytes, "sha256": staged.engineSHA,
		"runtime_receipt": nil, "ready_to_run": false, "model_requests_sent": 0,
	}
	prepareDoc := map[string]any{
		"kind": "engine_prepare.v1", "schema_version": evidence.SchemaVersion,
		"definition": EngineSourceDefinition, "parser": EngineSourceParser,
		"source_url": source.URL, "retrieved_at": utcNowISO(),
	}
	for k, v := range details {
		prepareDoc[k] = v
	}
	if isNInfer {
		prepareDoc["family"] = "ninfer"
	}
	if len(staged.runtimeRecords) > 0 {
		prepareDoc["runtime_archives"] = staged.runtimeRecords
	}
	if _, err := outHandle.writeJSON("engine-prepare.json", prepareDoc); err != nil {
		return nil, err
	}
	outHandle.close()

	family := "llama-cpp"
	if isNInfer {
		family = "ninfer"
	}
	if _, err := WriteManagedEngineReceipt(stagedOut, ManagedEngineReceiptOptions{
		Family: family, InstallMode: ManagedBinaryInstallMode,
		Version: InferManagedVersion("", "", source.URL, nil, nil, filepath.Base(outPath)), SourceURL: source.URL,
	}); err != nil {
		return nil, err
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	if err := PublishStagedDirectory(stagedOut, outPath); err != nil {
		return nil, err
	}
	return details, nil
}
