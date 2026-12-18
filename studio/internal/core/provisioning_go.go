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

func (s *Service) hfEndpointOverride() string {
	if s.UseHFMirror() {
		return HFMirrorEndpoint
	}
	return ""
}

func (s *Service) polystrataProvisionEnv(uvDir string) map[string]string {
	useMirror := s.UseHFMirror()
	effEndpoint, effSource := EffectiveHFEndpointInfo(useMirror)
	hasMirrorEndpoint := useMirror || (effSource == HFEndpointSourceEnv && effEndpoint != provisioning.DefaultHFEndpoint)
	if uvDir == "" && !hasMirrorEndpoint {
		return nil
	}
	env := currentProcessEnvMap()
	if uvDir != "" {
		pathKey, _ := findEnvKey(env, "PATH")
		if cur := env[pathKey]; cur != "" {
			env[pathKey] = uvDir + string(os.PathListSeparator) + cur
		} else {
			env[pathKey] = uvDir
		}
	}
	if useMirror {
		k, _ := findEnvKey(env, "HF_ENDPOINT")
		env[k] = HFMirrorEndpoint
	}
	if hasMirrorEndpoint {
		if k, ok := findEnvKey(env, "HF_HUB_DISABLE_XET"); !ok || strings.TrimSpace(env[k]) == "" {
			env[k] = "1"
		}
	}
	return env
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}
