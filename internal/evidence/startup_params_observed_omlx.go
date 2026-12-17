package evidence

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	reOMLXMemoryGuardCLI    = regexp.MustCompile(`(?i)\bmemory guard:\s*(?:on\s*\(\s*tier:\s*([A-Za-z0-9_-]+)\s*\)|(off)\b)`)
	reOMLXMemoryGuardServer = regexp.MustCompile(`(?i)\bmemory guard tier:\s*([A-Za-z0-9_-]+)\s*\(\s*guard\s+(on|off)\s*\)`)
	reOMLXEnforcerStarted   = regexp.MustCompile(`(?i)process memory enforcer started\s*\([^)\r\n]*\btier\s*=\s*([A-Za-z0-9_-]+)[^)\r\n]*\bceiling\s*=\s*([0-9]+(?:\.[0-9]+)?)\s*(?:Gi?B)\b`)
	reOMLXCacheMode         = regexp.MustCompile(`(?i)(?:(no omlx cache|continuous batching,\s*no cache|omlx cache disabled)|(continuous batching\s*\+\s*paged ssd cache|paged ssd cache enabled:|hot-cache-only mode enabled:))`)
	reOMLXPagedSSDState     = regexp.MustCompile(`(?i)\bpaged\s+ssd\s+cache:\s*(?:(off)\b|[^\r\n]*?\(max:\s*(?:auto,\s*current\s+limit\s+)?([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]i?B|B))\))`)
	reOMLXHotCache          = regexp.MustCompile(`(?i)\bhot\s+cache:\s*([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]i?B|B))\s*\(in-memory\)`)
	reOMLXMaxConcurrent     = regexp.MustCompile(`(?i)\bmax[_ ]concurrent[_ ]requests\s*[=:]\s*(\d+)`)
)

func extractOMLXHTTPObservedParams(
	eng map[string]any,
	endpoints map[string]any,
	out map[string]observedStartupParam,
) {
	applyCeilingBytes := func(raw any, source string) {
		n, ok := asInt64(raw)
		if !ok || n < 0 {
			return
		}
		if n == 0 {
			out["memory_guard"] = observedStartupParam{value: "off", source: source}
			return
		}
		out["memory_guard_gb"] = observedStartupParam{value: formatGiBFromBytes(n), source: source}
		if prev, exists := out["memory_guard"]; exists && prev.value == "off" {
			out["memory_guard"] = observedStartupParam{value: "on", source: source}
		}
	}

	if health := decodeEndpointJSON(endpoints["/health"]); len(health) > 0 {
		if pool, ok := asMap(health["engine_pool"]); ok {
			if rawCeiling, hasCeiling := pool["final_ceiling"]; hasCeiling && rawCeiling != nil {
				applyCeilingBytes(rawCeiling, "http_health")
			}
		}
	}

	if ms := decodeEndpointJSON(endpoints["/v1/models/status"]); len(ms) > 0 {
		if rawCeiling, hasCeiling := ms["final_ceiling"]; hasCeiling && rawCeiling != nil {
			applyCeilingBytes(rawCeiling, "http_models_status")
		}
		if entry := selectOMLXModelStatusEntry(ms["models"], eng); len(entry) > 0 {
			if mc, ok := asInt64(entry["max_context_window"]); ok && mc > 0 {
				out["context_size"] = observedStartupParam{value: strconv.FormatInt(mc, 10), source: "http_models_status"}
			} else if mc, ok := asInt64(entry["model_context_length"]); ok && mc > 0 {
				out["context_size"] = observedStartupParam{value: strconv.FormatInt(mc, 10), source: "http_models_status"}
			}
		}
	}

	if status := decodeEndpointJSON(endpoints["/api/status"]); len(status) > 0 {
		rawMax, hasMax := status["model_memory_max"]
		if hasMax && rawMax != nil {
			applyCeilingBytes(rawMax, "http_status")
		} else if !hasMax {
			if fmtMax, ok := status["model_memory_max_formatted"].(string); ok {
				trimmed := strings.TrimSpace(fmtMax)
				if strings.EqualFold(trimmed, "unlimited") {
					out["memory_guard"] = observedStartupParam{value: "off", source: "http_status"}
				} else if bytes, ok := parseByteSize(trimmed); ok && bytes > 0 {
					applyCeilingBytes(int64(math.Round(bytes)), "http_status")
				}
			}
		}
	}
}

func selectOMLXModelStatusEntry(rawModels any, eng map[string]any) map[string]any {
	entries, ok := asSlice(rawModels)
	if !ok || len(entries) == 0 {
		return nil
	}
	served, _ := eng["served_model"].(string)
	served = strings.TrimSpace(served)
	if served != "" {
		for _, raw := range entries {
			if m, mOK := asMap(raw); mOK && m["id"] == served {
				return m
			}
		}
	}
	if len(entries) == 1 {
		m, _ := asMap(entries[0])
		return m
	}
	return nil
}

func extractOMLXLogParams(rawLog string, setLog func(key, val string)) {
	if matches := reOMLXMemoryGuardCLI.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("memory_guard", strings.ToLower(last[1]))
		} else if last[2] != "" {
			setLog("memory_guard", "off")
		}
	}
	if matches := reOMLXMemoryGuardServer.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if strings.EqualFold(strings.TrimSpace(last[2]), "off") {
			setLog("memory_guard", "off")
		} else if last[1] != "" {
			setLog("memory_guard", strings.ToLower(last[1]))
		}
	}
	if matches := reOMLXEnforcerStarted.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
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
	if matches := reOMLXCacheMode.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("no_cache", "on")
		} else if last[2] != "" {
			setLog("no_cache", "off")
		}
	}
	if matches := reOMLXPagedSSDState.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("paged_ssd_cache_max_size", "0")
		} else if last[2] != "" {
			setLog("paged_ssd_cache_max_size", strings.ReplaceAll(strings.TrimSpace(last[2]), " ", ""))
		}
	}
	if m := lastSubmatch(reOMLXHotCache, rawLog); m != "" {
		setLog("hot_cache_max_size", strings.ReplaceAll(strings.TrimSpace(m), " ", ""))
	}
	if m := lastSubmatch(reOMLXMaxConcurrent, rawLog); m != "" {
		setLog("max_concurrent_requests", m)
	}
}
