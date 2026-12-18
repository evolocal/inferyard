package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
	"math"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
)

var (
	initWorkspace           = provisioning.InitWorkspace
	resolveModelURL         = provisioning.ResolveModelURLTyped
	acquireModel            = provisioning.AcquireModel
	acquireEngine           = provisioning.AcquireEngine
	prepareEngine           = provisioning.PrepareEngine
	prepareStrata           = provisioning.PrepareStrata
	preparePolystrata       = provisioning.PreparePolystrata
	preparePolystrataMocked = false
	acquirePolystrataModel  = provisioning.AcquirePolystrataModel
)

func SetTestInitWorkspace(fn func(context.Context, provisioning.InitWorkspaceOptions) (map[string]any, error)) func() {
	prev := initWorkspace
	initWorkspace = fn
	return func() { initWorkspace = prev }
}

func SetTestResolveModelURL(fn func(context.Context, provisioning.ModelResolveOptions) (provisioning.ModelResolve, error)) func() {
	prev := resolveModelURL
	resolveModelURL = fn
	return func() { resolveModelURL = prev }
}

func SetTestAcquireModel(fn func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error)) func() {
	prev := acquireModel
	acquireModel = fn
	return func() { acquireModel = prev }
}

func SetTestAcquireEngine(fn func(context.Context, provisioning.EngineAcquireOptions) (map[string]any, error)) func() {
	prev := acquireEngine
	acquireEngine = fn
	return func() { acquireEngine = prev }
}

func SetTestPrepareEngine(fn func(context.Context, provisioning.EnginePrepareOptions) (map[string]any, error)) func() {
	prev := prepareEngine
	prepareEngine = fn
	return func() { prepareEngine = prev }
}

func SetTestPrepareStrata(fn func(context.Context, provisioning.StrataPrepareOptions) (map[string]any, error)) func() {
	prev := prepareStrata
	prepareStrata = fn
	return func() { prepareStrata = prev }
}

func SetTestPreparePolystrata(fn func(context.Context, provisioning.PolystrataPrepareOptions) (map[string]any, error)) func() {
	prev, prevMocked := preparePolystrata, preparePolystrataMocked
	preparePolystrata, preparePolystrataMocked = fn, true
	return func() { preparePolystrata, preparePolystrataMocked = prev, prevMocked }
}

func SetTestAcquirePolystrataModel(fn func(context.Context, provisioning.PolystrataModelAcquireOptions) (map[string]any, error)) func() {
	prev := acquirePolystrataModel
	acquirePolystrataModel = fn
	return func() { acquirePolystrataModel = prev }
}

func runProvisioningTyped[T any](s *Service, ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if !s.beginExec() {
		return zero, context.Canceled
	}
	defer s.execWG.Done()
	if ctx == nil {
		ctx = cmp.Or[context.Context](s.ctx, context.Background())
	}
	return fn(ctx)
}

func (s *Service) runProvisioning(ctx context.Context, fn func(context.Context) (map[string]any, error)) (map[string]any, error) {
	return runProvisioningTyped(s, ctx, fn)
}

func isProvisioningCancelled(ctx context.Context, err error) bool {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return true
	}
	var prep *provisioning.PreparationError
	return errors.As(err, &prep) && prep.Code == inferyard.ExitCancelled
}

func isProvisioningIOError(err error) bool {
	var pathErr *os.PathError
	var linkErr *os.LinkError
	var sysErr *os.SyscallError
	return errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &sysErr) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist)
}

func provisioningInt64(raw any) (int64, bool) {
	switch v := raw.(type) {
	case int64:
		return v, true
	case *int64:
		if v != nil {
			return *v, true
		}
	case int:
		return int64(v), true
	case *int:
		if v != nil {
			return int64(*v), true
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && math.Trunc(v) == v {
			return int64(v), true
		}
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, true
		}
	}
	return 0, false
}

func parseProvisioningBlockerMap(raw map[string]any) (map[string]any, bool) {
	code, _ := raw["code"].(string)
	if strings.TrimSpace(code) == "" {
		return nil, false
	}
	msg, _ := raw["message"].(string)
	entry := map[string]any{"code": code, "message": msg}
	switch fc := raw["fix_command"].(type) {
	case string:
		if strings.TrimSpace(fc) != "" {
			entry["fix_command"] = fc
		}
	case *string:
		if fc != nil && strings.TrimSpace(*fc) != "" {
			entry["fix_command"] = *fc
		}
	}
	if req, ok := provisioningInt64(raw["required_bytes"]); ok {
		entry["required_bytes"] = req
	}
	if free, ok := provisioningInt64(raw["free_bytes"]); ok {
		entry["free_bytes"] = free
	}
	return entry, true
}

func extractProvisioningErrorMeta(details map[string]any) (string, []map[string]any) {
	if len(details) == 0 {
		return "", nil
	}
	logPath, _ := details["log_path"].(string)
	var blockers []map[string]any
	switch raw := details["blockers"].(type) {
	case []map[string]any:
		for _, item := range raw {
			if entry, ok := parseProvisioningBlockerMap(item); ok {
				blockers = append(blockers, entry)
			}
		}
	case []any:
		for _, item := range raw {
			if m, ok := item.(map[string]any); ok {
				if entry, ok := parseProvisioningBlockerMap(m); ok {
					blockers = append(blockers, entry)
				}
			}
		}
	}
	return strings.TrimSpace(logPath), blockers
}

func provisioningPrepErrorToAPI(prep *provisioning.PreparationError) (*ApiError, string) {
	code := "cli_error"
	if prep.Code == 0 || prep.Code == inferyard.ExitBlocked {
		code = "cli_blocked"
	}
	e := Err(code)
	var limits []string
	if r := strings.TrimSpace(prep.Reason); r != "" {
		limits = []string{r}
	}
	populateDirectExecutionError(e, limits, prep.Details)
	logPath, blockers := extractProvisioningErrorMeta(prep.Details)
	if len(blockers) > 0 {
		if e.Details == nil {
			e.Details = map[string]any{}
		}
		e.Details["blockers"] = blockers
	}
	return e, logPath
}

func provisioningErrorToAPI(ctx context.Context, err error) (*ApiError, string) {
	if isProvisioningCancelled(ctx, err) {
		return Err("cancelled"), ""
	}
	if err == nil {
		return Err("internal_error"), ""
	}
	var prep *provisioning.PreparationError
	if errors.As(err, &prep) {
		return provisioningPrepErrorToAPI(prep)
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		e := Err("cli_blocked")
		populateDirectExecutionError(e, []string{"invalid_input"}, map[string]any{"field": ce.Field, "reason": ce.Reason})
		return e, ""
	}
	if isProvisioningIOError(err) {
		e := Err("cli_error")
		e.Limitations = []string{"io_error"}
		return e, ""
	}
	return Err("internal_error"), ""
}

func sanitizeProgressRate(raw *float64) *float64 {
	if raw == nil || math.IsNaN(*raw) || math.IsInf(*raw, 0) || *raw < 0 {
		return nil
	}
	v := *raw
	return &v
}

func sanitizeProgressPercent(raw *float64) *float64 {
	if raw == nil || math.IsNaN(*raw) || math.IsInf(*raw, 0) {
		return nil
	}
	v := max(0.0, min(100.0, *raw))
	return &v
}

func transferProgressFromProvisioning(ev provisioning.TransferProgress) transferProgressLine {
	line := transferProgressLine{
		Event:          cmp.Or(ev.Event, "transfer.progress"),
		Stage:          ev.Stage,
		BytesPerSecond: sanitizeProgressRate(ev.BytesPerSecond),
		Percent:        sanitizeProgressPercent(ev.Percent),
	}
	if ev.DownloadedBytes >= 0 {
		line.DownloadedBytes = ptr(ev.DownloadedBytes)
	}
	if ev.TotalBytes != nil && *ev.TotalBytes > 0 {
		line.TotalBytes = ptr(*ev.TotalBytes)
	}
	if ev.Step != nil && *ev.Step >= 0 {
		line.Step = ptr(*ev.Step)
	}
	if ev.StepTotal != nil && *ev.StepTotal > 0 {
		line.StepTotal = ptr(*ev.StepTotal)
	}
	if ev.Detail != "" {
		line.Detail = ptr(ev.Detail)
	}
	return line
}

func (s *Service) newTransferProgressCallback(d *downloadEntry, streamSeen *atomic.Bool) provisioning.ProgressCallback {
	return func(ev provisioning.TransferProgress) {
		if streamSeen != nil {
			streamSeen.Store(true)
		}
		s.applyTransferProgress(d, transferProgressFromProvisioning(ev))
	}
}

func currentProcessEnvMap() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

func findEnvKey(env map[string]string, target string) (string, bool) {
	if _, ok := env[target]; ok {
		return target, true
	}
	if runtime.GOOS == "windows" {
		for k := range env {
			if strings.EqualFold(k, target) {
				return k, true
			}
		}
	}
	return target, false
}

// hfEndpointOverride pins the resolved Hugging Face endpoint for every download call so an
// ambient HF_ENDPOINT cannot silently override an explicit "use the official source" choice.
func (s *Service) hfEndpointOverride() string {
	endpoint, _ := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	return endpoint
}

func prependEnvPath(env map[string]string, dir string) {
	if dir == "" {
		return
	}
	pathKey, _ := findEnvKey(env, "PATH")
	if cur := env[pathKey]; cur != "" {
		env[pathKey] = dir + string(os.PathListSeparator) + cur
	} else {
		env[pathKey] = dir
	}
}

func (s *Service) polystrataProvisionEnv(uvDir string) map[string]string {
	effEndpoint, effSource := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	env := currentProcessEnvMap()
	if provisioning.IsHFMirrorHost(effEndpoint) {
		provisioning.ScrubHFCredentialEnv(env)
	}
	prependEnvPath(env, uvDir)
	if effSource != HFEndpointSourceEnv {
		k, _ := findEnvKey(env, "HF_ENDPOINT")
		env[k] = effEndpoint
	}
	if effSource != HFEndpointSourceOfficialSetting {
		if k, ok := findEnvKey(env, "HF_HUB_DISABLE_XET"); !ok || strings.TrimSpace(env[k]) == "" {
			env[k] = "1"
		}
	}
	return env
}

// polystrataOfficialRetryEnv builds the child-process environment for a one-shot retry
// against the official Hugging Face endpoint, restoring the credentials that were withheld
// from the mirror attempt.
func (s *Service) polystrataOfficialRetryEnv(uvDir string) map[string]string {
	env := currentProcessEnvMap()
	prependEnvPath(env, uvDir)
	k, _ := findEnvKey(env, "HF_ENDPOINT")
	env[k] = provisioning.DefaultHFEndpoint
	return env
}

// isModelScopeSource reports whether a task explicitly selected ModelScope, which must never
// be silently retried against the Hugging Face mirror fallback.
func isModelScopeSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case DownloadSourceModelScope, "ms":
		return true
	}
	return false
}

// polystrataMirrorRetryEligible reports whether a failed PolyStrata attempt may be retried
// once against the official Hugging Face endpoint. Only the bundled hf-mirror endpoint
// qualifies — a custom HF_ENDPOINT was chosen deliberately — and only when the failure
// happened while downloading the model, never for cancellation, blockers, structured
// non-source errors (e.g. no_space / interrupted / refused), local OS errors, engine-only
// setup, or a task that explicitly asked for ModelScope.
func (s *Service) polystrataMirrorRetryEligible(ctx context.Context, err error, modelSource string, engineOnly bool) bool {
	if err == nil || isProvisioningCancelled(ctx, err) || engineOnly || isModelScopeSource(modelSource) {
		return false
	}
	endpoint, _ := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	if strings.TrimRight(strings.TrimSpace(endpoint), "/") != strings.TrimRight(HFMirrorEndpoint, "/") {
		return false
	}
	var prep *provisioning.PreparationError
	if !errors.As(err, &prep) || prep.Details == nil {
		return false
	}
	switch prep.Reason {
	case "polystrata_setup_failed", "polystrata_setup_timeout":
	default:
		return false
	}
	stage, _ := prep.Details["failure_stage"].(string)
	if stage != "downloading_model" {
		return false
	}
	cause, _ := prep.Details["failure_cause"].(string)
	if cause != "" && cause != "polystrata_setup_failed" && cause != "timeout" {
		return false
	}
	if kind, _ := prep.Details["error_kind"].(string); kind != "" {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "no_space", "interrupted", "refused":
			return false
		}
	}
	if _, hasFree := prep.Details["free_bytes"]; hasFree {
		return false
	}
	if _, hasNeeded := prep.Details["needed_bytes"]; hasNeeded {
		return false
	}
	return true
}

// recordMirrorFallback marks a completed task as having been retried against the official
// Hugging Face source after the mirror attempt failed.
func (s *Service) recordMirrorFallback(d *downloadEntry, from, cause string) {
	if d == nil {
		return
	}
	s.mu.Lock()
	if d.Task.Result == nil {
		d.Task.Result = &DownloadResult{}
	}
	d.Task.Result.MirrorFallback = true
	d.Task.Result.MirrorFallbackFrom = from
	d.Task.Result.MirrorFallbackCause = cause
	s.mu.Unlock()
}

func mirrorFallbackCauseOf(err error) string {
	var prep *provisioning.PreparationError
	if errors.As(err, &prep) {
		if cause, ok := prep.Details["failure_cause"].(string); ok {
			return cause
		}
	}
	return ""
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}
