package omlx

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/flagparse"
)

var (
	reMemoryGuardCLI    = regexp.MustCompile(`(?i)\bmemory guard:\s*(?:on\s*\(\s*tier:\s*([A-Za-z0-9_-]+)\s*\)|(off)\b)`)
	reMemoryGuardServer = regexp.MustCompile(`(?i)\bmemory guard tier:\s*([A-Za-z0-9_-]+)\s*\(\s*guard\s+(on|off)\s*\)`)
	reEnforcerStarted   = regexp.MustCompile(`(?i)process memory enforcer started\s*\([^)\r\n]*\btier\s*=\s*([A-Za-z0-9_-]+)[^)\r\n]*\bceiling\s*=\s*([0-9]+(?:\.[0-9]+)?)\s*(?:Gi?B)\b`)
	reCacheMode         = regexp.MustCompile(`(?i)(?:(no omlx cache|continuous batching,\s*no cache|omlx cache disabled)|(continuous batching\s*\+\s*paged ssd cache|paged ssd cache enabled:|hot-cache-only mode enabled:))`)
	rePagedSSDState     = regexp.MustCompile(`(?i)\bpaged\s+ssd\s+cache:\s*(?:(off)\b|[^\r\n]*?\(max:\s*(?:auto,\s*current\s+limit\s+)?([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]i?B|B))\))`)
	reHotCache          = regexp.MustCompile(`(?i)\bhot\s+cache:\s*([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]i?B|B))\s*\(in-memory\)`)
	reMaxConcurrent     = regexp.MustCompile(`(?i)\bmax[_ ]concurrent[_ ]requests\s*[=:]\s*(\d+)`)
)

func (*Driver) ExtractRequestedParams(in engine.RequestedParamsInput) map[string]string {
	out := map[string]string{}
	flagparse.ExtractFlagTable(in.Args, map[string][]string{
		"max_concurrent_requests":  {"--max-concurrent-requests"},
		"memory_guard":             {"--memory-guard"},
		"memory_guard_gb":          {"--memory-guard-gb"},
		"hot_cache_max_size":       {"--hot-cache-max-size"},
		"paged_ssd_cache_max_size": {"--paged-ssd-cache-max-size"},
		"no_cache":                 {"--no-cache"},
	}, nil, map[string]bool{"--no-cache": true}, out)
	return out
}

func (*Driver) ExtractHTTPObservedParams(in engine.HTTPObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	applyCeilingBytes := func(raw any, source string) {
		n, ok := flagparse.AsInt64(raw)
		if !ok || n < 0 {
			return
		}
		if n == 0 {
			out["memory_guard"] = engine.ObservedParam{Value: "off", Source: source}
			return
		}
		out["memory_guard_gb"] = engine.ObservedParam{Value: flagparse.FormatGiBFromBytes(n), Source: source}
		if prev, exists := out["memory_guard"]; exists && prev.Value == "off" {
			out["memory_guard"] = engine.ObservedParam{Value: "on", Source: source}
		}
	}

	if health := flagparse.DecodeEndpointJSON(in.Endpoints["/health"]); len(health) > 0 {
		if pool, ok := flagparse.AsMap(health["engine_pool"]); ok {
			if rawCeiling, hasCeiling := pool["final_ceiling"]; hasCeiling && rawCeiling != nil {
				applyCeilingBytes(rawCeiling, "http_health")
			}
		}
	}
	if ms := flagparse.DecodeEndpointJSON(in.Endpoints["/v1/models/status"]); len(ms) > 0 {
		if rawCeiling, hasCeiling := ms["final_ceiling"]; hasCeiling && rawCeiling != nil {
			applyCeilingBytes(rawCeiling, "http_models_status")
		}
		if entry := selectModelStatusEntry(ms["models"], in.EngineConfig); len(entry) > 0 {
			if mc, ok := flagparse.AsInt64(entry["max_context_window"]); ok && mc > 0 {
				out["context_size"] = engine.ObservedParam{Value: strconv.FormatInt(mc, 10), Source: "http_models_status"}
			} else if mc, ok := flagparse.AsInt64(entry["model_context_length"]); ok && mc > 0 {
				out["context_size"] = engine.ObservedParam{Value: strconv.FormatInt(mc, 10), Source: "http_models_status"}
			}
		}
	}
	if status := flagparse.DecodeEndpointJSON(in.Endpoints["/api/status"]); len(status) > 0 {
		rawMax, hasMax := status["model_memory_max"]
		if hasMax && rawMax != nil {
			applyCeilingBytes(rawMax, "http_status")
		} else if !hasMax {
			if fmtMax, ok := status["model_memory_max_formatted"].(string); ok {
				trimmed := strings.TrimSpace(fmtMax)
				if strings.EqualFold(trimmed, "unlimited") {
					out["memory_guard"] = engine.ObservedParam{Value: "off", Source: "http_status"}
				} else if b, ok := flagparse.ParseByteSize(trimmed); ok && b > 0 {
					applyCeilingBytes(int64(math.Round(b)), "http_status")
				}
			}
		}
	}
	return out
}

func selectModelStatusEntry(rawModels any, eng map[string]any) map[string]any {
	entries, ok := flagparse.AsSlice(rawModels)
	if !ok || len(entries) == 0 {
		return nil
	}
	served, _ := eng["served_model"].(string)
	served = strings.TrimSpace(served)
	if served != "" {
		for _, raw := range entries {
			if m, mOK := flagparse.AsMap(raw); mOK && m["id"] == served {
				return m
			}
		}
	}
	if len(entries) == 1 {
		m, _ := flagparse.AsMap(entries[0])
		return m
	}
	return nil
}

func (*Driver) ExtractLogObservedParams(in engine.LogObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	rawLog := in.RawLog
	if strings.TrimSpace(rawLog) == "" {
		return out
	}
	setLog := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			out[key] = engine.ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	if matches := reMemoryGuardCLI.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("memory_guard", strings.ToLower(last[1]))
		} else if last[2] != "" {
			setLog("memory_guard", "off")
		}
	}
	if matches := reMemoryGuardServer.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if strings.EqualFold(strings.TrimSpace(last[2]), "off") {
			setLog("memory_guard", "off")
		} else if last[1] != "" {
			setLog("memory_guard", strings.ToLower(last[1]))
		}
	}
	if matches := reEnforcerStarted.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		tier := strings.ToLower(strings.TrimSpace(last[1]))
		ceilingStr := strings.TrimSpace(last[2])
		if ceilVal, err := strconv.ParseFloat(ceilingStr, 64); err == nil {
			if ceilVal <= 0 {
				setLog("memory_guard", "off")
			} else {
				if tier != "" {
					setLog("memory_guard", tier)
				}
				setLog("memory_guard_gb", ceilingStr)
			}
		}
	}
	if matches := reCacheMode.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("no_cache", "on")
		} else if last[2] != "" {
			setLog("no_cache", "off")
		}
	}
	if matches := rePagedSSDState.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("paged_ssd_cache_max_size", "0")
		} else if last[2] != "" {
			setLog("paged_ssd_cache_max_size", strings.ReplaceAll(strings.TrimSpace(last[2]), " ", ""))
		}
	}
	if m := flagparse.LastSubmatch(reHotCache, rawLog); m != "" {
		setLog("hot_cache_max_size", strings.ReplaceAll(strings.TrimSpace(m), " ", ""))
	}
	if m := flagparse.LastSubmatch(reMaxConcurrent, rawLog); m != "" {
		setLog("max_concurrent_requests", m)
	}
	return out
}

// MatchStartupParam applies oMLX-specific rounding tolerances for memory guard
// GiB limits and hot/SSD cache byte sizes.
func (*Driver) MatchStartupParam(key, req string, obs engine.ObservedParam) (bool, bool) {
	switch key {
	case "memory_guard_gb":
		rf, ok1 := flagparse.ParseGigabytes(req)
		of, ok2 := flagparse.ParseGigabytes(obs.Value)
		if ok1 && ok2 {
			tol := 0.01
			if obs.Source == "startup_log" {
				// oMLX formats startup ceiling logs with Python ":.1f" GB precision.
				tol = 0.06
			}
			return math.Abs(rf-of) <= tol, true
		}
		return false, false
	case "hot_cache_max_size", "paged_ssd_cache_max_size":
		rb, ok1 := flagparse.ParseByteSize(req)
		ob, ok2 := flagparse.ParseByteSize(obs.Value)
		if ok1 && ok2 {
			if rb == 0 || ob == 0 {
				return rb == ob, true
			}
			if obs.Source == "startup_log" {
				// oMLX formats startup cache sizes with ":.1f" GiB precision.
				return math.Abs(rb-ob) <= 0.06*1024*1024*1024, true
			}
			return math.Abs(rb-ob) <= 1e-6*math.Max(rb, ob), true
		}
		return false, false
	default:
		return false, false
	}
}
