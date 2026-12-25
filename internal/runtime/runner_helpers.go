package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/redaction"
)

func ResolveHostStatePath(statePath string) (string, error) {
	if statePath != "" {
		return statePath, nil
	}
	if dir := os.Getenv(hostLockDirEnv); dir != "" {
		return filepath.Join(dir, hostlock.StateFileName), nil
	}
	return hostlock.ResolveDefaultStatePath()
}

func acquireHostLock(lockPath, statePath string) (*hostlock.Lock, error) {
	switch {
	case lockPath != "" && statePath == "":
		statePath = filepath.Join(filepath.Dir(lockPath), hostlock.StateFileName)
	case statePath != "" && lockPath == "":
		lockPath = filepath.Join(filepath.Dir(statePath), hostlock.LockFileName)
	case lockPath == "" && statePath == "":
		if dir := os.Getenv(hostLockDirEnv); dir != "" {
			if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
				if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
					err := &evidence.PreflightError{Code: hostlock.ErrCodeLockUnavailable, Message: mkErr.Error()}
					logRuntimeWarn("runtime_hostlock_failed", nil, err, "lock_dir", dir, "reason", hostlock.ErrCodeLockUnavailable)
					return nil, err
				}
			}
			lockPath, statePath = filepath.Join(dir, hostlock.LockFileName), filepath.Join(dir, hostlock.StateFileName)
		} else {
			var err1, err2 error
			lockPath, err1 = hostlock.ResolveDefaultLockPath()
			statePath, err2 = hostlock.ResolveDefaultStatePath()
			if err := cmp.Or(err1, err2); err != nil {
				logRuntimeWarn("runtime_hostlock_failed", nil, err, "reason", safeErrorCode(err, hostlock.ErrCodeLockUnavailable))
				return nil, err
			}
		}
	}
	lock, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		logRuntimeWarn("runtime_hostlock_failed", nil, err, "lock_path", lockPath, "state_path", statePath, "reason", safeErrorCode(err, hostlock.ErrCodeLockUnavailable))
		return nil, err
	}
	return lock, nil
}

func markLockDirty(lock *hostlock.Lock, cfg M, runID, reqID, kind string) error {
	u, pid, ticks := endpointProc(cfg)
	_, err := lock.MarkDirty(runID, u, pid, ticks, reqID, kind)
	return err
}

func safeErrorCode(err error, fallback string) string {
	if err == nil {
		return fallback
	}
	if pe, ok := errors.AsType[*evidence.PreflightError](err); ok && pe.Code != "" {
		return pe.Code
	}
	if hl, ok := errors.AsType[*hostlock.Error](err); ok && hl.Code != "" {
		return hl.Code
	}
	if ev, ok := errors.AsType[*evidence.EvidenceError](err); ok && ev.Code != "" {
		return ev.Code
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok && ce.Reason != "" {
		return ce.Reason
	}
	return pick(errors.Is(err, context.Canceled), "user_cancelled", fallback)
}

func mapTopLevelError(err error) RunResult {
	if err == nil {
		return RunResult{Status: "finished", Completeness: "complete", Limitations: []string{}, Details: M{}}
	}
	mk := func(code int, status, lim, stderr string, details M) RunResult {
		res := RunResult{ExitCode: code, Status: status, Completeness: "incomplete", Limitations: []string{lim}, Details: firstMap(details, M{}), Stderr: stderr}
		logRuntimeRunFailed(err, res)
		return res
	}
	if ufe, ok := errors.AsType[*evidence.UnsupportedFormatError](err); ok {
		return mk(2, "blocked", "unsupported_format", "unsupported_format; use the original project for historical data\n", M{"artifact": ufe.Artifact, "saved_version": ufe.SavedVersion, "supported_versions": pick[any](len(ufe.SupportedLabels) > 0, ufe.SupportedLabels, ufe.SupportedVersions)})
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok {
		return mk(2, "blocked", "invalid_input", redaction.RedactSensitiveText(ce.Error())+"\n", M{"field": ce.Field, "reason": redaction.RedactSensitiveText(ce.Reason)})
	}
	if pe, ok := errors.AsType[*evidence.PreflightError](err); ok {
		lim := cmp.Or(pe.Code, "preflight_blocked")
		return mk(2, "blocked", lim, pick(lim == "windows_phase2_live_not_supported", "Windows live experiments are not supported yet\n", "preflight blocked; verify configuration, identity and service readiness\n"), diagnosticDetails(lim, cmp.Or(pe.Message, pe.Error())))
	}
	if hl, ok := errors.AsType[*hostlock.Error](err); ok {
		lim := cmp.Or(hl.Code, "preflight_blocked")
		return mk(2, "blocked", lim, "preflight blocked; verify configuration, identity and service readiness\n", diagnosticDetails(lim, cmp.Or(hl.Message, hl.Error())))
	}
	if ev, ok := errors.AsType[*evidence.EvidenceError](err); ok {
		lim := cmp.Or(ev.Code, "evidence_error")
		return mk(4, "error", lim, "evidence integrity or storage error\n", diagnosticDetails(lim, cmp.Or(ev.Message, ev.Error())))
	}
	if errors.Is(err, context.Canceled) {
		return mk(130, "interrupted", "cancelled", "cancelled\n", nil)
	}
	if _, ok := errors.AsType[*os.PathError](err); ok || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return mk(4, "error", "io_error", "local input/output error; check file accessibility\n", diagnosticDetails("io_error", err.Error()))
	}
	return mk(4, "error", "tool_internal_error", strings.TrimSpace(redaction.RedactSensitiveText(err.Error()))+"\n", diagnosticDetails("tool_internal_error", err.Error()))
}

func hasUnscorableRequest(reqs []M) bool {
	return slices.ContainsFunc(reqs, func(req M) bool {
		return asString(req["quality_state"]) == "unscorable" || asString(asMap(req["score"])["quality_state"]) == "unscorable"
	})
}

func backendDetailsFromRunDir(runPath string) M {
	raw, err := os.ReadFile(evidence.JoinRaw(runPath, "inputs.json"))
	var inputs M
	if runPath == "" || err != nil || json.Unmarshal(raw, &inputs) != nil {
		return nil
	}
	cfg := firstMap(asMap(asMap(asMap(inputs["documents"])["config"])["payload"]), asMap(inputs["config"]))
	lower := strings.ToLower(strings.TrimSpace(asString(asMap(cfg["engine"])["backend"])))
	if lower == "" {
		return nil
	}
	for _, exact := range []bool{true, false} {
		if i := slices.IndexFunc(backendLabels, func(it [2]string) bool {
			return (exact && lower == it[0]) || (!exact && strings.Contains(lower, it[0]))
		}); i >= 0 {
			return M{"compute_backend": lower, "compute_backend_label": backendLabels[i][1]}
		}
	}
	return M{"compute_backend": lower, "compute_backend_label": lower}
}

func replaceStartupArgsExpected(args []string, replacements, expected map[string]string) []string {
	res := slices.Clone(args)
	for i, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		rep, ok := replacements[opt]
		if !ok || (!hasEq && i+1 >= len(args)) {
			continue
		}
		if exp, hasExp := expected[opt]; hasExp && pick(hasEq, inline, args[min(i+1, len(args)-1)]) != exp {
			continue
		}
		res[pick(hasEq, i, i+1)] = pick(hasEq, opt+"="+rep, rep)
	}
	return res
}

func planDigestOrHash(plan M) string {
	if sha := asString(plan["plan_sha256"]); sha != "" {
		return sha
	}
	if raw, err := canonicaljson.MarshalCompact(plan); err == nil {
		return evidence.SHA256Bytes(raw)
	}
	return ""
}

type errGate struct{ err error }

func (g *errGate) do(fn func() error) {
	if g.err == nil {
		g.err = fn()
	}
}
func (g *errGate) obs(j *evidence.TrialJournal, k, s, id string, v M) {
	if g.err == nil {
		g.err = j.Observe(k, s, id, v)
	}
}
func (g *errGate) ev(j *evidence.TrialJournal, t, p, id string, d M, ns *int64) {
	if g.err == nil {
		g.err = appendJournalEvent(j, t, p, id, d, ns)
	}
}

func findByKey(items []M, key, val string) M {
	if i := slices.IndexFunc(items, func(m M) bool { return asString(m[key]) == val }); i >= 0 {
		return items[i]
	}
	return nil
}

func firstMap(ms ...M) M {
	for _, m := range ms {
		if m != nil {
			return m
		}
	}
	return nil
}

func casesByID(bundle M) map[string]M {
	cases := asMapSlice(bundle["cases"])
	out := make(map[string]M, len(cases))
	for _, c := range cases {
		out[asString(c["case_id"])] = c
	}
	return out
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}

func preflightErr(code string) error  { return &evidence.PreflightError{Code: code} }
func strPtrNonEmpty(s string) *string { return pick(s != "", &s, (*string)(nil)) }
func asMap(v any) M                   { m, _ := v.(M); return m }
func asString(v any) string           { s, _ := v.(string); return s }
func asBool(v any) bool               { b, _ := v.(bool); return b }
func statusFromCode(code int) string {
	return pick(code == 0, "finished", pick(code == 130, "interrupted", pick(code == 2, "blocked", "error")))
}
func durationFromSeconds(s float64) time.Duration {
	return pick(s > 0, time.Duration(s*float64(time.Second)), time.Duration(0))
}
func isErr[E error](err error) bool { _, ok := errors.AsType[E](err); return ok }
func wrapPreflight(err error, code string) error {
	return pick(isErr[*evidence.PreflightError](err), err, error(&evidence.PreflightError{Code: code, Message: err.Error()}))
}

func endpointProc(cfg M) (string, int64, int64) {
	ep := asMap(cfg["endpoint"])
	pid, _ := strictInt64(ep["server_pid"])
	ticks, _ := strictInt64(ep["process_start_ticks"])
	return asString(ep["url"]), pid, ticks
}

func stringSliceToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func strictInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint64:
		return int64(x), x <= math.MaxInt64
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case float64:
		return int64(x), !math.IsNaN(x) && !math.IsInf(x, 0) && x == math.Trunc(x) && x >= math.MinInt64 && x <= math.MaxInt64
	}
	return 0, false
}

func optInt64Ptr(m M, key string) *int64 {
	if v, ok := strictInt64(m[key]); ok {
		return &v
	}
	return nil
}

func asFloat64(v any) (float64, bool) {
	if n, ok := strictInt64(v); ok {
		return float64(n), true
	}
	switch x := v.(type) {
	case float32:
		f := float64(x)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func sliceOf[T any](v any) []T {
	if s, ok := v.([]T); ok {
		return slices.Clone(s)
	}
	items, _ := v.([]any)
	out := make([]T, 0, len(items))
	for _, it := range items {
		if x, ok := it.(T); ok {
			out = append(out, x)
		}
	}
	return out
}

func toStringSlice(v any) []string { return sliceOf[string](v) }
func asMapSlice(v any) []M         { return sliceOf[M](v) }

func deepCopyAny(v any) any {
	switch x := v.(type) {
	case M:
		out := make(M, len(x))
		for k, val := range x {
			out[k] = deepCopyAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = deepCopyAny(val)
		}
		return out
	case []string:
		return slices.Clone(x)
	case []M:
		out := make([]M, len(x))
		for i, val := range x {
			out[i], _ = deepCopyAny(val).(M)
		}
		return out
	}
	return v
}

func compactCopyMap(m M) M { cp, _ := deepCopyAny(m).(M); return pick(cp != nil, cp, M{}) }
func hasDup(ss []string) bool {
	return len(slices.Compact(slices.Sorted(slices.Values(ss)))) != len(ss)
}
