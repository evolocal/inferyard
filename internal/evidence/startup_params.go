package evidence

import (
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
)

const (
	StartupParametersDefinition = "startup-parameters.v1"
	startupLogHeadBytes         = 64 * 1024
	startupLogTailBytes         = 16 * 1024
)

func ReadStartupLogExcerpt(path string) (string, bool) {
	f, err := os.Open(strings.TrimSpace(path))
	if strings.TrimSpace(path) == "" || err != nil {
		return "", false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() || info.Size() <= 0 {
		return "", false
	}
	limit := int64(startupLogHeadBytes + startupLogTailBytes)
	if info.Size() <= limit {
		buf, err := io.ReadAll(io.LimitReader(f, limit))
		return string(buf), err == nil && len(buf) > 0
	}
	head, tail := make([]byte, startupLogHeadBytes), make([]byte, startupLogTailBytes)
	hn, _ := io.ReadFull(f, head)
	tn, _ := f.ReadAt(tail, info.Size()-startupLogTailBytes)
	return string(head[:hn]) + engine.StartupLogTruncatedSep + string(tail[:tn]), hn+tn > 0
}

func VerifyStartupParameters(cfg, capabilities map[string]any, rawLog string) map[string]any {
	eng, cond := mapAt(cfg, "engine"), mapAt(cfg, "conditions")
	family := strAt(eng, "family")
	args, _ := stringSliceField(eng, "startup_args")
	expectedCtx, hasCtx := asInt64(cond["context_size"])
	drv, hasDrv := engine.Lookup(family)
	parser, hasParser := drv.(engine.StartupEvidenceParser)
	requested, observed := map[string]string{}, map[string]engine.ObservedParam{}
	if hasDrv && hasParser {
		if parsed := parser.ExtractRequestedParams(engine.RequestedParamsInput{EngineConfig: eng, Args: args, ExpectedCtx: expectedCtx, HasCtx: hasCtx}); parsed != nil {
			requested = parsed
		}
		if strings.TrimSpace(rawLog) != "" {
			hasDraft := requested["draft_model"] != "" || strings.Contains(strings.ToLower(requested["spec_type"]), "draft")
			maps.Copy(observed, parser.ExtractLogObservedParams(engine.LogObservedInput{RawLog: rawLog, HasDraft: hasDraft}))
		}
		if eps := mapAt(capabilities, "endpoints"); len(eps) > 0 {
			maps.Copy(observed, parser.ExtractHTTPObservedParams(engine.HTTPObservedInput{EngineConfig: eng, Endpoints: eps}))
		}
	} else if hasCtx && expectedCtx > 0 {
		requested["context_size"] = strconv.FormatInt(expectedCtx, 10)
	}
	if tuneMap := mapAt(eng, "tuning"); len(tuneMap) > 0 {
		if requested["tuning_source"] == "" {
			if src := strings.TrimSpace(strAt(tuneMap, "source")); src != "" {
				requested["tuning_source"] = src
			}
		}
		if requested["tuning_answer_class"] == "" {
			if cls := strings.ToLower(strings.TrimSpace(strAt(tuneMap, "answer_class"))); cls != "" {
				requested["tuning_answer_class"] = cls
			}
		}
	}
	keySet := make(map[string]bool, len(requested)+len(observed))
	for k := range requested {
		keySet[k] = true
	}
	for k := range observed {
		keySet[k] = true
	}
	paramsOut, mismatches := make(map[string]any, len(keySet)), []any{}
	var verified, obsCount, mismatch, unverified int
	for _, key := range slices.Sorted(maps.Keys(keySet)) {
		reqVal, hasReq := requested[key]
		obs, hasObs := observed[key]
		var reqAny, obsAny, srcAny any
		if hasReq {
			reqAny = reqVal
		}
		if hasObs {
			obsAny, srcAny = obs.Value, obs.Source
		}
		status := "unverified"
		switch {
		case hasReq && hasObs:
			if startupParamMatches(drv, key, reqVal, obs) {
				status, verified = "verified", verified+1
			} else {
				status, mismatch, mismatches = "mismatch", mismatch+1, append(mismatches, key)
			}
		case hasObs:
			status, obsCount = "observed", obsCount+1
		default:
			unverified++
		}
		paramsOut[key] = map[string]any{"requested": reqAny, "observed": obsAny, "source": srcAny, "status": status}
	}
	return map[string]any{
		"definition": StartupParametersDefinition, "family": family, "has_startup_log": strings.TrimSpace(rawLog) != "",
		"parameters": paramsOut,
		"summary":    map[string]any{"verified_count": verified, "observed_count": obsCount, "mismatch_count": mismatch, "unverified_count": unverified, "mismatches": mismatches},
	}
}

func startupParamMatches(drv any, key, req string, obs engine.ObservedParam) bool {
	if key == "flash_attention" {
		rn, on := engine.NormalizeBoolToggle(req), engine.NormalizeBoolToggle(obs.Value)
		return (rn == "auto" && (on == "on" || on == "off" || on == "auto")) || rn == on
	}
	if key == "no_cache" || key == "vision" {
		return engine.NormalizeBoolToggle(req) == engine.NormalizeBoolToggle(obs.Value)
	}
	if matcher, ok := drv.(engine.StartupParamMatcher); ok {
		if matched, handled := matcher.MatchStartupParam(key, req, obs); handled {
			return matched
		}
	}
	if key == "gpu_memory_utilization" {
		rf, e1 := strconv.ParseFloat(strings.TrimSpace(req), 64)
		of, e2 := strconv.ParseFloat(strings.TrimSpace(obs.Value), 64)
		if e1 == nil && e2 == nil {
			return math.Abs(rf-of) < 1e-6
		}
	}
	return strings.EqualFold(strings.TrimSpace(req), strings.TrimSpace(obs.Value))
}
