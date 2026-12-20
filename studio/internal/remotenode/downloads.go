package remotenode

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

var (
	allowedDownloadSources = map[string]struct{}{"huggingface": {}, "modelscope": {}, "github": {}, "": {}}
	winReservedNames       = map[string]struct{}{
		"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
		"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
		"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
	}
)

type DownloadRecord struct {
	TaskID          string         `json:"task_id"`
	Kind            string         `json:"kind"`
	Title           string         `json:"title"`
	Format          string         `json:"format"`
	Source          string         `json:"source"`
	SourceURL       string         `json:"source_url"`
	State           string         `json:"state"`
	Stage           string         `json:"stage"`
	DownloadedBytes int64          `json:"downloaded_bytes"`
	TotalBytes      int64          `json:"total_bytes"`
	BytesPerSecond  float64        `json:"bytes_per_second"`
	Percent         *float64       `json:"percent"`
	OutPath         string         `json:"out_path"`
	Error           map[string]any `json:"error"`
	StartedAt       string         `json:"started_at"`
	FinishedAt      *string        `json:"finished_at"`
}

type downloadPlan struct {
	destination, replaceUnit                  string
	keepPartial, preserveDestination, managed bool
}

type downloadTask struct {
	mu      sync.Mutex
	record  DownloadRecord
	plan    downloadPlan
	cancel  context.CancelFunc
	stopped bool
	done    chan struct{}
}

func (t *downloadTask) requestStop() {
	t.mu.Lock()
	t.stopped = true
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
func (t *downloadTask) isStopped() bool          { t.mu.Lock(); defer t.mu.Unlock(); return t.stopped }
func (t *downloadTask) snapshot() DownloadRecord { t.mu.Lock(); defer t.mu.Unlock(); return t.record }

type DownloadManager struct {
	stateDir, uvPath string
	receipts         *ReceiptStore
	hasActiveJobs    func() bool
	onEvent          func(remote.ControlV2Frame)
	httpClient       *provisioning.HTTPClient
	workspaceMu      *sync.Mutex
	assetOpMu        *sync.RWMutex
	mu               sync.Mutex
	closed           bool
	downloads        map[string]*downloadTask
	order            []string
	wg               sync.WaitGroup
}

func (m *DownloadManager) dbRef() *agentDBRef {
	if m.receipts != nil {
		return m.receipts.dbRef
	}
	return nil
}

func (m *DownloadManager) HasActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.downloads {
		if t.snapshot().FinishedAt == nil {
			return true
		}
	}
	return false
}

func (m *DownloadManager) List() []DownloadRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]DownloadRecord, 0, len(m.order))
	for _, id := range m.order {
		if t := m.downloads[id]; t != nil {
			out = append(out, t.snapshot())
		}
	}
	return out
}

func (m *DownloadManager) Cancel(taskID string) (DownloadRecord, *remote.RPCError) {
	if taskID == "" {
		return DownloadRecord{}, rpcErrInvalid("task_id must be a non-empty string")
	}
	m.mu.Lock()
	task := m.downloads[taskID]
	m.mu.Unlock()
	if task == nil {
		return DownloadRecord{}, &remote.RPCError{Code: "not_found", Message: "download task not found"}
	}
	task.requestStop()
	<-task.done
	return task.snapshot(), nil
}

func (m *DownloadManager) Close() {
	m.mu.Lock()
	m.closed = true
	for _, t := range m.downloads {
		t.requestStop()
	}
	m.mu.Unlock()
	m.wg.Wait()
}

func (m *DownloadManager) Start(params map[string]any) (DownloadRecord, *remote.RPCError) {
	if m.workspaceMu != nil {
		m.workspaceMu.Lock()
		defer m.workspaceMu.Unlock()
	}
	rec, plan, rpcErr := m.planDownloadTask(params)
	if rpcErr != nil {
		return DownloadRecord{}, rpcErr
	}
	m.mu.Lock()
	var conflictErr *remote.RPCError
	switch {
	case m.closed:
		conflictErr = rpcErrFailed("download manager is closed")
	case m.downloads[rec.TaskID] != nil:
		conflictErr = &remote.RPCError{Code: "conflict", Message: "download task_id already exists"}
	default:
		for _, ex := range m.downloads {
			if ex.snapshot().FinishedAt == nil && ex.plan.destination == plan.destination {
				conflictErr = &remote.RPCError{Code: "conflict", Message: "download output is already in use"}
				break
			}
		}
		if conflictErr == nil && !plan.preserveDestination {
			if info, err := os.Stat(plan.destination); err == nil && (!plan.keepPartial || !info.IsDir() || (rec.Kind == "engine" && !isResumableEngineDir(plan.destination, params))) {
				conflictErr = &remote.RPCError{Code: "conflict", Message: "download output already exists"}
			}
		}
	}
	if conflictErr != nil {
		m.mu.Unlock()
		return DownloadRecord{}, conflictErr
	}
	taskCtx, cancel := context.WithCancel(context.Background())
	task := &downloadTask{record: rec, plan: plan, cancel: cancel, done: make(chan struct{})}
	m.downloads[rec.TaskID], m.order = task, append(m.order, rec.TaskID)
	m.mu.Unlock()
	paramsCopy := cloneMapShallow(params)
	m.wg.Go(func() { defer close(task.done); m.runTask(taskCtx, task, paramsCopy) })
	return task.snapshot(), nil
}

func (m *DownloadManager) planDownloadTask(params map[string]any) (DownloadRecord, downloadPlan, *remote.RPCError) {
	fields := [7]string{}
	for i, k := range [7]string{"task_id", "kind", "title", "source_url", "source", "format", "out_name"} {
		if raw, exists := params[k]; exists {
			s, ok := raw.(string)
			if !ok || strings.ContainsRune(s, 0) {
				return DownloadRecord{}, downloadPlan{}, rpcErrInvalid(k + " must be a string")
			}
			fields[i] = s
		}
	}
	taskID, kind, title, sourceURL, source, format, outName := fields[0], fields[1], fields[2], fields[3], fields[4], fields[5], fields[6]
	if _, ok := allowedDownloadSources[source]; !ok || (kind != "model" && kind != "engine") || strings.TrimSpace(title) == "" {
		return DownloadRecord{}, downloadPlan{}, rpcErrInvalid("invalid download kind, title, or source")
	}
	managed := kind == "engine" && usesManagedVenv(params)
	if managed {
		for _, k := range []string{"packages", "wheel_urls"} {
			if raw := params[k]; raw != nil {
				list, ok := extractStringSlice(raw)
				if !ok {
					return DownloadRecord{}, downloadPlan{}, rpcErrInvalid(k + " must contain package names or URLs")
				}
				for _, s := range list {
					if strings.HasPrefix(s, "-") {
						return DownloadRecord{}, downloadPlan{}, rpcErrInvalid(k + " must contain package names or URLs")
					}
				}
			}
		}
	}
	if sourceURL == "" && !managed {
		return DownloadRecord{}, downloadPlan{}, rpcErrInvalid("source_url is required")
	}
	if rawProxy := params["proxy_origin"]; rawProxy != nil {
		if s, ok := rawProxy.(string); !ok {
			return DownloadRecord{}, downloadPlan{}, rpcErrInvalid("invalid_proxy_origin")
		} else if _, err := provisioning.ValidateProxyOrigin(s); err != nil {
			return DownloadRecord{}, downloadPlan{}, rpcErrInvalid("invalid_proxy_origin")
		}
	}
	if rpcErr := validateHFEndpoint(params["hf_endpoint"]); rpcErr != nil {
		return DownloadRecord{}, downloadPlan{}, rpcErr
	}
	var totalBytes int64
	if raw, exists := params["total_bytes"]; exists {
		num, ok := raw.(json.Number)
		v, err := num.Int64()
		if !ok || strings.ContainsAny(num.String(), ".eE") || err != nil || v < 0 {
			return DownloadRecord{}, downloadPlan{}, rpcErrInvalid("total_bytes must be a non-negative integer")
		}
		totalBytes = v
	}
	plan, rpcErr := m.planDownloadDest(params, kind, sourceURL, outName, managed)
	if rpcErr != nil {
		return DownloadRecord{}, downloadPlan{}, rpcErr
	}
	var pct *float64
	if totalBytes > 0 {
		z := 0.0
		pct = &z
	}
	return DownloadRecord{
		TaskID: cmp.Or(taskID, randomHexID()), Kind: kind, Title: title, Format: format,
		Source: source, SourceURL: sourceURL, State: "queued", Stage: "queued", TotalBytes: totalBytes, Percent: pct,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}, plan, nil
}

func (m *DownloadManager) planDownloadDest(params map[string]any, kind, sourceURL, outName string, managed bool) (downloadPlan, *remote.RPCError) {
	workspaces := allWorkspaces(m.dbRef(), m.stateDir)
	currentWS := workspaces[0]
	resumeFlag, _ := params["resume"].(bool)
	keepPartial := resumeFlag && !managed
	noSymlinks := func(dest string) *remote.RPCError {
		for _, d := range []string{currentWS, filepath.Dir(dest), dest} {
			if isSymlinkPath(d) {
				return rpcErrInvalid("download output cannot be a symlink")
			}
		}
		return nil
	}
	if kind == "model" {
		if (params["upgrade"] != nil && params["upgrade"] != false) || params["replace_path"] != nil {
			return downloadPlan{}, rpcErrInvalid("upgrade and replace_path are only supported for engines")
		}
		src, err := provisioning.ParseResolvableSourceWithEndpoint(strings.TrimRight(provisioning.RewriteModelScopeLegacyURL(sourceURL), "/"), "auto", stringField(params, "hf_endpoint"))
		if err != nil {
			return downloadPlan{}, rpcErrInvalid("invalid_model_source")
		}
		defaultName := path.Base(src.Repository)
		if src.Path != "" {
			defaultName = path.Base(src.Path)
			if src.Kind != "directory" {
				defaultName = strings.TrimSuffix(defaultName, ".gguf")
			}
		}
		name := cmp.Or(outName, defaultName)
		if rpcErr := validateSafeOutputNameForOS(name, runtime.GOOS); rpcErr != nil {
			return downloadPlan{}, rpcErr
		}
		dest := filepath.Join(currentWS, "models", name)
		return downloadPlan{destination: dest, keepPartial: keepPartial}, noSymlinks(dest)
	}
	upgrade := false
	if rawUpg, exists := params["upgrade"]; exists {
		b, ok := rawUpg.(bool)
		if !ok {
			return downloadPlan{}, rpcErrInvalid("upgrade must be a boolean")
		}
		upgrade = b
	}
	replaceRaw := ""
	if rawRep := params["replace_path"]; rawRep != nil {
		s, ok := rawRep.(string)
		if !ok || strings.TrimSpace(s) == "" || strings.ContainsRune(s, 0) {
			return downloadPlan{}, rpcErrInvalid("replace_path must be a non-empty string")
		}
		if !upgrade {
			return downloadPlan{}, rpcErrInvalid("replace_path requires upgrade=true")
		}
		replaceRaw = s
	}
	expectedFamily := strings.TrimSpace(stringField(params, "family"))
	if upgrade && expectedFamily == "" {
		return downloadPlan{}, rpcErrInvalid("family is required for engine upgrade")
	}
	var defaultDest string
	if !(upgrade && managed && replaceRaw != "") {
		fam, rel := stringField(params, "family"), stringField(params, "release_id")
		if !validServiceID(fam) || !validServiceID(rel) {
			return downloadPlan{}, rpcErrInvalid("invalid engine family or release_id")
		}
		name := fam + "-" + rel
		if trimmedOut := strings.TrimSpace(outName); trimmedOut != "" {
			if !validServiceID(trimmedOut) {
				return downloadPlan{}, rpcErrInvalid("invalid engine out_name")
			}
			name = trimmedOut
		}
		if rpcErr := validateSafeOutputNameForOS(name, runtime.GOOS); rpcErr != nil {
			return downloadPlan{}, rpcErr
		}
		defaultDest = filepath.Join(currentWS, "engines", name)
		if rpcErr := noSymlinks(defaultDest); rpcErr != nil {
			return downloadPlan{}, rpcErr
		}
	}
	targetWS := replaceTargetWorkspace(replaceRaw, workspaces)
	if upgrade && managed {
		dest := defaultDest
		if replaceRaw != "" {
			var rpcErr *remote.RPCError
			if dest, rpcErr = resolveManagedEngineUnit(replaceRaw, targetWS); rpcErr != nil {
				return downloadPlan{}, rpcErr
			}
		}
		if dest == "" || !isExistingDir(dest) {
			return downloadPlan{}, &remote.RPCError{Code: "not_found", Message: "managed engine venv not found"}
		}
		if err := provisioning.ValidateManagedVenvTarget(dest, expectedFamily); err != nil {
			return downloadPlan{}, rpcErrInvalid(err.Error())
		}
		return downloadPlan{destination: dest, preserveDestination: true, managed: true}, m.requireEngineIdle(dest)
	}
	if replaceRaw == "" {
		return downloadPlan{destination: defaultDest, keepPartial: keepPartial}, nil
	}
	replaceUnit, rpcErr := resolveManagedEngineUnit(replaceRaw, targetWS)
	if rpcErr != nil {
		return downloadPlan{}, rpcErr
	}
	if replaceUnit == "" {
		return downloadPlan{}, rpcErrInvalid("replace_path must point to a managed engine directory")
	}
	if replaceUnit == resolvePathLikePython(defaultDest) {
		return downloadPlan{}, &remote.RPCError{Code: "conflict", Message: "upgrade destination matches replace_path"}
	}
	if readManagedEngineFamily(replaceUnit) != expectedFamily {
		return downloadPlan{}, rpcErrInvalid("replace_path family mismatch")
	}
	return downloadPlan{destination: defaultDest, keepPartial: keepPartial, replaceUnit: replaceUnit}, m.requireEngineIdle(replaceUnit)
}

func (m *DownloadManager) requireEngineIdle(targetDir string) *remote.RPCError {
	if (m.hasActiveJobs != nil && m.hasActiveJobs()) || hasActiveJobsInDB(m.dbRef(), m.stateDir) {
		return &remote.RPCError{Code: "run_active", Message: "benchmark run is active on this node"}
	}
	if isEngineDirInUse(targetDir, m.receipts) {
		return &remote.RPCError{Code: "service_active", Message: "engine is in use by an active service"}
	}
	return nil
}

func (m *DownloadManager) runTask(ctx context.Context, task *downloadTask, params map[string]any) {
	var completedBytes int64
	var succeeded, started bool
	var workerErr map[string]any
	if !task.isStopped() {
		if mkErr := os.MkdirAll(filepath.Dir(task.plan.destination), 0o755); mkErr != nil {
			workerErr = map[string]any{"code": "download_failed", "message": mkErr.Error()}
		} else {
			started = true
			completedBytes, succeeded, workerErr = m.executeWorker(ctx, task, params)
		}
	}
	var cleanupErr map[string]any
	if succeeded {
		if ru := task.plan.replaceUnit; ru != "" && ru != resolvePathLikePython(task.plan.destination) {
			if m.assetOpMu != nil {
				m.assetOpMu.Lock()
			}
			if rpcErr := m.requireEngineIdle(ru); rpcErr != nil {
				cleanupErr = map[string]any{"code": rpcErr.Code, "message": rpcErr.Message}
			} else if _, handled, rpcErr := deleteManagedEngineDir(ru, replaceTargetWorkspace(ru, allWorkspaces(m.dbRef(), m.stateDir))); rpcErr != nil {
				cleanupErr = map[string]any{"code": "cleanup_failed", "message": rpcErr.Message}
			} else if !handled {
				cleanupErr = map[string]any{"code": "cleanup_failed", "message": "replace_path is not a managed engine directory"}
			}
			if m.assetOpMu != nil {
				m.assetOpMu.Unlock()
			}
		}
	} else if errCode := stringField(workerErr, "code"); started && !task.plan.preserveDestination && stringField(workerErr, "message") != "output_exists" && isExistingDir(task.plan.destination) &&
		(!task.plan.keepPartial || errCode == "checksum_mismatch" || errCode == "engine_checksum_mismatch" || (task.isStopped() && task.record.Kind == "engine")) {
		if err := os.RemoveAll(task.plan.destination); err != nil {
			if workerErr == nil {
				workerErr = map[string]any{"code": "cleanup_failed", "message": err.Error()}
			} else {
				workerErr["cleanup_warning"] = err.Error()
			}
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	task.mu.Lock()
	switch {
	case succeeded:
		if received := max(task.record.DownloadedBytes, completedBytes); received > 0 {
			task.record.DownloadedBytes, task.record.TotalBytes = received, received
		}
		task.record.OutPath = task.plan.destination
		if cleanupErr != nil {
			task.record.State, task.record.Error = "failed", cleanupErr
		} else {
			pct := 100.0
			task.record.State, task.record.Percent = "done", &pct
		}
	case task.stopped && stringField(workerErr, "code") != "cleanup_failed":
		task.record.State = "cancelled"
	default:
		task.record.State = "failed"
		if workerErr == nil {
			workerErr = map[string]any{"code": "download_failed", "message": "worker exited"}
		}
		task.record.Error = workerErr
	}
	task.record.Stage, task.record.BytesPerSecond, task.record.FinishedAt = task.record.State, 0, &now
	snap := task.record
	task.mu.Unlock()
	m.emitDownloadEvent(snap)
}

func (m *DownloadManager) executeWorker(ctx context.Context, task *downloadTask, params map[string]any) (int64, bool, map[string]any) {
	if task.isStopped() || ctx.Err() != nil {
		return 0, false, nil
	}
	task.mu.Lock()
	task.record.State, task.record.Stage = "downloading", "starting"
	stopped, snap := task.stopped, task.record
	task.mu.Unlock()
	if !stopped {
		m.emitDownloadEvent(snap)
	}
	progressCB := func(prog provisioning.TransferProgress) {
		if prog.Stage == "" {
			return
		}
		task.mu.Lock()
		if task.stopped {
			task.mu.Unlock()
			return
		}
		total := task.record.TotalBytes
		if prog.TotalBytes != nil && *prog.TotalBytes > 0 {
			total = *prog.TotalBytes
		}
		var pct *float64
		if prog.Percent != nil {
			p := *prog.Percent
			pct = &p
		} else if total > 0 {
			c := math.Round(math.Min(100.0, 100.0*float64(prog.DownloadedBytes)/float64(total))*100) / 100
			pct = &c
		}
		var bps float64
		if prog.BytesPerSecond != nil {
			bps = *prog.BytesPerSecond
		}
		task.record.State = "preparing"
		if strings.HasPrefix(prog.Stage, "downloading") {
			task.record.State = "downloading"
		}
		task.record.Stage, task.record.DownloadedBytes, task.record.TotalBytes, task.record.BytesPerSecond, task.record.Percent =
			prog.Stage, prog.DownloadedBytes, total, bps, pct
		s := task.record
		task.mu.Unlock()
		m.emitDownloadEvent(s)
	}
	var completedBytes int64
	var workerErr map[string]any
	dest := task.plan.destination
	resume, _ := params["resume"].(bool)
	switch {
	case task.record.Kind == "model":
		completedBytes, workerErr = m.runModelDownload(ctx, dest, params, progressCB)
	case task.plan.managed || usesManagedVenv(params):
		upgrade, _ := params["upgrade"].(bool)
		pkgs, _ := extractStringSlice(params["packages"])
		wheels, _ := extractStringSlice(params["wheel_urls"])
		if _, err := provisioning.PrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
			OutDir: dest, Family: strings.TrimSpace(stringField(params, "family")), Packages: pkgs, WheelURLs: wheels,
			Python: strings.TrimSpace(stringField(params, "python")), Version: stringField(params, "version"),
			ReleaseID: stringField(params, "release_id"), BuildID: stringField(params, "build_id"),
			SourceURL: stringField(params, "source_url"), ProxyOrigin: strings.TrimSpace(stringField(params, "proxy_origin")),
			Upgrade: upgrade, UVPath: m.uvPath, UVTimeout: parseTimeoutSeconds(params["timeout_seconds"]),
			Emitter: provisioning.NewProgressEmitter(nil, progressCB),
		}); err != nil {
			workerErr = mapProvisioningDownloadError(err, "managed_venv")
		}
	default:
		source := strings.TrimSpace(firstNonEmptyString(params["source_url"], params["source"]))
		if source == "" {
			workerErr = map[string]any{"code": "download_failed", "message": "engine source URL is required"}
		} else if runtimeSpecs, err := provisioning.NormalizeRuntimeSpecs(params); err != nil {
			workerErr = mapProvisioningDownloadError(err, "binary")
		} else if details, err := provisioning.PrepareEngine(ctx, provisioning.EnginePrepareOptions{
			Source: source, OutDir: dest, ExpectedSHA256: strings.TrimSpace(stringField(params, "expected_sha256")),
			Profile: strings.TrimSpace(stringField(params, "runtime_profile")), RuntimeSources: runtimeSpecs,
			ProxyOrigin: strings.TrimSpace(stringField(params, "proxy_origin")), Resume: resume,
			Timeout: parseTimeoutSeconds(params["timeout_seconds"]),
			Emitter: provisioning.NewProgressEmitter(nil, progressCB), Client: m.httpClient,
		}); err != nil {
			workerErr = mapProvisioningDownloadError(err, "binary")
		} else {
			b, _ := jsonNumberFloat(details["bytes"])
			completedBytes = int64(b)
		}
	}
	if workerErr != nil || task.isStopped() || ctx.Err() != nil {
		return 0, false, workerErr
	}
	return completedBytes, true, nil
}

func (m *DownloadManager) runModelDownload(ctx context.Context, dest string, params map[string]any, progressCB provisioning.ProgressCallback) (int64, map[string]any) {
	trimmed := strings.TrimRight(provisioning.RewriteModelScopeLegacyURL(strings.TrimSpace(stringField(params, "source_url"))), "/")
	hfEndpoint := strings.TrimSpace(stringField(params, "hf_endpoint"))
	source, err := provisioning.ParseResolvableSourceWithEndpoint(trimmed, strings.TrimSpace(stringField(params, "model_kind")), hfEndpoint)
	if err != nil {
		return 0, mapProvisioningDownloadError(err, "model")
	}
	proxyOrigin, tokenEnv, timeout := strings.TrimSpace(stringField(params, "proxy_origin")), strings.TrimSpace(stringField(params, "token_env")), parseTimeoutSeconds(params["timeout_seconds"])
	pinnedURL := trimmed
	if !(len(source.Ref) == 40 && isHexString(source.Ref)) {
		resolved, rErr := provisioning.ResolveModelURL(ctx, provisioning.ModelResolveOptions{
			URL: trimmed, Kind: source.Kind, TokenEnv: tokenEnv, Timeout: timeout, ProxyOrigin: proxyOrigin, HFEndpoint: hfEndpoint, Client: m.httpClient,
		})
		if rErr != nil {
			return 0, mapProvisioningDownloadError(rErr, "model")
		}
		if pinnedURL = stringField(resolved, "pinned_url"); pinnedURL == "" {
			return 0, mapProvisioningDownloadError(provisioning.NewPrepError("model_resolve_failed", 2, provisioning.FailureDetails("resolve", "upstream_http_error")), "model")
		}
	}
	var companions []provisioning.ModelCompanionSpec
	if raw := params["companions"]; raw != nil {
		if enc, mErr := json.Marshal(raw); mErr != nil || json.Unmarshal(enc, &companions) != nil {
			return 0, mapProvisioningDownloadError(provisioning.NewPrepError("invalid_model_source", 2, nil), "model")
		}
	}
	expectedSHA := strings.ToLower(strings.TrimSpace(stringField(params, "expected_sha256")))
	acquireSHA := ""
	if len(expectedSHA) == 64 && isHexString(expectedSHA) {
		acquireSHA = expectedSHA
	}
	resume, _ := params["resume"].(bool)
	details, err := provisioning.AcquireModel(ctx, provisioning.ModelAcquireOptions{
		Source: pinnedURL, OutDir: dest, Kind: source.Kind, TokenEnv: tokenEnv, Timeout: timeout,
		ProxyOrigin: proxyOrigin, HFEndpoint: hfEndpoint, Resume: resume, RequirePinned: true,
		ExpectedSHA256: acquireSHA, Companions: companions, OnProgress: progressCB, Client: m.httpClient,
	})
	if err != nil {
		return 0, mapProvisioningDownloadError(err, "model")
	}
	if expectedSHA != "" && strings.ToLower(strings.TrimSpace(stringField(details, "sha256"))) != expectedSHA && strings.ToLower(strings.TrimSpace(stringField(details, "primary_sha256"))) != expectedSHA {
		return 0, mapProvisioningDownloadError(provisioning.NewPrepError("checksum_mismatch", 2, nil), "model")
	}
	b, _ := jsonNumberFloat(details["bytes"])
	return int64(b), nil
}

func mapProvisioningDownloadError(err error, mode string) map[string]any {
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		cause := strings.TrimSpace(stringField(prep.Details, "failure_cause"))
		code, msg := cmp.Or(prep.Reason, "download_failed"), cmp.Or(prep.Reason, "download_failed")
		if mode == "managed_venv" {
			if code == "invalid_input" || code == "invalid_proxy_origin" {
				code = "download_failed"
			}
			code, msg = cmp.Or(code, "engine_install_failed"), cmp.Or(cause, prep.Reason)
		} else if mode == "binary" {
			code, msg = cmp.Or(cause, "engine_install_failed"), cmp.Or(prep.Reason, "engine_install_failed")
		}
		payload, safe := map[string]any{"code": code, "message": msg}, map[string]any{}
		for _, k := range []string{"failure_stage", "failure_cause"} {
			if v := stringField(prep.Details, k); v != "" {
				safe[k] = v
			}
		}
		if len(safe) > 0 {
			payload["details"] = safe
		}
		return payload
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok {
		return map[string]any{"code": "invalid_params", "message": ce.Error()}
	}
	if errors.Is(err, context.Canceled) {
		return map[string]any{"code": "cancelled", "message": "cancelled"}
	}
	return map[string]any{"code": "download_failed", "message": err.Error()}
}

func (m *DownloadManager) emitDownloadEvent(rec DownloadRecord) {
	if m.onEvent != nil {
		if raw, err := json.Marshal(map[string]any{"download": rec}); err == nil {
			m.onEvent(remote.ControlV2Frame{Type: remote.ControlV2FrameEvent, Event: remote.EventDownloadUpdated, Data: raw})
		}
	}
}

func usesManagedVenv(params map[string]any) bool {
	if trimmed := strings.TrimSpace(stringField(params, "install_mode")); trimmed != "" {
		return trimmed == "managed_venv"
	}
	for _, k := range []string{"packages", "wheel_urls"} {
		if list, ok := params[k].([]any); ok && len(list) > 0 {
			return true
		}
	}
	return false
}

func validateHFEndpoint(raw any) *remote.RPCError {
	if raw == nil {
		return nil
	}
	s, ok := raw.(string)
	bad := rpcErrInvalid("invalid_hf_endpoint")
	if !ok || s == "" || strings.ContainsAny(s, "?#") || strings.ContainsFunc(s, func(r rune) bool { return r < 33 || r >= 127 }) {
		return bad
	}
	u, err := url.Parse(s)
	if err != nil || strings.ToLower(u.Scheme) != "https" || u.User != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") || strings.Contains(u.Host, "@") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return bad
	}
	if pStr := u.Port(); pStr != "" {
		if p, pErr := strconv.Atoi(pStr); pErr != nil || p < 1 || p > 65535 || strings.ContainsFunc(pStr, func(r rune) bool { return r < '0' || r > '9' }) {
			return bad
		}
	}
	return nil
}

func validateSafeOutputNameForOS(name, goos string) *remote.RPCError {
	bad := rpcErrInvalid("invalid download output name")
	if name == "" || name == "." || name == ".." || name != strings.TrimSpace(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 || strings.ContainsRune(`/\:<>|?*"`, r) }) {
		return bad
	}
	if goos == "windows" {
		if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
			return bad
		}
		if _, reserved := winReservedNames[strings.ToUpper(strings.SplitN(strings.TrimRight(name, ". "), ".", 2)[0])]; reserved {
			return bad
		}
	}
	return nil
}

func resolveManagedEngineUnit(rawPath, workspace string) (string, *remote.RPCError) {
	if strings.TrimSpace(rawPath) == "" || strings.ContainsRune(rawPath, 0) {
		return "", nil
	}
	if isSymlinkPath(workspace) {
		return "", rpcErrInvalid("asset_delete_symlink_refused")
	}
	target, ws := filepath.Clean(rawPath), filepath.Clean(workspace)
	if !isPathStrictlyWithin(target, ws) {
		ws = resolvePathLikePython(ws)
	}
	if !isPathStrictlyWithin(target, ws) || hasParentTraversalSegment(rawPath) {
		return "", nil
	}
	if rpcErr := checkNoSymlinkAncestors(rawPath, ws, "asset_delete_symlink_refused"); rpcErr != nil {
		return "", rpcErr
	}
	resolved, err := filepath.EvalSymlinks(managedDeleteUnit(target, ws))
	if err != nil || filepath.Dir(resolved) != resolvePathLikePython(filepath.Join(ws, "engines")) || !isExistingDir(resolved) {
		return "", nil
	}
	return resolved, nil
}

func replaceTargetWorkspace(rawPath string, workspaces []string) string {
	if valid, ok := validAbsolutePath(rawPath); ok {
		if owner := owningWorkspace(valid, workspaces); owner != "" {
			return owner
		}
	}
	return workspaces[0]
}

func isResumableEngineDir(dir string, params map[string]any) bool {
	names, err := provisioning.ExpectedEnginePartNames(params)
	if err != nil || len(names) == 0 {
		return false
	}
	allowed := make(map[string]struct{}, len(names))
	for _, n := range names {
		allowed[n] = struct{}{}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if _, ok := allowed[ent.Name()]; !ok || ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || isSymlinkPath(filepath.Join(dir, ent.Name())) {
			return false
		}
	}
	return true
}

func isHexString(s string) bool { _, err := hex.DecodeString(s); return err == nil }
func parseTimeoutSeconds(raw any) time.Duration {
	if f, ok := jsonNumberFloat(raw); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f != 0 {
		return time.Duration(f * float64(time.Second))
	}
	return 0
}
