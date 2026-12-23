package tuning

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Engine-agnostic auto-tune aliases sharing the wire/runtime contract across
// Strata, Splash, llama.cpp, mlx-lm, and vLLM while keeping 100% source
// compatibility with existing callers.
type (
	AutoTuneOverlay     = StrataTuneOverlay
	AutoTuneOptions     = StrataTuneOptions
	AutoTunePlanArm     = StrataTunePlanArm
	AutoTunePlanSkipped = StrataTunePlanSkipped
	AutoTunePlan        = StrataTunePlan
	AutoTuneProgress    = StrataTuneProgress
	AutoTuneResult      = StrataTuneResult
)

// OverlayArgsToCLI converts a sanitized overlay Args map (e.g.
// {"--kv-format": "bf16", "--disable-ane": true}) into deterministic sorted CLI
// tokens (["--disable-ane", "--kv-format", "bf16"]), skipping nil and false values.
func OverlayArgsToCLI(args map[string]any) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args)*2)
	for _, rawKey := range slices.Sorted(maps.Keys(args)) {
		flag := strings.TrimSpace(rawKey)
		if flag == "" {
			continue
		}
		rawVal := args[rawKey]
		switch v := rawVal.(type) {
		case nil:
			continue
		case bool:
			if v {
				out = append(out, flag)
			}
		case string:
			if s := strings.TrimSpace(v); s != "" {
				out = append(out, flag, s)
			}
		case int:
			out = append(out, flag, strconv.Itoa(v))
		case int64:
			out = append(out, flag, strconv.FormatInt(v, 10))
		case float64:
			if !isFinite(v) {
				continue
			}
			if i := int64(v); float64(i) == v && !math.Signbit(v) {
				out = append(out, flag, strconv.FormatInt(i, 10))
			} else {
				out = append(out, flag, strconv.FormatFloat(v, 'f', -1, 64))
			}
		case float32:
			f := float64(v)
			if !isFinite(f) {
				continue
			}
			if i := int64(f); float64(i) == f && !math.Signbit(f) {
				out = append(out, flag, strconv.FormatInt(i, 10))
			} else {
				out = append(out, flag, strconv.FormatFloat(f, 'f', -1, 64))
			}
		case json.Number:
			if s := strings.TrimSpace(v.String()); s != "" {
				out = append(out, flag, s)
			}
		default:
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				out = append(out, flag, s)
			}
		}
	}
	return out
}
