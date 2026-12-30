package inferyard

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"testing"

	"pgregory.net/rapid"
)

func drawFiniteAnyTree(t *rapid.T, depth int, label string) any {
	if depth <= 0 {
		switch rapid.IntRange(0, 4).Draw(t, label+"_leaf") {
		case 0:
			return nil
		case 1:
			return rapid.Bool().Draw(t, label+"_bool")
		case 2:
			return rapid.StringMatching(`[a-zA-Z0-9 _.-]{0,24}`).Draw(t, label+"_str")
		case 3:
			return rapid.Float64Range(-1e9, 1e9).Draw(t, label+"_f64")
		default:
			n := rapid.Int64Range(-1_000_000, 1_000_000).Draw(t, label+"_num")
			return json.Number(fmt.Sprintf("%d", n))
		}
	}
	switch rapid.IntRange(0, 4).Draw(t, label+"_kind") {
	case 0, 1:
		return drawFiniteAnyTree(t, 0, label+"_base")
	case 2:
		n := rapid.IntRange(0, 4).Draw(t, label+"_arr_len")
		out := make([]any, n)
		for i := range n {
			out[i] = drawFiniteAnyTree(t, depth-1, fmt.Sprintf("%s_a%d", label, i))
		}
		return out
	default:
		n := rapid.IntRange(0, 4).Draw(t, label+"_map_len")
		out := make(map[string]any, n)
		for i := range n {
			k := fmt.Sprintf("k%d_%s", i, rapid.StringMatching(`[a-z]{1,6}`).Draw(t, fmt.Sprintf("%s_mk%d", label, i)))
			out[k] = drawFiniteAnyTree(t, depth-1, fmt.Sprintf("%s_mv%d", label, i))
		}
		return out
	}
}

func drawPoisonValue(t *rapid.T, label string) any {
	switch rapid.IntRange(0, 7).Draw(t, label+"_poison") {
	case 0:
		return math.NaN()
	case 1:
		return math.Inf(1)
	case 2:
		return math.Inf(-1)
	case 3:
		return json.Number("NaN")
	case 4:
		return json.Number("Infinity")
	case 5:
		return json.Number("-Infinity")
	case 6:
		return json.Number("1e99999")
	default:
		return struct{}{}
	}
}

func wrapPoisonAtDepth(t *rapid.T, depth int, poison any, label string) any {
	cur := poison
	for d := range depth {
		if rapid.Bool().Draw(t, fmt.Sprintf("%s_wrap_map_%d", label, d)) {
			m := map[string]any{
				"clean": drawFiniteAnyTree(t, 1, fmt.Sprintf("%s_clean_%d", label, d)),
				"bad":   cur,
			}
			cur = m
		} else {
			cur = []any{
				drawFiniteAnyTree(t, 1, fmt.Sprintf("%s_arr_%d", label, d)),
				cur,
			}
		}
	}
	return cur
}

func TestPropG43StrictAnyValueRecursiveFiniteAndRejectsNonFinite(t *testing.T) {
	anyType := reflect.TypeOf((*any)(nil)).Elem()

	rapid.Check(t, func(t *rapid.T) {
		depth := rapid.IntRange(0, 4).Draw(t, "depth")
		tree := drawFiniteAnyTree(t, depth, "finite")
		if !strictValue(tree, anyType, "") {
			t.Fatalf("strictValue rejected valid finite any tree: %#v", tree)
		}
		if tree == nil {
			if strictValue(tree, anyType, "nonnull") {
				t.Fatal("strictValue accepted nil for nonnull any")
			}
		} else if !strictValue(tree, anyType, "nonnull") {
			t.Fatalf("strictValue rejected non-nil finite tree with nonnull tag: %#v", tree)
		}

		poisonDepth := rapid.IntRange(0, 5).Draw(t, "poison_depth")
		poison := drawPoisonValue(t, "p")
		poisoned := wrapPoisonAtDepth(t, poisonDepth, poison, "pw")
		if strictValue(poisoned, anyType, "") {
			t.Fatalf("strictValue accepted poisoned tree (depth=%d poison=%#v): %#v", poisonDepth, poison, poisoned)
		}

		details := map[string]any{
			"template_sha256": rapid.StringMatching(`[0-9a-f]{16}`).Draw(t, "sha"),
			"nested": map[string]any{
				"flag":  rapid.Bool().Draw(t, "nested_flag"),
				"score": rapid.IntRange(0, 100).Draw(t, "nested_score"),
			},
			"tags": []any{
				rapid.StringMatching(`[a-z]{2,8}`).Draw(t, "tag0"),
				rapid.StringMatching(`[a-z]{2,8}`).Draw(t, "tag1"),
			},
		}
		scanDoc := map[string]any{
			"definition": AssetScanDefinition,
			"models": []any{
				map[string]any{
					"path":           "/models/m.gguf",
					"name":           "M",
					"format":         "gguf",
					"size_bytes":     int64(1024),
					"architecture":   "qwen3",
					"context_length": int64(32768),
					"available":      true,
					"reason":         nil,
					"security": map[string]any{
						"verdict":      "warn",
						"target":       "/models/m.gguf",
						"model_name":   "M",
						"format":       "gguf",
						"can_override": true,
						"findings": []any{
							map[string]any{
								"code":     "untrusted_template",
								"severity": "warn",
								"subject":  "tokenizer.chat_template",
								"title":    "Untrusted template",
								"message":  "Template hash not pinned",
								"details":  details,
							},
						},
					},
				},
			},
			"engines":             []any{},
			"model_requests_sent": 0,
		}
		raw, err := json.Marshal(scanDoc)
		if err != nil {
			t.Fatalf("marshal scanDoc: %v", err)
		}
		parsed, err := ParseAssetScan(raw)
		if err != nil {
			t.Fatalf("ParseAssetScan failed on valid nested security details: %v", err)
		}
		if len(parsed.Models) != 1 || parsed.Models[0].Security == nil || len(parsed.Models[0].Security.Findings) != 1 {
			t.Fatalf("unexpected parsed security scan: %+v", parsed)
		}
		if parsed.Models[0].Security.Findings[0].Details["template_sha256"] != details["template_sha256"] {
			t.Fatalf("security details mismatch: got=%v want=%v", parsed.Models[0].Security.Findings[0].Details["template_sha256"], details["template_sha256"])
		}
	})
}
