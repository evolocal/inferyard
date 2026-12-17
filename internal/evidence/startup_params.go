package evidence

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// StartupParametersDefinition identifies the structured startup parameter verification payload.
const StartupParametersDefinition = "startup-parameters.v1"

const (
	startupLogHeadBytes    = 64 * 1024
	startupLogTailBytes    = 16 * 1024
	startupLogTruncatedSep = "\n...\n"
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
	extractLogObservedParams(family, rawLog, hasLlamaDraft(requested), observed)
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

func decodeEndpointJSON(raw any) map[string]any {
	rec, ok := asMap(raw)
	if !ok || rec["available"] != true {
		return nil
	}
	bodyStr, ok := rec["body"].(string)
	if !ok || strings.TrimSpace(bodyStr) == "" {
		return nil
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(bodyStr))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil
	}
	return parsed
}

func lastSubmatch(re *regexp.Regexp, s string) string {
	all := re.FindAllStringSubmatch(s, -1)
	if len(all) == 0 || len(all[len(all)-1]) < 2 {
		return ""
	}
	return all[len(all)-1][1]
}

func normalizeBoolToggle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "enabled", "yes":
		return "on"
	case "0", "false", "off", "disabled", "no":
		return "off"
	case "auto":
		return "auto"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func normalizeSpecTypeList(raw string) string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.ToLower(strings.TrimSpace(p)); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

func parseByteSize(raw string) (float64, bool) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if s == "" {
		return 0, false
	}
	units := []struct {
		suffix string
		mult   float64
	}{
		{"TIB", 1024 * 1024 * 1024 * 1024},
		{"GIB", 1024 * 1024 * 1024},
		{"MIB", 1024 * 1024},
		{"KIB", 1024},
		{"TB", 1024 * 1024 * 1024 * 1024},
		{"GB", 1024 * 1024 * 1024},
		{"MB", 1024 * 1024},
		{"KB", 1024},
		{"B", 1},
	}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			numStr := strings.TrimSpace(s[:len(s)-len(u.suffix)])
			v, err := strconv.ParseFloat(numStr, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return 0, false
			}
			return v * u.mult, true
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func parseGigabytes(raw string) (float64, bool) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if s == "" {
		return 0, false
	}
	for _, suf := range []string{"GIB", "GB", "G"} {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSpace(s[:len(s)-len(suf)])
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func formatGiBFromBytes(b int64) string {
	gb := float64(b) / (1024 * 1024 * 1024)
	rounded := math.Round(gb*100) / 100
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}

func startupParamMatches(family, key, req string, obs observedStartupParam) bool {
	if key == "flash_attention" {
		rn := normalizeBoolToggle(req)
		on := normalizeBoolToggle(obs.value)
		if rn == "auto" {
			return on == "on" || on == "off" || on == "auto"
		}
		return rn == on
	}
	if key == "no_cache" || key == "vision" {
		return normalizeBoolToggle(req) == normalizeBoolToggle(obs.value)
	}
	if family == "llama-cpp" && key == "spec_type" {
		return normalizeSpecTypeList(req) == normalizeSpecTypeList(obs.value)
	}
	if family == "llama-cpp" && key == "gpu_layers" {
		reqLow := strings.ToLower(strings.TrimSpace(req))
		if reqLow == "auto" || reqLow == "all" || reqLow == "-1" {
			return obs.value != ""
		}
		if reqInt, err := strconv.Atoi(reqLow); err == nil {
			if reqInt == 0 {
				return strings.HasPrefix(obs.value, "0/")
			}
			if offStr, totalStr, ok := strings.Cut(obs.value, "/"); ok {
				offInt, err2 := strconv.Atoi(offStr)
				totalInt, err3 := strconv.Atoi(totalStr)
				if err2 == nil && err3 == nil {
					return offInt == reqInt || (obs.full && reqInt >= totalInt)
				}
			}
		}
	}
	if family == "omlx" && key == "memory_guard_gb" {
		rf, ok1 := parseGigabytes(req)
		of, ok2 := parseGigabytes(obs.value)
		if ok1 && ok2 {
			tol := 0.01
			if obs.source == "startup_log" {
				// oMLX formats startup ceiling logs with Python ":.1f" GB precision.
				tol = 0.06
			}
			return math.Abs(rf-of) <= tol
		}
	}
	if family == "omlx" && (key == "hot_cache_max_size" || key == "paged_ssd_cache_max_size") {
		rb, ok1 := parseByteSize(req)
		ob, ok2 := parseByteSize(obs.value)
		if ok1 && ok2 {
			if rb == 0 || ob == 0 {
				return rb == ob
			}
			if obs.source == "startup_log" {
				// oMLX formats startup cache sizes with ":.1f" GiB precision.
				return math.Abs(rb-ob) <= 0.06*1024*1024*1024
			}
			return math.Abs(rb-ob) <= 1e-6*math.Max(rb, ob)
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
