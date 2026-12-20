package ninfer

import (
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/flagparse"
)

var (
	reKVDtype = regexp.MustCompile(`(?i)\bkv[_-]dtype\s*[=:]\s*([A-Za-z0-9_.-]+)`)
	reMaxCtx  = regexp.MustCompile(`(?i)\bmax[_-]context\s*[=:]\s*(\d+)`)
	reDraft   = regexp.MustCompile(`(?i)\bdraft[_-]tokens\s*[=:]\s*(\d+)`)
)

func (*Driver) ExtractRequestedParams(in engine.RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	flagparse.ExtractFlagTable(in.Args, map[string][]string{
		"context_size": {"--max-context"},
		"kv_dtype":     {"--kv-dtype"},
		"draft_tokens": {"--draft-tokens"},
	}, nil, nil, out)
	return out
}

func (*Driver) ExtractHTTPObservedParams(_ engine.HTTPObservedInput) map[string]engine.ObservedParam {
	return map[string]engine.ObservedParam{}
}

func (*Driver) ExtractLogObservedParams(in engine.LogObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	setLog := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			out[key] = engine.ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	if m := flagparse.LastSubmatch(reMaxCtx, in.RawLog); m != "" {
		setLog("context_size", m)
	}
	if m := flagparse.LastSubmatch(reKVDtype, in.RawLog); m != "" {
		setLog("kv_dtype", strings.ToLower(m))
	}
	if m := flagparse.LastSubmatch(reDraft, in.RawLog); m != "" {
		setLog("draft_tokens", m)
	}
	return out
}
