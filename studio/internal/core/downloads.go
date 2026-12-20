package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/provisioning"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

type downloadEntry struct {
	Task            DownloadTask
	cancel          context.CancelFunc
	tokenEnv        string
	resume          bool
	retryOf         string
	polystrata      *PolystrataSetupRequest
	polystrataModel *PolystrataModelRequest
	strata          *StrataSetupRequest
	followUpModel   *PolystrataModelRequest
	dataDir         string
	replacedEngine  *replacedEngineTarget
	commitSealed    bool
}

type downloadRetrySpec struct {
	retryOf, prevOutName, prevOutDir, displayName, dataDir, modelSource string
	totalBytes                                                          *int64
}

var (
	outputName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	revision   = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	repoOwner  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func parsePinnedSourceParts(source string) ([]string, bool) {
	u, e := url.Parse(source)
	if e != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Host != "huggingface.co" && u.Host != "modelscope.cn") || !isPrintableASCII(source) {
		return nil, false
	}
	p, ok := decodeCleanURLPathParts(u.EscapedPath())
	if !ok || len(p) < 4 || !repoOwner.MatchString(p[0]) || !repoOwner.MatchString(p[1]) || !revision.MatchString(p[3]) {
		return nil, false
	}
	return p, true
}

func validSource(source string) bool {
	p, ok := parsePinnedSourceParts(source)
	return ok && len(p) >= 5 && p[2] == "blob" && (strings.HasSuffix(p[len(p)-1], ".gguf") || strings.HasSuffix(p[len(p)-1], ".ninfer"))
}

func validDirectorySource(source string) bool {
	p, ok := parsePinnedSourceParts(source)
	return ok && len(p) >= 4 && p[2] == "tree" && (len(p) == 4 || (!strings.HasSuffix(p[len(p)-1], ".gguf") && !strings.HasSuffix(p[len(p)-1], ".ninfer")))
}

func PinnedSourceRevision(source string) string {
	if !validSource(source) && !validDirectorySource(source) {
		return ""
	}
	if p, ok := parsePinnedSourceParts(source); ok {
		return p[3]
	}
	return ""
}

func (s *Service) CreateModelDownload(req CreateDownloadRequest, tokenEnv string) (DownloadTask, *ApiError) {
	return s.createModelDownload(req, "", tokenEnv)
}

func (s *Service) createModelDownload(req CreateDownloadRequest, requestedSource, tokenEnv string) (DownloadTask, *ApiError) {
	return s.createModelDownloadWithRetry(req, requestedSource, tokenEnv, nil)
}

func (s *Service) checkExistingDownloadLocked(kind, root, sourceURL, requestedSource, outName string, retry *downloadRetrySpec) (string, DownloadTask, bool) {
	if retry != nil {
		if existing, found := s.activeDownloadMatchLocked(retry.retryOf, kind, root, sourceURL, ""); found {
			return retry.retryOf, existing, true
		}
		return retry.retryOf, DownloadTask{}, false
	}
	if outName == "" {
		if existing, found := s.activeDownloadLocked(kind, root, sourceURL, requestedSource); found {
			return "", existing, true
		}
	}
	return "", DownloadTask{}, false
}

type partReading struct {
	at    time.Time
	bytes int64
}

func validModelDownloadRequest(req CreateDownloadRequest, tokenEnv string) bool {
	if req.OutName != "" && !ValidDownloadName(req.OutName) {
		return false
	}
	if !validSource(req.SourceUrl) && !validDirectorySource(req.SourceUrl) {
		return false
	}
	return tokenEnv == "" || envName.MatchString(tokenEnv)
}

func modelDownloadDisplayMeta(sourceURL string, retry *downloadRetrySpec) (string, *int64) {
	displayName, totalBytes := ResolveDownloadDisplayName("model", sourceURL), catalogTotalBytes(sourceURL)
	if retry == nil {
		return displayName, totalBytes
	}
	if retry.displayName != "" {
		displayName = retry.displayName
	}
	if retry.totalBytes != nil {
		totalBytes = ptr(*retry.totalBytes)
	}
	return displayName, totalBytes
}

func (s *Service) createModelDownloadWithRetry(req CreateDownloadRequest, requestedSource, tokenEnv string, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if !validModelDownloadRequest(req, tokenEnv) {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, apiErr := s.prepareDownloadEnv("model")
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	retryOf, existing, found := s.checkExistingDownloadLocked("model", root, req.SourceUrl, requestedSource, req.OutName, retry)
	if found {
		return existing, nil
	}
	name, dir, resume, partBytes, failure := s.resolveOutputWithRetryLocked(root, "model", u, req.SourceUrl, req.OutName, resolveAutoDownloadName("model", req.SourceUrl), retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	displayName, totalBytes := modelDownloadDisplayMeta(req.SourceUrl, retry)
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{Task: DownloadTask{
		Kind: "model", DisplayName: displayName, TaskId: uuid(), State: "downloading",
		SourceUrl: req.SourceUrl, RequestedSourceUrl: requestedSource, OutName: name, OutDir: dir,
		DownloadedBytes: partBytes, TotalBytes: totalBytes, StartedAt: now(),
	}, cancel: cancel, tokenEnv: tokenEnv, resume: resume, retryOf: retryOf}
	snap := s.registerDownloadLocked(d)
	go s.download(ctx, d)
	return snap, nil
}

func (s *Service) Downloads() []DownloadTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DownloadTask, 0, len(s.downloads))
	for i := len(s.downloads) - 1; i >= 0; i-- {
		out = append(out, clone(s.downloads[i].Task))
	}
	return out
}

func (s *Service) CancelDownload(id string) (DownloadTask, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.downloads {
		if d.Task.TaskId == id {
			if d.Task.State != "downloading" || d.commitSealed {
				return DownloadTask{}, Conflict("invalid_state")
			}
			d.cancel()
			return clone(d.Task), nil
		}
	}
	return DownloadTask{}, Err("not_found")
}

func (s *Service) sealDownloadCommit(ctx context.Context, d *downloadEntry) bool {
	if d == nil {
		return ctx == nil || ctx.Err() == nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if (ctx != nil && ctx.Err() != nil) || d.Task.State != "downloading" {
		return false
	}
	d.commitSealed = true
	return true
}

func (s *Service) unsealDownloadCommit(d *downloadEntry) {
	if d == nil {
		return
	}
	s.mu.Lock()
	d.commitSealed = false
	s.mu.Unlock()
}

func modelAcquireOptions(d *downloadEntry, proxy string, onProgress provisioning.ProgressCallback) provisioning.ModelAcquireOptions {
	kind := "auto"
	if validDirectorySource(d.Task.SourceUrl) {
		kind = "directory"
	}
	return provisioning.ModelAcquireOptions{
		Source:        d.Task.SourceUrl,
		OutDir:        d.Task.OutDir,
		Kind:          kind,
		TokenEnv:      d.tokenEnv,
		ProxyOrigin:   proxy,
		Resume:        d.resume,
		RequirePinned: true,
		OnProgress:    onProgress,
	}
}

func findActivePartFile(dir string) (string, int64, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", 0, false
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".json.part") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		return name, info.Size(), true
	}
	return "", 0, false
}

func (s *Service) pollModelDownloadPart(d *downloadEntry, streamSeen *atomic.Bool, window *[]partReading) {
	if streamSeen.Load() {
		s.mu.Lock()
		hasFileName := d.Task.FileName != nil
		s.mu.Unlock()
		if hasFileName {
			return
		}
	}
	name, size, ok := findActivePartFile(d.Task.OutDir)
	if !ok {
		return
	}
	if streamSeen.Load() {
		s.mu.Lock()
		if d.Task.FileName == nil {
			d.Task.FileName = ptr(name)
		}
		s.mu.Unlock()
		return
	}
	at := time.Now()
	*window = append(*window, partReading{at, size})
	if len(*window) > 5 {
		*window = (*window)[len(*window)-5:]
	}
	var rate *float64
	if len(*window) > 1 && size >= (*window)[0].bytes {
		if dt := at.Sub((*window)[0].at).Seconds(); dt > 0 {
			rate = ptr(float64(size-(*window)[0].bytes) / dt)
		}
	}
	s.mu.Lock()
	d.Task.FileName, d.Task.DownloadedBytes, d.Task.BytesPerSecond = ptr(name), size, rate
	s.Bus.Publish("download.progress", map[string]any{
		"task_id": d.Task.TaskId, "downloaded_bytes": size, "total_bytes": d.Task.TotalBytes,
		"bytes_per_second": rate, "utc": now(),
	})
	s.mu.Unlock()
}

func parseModelDownloadResult(details map[string]any, outDir string) (DownloadResult, bool) {
	var res DownloadResult
	var err error
	if details != nil {
		if raw, mErr := json.Marshal(details); mErr == nil {
			err = json.Unmarshal(raw, &res)
		} else {
			err = mErr
		}
	}
	if details == nil || err != nil || res.Sha256 == "" {
		raw, rErr := os.ReadFile(filepath.Join(outDir, "source.json"))
		if rErr != nil {
			return DownloadResult{}, false
		}
		err = json.Unmarshal(raw, &res)
	}
	if err != nil || res.Bytes < 0 || len(res.Sha256) != 64 {
		return DownloadResult{}, false
	}
	return res, true
}

func (s *Service) finishModelDownloadLocked(ctx context.Context, d *downloadEntry, details map[string]any, prepErr error) bool {
	d.Task.FinishedAt, d.Task.BytesPerSecond = ptr(now()), nil
	switch {
	case isProvisioningCancelled(ctx, prepErr):
		d.Task.State = "cancelled"
	case prepErr != nil:
		apiErr, _ := provisioningErrorToAPI(ctx, prepErr)
		d.Task.State, d.Task.Error = "failed", apiErr
	default:
		if res, ok := parseModelDownloadResult(details, d.Task.OutDir); !ok {
			d.Task.State, d.Task.Error = "failed", Err("internal_error")
		} else {
			d.Task.Stage, d.Task.Result, d.Task.DownloadedBytes, d.Task.State = "", &res, res.Bytes, "done"
		}
	}
	s.pruneTerminalDownloadsLocked()
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	return d.Task.State == "done"
}

func (s *Service) download(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	type result struct {
		details map[string]any
		err     error
	}
	var streamSeen atomic.Bool
	done := make(chan result, 1)
	go func() {
		opts := modelAcquireOptions(d, s.downloadProxy(), s.newTransferProgressCallback(d, &streamSeen))
		opts.HFEndpoint = s.hfEndpointOverride()
		details, err := s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
			return acquireModel(callCtx, opts)
		})
		done <- result{details, err}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var window []partReading
	var r result
	for {
		select {
		case <-ticker.C:
			s.pollModelDownloadPart(d, &streamSeen, &window)
		case r = <-done:
			s.pollModelDownloadPart(d, &streamSeen, &window)
			s.mu.Lock()
			doneOK := s.finishModelDownloadLocked(ctx, d, r.details, r.err)
			s.mu.Unlock()
			if doneOK {
				_ = s.RefreshAssets()
			}
			return
		}
	}
}
