package remotenode

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func ptrOf[T any](v T) *T { return &v }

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
	destination, replaceUnit                               string
	keepPartial, preserveDestination, cleanupOnly, managed bool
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
	callIf(withLockVal(&t.mu, func() context.CancelFunc { t.stopped = true; return t.cancel }))
}
func (t *downloadTask) isStopped() bool { return withLockVal(&t.mu, func() bool { return t.stopped }) }
func (t *downloadTask) snapshot() DownloadRecord {
	return withLockVal(&t.mu, func() DownloadRecord { return t.record })
}

type DownloadManager struct {
	stateDir, uvPath string
	log              *slog.Logger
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
	return withLockVal(&m.mu, func() bool {
		for _, t := range m.downloads {
			if t.snapshot().FinishedAt == nil {
				return true
			}
		}
		return false
	})
}

func (m *DownloadManager) List() []DownloadRecord {
	return withLockVal(&m.mu, func() []DownloadRecord {
		out := make([]DownloadRecord, 0, len(m.order))
		for _, id := range m.order {
			if t := m.downloads[id]; t != nil {
				out = append(out, t.snapshot())
			}
		}
		return out
	})
}

func (m *DownloadManager) Cancel(taskID string) (DownloadRecord, *remote.RPCError) {
	return catchRPC(func() DownloadRecord {
		assertRPC(taskID != "", "", "task_id must be a non-empty string")
		task := withLockVal(&m.mu, func() *downloadTask { return m.downloads[taskID] })
		assertRPC(task != nil, "not_found", "download task not found")
		task.requestStop()
		<-task.done
		return task.snapshot()
	})
}

func (m *DownloadManager) Close() {
	withLock(&m.mu, func() {
		m.closed = true
		for _, t := range m.downloads {
			t.requestStop()
		}
	})
	m.wg.Wait()
}

func (m *DownloadManager) Start(params map[string]any) (DownloadRecord, *remote.RPCError) {
	if m.workspaceMu != nil {
		m.workspaceMu.Lock()
		defer m.workspaceMu.Unlock()
	}
	return catchRPC(func() DownloadRecord {
		rec, plan, err := m.planDownloadTask(params)
		checkRPC(err)
		var task *downloadTask
		var taskCtx context.Context
		withLock(&m.mu, func() {
			assertRPC(!m.closed, "operation_failed", "download manager is closed")
			assertRPC(m.downloads[rec.TaskID] == nil, "conflict", "download task_id already exists")
			for _, ex := range m.downloads {
				assertRPC(ex.snapshot().FinishedAt != nil || ex.plan.destination != plan.destination, "conflict", "download output is already in use")
			}
			if !plan.preserveDestination {
				if info, sErr := os.Stat(plan.destination); sErr == nil {
					names, pErr := provisioning.ExpectedEnginePartNames(params)
					ents, rErr := os.ReadDir(plan.destination)
					resumable := rec.Kind != "engine" || (pErr == nil && rErr == nil && len(names) > 0 && !slices.ContainsFunc(ents, func(e os.DirEntry) bool {
						return !slices.Contains(names, e.Name()) || e.IsDir() || e.Type()&os.ModeSymlink != 0 || isSymlinkPath(filepath.Join(plan.destination, e.Name()))
					}))
					assertRPC(plan.keepPartial && info.IsDir() && resumable, "conflict", "download output already exists")
				}
			}
			var cancel context.CancelFunc
			taskCtx, cancel = context.WithCancel(context.Background())
			task = &downloadTask{record: rec, plan: plan, cancel: cancel, done: make(chan struct{})}
			m.downloads[rec.TaskID], m.order = task, append(m.order, rec.TaskID)
		})
		paramsCopy := cloneMapShallow(params)
		m.wg.Go(func() {
			defer close(task.done)
			defer func() {
				if task.snapshot().FinishedAt == nil {
					snap := withLockVal(&task.mu, func() DownloadRecord {
						if task.record.FinishedAt != nil {
							return task.record
						}
						task.record.State, task.record.Stage, task.record.BytesPerSecond = "failed", "failed", 0
						task.record.Error = errMap("download_failed", "internal panic")
						task.record.FinishedAt = ptrOf(nowRFC3339())
						return task.record
					})
					emitControlEvent(m.onEvent, remote.EventDownloadUpdated, map[string]any{"download": snap})
				}
			}()
			defer recoverAgentGoroutine(m.logger(), "download_worker", "task_id", rec.TaskID, "kind", rec.Kind)
			m.runTask(taskCtx, task, paramsCopy)
		})
		return task.snapshot()
	})
}

func (m *DownloadManager) runTask(ctx context.Context, task *downloadTask, params map[string]any) {
	completedBytes, succeeded, started := int64(0), false, false
	var workerErr, cleanupErr map[string]any
	if !task.isStopped() {
		if task.plan.cleanupOnly {
			succeeded = true
		} else if mkErr := os.MkdirAll(filepath.Dir(task.plan.destination), 0o755); mkErr != nil {
			workerErr = errMap("download_failed", mkErr.Error())
		} else {
			started = true
			completedBytes, succeeded, workerErr = m.executeWorker(ctx, task, params)
		}
	}
	if succeeded {
		if ru := task.plan.replaceUnit; ru != "" && ru != resolvePathLikePython(task.plan.destination) {
			func() {
				if m.assetOpMu != nil {
					m.assetOpMu.Lock()
					defer m.assetOpMu.Unlock()
				}
				if err := m.requireEngineIdle(ru); err != nil {
					cleanupErr = errMap(err.Code, err.Message)
				} else if _, handled, err := deleteManagedEngineDir(ru, replaceTargetWorkspace(ru, allWorkspaces(m.dbRef(), m.stateDir))); err != nil {
					cleanupErr = errMap("cleanup_failed", err.Message)
				} else if !handled {
					cleanupErr = errMap("cleanup_failed", "replace_path is not a managed engine directory")
				}
			}()
		}
	} else if errCode := stringField(workerErr, "code"); started && !task.plan.preserveDestination && stringField(workerErr, "message") != "output_exists" && isExistingDir(task.plan.destination) &&
		(!task.plan.keepPartial || errCode == "checksum_mismatch" || errCode == "engine_checksum_mismatch" || (task.isStopped() && task.record.Kind == "engine")) {
		if err := os.RemoveAll(task.plan.destination); err != nil {
			if workerErr == nil {
				workerErr = errMap("cleanup_failed", err.Error())
			} else {
				workerErr["cleanup_warning"] = err.Error()
			}
		}
	}
	snap := withLockVal(&task.mu, func() DownloadRecord {
		r := &task.record
		switch {
		case succeeded:
			if received := max(r.DownloadedBytes, completedBytes); received > 0 {
				r.DownloadedBytes, r.TotalBytes = received, received
			}
			r.OutPath = task.plan.destination
			if cleanupErr != nil {
				r.State, r.Error = "failed", cleanupErr
			} else {
				r.State, r.Percent = "done", ptrOf(100.0)
			}
		case task.stopped && stringField(workerErr, "code") != "cleanup_failed":
			r.State = "cancelled"
		default:
			r.State, r.Error = "failed", pick(workerErr != nil, workerErr, errMap("download_failed", "worker exited"))
		}
		r.Stage, r.BytesPerSecond, r.FinishedAt = r.State, 0, ptrOf(nowRFC3339())
		return *r
	})
	emitControlEvent(m.onEvent, remote.EventDownloadUpdated, map[string]any{"download": snap})
}

func (m *DownloadManager) executeWorker(ctx context.Context, task *downloadTask, params map[string]any) (int64, bool, map[string]any) {
	if task.isStopped() || ctx.Err() != nil {
		return 0, false, nil
	}
	emitUpdate := func(fn func(*DownloadRecord) bool) {
		if snap := withLockVal(&task.mu, func() *DownloadRecord {
			return pick[*DownloadRecord](!task.stopped && fn(&task.record), ptrOf(task.record), nil)
		}); snap != nil {
			emitControlEvent(m.onEvent, remote.EventDownloadUpdated, map[string]any{"download": *snap})
		}
	}
	emitUpdate(func(r *DownloadRecord) bool { r.State, r.Stage = "downloading", "starting"; return true })
	progressCB := func(prog provisioning.TransferProgress) {
		if prog.Stage == "" {
			return
		}
		emitUpdate(func(r *DownloadRecord) bool {
			total := pick(deref(prog.TotalBytes) > 0, deref(prog.TotalBytes), r.TotalBytes)
			var pct *float64
			if prog.Percent != nil {
				pct = ptrOf(*prog.Percent)
			} else if total > 0 {
				pct = ptrOf(math.Round(min(100.0, 100.0*float64(prog.DownloadedBytes)/float64(total))*100) / 100)
			}
			r.State, r.Stage, r.DownloadedBytes, r.TotalBytes, r.BytesPerSecond, r.Percent =
				pick(strings.HasPrefix(prog.Stage, "downloading"), "downloading", "preparing"), prog.Stage, prog.DownloadedBytes, total, deref(prog.BytesPerSecond), pct
			return true
		})
	}
	dest, mode := task.plan.destination, "binary"
	completedBytes, err := catchVal(func() int64 {
		switch {
		case task.record.Kind == "model":
			mode = "model"
			return m.reqModelDownload(ctx, dest, params, progressCB)
		case task.plan.managed || usesManagedVenv(params):
			mode = "managed_venv"
			must(provisioning.PrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
				OutDir: dest, Family: trimField(params, "family"), Packages: coerceStrings(params["packages"]), WheelURLs: coerceStrings(params["wheel_urls"]),
				Python: trimField(params, "python"), Version: stringField(params, "version"), ReleaseID: stringField(params, "release_id"),
				BuildID: stringField(params, "build_id"), SourceURL: stringField(params, "source_url"), ProxyOrigin: trimField(params, "proxy_origin"),
				Upgrade: boolField(params, "upgrade"), UVPath: m.uvPath, UVTimeout: parseTimeoutSeconds(params["timeout_seconds"]), Emitter: provisioning.NewProgressEmitter(nil, progressCB),
			}))
			return 0
		default:
			source := firstTrimmed(params["source_url"], params["source"])
			mustErr(source != "", "engine source URL is required")
			details := must(provisioning.PrepareEngine(ctx, provisioning.EnginePrepareOptions{
				Source: source, OutDir: dest, ExpectedSHA256: trimField(params, "expected_sha256"), Profile: trimField(params, "runtime_profile"),
				RuntimeSources: must(provisioning.NormalizeRuntimeSpecs(params)), ProxyOrigin: trimField(params, "proxy_origin"), Resume: boolField(params, "resume"),
				Timeout: parseTimeoutSeconds(params["timeout_seconds"]), Emitter: provisioning.NewProgressEmitter(nil, progressCB), Client: m.httpClient,
			}))
			b, _ := jsonNumberFloat(details["bytes"])
			return int64(b)
		}
	})
	if err != nil {
		return 0, false, mapProvisioningDownloadError(err, mode)
	}
	return completedBytes, !task.isStopped() && ctx.Err() == nil, nil
}

func (m *DownloadManager) reqModelDownload(ctx context.Context, dest string, params map[string]any, progressCB provisioning.ProgressCallback) int64 {
	trimmed := strings.TrimRight(provisioning.RewriteModelScopeLegacyURL(trimField(params, "source_url")), "/")
	hfEndpoint, proxyOrigin, tokenEnv, timeout := trimField(params, "hf_endpoint"), trimField(params, "proxy_origin"), trimField(params, "token_env"), parseTimeoutSeconds(params["timeout_seconds"])
	source := must(provisioning.ParseResolvableSourceWithEndpoint(trimmed, trimField(params, "model_kind"), hfEndpoint))
	pinnedURL := trimmed
	if !(len(source.Ref) == 40 && isHexString(source.Ref)) {
		resolved := must(provisioning.ResolveModelURL(ctx, provisioning.ModelResolveOptions{
			URL: trimmed, Kind: source.Kind, TokenEnv: tokenEnv, Timeout: timeout, ProxyOrigin: proxyOrigin, HFEndpoint: hfEndpoint, Client: m.httpClient,
		}))
		if pinnedURL = stringField(resolved, "pinned_url"); pinnedURL == "" {
			check(provisioning.NewPrepError("model_resolve_failed", 2, provisioning.FailureDetails("resolve", "upstream_http_error")))
		}
	}
	var companions []provisioning.ModelCompanionSpec
	if raw := params["companions"]; raw != nil {
		if enc, mErr := json.Marshal(raw); mErr != nil || json.Unmarshal(enc, &companions) != nil {
			check(provisioning.NewPrepError("invalid_model_source", 2, nil))
		}
	}
	expectedSHA := strings.ToLower(trimField(params, "expected_sha256"))
	details := must(provisioning.AcquireModel(ctx, provisioning.ModelAcquireOptions{
		Source: pinnedURL, OutDir: dest, Kind: source.Kind, TokenEnv: tokenEnv, Timeout: timeout, ProxyOrigin: proxyOrigin,
		HFEndpoint: hfEndpoint, Resume: boolField(params, "resume"), RequirePinned: true, ExpectedSHA256: pick(len(expectedSHA) == 64 && isHexString(expectedSHA), expectedSHA, ""),
		Companions: companions, OnProgress: progressCB, Client: m.httpClient,
	}))
	if expectedSHA != "" && strings.ToLower(trimField(details, "sha256")) != expectedSHA && strings.ToLower(trimField(details, "primary_sha256")) != expectedSHA {
		check(provisioning.NewPrepError("checksum_mismatch", 2, nil))
	}
	b, _ := jsonNumberFloat(details["bytes"])
	return int64(b)
}

func mapProvisioningDownloadError(err error, mode string) map[string]any {
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		cause, code, msg := trimField(prep.Details, "failure_cause"), cmp.Or(prep.Reason, "download_failed"), cmp.Or(prep.Reason, "download_failed")
		if mode == "managed_venv" {
			code, msg = pick(code == "invalid_input" || code == "invalid_proxy_origin", "download_failed", cmp.Or(code, "engine_install_failed")), cmp.Or(cause, prep.Reason)
		} else if mode == "binary" {
			code, msg = cmp.Or(cause, "engine_install_failed"), cmp.Or(prep.Reason, "engine_install_failed")
		}
		payload, safe := errMap(code, msg), map[string]any{}
		setNonEmpty(safe, "failure_stage", stringField(prep.Details, "failure_stage"))
		setNonEmpty(safe, "failure_cause", stringField(prep.Details, "failure_cause"))
		if len(safe) > 0 {
			payload["details"] = safe
		}
		return payload
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok {
		return errMap("invalid_params", ce.Error())
	}
	return pick(errors.Is(err, context.Canceled), errMap("cancelled", "cancelled"), errMap("download_failed", err.Error()))
}
