package remotenode

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/internal/logging"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func dedupe[T comparable](items []T) []T {
	seen, out := make(map[T]struct{}, len(items)), make([]T, 0, len(items))
	for _, item := range items {
		if _, dup := seen[item]; !dup {
			seen[item], out = struct{}{}, append(out, item)
		}
	}
	return out
}

func mapSlice[A, B any](in []A, fn func(A) B) []B {
	out := make([]B, len(in))
	for i, item := range in {
		out[i] = fn(item)
	}
	return out
}

func coerceStrings(raw any) []string                     { list, _ := extractStringSlice(raw); return list }
func stringField(m map[string]any, key string) string    { s, _ := m[key].(string); return s }
func trimField(m map[string]any, key string) string      { return strings.TrimSpace(stringField(m, key)) }
func boolField(m map[string]any, key string) bool        { b, _ := m[key].(bool); return b }
func subMap(m map[string]any, key string) map[string]any { v, _ := m[key].(map[string]any); return v }
func setNonEmpty(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}
func firstNonEmptyString(values ...any) string {
	for _, val := range values {
		if s, ok := val.(string); ok && s != "" {
			return s
		}
	}
	return ""
}
func firstTrimmed(values ...any) string { return strings.TrimSpace(firstNonEmptyString(values...)) }
func firstOr(s []string, fallback string) string {
	if len(s) > 0 && s[0] != "" {
		return s[0]
	}
	return fallback
}

func extractStringSlice(raw any) ([]string, bool) {
	if s, ok := raw.([]string); ok {
		return slices.Clone(s), true
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(items))
	for i, item := range items {
		if s, ok := item.(string); !ok {
			return nil, false
		} else {
			out[i] = s
		}
	}
	return out, true
}

func extractAnyMapSlice(raw any) []map[string]any {
	if s, ok := raw.([]map[string]any); ok {
		return s
	}
	items, _ := raw.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func jsonNumberFloat(raw any) (float64, bool) {
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case float32:
		return float64(v), true
	}
	n, ok := jsonNumberInt(raw)
	return float64(n), ok
}

func jsonNumberInt64(raw any) (int64, bool) {
	switch v := raw.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil && !strings.ContainsAny(v.String(), ".eE")
	case int:
		return int64(v), true
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case uint64:
		return int64(v), v <= math.MaxInt64
	}
	return 0, false
}

func jsonNumberInt(raw any) (int, bool) {
	n, ok := jsonNumberInt64(raw)
	return int(n), ok && n >= math.MinInt && n <= math.MaxInt
}

func extractOptionalInt(raw any) *int {
	if v, ok := jsonNumberInt(raw); raw != nil && ok {
		return &v
	}
	return nil
}

func reqStringSliceParam(params map[string]any, key string) ([]string, bool) {
	rawVal, present := params[key]
	if !present {
		return nil, false
	}
	out, ok := extractStringSlice(rawVal)
	assertRPC(ok, "", key+" must be a list of strings")
	return out, true
}

func reqBoolParam(params map[string]any, key, errMsg string) bool {
	if raw := params[key]; raw != nil {
		b, ok := raw.(bool)
		assertRPC(ok, "", errMsg)
		return b
	}
	return false
}

func reqIntParam(params map[string]any, key string, minVal, maxVal int, errMsg string) *int {
	if raw := params[key]; raw != nil {
		v, ok := jsonNumberInt(raw)
		assertRPC(ok && v >= minVal && (maxVal == 0 || v <= maxVal), "", errMsg)
		return &v
	}
	return nil
}

func reqProxyOrigin(params map[string]any, keys []string, allowEmpty bool, errMsg string) string {
	for _, k := range keys {
		if raw := params[k]; raw != nil {
			if allowEmpty && raw == "" {
				return ""
			}
			s, ok := raw.(string)
			norm, err := provisioning.ValidateProxyOrigin(s)
			assertRPC(ok && err == nil, "", errMsg)
			return norm
		}
	}
	return ""
}

func reqStringParams(params map[string]any, keys []string, rejectNul bool) {
	for _, k := range keys {
		if raw, exists := params[k]; exists && (raw != nil || rejectNul) {
			s, ok := raw.(string)
			assertRPC(ok && (!rejectNul || !strings.ContainsRune(s, 0)), "", k+" must be a string")
		}
	}
}

// Package-internal bailout helpers for linear error/RPC pipelines (stdlib encoding/json pattern).
type bail struct{ err error }

func check(err error) {
	if err != nil {
		panic(bail{err})
	}
}
func must[T any](v T, err error) T { check(err); return v }
func mustErr(cond bool, msg string) {
	if !cond {
		panic(bail{errors.New(msg)})
	}
}
func checkRPC(err *remote.RPCError) {
	if err != nil {
		panic(bail{err})
	}
}
func checkRPCMsg(err *remote.RPCError) {
	if err != nil {
		panic(bail{errors.New(err.Message)})
	}
}
func checkCtxRPC(ctx context.Context) {
	if ctx != nil && ctx.Err() != nil {
		checkRPC(cancelledRPCError())
	}
}
func mustRPC[T any](v T, err *remote.RPCError) T { checkRPC(err); return v }
func assertRPC(cond bool, code, msg string) {
	if !cond {
		panic(bail{rpcErr(cmp.Or(code, "invalid_params"), msg)})
	}
}
func catchErr(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(bail); ok {
				err = b.err
				return
			}
			panic(r)
		}
	}()
	fn()
	return nil
}
func catchVal[T any](fn func() T) (v T, err error) { err = catchErr(func() { v = fn() }); return }
func catchRPC[T any](fn func() T) (v T, err *remote.RPCError) {
	return catchRPCLogged(logging.Component("remotenode"), "", "", fn)
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func deref[T any](p *T) (z T) {
	if p != nil {
		return *p
	}
	return z
}
func callIf(fn func()) {
	if fn != nil {
		fn()
	}
}
func withLock(mu sync.Locker, fn func())               { mu.Lock(); defer mu.Unlock(); fn() }
func withLockVal[T any](mu sync.Locker, fn func() T) T { mu.Lock(); defer mu.Unlock(); return fn() }
func cloneMapShallow(src map[string]any) map[string]any {
	return pick(src == nil, map[string]any{}, maps.Clone(src))
}
func errMap(code, msg string) map[string]any { return map[string]any{"code": code, "message": msg} }
func jobErrMap(code, msg string, lims []string) map[string]any {
	return map[string]any{"code": code, "message": msg, "limitations": pick(lims != nil, lims, []string{})}
}
func nullableString(s string) any                 { return pick[any](s == "", nil, s) }
func nowRFC3339() string                          { return time.Now().UTC().Format(time.RFC3339) }
func ctxOrBg(ctx context.Context) context.Context { return cmp.Or(ctx, context.Background()) }
func rpcErr(code, msg string) *remote.RPCError    { return &remote.RPCError{Code: code, Message: msg} }
func rpcErrInvalid(msg string) *remote.RPCError   { return rpcErr("invalid_params", msg) }
func rpcErrFailed(msg string) *remote.RPCError    { return rpcErr("operation_failed", msg) }
func cancelledRPCError() *remote.RPCError         { return rpcErr("cancelled", "request cancelled") }
func isActiveServiceStatus(s string) bool {
	return s == "starting" || s == "running" || s == "stopping"
}
func isTerminalServiceStatus(s string) bool { return s == "stopped" || s == "exited" }
func isLoopbackHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1"
}
func randomHexID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("id-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
func emitControlEvent(onEvent func(remote.ControlV2Frame), event string, payload any) {
	if onEvent != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			logging.Component("remotenode").Warn("remotenode_event_marshal_failed", "event", event, "error", err)
			return
		}
		onEvent(remote.ControlV2Frame{Type: remote.ControlV2FrameEvent, Event: event, Data: raw})
	}
}
func spawnStoppable(fn func(stop <-chan struct{})) func() {
	return spawnStoppableLogged(logging.Component("remotenode"), "stoppable", fn)
}
