package core

import (
	"context"
	"inferyard/internal/provisioning"
	"strings"
)

type engineDownloadSpec struct {
	source        string
	outName       string
	preferredBase string
	displayName   string
	knownBytes    int64
	replaced      *replacedEngineTarget
	retry         *downloadRetrySpec
}

func (s *Service) CreateEngineDownload(source, outName string) (DownloadTask, *ApiError) {
	return s.createEngineDownloadTask(source, outName, "", "", 0, nil)
}

func (s *Service) createEngineDownloadTask(source, outName, preferredBase, displayName string, knownBytes int64, replaced *replacedEngineTarget) (DownloadTask, *ApiError) {
	return s.createEngineDownloadTaskWithRetry(engineDownloadSpec{
		source: source, outName: outName, preferredBase: preferredBase,
		displayName: displayName, knownBytes: knownBytes, replaced: replaced,
	})
}

func engineDownloadTotalBytes(source string, knownBytes int64, retry *downloadRetrySpec) *int64 {
	totalBytes := catalogTotalBytes(source)
	if retry != nil && retry.totalBytes != nil {
		return ptr(*retry.totalBytes)
	}
	if totalBytes == nil && knownBytes > 0 {
		return ptr(knownBytes)
	}
	return totalBytes
}

func (s *Service) createEngineDownloadTaskWithRetry(spec engineDownloadSpec) (DownloadTask, *ApiError) {
	if !validEngineSource(spec.source) || (spec.outName != "" && !ValidDownloadName(spec.outName)) {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, apiErr := s.prepareDownloadEnv("engine")
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(spec.retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	retryOf, existing, found := s.checkExistingDownloadLocked("engine", root, spec.source, "", spec.outName, spec.retry)
	if found {
		return existing, nil
	}
	base := resolveAutoDownloadName("engine", spec.source)
	if spec.preferredBase != "" && ValidDownloadName(spec.preferredBase) {
		base = spec.preferredBase
	}
	outName, dir, resume, partBytes, failure := s.resolveOutputWithRetryLocked(root, "engine", u, spec.source, spec.outName, base, spec.retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	displayName := strings.TrimSpace(spec.displayName)
	if displayName == "" {
		displayName = ResolveDownloadDisplayName("engine", spec.source)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	task := DownloadTask{
		Kind: "engine", DisplayName: displayName, TaskId: uuid(), State: "downloading",
		SourceUrl: spec.source, OutName: outName, OutDir: dir, DownloadedBytes: partBytes,
		TotalBytes: engineDownloadTotalBytes(spec.source, spec.knownBytes, spec.retry), StartedAt: now(),
	}
	if partBytes == 0 {
		task.ProgressReason = ptr("engine_transfer_progress_unavailable")
	}
	d := &downloadEntry{Task: task, cancel: cancel, resume: resume, retryOf: retryOf, replacedEngine: spec.replaced}
	snap := s.registerDownloadLocked(d)
	go s.downloadEngine(ctx, d)
	return snap, nil
}

func enginePrepareOptions(sourceURL, outDir string, resume bool, proxy string, onProgress provisioning.ProgressCallback) provisioning.EnginePrepareOptions {
	opts := provisioning.EnginePrepareOptions{
		Source:      sourceURL,
		OutDir:      outDir,
		ProxyOrigin: proxy,
		Resume:      resume,
		OnProgress:  onProgress,
	}
	if entry, ok := CatalogEntryByURL(sourceURL); ok {
		opts.ExpectedSHA256 = entry.SHA256
		opts.Profile = entry.Profile
		for _, rt := range entry.AllRuntimeArchives() {
			opts.RuntimeSources = append(opts.RuntimeSources, provisioning.RuntimeSourceSpec{
				URL:            rt.URL,
				ExpectedSHA256: rt.SHA256,
			})
		}
	}
	return opts
}

func (s *Service) finishEngineDownloadLocked(ctx context.Context, d *downloadEntry, prepErr error, prepEng string, prepBytes int64, prepSHA string) bool {
	d.Task.FinishedAt, d.Task.BytesPerSecond = ptr(now()), nil
	switch {
	case isProvisioningCancelled(ctx, prepErr):
		d.Task.State = "cancelled"
	case prepErr != nil:
		apiErr, _ := provisioningErrorToAPI(ctx, prepErr)
		d.Task.State, d.Task.Error = "failed", apiErr
	case prepEng == "":
		d.Task.State, d.Task.Error = "failed", Err("internal_error")
	default:
		d.Task.Stage, d.Task.EnginePath = "", ptr(prepEng)
		d.Task.Result = &DownloadResult{Bytes: prepBytes, Sha256: prepSHA}
		d.Task.State = "done"
	}
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	return d.Task.State == "done"
}

func (s *Service) downloadEngine(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	if d.Task.ProgressReason != nil {
		s.Bus.Publish("download.progress", map[string]any{
			"task_id": d.Task.TaskId, "downloaded_bytes": nil, "bytes_per_second": nil,
			"total_bytes": d.Task.TotalBytes, "progress_reason": d.Task.ProgressReason, "utc": now(),
		})
	}
	opts := enginePrepareOptions(d.Task.SourceUrl, d.Task.OutDir, d.resume, s.downloadProxy(), s.newTransferProgressCallback(d, nil))
	details, prepErr := s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
		return prepareEngine(callCtx, opts)
	})
	var prepEng, prepSHA string
	var prepBytes int64
	sealed := false
	if prepErr == nil && ctx.Err() == nil {
		if eng, bytes, sha, ok := parsePreparedEngineDetailsMap(details, d.Task.OutDir, d.Task.SourceUrl); ok {
			if !s.sealDownloadCommit(ctx, d) {
				if ctx.Err() == nil {
					return
				}
			} else {
				sealed = true
				prepEng, prepBytes, prepSHA = eng, bytes, sha
				s.cleanupReplacedManagedBinaryEngine(d.replacedEngine, d.Task.OutDir)
			}
		}
	}
	s.mu.Lock()
	if sealed {
		d.commitSealed = false
	}
	doneOK := s.finishEngineDownloadLocked(ctx, d, prepErr, prepEng, prepBytes, prepSHA)
	s.mu.Unlock()
	if doneOK {
		go func() {
			s.VerifyEngines()
			_ = s.RefreshAssets()
			s.publishEngineUpdatesEvent(false)
		}()
	}
}
