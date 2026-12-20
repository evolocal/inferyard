package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func detectPartFileName(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, ".part") && !strings.HasSuffix(name, ".json.part") {
			return name
		}
	}
	return ""
}

func catalogTotalBytes(sourceURL string) *int64 {
	entry, ok := CatalogEntryByURL(sourceURL)
	if !ok || entry.Bytes <= 0 {
		return nil
	}
	total := entry.Bytes
	for _, rt := range entry.AllRuntimeArchives() {
		if rt.Bytes > 0 {
			total += rt.Bytes
		}
	}
	return ptr(total)
}

func inspectResumeDirectory(dir string) (bool, int64) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return true, 0
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, 0
	}
	var totalPartBytes int64
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".part") {
			return false, 0
		}
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return false, 0
		}
		if !strings.HasSuffix(name, ".json.part") {
			totalPartBytes += st.Size()
		}
	}
	return true, totalPartBytes
}

func (s *Service) downloadRoot(kind string, u UserSettings) (string, *ApiError) {
	if kind == "engine" || kind == "polystrata" || kind == ManagedStrataInstallMode {
		var root string
		var err error
		if s.paths != nil {
			root, err = Resolve(s.paths.Engines, s.paths.Engines)
		} else {
			workspace := str(u.WorkspaceRoot)
			if workspace == "" {
				return "", Conflict("settings_incomplete")
			}
			root, err = Resolve(workspace, "engines")
		}
		if err != nil {
			return "", Err("invalid_request")
		}
		if err := os.MkdirAll(root, 0755); err != nil {
			return "", Err("internal_error")
		}
		return root, nil
	}
	models := s.modelsRoot(u)
	if models == nil {
		return "", Conflict("settings_incomplete")
	}
	if err := os.MkdirAll(*models, 0700); err != nil {
		return "", Err("internal_error")
	}
	return *models, nil
}

func (s *Service) prepareDownloadEnv(kind string) (UserSettings, string, *ApiError) {
	u := s.userSettings()
	root, apiErr := s.downloadRoot(kind, u)
	if apiErr != nil {
		return u, "", apiErr
	}
	return u, root, nil
}

const maxTerminalDownloads = 50

func (s *Service) pruneTerminalDownloadsLocked() {
	if len(s.downloads) <= maxTerminalDownloads {
		return
	}
	keep := make([]bool, len(s.downloads))
	terminalSeen := 0
	dropped := 0
	for i := len(s.downloads) - 1; i >= 0; i-- {
		d := s.downloads[i]
		if d == nil {
			dropped++
			continue
		}
		if d.Task.State == "downloading" {
			keep[i] = true
			continue
		}
		terminalSeen++
		if terminalSeen <= maxTerminalDownloads {
			keep[i] = true
		} else {
			dropped++
		}
	}
	if dropped == 0 {
		return
	}
	w := 0
	for i, d := range s.downloads {
		if keep[i] {
			s.downloads[w] = d
			w++
		}
	}
	clear(s.downloads[w:])
	s.downloads = s.downloads[:w]
}

func (s *Service) retryEntryLocked(taskID string) (*downloadEntry, *ApiError) {
	for _, d := range s.downloads {
		if d.Task.TaskId == taskID {
			if d.Task.State != "failed" && d.Task.State != "cancelled" {
				return nil, Conflict("invalid_state")
			}
			return d, nil
		}
		if taskID != "" && d.retryOf == taskID && d.Task.State == "downloading" {
			return d, nil
		}
	}
	return nil, Err("not_found")
}

// Recheck under the registration lock. Another caller may have replaced
// the original and even finished while we prepared the download environment.
func (s *Service) admitDownloadWithRetryLocked(retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if err := s.admitDownloadLocked(); err != nil || retry == nil {
		return DownloadTask{}, err
	}
	d, err := s.retryEntryLocked(retry.retryOf)
	if err != nil || d.Task.TaskId == retry.retryOf {
		return DownloadTask{}, err
	}
	return clone(d.Task), nil
}

func (s *Service) registerDownloadLocked(d *downloadEntry) DownloadTask {
	advanceDownloadProgress(&d.Task, d.Task)
	if d.retryOf != "" {
		s.downloads = slices.DeleteFunc(s.downloads, func(old *downloadEntry) bool {
			return old.Task.TaskId == d.retryOf && (old.Task.State == "failed" || old.Task.State == "cancelled")
		})
	}
	s.downloads = append(s.downloads, d)
	s.pruneTerminalDownloadsLocked()
	snap := clone(d.Task)
	s.Bus.Publish("download.state", map[string]any{"task": snap})
	return snap
}

func (s *Service) resolveManagedDataDir(u UserSettings, explicit, outDir, modelsSubdir, fallbackSubdir string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	if models := s.modelsRoot(u); models != nil && strings.TrimSpace(*models) != "" {
		return filepath.Join(*models, modelsSubdir)
	}
	return filepath.Join(filepath.Dir(outDir), fallbackSubdir)
}

func (s *Service) activeDownloadLocked(kind, root, sourceURL, requestedSource string) (DownloadTask, bool) {
	return s.activeDownloadMatchLocked("", kind, root, sourceURL, requestedSource)
}

func (s *Service) activeDownloadMatchLocked(retryOf, kind, root, sourceURL, requestedSource string) (DownloadTask, bool) {
	inRoot := func(d *downloadEntry) bool {
		if root == "" {
			return true
		}
		if !filepath.IsAbs(d.Task.OutDir) {
			return false
		}
		_, err := Resolve(root, d.Task.OutDir)
		return err == nil
	}
	if retryOf != "" {
		for _, d := range s.downloads {
			if d.Task.State == "downloading" && d.retryOf == retryOf && inRoot(d) {
				return clone(d.Task), true
			}
		}
	}
	for _, d := range s.downloads {
		if d.Task.Kind != kind || d.Task.State != "downloading" || !inRoot(d) {
			continue
		}
		for _, want := range []string{sourceURL, requestedSource} {
			if want != "" && (d.Task.SourceUrl == want || (d.Task.RequestedSourceUrl != "" && d.Task.RequestedSourceUrl == want)) {
				return clone(d.Task), true
			}
		}
	}
	return DownloadTask{}, false
}

func (s *Service) resolveOutputWithRetryLocked(root, kind string, u UserSettings, sourceURL, reqOutName, base string, retry *downloadRetrySpec) (outName, outDir string, resume bool, partBytes int64, failure *ApiError) {
	if retry != nil && retry.prevOutDir != "" {
		if resolvedPrev, err := Resolve(root, retry.prevOutDir); err == nil {
			activeWriter, hasDone := false, false
			for _, other := range s.downloads {
				if other.Task.OutDir != resolvedPrev {
					continue
				}
				if other.Task.State == "downloading" {
					activeWriter = true
					break
				}
				if other.Task.State == "done" {
					hasDone = true
				}
			}
			canReuse := false
			if !activeWriter {
				if kind == "polystrata" {
					if hasDone {
						canReuse = isManagedPolystrataDir(root, u, resolvedPrev, sourceURL)
					} else if info, statErr := os.Lstat(resolvedPrev); os.IsNotExist(statErr) || (statErr == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()) {
						canReuse = true
					}
				} else if !hasDone {
					canReuse, partBytes = inspectResumeDirectory(resolvedPrev)
				}
			}
			if canReuse && ValidDownloadName(retry.prevOutName) {
				return retry.prevOutName, resolvedPrev, true, partBytes, nil
			}
		}
	}
	outName, outDir, failure = s.downloadOutputLocked(root, reqOutName, base)
	return outName, outDir, false, 0, failure
}

func retryTaskID(retry *downloadRetrySpec) string {
	if retry == nil {
		return ""
	}
	return retry.retryOf
}

func (s *Service) RetryDownload(taskID string) (DownloadTask, *ApiError) {
	origCopy, retry, apiErr := s.prepareRetryEntry(taskID)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	if retry == nil {
		return origCopy.task, nil
	}
	return s.dispatchRetryDownload(origCopy, retry)
}

type retryEntrySnapshot struct {
	task            DownloadTask
	strata          *StrataSetupRequest
	polystrata      *PolystrataSetupRequest
	polystrataModel *PolystrataModelRequest
	followUpModel   *PolystrataModelRequest
	tokenEnv        string
	replaced        *replacedEngineTarget
}

func (s *Service) prepareRetryEntry(taskID string) (retryEntrySnapshot, *downloadRetrySpec, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	orig, err := s.retryEntryLocked(taskID)
	if err != nil {
		return retryEntrySnapshot{}, nil, err
	}
	if orig.Task.TaskId != taskID {
		return retryEntrySnapshot{task: clone(orig.Task)}, nil, nil
	}
	if apiErr := s.admitDownloadLocked(); apiErr != nil {
		return retryEntrySnapshot{}, nil, apiErr
	}
	snap := retryEntrySnapshot{
		task: clone(orig.Task), strata: clone(orig.strata), polystrata: clone(orig.polystrata),
		polystrataModel: clone(orig.polystrataModel), followUpModel: clone(orig.followUpModel),
		tokenEnv: orig.tokenEnv, replaced: orig.replacedEngine,
	}
	retry := &downloadRetrySpec{
		retryOf: taskID, prevOutName: snap.task.OutName, prevOutDir: snap.task.OutDir,
		displayName: snap.task.DisplayName, totalBytes: snap.task.TotalBytes, dataDir: orig.dataDir,
		modelSource: strings.TrimSpace(snap.task.ModelSource),
	}
	return snap, retry, nil
}

func (s *Service) dispatchRetryDownload(snap retryEntrySnapshot, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	switch snap.task.Kind {
	case ManagedStrataInstallMode:
		var req StrataSetupRequest
		if snap.strata != nil {
			req = *snap.strata
		}
		return s.createStrataSetup(req, snap.replaced, retry)
	case "polystrata_model":
		if snap.polystrataModel != nil {
			return s.createPolystrataModelAcquireWithRetry(*snap.polystrataModel, retry)
		}
		return DownloadTask{}, Err("invalid_request")
	case "polystrata":
		var req PolystrataSetupRequest
		if snap.polystrata != nil {
			req = *snap.polystrata
			if retry.modelSource == "" {
				retry.modelSource = strings.TrimSpace(req.ModelSource)
			}
		} else {
			req.Source = snap.task.SourceUrl
		}
		return s.createPolystrataSetupWithRetry(req, "", snap.replaced, snap.followUpModel, retry)
	case "engine":
		if managedReq, ok := managedEngineRequestFromTask(snap.task); ok {
			return s.createManagedEngineInstallWithRetry(s.ctx, managedReq, retry)
		}
		return s.createEngineDownloadTaskWithRetry(engineDownloadSpec{
			source: snap.task.SourceUrl, displayName: snap.task.DisplayName, replaced: snap.replaced, retry: retry,
		})
	default:
		return s.createModelDownloadWithRetry(CreateDownloadRequest{SourceUrl: snap.task.SourceUrl}, snap.task.RequestedSourceUrl, snap.tokenEnv, retry)
	}
}
