package preparation

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

func TestPropBundleMaxTokensHintClampingAndMonotonicity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hints := map[string]any{}
		defHint := 0
		if rapid.Bool().Draw(rt, "hasDefaultHint") {
			defHint = rapid.IntRange(-5, 65536).Draw(rt, "defaultMaxTokens")
			hints["default_max_tokens"] = int64(defHint)
		}
		reasHint := 0
		if rapid.Bool().Draw(rt, "hasReasoningHint") {
			reasHint = rapid.IntRange(-5, 65536).Draw(rt, "reasoningMaxTokens")
			hints["reasoning_max_tokens"] = int64(reasHint)
		}
		hasSVG := rapid.Bool().Draw(rt, "hasSVG")
		var cases []any
		if hasSVG {
			cases = append(cases, map[string]any{"category": "svg"})
		} else {
			cases = append(cases, map[string]any{"category": "qa"})
		}
		bundle := map[string]any{
			"cases":           cases,
			"execution_hints": hints,
		}
		mode := rapid.SampledFrom([]string{"on", "off"}).Draw(rt, "mode")
		ctx1 := rapid.IntRange(1, 131072).Draw(rt, "ctx1")
		ctx2 := rapid.IntRange(ctx1, 131072).Draw(rt, "ctx2")

		explicit := rapid.IntRange(1, 32768).Draw(rt, "explicit")
		if got := candResolveBundleMaxTokens(bundle, ctx1, &explicit, mode); got != explicit {
			rt.Fatalf("explicit max_tokens ignored: got %d, want %d", got, explicit)
		}

		target := candBundleTargetMaxTokens(bundle, mode)
		if mode == "on" && reasHint > 0 && target != reasHint {
			rt.Fatalf("reasoning_max_tokens=%d not honored: got %d", reasHint, target)
		}
		if mode == "off" && defHint > 0 && target != defHint {
			rt.Fatalf("default_max_tokens=%d not honored: got %d", defHint, target)
		}

		res1 := candResolveBundleMaxTokens(bundle, ctx1, nil, mode)
		res2 := candResolveBundleMaxTokens(bundle, ctx2, nil, mode)
		cap1 := min(MaxGenerationTokens, max(1, ctx1-min(256, ctx1/2)))
		if res1 < 1 || res1 > cap1 {
			rt.Fatalf("res1=%d outside [1, %d] for ctx=%d target=%d", res1, cap1, ctx1, target)
		}
		if res1 != min(target, cap1) {
			rt.Fatalf("res1=%d != min(target=%d, cap=%d)", res1, target, cap1)
		}
		if res2 < res1 {
			rt.Fatalf("non-monotonic in contextSize: ctx1=%d -> %d, ctx2=%d -> %d", ctx1, res1, ctx2, res2)
		}
	})
}

func TestPropModelSourceV2AcquisitionBudgetValidationBounds(t *testing.T) {
	const maxAllowedBudget int64 = 20 * (1 << 30)
	baseTmp := t.TempDir()
	seq := 0

	if strictPositiveFloat(math.NaN()) || strictPositiveFloat(math.Inf(1)) || strictPositiveFloat(math.Inf(-1)) {
		t.Fatal("strictPositiveFloat accepted non-finite float")
	}

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "src_"+strconv.Itoa(seq))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		payloadBytes := []byte("gguf-payload-bytes-" + strconv.Itoa(seq))
		modelFile := filepath.Join(caseDir, "model.gguf")
		if err := os.WriteFile(modelFile, payloadBytes, 0o644); err != nil {
			rt.Fatalf("write model: %v", err)
		}
		modelID, err := candStatIdentity(modelFile)
		if err != nil {
			rt.Fatalf("candStatIdentity: %v", err)
		}
		fileSHA := evidence.SHA256Bytes(payloadBytes)
		modelID.SHA256 = fileSHA
		fileSize := modelID.Size

		budget := map[string]any{}
		wantValid := true

		for _, key := range []string{"total_seconds", "read_seconds", "cleanup_seconds"} {
			kind := rapid.SampledFrom([]string{
				"pos_int", "pos_float", "zero", "neg_float", "bool", "str", "missing",
			}).Draw(rt, "timeout_"+key)
			switch kind {
			case "pos_int":
				budget[key] = int64(rapid.IntRange(1, 3600).Draw(rt, "v_"+key))
			case "pos_float":
				budget[key] = rapid.Float64Range(0.001, 3600).Draw(rt, "f_"+key)
			case "zero":
				budget[key] = float64(0)
				wantValid = false
			case "neg_float":
				budget[key] = -rapid.Float64Range(0.001, 100).Draw(rt, "neg_"+key)
				wantValid = false
			case "bool":
				budget[key] = true
				wantValid = false
			case "str":
				budget[key] = "10"
				wantValid = false
			case "missing":
				wantValid = false
			}
		}

		var wantMax int64
		mbKind := rapid.SampledFrom([]string{
			"valid_small", "valid_exact_20gib", "under_size", "zero", "negative", "over_20gib", "float_frac", "bool", "str", "missing",
		}).Draw(rt, "maxBytesKind")
		switch mbKind {
		case "valid_small":
			wantMax = rapid.Int64Range(fileSize, maxAllowedBudget-1).Draw(rt, "mbSmall")
			budget["max_bytes"] = wantMax
		case "valid_exact_20gib":
			wantMax = maxAllowedBudget
			budget["max_bytes"] = wantMax
		case "under_size":
			wantMax = rapid.Int64Range(1, fileSize-1).Draw(rt, "mbUnder")
			budget["max_bytes"] = wantMax
			wantValid = false
		case "zero":
			budget["max_bytes"] = int64(0)
			wantValid = false
		case "negative":
			budget["max_bytes"] = -rapid.Int64Range(1, 1024).Draw(rt, "mbNeg")
			wantValid = false
		case "over_20gib":
			budget["max_bytes"] = maxAllowedBudget + rapid.Int64Range(1, 1<<20).Draw(rt, "mbOver")
			wantValid = false
		case "float_frac":
			budget["max_bytes"] = 1024.5
			wantValid = false
		case "bool":
			budget["max_bytes"] = true
			wantValid = false
		case "str":
			budget["max_bytes"] = "1024"
			wantValid = false
		case "missing":
			wantValid = false
		}

		if rapid.Bool().Draw(rt, "addExtraKey") {
			budget["extra"] = int64(1)
			wantValid = false
		}

		rev := strings.Repeat("a", 40)
		writeRec := func(name string, b any) string {
			rec := map[string]any{
				"definition":         provisioning.ModelSourceDefinitionV2,
				"parser":             provisioning.ModelSourceParser,
				"platform":           "huggingface",
				"repository":         "org/model",
				"revision":           rev,
				"path":               "model.gguf",
				"bytes":              fileSize,
				"sha256":             fileSHA,
				"metadata_sha256":    strings.Repeat("b", 64),
				"retrieved_at":       "2026-10-11T00:00:00Z",
				"acquisition_budget": b,
			}
			recBytes, mErr := json.Marshal(rec)
			if mErr != nil {
				rt.Fatalf("marshal rec: %v", mErr)
			}
			p := filepath.Join(caseDir, name)
			if wErr := os.WriteFile(p, recBytes, 0o644); wErr != nil {
				rt.Fatalf("write rec: %v", wErr)
			}
			return p
		}

		recPath := writeRec("source-budget.json", budget)
		gotRepo, gotRev, declErr := candSourceDeclaration(recPath, modelID, "", "")
		if wantValid {
			if declErr != nil || gotRepo != "org/model" || gotRev != rev {
				rt.Fatalf("expected valid v2 budget %#v to be accepted, got (%q, %q, %v)", budget, gotRepo, gotRev, declErr)
			}
		} else {
			var pe *provisioning.PreparationError
			if !errors.As(declErr, &pe) || pe.Reason != "model_source_metadata_mismatch" {
				rt.Fatalf("expected model_source_metadata_mismatch for budget %#v, got %v", budget, declErr)
			}
		}

		recBudgetMax := rapid.Int64Range(1, fileSize*2+10).Draw(rt, "recBudgetMax")
		budgetCorrupt := rapid.Bool().Draw(rt, "budgetCorrupt")
		recBudget := map[string]any{
			"total_seconds":   int64(600),
			"read_seconds":    int64(60),
			"cleanup_seconds": int64(10),
			"max_bytes":       recBudgetMax,
		}
		if budgetCorrupt {
			recBudget["read_seconds"] = int64(0)
		}
		boundPath := writeRec("source.json", recBudget)
		gotRepo, gotRev, declErr = candSourceDeclaration(boundPath, modelID, "", "")
		shouldAccept := !budgetCorrupt && fileSize <= recBudgetMax
		if shouldAccept {
			if declErr != nil || gotRepo != "org/model" || gotRev != rev {
				rt.Fatalf("expected valid v2 source declaration, got (%q, %q, %v)", gotRepo, gotRev, declErr)
			}
		} else {
			var pe *provisioning.PreparationError
			if !errors.As(declErr, &pe) || pe.Reason != "model_source_metadata_mismatch" {
				rt.Fatalf("expected model_source_metadata_mismatch (corrupt=%v size=%d max=%d), got %v",
					budgetCorrupt, fileSize, recBudgetMax, declErr)
			}
		}
	})
}

func TestPropCandidateModelsContextCapacityAndBlockedError(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nModels := rapid.IntRange(1, 5).Draw(rt, "nModels")
		models := make([]map[string]any, 0, nModels)
		maxKnown := int64(0)
		hasUnknown := false

		for i := 0; i < nModels; i++ {
			ctxLen := rapid.Int64Range(512, 65536).Draw(rt, "ctxLen_"+strconv.Itoa(i))
			known := rapid.Bool().Draw(rt, "known_"+strconv.Itoa(i))
			m := map[string]any{
				"status":                  "available",
				"chat_template_available": true,
				"path":                    "/nonexistent/model_" + strconv.Itoa(i) + ".gguf",
			}
			if known {
				m["context_length"] = ctxLen
				if ctxLen > maxKnown {
					maxKnown = ctxLen
				}
			} else {
				hasUnknown = true
			}
			models = append(models, m)
		}

		targetCtx := rapid.Int64Range(0, 131072).Draw(rt, "targetCtx")
		err := candCheckModelsContextCapacity(models, "", targetCtx)
		if targetCtx <= 0 || hasUnknown || targetCtx <= maxKnown {
			if err != nil {
				rt.Fatalf("expected nil for targetCtx=%d maxKnown=%d hasUnknown=%v, got %v", targetCtx, maxKnown, hasUnknown, err)
			}
		} else {
			var pe *provisioning.PreparationError
			if !errors.As(err, &pe) || pe.Reason != "model_context_unsupported" {
				rt.Fatalf("expected model_context_unsupported for targetCtx=%d > maxKnown=%d, got %v", targetCtx, maxKnown, err)
			}
		}

		reason := rapid.SampledFrom([]string{"", "insufficient_memory", "insufficient_disk", "model_context_unsupported", "custom_reason_x"}).Draw(rt, "reason")
		var rec map[string]any
		if reason != "" || rapid.Bool().Draw(rt, "nonNilEmpty") {
			rec = map[string]any{"status": "blocked", "reason": reason}
		}
		_, bErr := candExtractSelected(rec, "Darwin", false)
		var bpe *provisioning.PreparationError
		if !errors.As(bErr, &bpe) {
			rt.Fatalf("expected PreparationError, got %T", bErr)
		}
		wantReason := reason
		if wantReason == "" {
			wantReason = "device_preflight_blocked"
		}
		if bpe.Reason != wantReason {
			rt.Fatalf("candExtractSelected(%+v) reason=%q, want %q", rec, bpe.Reason, wantReason)
		}
	})
}

func TestPropDirectoryContextLimitPrecedence(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	drawVal := func(rt *rapid.T, label string) (any, int, bool) {
		kind := rapid.SampledFrom([]string{"absent", "nil", "zero", "neg", "str", "pos"}).Draw(rt, label)
		switch kind {
		case "absent":
			return nil, 0, false
		case "nil":
			return nil, 0, true
		case "zero":
			return int64(0), 0, true
		case "neg":
			return -int64(rapid.IntRange(1, 1024).Draw(rt, label+"_n")), 0, true
		case "str":
			return "4096", 0, true
		default:
			v := rapid.IntRange(1, 262144).Draw(rt, label+"_p")
			return int64(v), v, true
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		dir := filepath.Join(baseTmp, "m_"+strconv.Itoa(seq))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		cfg := map[string]any{}
		tc := map[string]any{}

		v1, p1, set1 := drawVal(rt, "mpe")
		v2, p2, set2 := drawVal(rt, "tc_mpe")
		v3, p3, set3 := drawVal(rt, "tc_mml")
		v4, p4, set4 := drawVal(rt, "mml")
		if set1 {
			cfg["max_position_embeddings"] = v1
		}
		if set2 {
			tc["max_position_embeddings"] = v2
		}
		if set3 {
			tc["model_max_length"] = v3
		}
		if len(tc) > 0 {
			cfg["text_config"] = tc
		}
		if set4 {
			cfg["model_max_length"] = v4
		}

		raw, err := json.Marshal(cfg)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o644); err != nil {
			rt.Fatalf("write config.json: %v", err)
		}

		want := 0
		for _, cand := range []int{p1, p2, p3, p4} {
			if cand > 0 {
				want = cand
				break
			}
		}

		got := directoryContextLimit(dir)
		if want == 0 {
			if got != nil {
				rt.Fatalf("directoryContextLimit(%s) = %d, want nil", string(raw), *got)
			}
		} else if got == nil || *got != want {
			rt.Fatalf("directoryContextLimit(%s) = %v, want %d", string(raw), got, want)
		}
	})
}
