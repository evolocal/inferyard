package vllm

import (
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/flagparse"
)

var (
	reMaxLen  = regexp.MustCompile(`(?i)\bmax_model_len\s*[=:]\s*(\d+)`)
	reGPUUtil = regexp.MustCompile(`(?i)\bgpu_memory_utilization\s*[=:]\s*([0-9]+(?:\.[0-9]+)?)`)
	reKVDtype = regexp.MustCompile(`(?i)\bkv_cache_dtype\s*[=:]\s*['"]?([A-Za-z0-9_.-]+)['"]?`)
	reTP      = regexp.MustCompile(`(?i)\btensor_parallel_size\s*[=:]\s*(\d+)`)
	reMaxSeqs = regexp.MustCompile(`(?i)\bmax_num_seqs\s*[=:]\s*(\d+)`)
)

func (*Driver) ExtractRequestedParams(in engine.RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	flagparse.ExtractFlagTable(in.Args, map[string][]string{
		"context_size":           {"--max-model-len"},
		"gpu_memory_utilization": {"--gpu-memory-utilization"},
		"kv_cache_dtype":         {"--kv-cache-dtype"},
		"tensor_parallel_size":   {"-tp", "--tensor-parallel-size"},
		"max_num_seqs":           {"--max-num-seqs"},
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
	if m := flagparse.LastSubmatch(reMaxLen, in.RawLog); m != "" {
		setLog("context_size", m)
	}
	if m := flagparse.LastSubmatch(reGPUUtil, in.RawLog); m != "" {
		setLog("gpu_memory_utilization", m)
	}
	if m := flagparse.LastSubmatch(reKVDtype, in.RawLog); m != "" {
		setLog("kv_cache_dtype", strings.ToLower(m))
	}
	if m := flagparse.LastSubmatch(reTP, in.RawLog); m != "" {
		setLog("tensor_parallel_size", m)
	}
	if m := flagparse.LastSubmatch(reMaxSeqs, in.RawLog); m != "" {
		setLog("max_num_seqs", m)
	}
	return out
}
