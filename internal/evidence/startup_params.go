package evidence

import (
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/flagparse"
)

// StartupParametersDefinition identifies the structured startup parameter verification payload.
const StartupParametersDefinition = "startup-parameters.v1"

const (
	startupLogHeadBytes    = 64 * 1024
	startupLogTailBytes    = 16 * 1024
	startupLogTruncatedSep = flagparse.StartupLogTruncatedSep
)

type observedStartupParam struct {
	value  string
	source string
	full   bool // true when gpu_layers offloaded N/N (all layers on GPU)
}

// ReadStartupLogExcerpt reads a bounded head+tail slice of an engine startup log file.
func ReadStartupLogExcerpt(path string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return "", false
	}
	size := info.Size()
	if size <= 0 {
		return "", false
	}
	limit := int64(startupLogHeadBytes + startupLogTailBytes)
	if size <= limit {
		buf, rErr := io.ReadAll(io.LimitReader(f, limit))
		if rErr != nil {
			return "", false
		}
		return string(buf), len(buf) > 0
	}
	head := make([]byte, startupLogHeadBytes)
	hn, _ := io.ReadFull(f, head)
	tail := make([]byte, startupLogTailBytes)
	tn, _ := f.ReadAt(tail, size-startupLogTailBytes)
	return string(head[:hn]) + startupLogTruncatedSep + string(tail[:tn]), hn+tn > 0
}

// VerifyStartupParameters cross-checks declared startup parameters against live HTTP
// capability payloads and the redacted startup log excerpt.
func VerifyStartupParameters(cfg map[string]any, capabilities map[string]any, rawLog string) map[string]any {
	eng, _ := asMap(cfg["engine"])
	cond, _ := asMap(cfg["conditions"])
	family, _ := eng["family"].(string)
	args, _ := stringSliceField(eng, "startup_args")
	expectedCtx, hasCtx := asInt64(cond["context_size"])

	requested := extractRequestedStartupParams(family, eng, args, expectedCtx, hasCtx)
	observed := map[string]observedStartupParam{}
	hasDraft := requested["draft_model"] != "" || strings.Contains(strings.ToLower(requested["spec_type"]), "draft")
	extractLogObservedParams(family, rawLog, hasDraft, observed)
	extractHTTPObservedParams(family, eng, capabilities, observed)

	allKeysSet := make(map[string]struct{}, len(requested)+len(observed))
	for k := range requested {
		allKeysSet[k] = struct{}{}
	}
	for k := range observed {
		allKeysSet[k] = struct{}{}
	}
	keys := make([]string, 0, len(allKeysSet))
	for k := range allKeysSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	paramsOut := make(map[string]any, len(keys))
	verifiedCount, observedCount, mismatchCount, unverifiedCount := 0, 0, 0, 0
	mismatches := make([]any, 0)

	for _, key := range keys {
		reqVal, hasReq := requested[key]
		obs, hasObs := observed[key]
		var reqAny, obsAny, srcAny any
		if hasReq {
			reqAny = reqVal
		}
		if hasObs {
			obsAny = obs.value
			srcAny = obs.source
		}
		status := "unverified"
		switch {
		case hasReq && hasObs:
			if startupParamMatches(family, key, reqVal, obs) {
				status = "verified"
				verifiedCount++
			} else {
				status = "mismatch"
				mismatchCount++
				mismatches = append(mismatches, key)
			}
		case !hasReq && hasObs:
			status = "observed"
			observedCount++
		default:
			unverifiedCount++
		}
		paramsOut[key] = map[string]any{
			"requested": reqAny,
			"observed":  obsAny,
			"source":    srcAny,
			"status":    status,
		}
	}

	return map[string]any{
		"definition":      StartupParametersDefinition,
		"family":          family,
		"has_startup_log": strings.TrimSpace(rawLog) != "",
		"parameters":      paramsOut,
		"summary": map[string]any{
			"verified_count":   verifiedCount,
			"observed_count":   observedCount,
			"mismatch_count":   mismatchCount,
			"unverified_count": unverifiedCount,
			"mismatches":       mismatches,
		},
	}
}

func startupParamMatches(family, key, req string, obs observedStartupParam) bool {
	if key == "flash_attention" {
		rn := flagparse.NormalizeBoolToggle(req)
		on := flagparse.NormalizeBoolToggle(obs.value)
		if rn == "auto" {
			return on == "on" || on == "off" || on == "auto"
		}
		return rn == on
	}
	if key == "no_cache" || key == "vision" {
		return flagparse.NormalizeBoolToggle(req) == flagparse.NormalizeBoolToggle(obs.value)
	}
	if drv, ok := engine.Lookup(family); ok {
		if matcher, ok := drv.(engine.StartupParamMatcher); ok {
			if matched, handled := matcher.MatchStartupParam(key, req, engine.ObservedParam{
				Value:  obs.value,
				Source: obs.source,
				Full:   obs.full,
			}); handled {
				return matched
			}
		}
	}
	if key == "gpu_memory_utilization" {
		rf, err1 := strconv.ParseFloat(strings.TrimSpace(req), 64)
		of, err2 := strconv.ParseFloat(strings.TrimSpace(obs.value), 64)
		if err1 == nil && err2 == nil {
			return math.Abs(rf-of) < 1e-6
		}
	}
	return strings.EqualFold(strings.TrimSpace(req), strings.TrimSpace(obs.value))
}
