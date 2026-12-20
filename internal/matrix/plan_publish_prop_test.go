package matrix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/contracts/canonicaljson"
)

func drawPlanValue(rt *rapid.T, depth int, label string) any {
	maxKind := 6
	if depth >= 2 {
		maxKind = 4
	}
	kind := rapid.IntRange(0, maxKind).Draw(rt, label+"_k")
	switch kind {
	case 0:
		return nil
	case 1:
		return rapid.Bool().Draw(rt, label+"_b")
	case 2:
		return rapid.StringMatching(`[a-zA-Z0-9._-]{0,12}`).Draw(rt, label+"_s")
	case 3:
		// Exact JSON-representable int64 in [-2^52, 2^52].
		const bound int64 = 1 << 52
		return rapid.Int64Range(-bound, bound).Draw(rt, label+"_i")
	case 4:
		sub := rapid.SampledFrom([]string{"neg_zero", "int_float", "frac_float"}).Draw(rt, label+"_fk")
		switch sub {
		case "neg_zero":
			return math.Copysign(0, -1)
		case "int_float":
			return float64(rapid.Int64Range(-100000, 100000).Draw(rt, label+"_if"))
		default:
			// Guaranteed non-integral finite float64.
			whole := rapid.IntRange(-10000, 10000).Draw(rt, label+"_fw")
			frac := rapid.SampledFrom([]float64{0.125, 0.25, 0.5, 0.75, 0.375}).Draw(rt, label+"_ff")
			return float64(whole) + frac
		}
	case 5:
		n := rapid.IntRange(0, 4).Draw(rt, label+"_alen")
		arr := make([]any, n)
		for i := 0; i < n; i++ {
			arr[i] = drawPlanValue(rt, depth+1, fmt.Sprintf("%s_%d", label, i))
		}
		return arr
	default:
		n := rapid.IntRange(0, 4).Draw(rt, label+"_mlen")
		m := make(map[string]any, n)
		for i := 0; i < n; i++ {
			k := fmt.Sprintf("k%d_%s", i, rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, fmt.Sprintf("%s_mk%d", label, i)))
			m[k] = drawPlanValue(rt, depth+1, fmt.Sprintf("%s_mv%d", label, i))
		}
		return m
	}
}

// INF-CORE-3411e069-02: matrix_plan_number_normalization_json_roundtrip
func TestPropMatrixPlanNumberNormalizationJSONRoundtrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nKeys := rapid.IntRange(1, 5).Draw(rt, "nKeys")
		root := make(map[string]any, nKeys)
		for i := 0; i < nKeys; i++ {
			k := fmt.Sprintf("field_%d", i)
			root[k] = drawPlanValue(rt, 0, k)
		}

		// (1) JSON roundtrip turning ints into float64 matches canonical bytes after normalizePlanNumbers.
		rawJSON, err := json.Marshal(root)
		if err != nil {
			rt.Fatalf("json.Marshal: %v", err)
		}
		var decoded any
		if err := json.Unmarshal(rawJSON, &decoded); err != nil {
			rt.Fatalf("json.Unmarshal: %v", err)
		}

		normOrig := normalizePlanNumbers(root)
		normDec := normalizePlanNumbers(decoded)
		bytesOrig, err1 := canonicaljson.Marshal(normOrig, canonicaljson.Options{})
		bytesDec, err2 := canonicaljson.Marshal(normDec, canonicaljson.Options{})
		if err1 != nil || err2 != nil {
			rt.Fatalf("canonicaljson.Marshal failed: err1=%v err2=%v", err1, err2)
		}
		if !bytes.Equal(bytesOrig, bytesDec) {
			rt.Fatalf("JSON roundtrip mismatch after normalizePlanNumbers:\norig=%s\ndec =%s", bytesOrig, bytesDec)
		}

		// (2) normalizePlanFloat(-0.0) == int64(0).
		negZero := normalizePlanFloat(math.Copysign(0, -1))
		if v, ok := negZero.(int64); !ok || v != 0 {
			rt.Fatalf("normalizePlanFloat(-0.0)=%#v (%T), want int64(0)", negZero, negZero)
		}

		// (3) Non-integral finite floats, NaN, +Inf, -Inf preserved unchanged.
		frac := float64(rapid.IntRange(-1000, 1000).Draw(rt, "fracBase")) + rapid.SampledFrom([]float64{0.25, 0.5, 0.75}).Draw(rt, "fracPart")
		if got, ok := normalizePlanFloat(frac).(float64); !ok || got != frac {
			rt.Fatalf("normalizePlanFloat(%v)=%#v, want unchanged float64", frac, normalizePlanFloat(frac))
		}
		if got, ok := normalizePlanFloat(math.NaN()).(float64); !ok || !math.IsNaN(got) {
			rt.Fatalf("normalizePlanFloat(NaN) did not preserve NaN")
		}
		if got, ok := normalizePlanFloat(math.Inf(1)).(float64); !ok || !math.IsInf(got, 1) {
			rt.Fatalf("normalizePlanFloat(+Inf) did not preserve +Inf")
		}
		if got, ok := normalizePlanFloat(math.Inf(-1)).(float64); !ok || !math.IsInf(got, -1) {
			rt.Fatalf("normalizePlanFloat(-Inf) did not preserve -Inf")
		}

		// (4) Idempotence of normalizePlanNumbers.
		normTwice := normalizePlanNumbers(normOrig)
		bytesTwice, err3 := canonicaljson.Marshal(normTwice, canonicaljson.Options{})
		if err3 != nil || !bytes.Equal(bytesOrig, bytesTwice) {
			rt.Fatalf("normalizePlanNumbers not idempotent: err=%v once=%s twice=%s", err3, bytesOrig, bytesTwice)
		}
	})
}

// INF-CORE-af30823b-01: matrix_publish_studio_report_traversal_and_omlx_args_gate
func TestPropMatrixPublishStudioReportTraversalAndOMLXArgsGate(t *testing.T) {
	tmp := t.TempDir()
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		iterRoot := filepath.Join(tmp, fmt.Sprintf("pub-%d", iter))
		reportsRoot := filepath.Join(iterRoot, "reports")
		srcPath := filepath.Join(iterRoot, "src-studio.json")
		if err := os.MkdirAll(reportsRoot, 0o755); err != nil {
			rt.Fatalf("mkdir reportsRoot: %v", err)
		}
		payload := []byte(fmt.Sprintf(`{"iter":%d,"msg":%q}`, iter, rapid.StringMatching(`[a-z0-9 _-]{0,64}`).Draw(rt, "payloadMsg")))
		if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
			rt.Fatalf("write src studio.json: %v", err)
		}

		idKind := rapid.SampledFrom([]string{
			"empty", "spaces", "dot", "dotdot", "slash", "backslash", "traversal", "valid", "valid_padded",
		}).Draw(rt, "idKind")
		var runID string
		switch idKind {
		case "empty":
			runID = ""
		case "spaces":
			runID = "   \t\n "
		case "dot":
			runID = "."
		case "dotdot":
			runID = ".."
		case "slash":
			runID = rapid.StringMatching(`[a-z]{1,5}/[a-z]{1,5}`).Draw(rt, "slashID")
		case "backslash":
			runID = rapid.StringMatching(`[a-z]{1,5}\\[a-z]{1,5}`).Draw(rt, "bsID")
		case "traversal":
			runID = "../escape-" + rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "escID")
		case "valid":
			runID = rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9_-]{0,16}`).Draw(rt, "validID")
		case "valid_padded":
			runID = "  " + rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9_-]{0,16}`).Draw(rt, "paddedID") + "  "
		}

		trimmed := strings.TrimSpace(runID)
		wantInvalid := trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `/\`)

		dst, err := publishStudioReport(srcPath, runID, reportsRoot)
		if wantInvalid {
			if err == nil {
				rt.Fatalf("publishStudioReport(%q) unexpectedly succeeded -> %q", runID, dst)
			}
			// Nothing written inside reportsRoot or leaked into iterRoot.
			entries, _ := os.ReadDir(reportsRoot)
			if len(entries) != 0 {
				rt.Fatalf("invalid runID %q wrote unexpected entries in reportsRoot: %+v", runID, entries)
			}
		} else {
			wantDst := filepath.Join(reportsRoot, trimmed, "studio.json")
			if err != nil || dst != wantDst {
				rt.Fatalf("publishStudioReport(%q) = (%q, %v), want (%q, nil)", runID, dst, err, wantDst)
			}
			gotBytes, rErr := os.ReadFile(dst)
			if rErr != nil || !bytes.Equal(gotBytes, payload) {
				rt.Fatalf("published studio.json mismatch: err=%v got=%q want=%q", rErr, gotBytes, payload)
			}
			dirEntries, _ := os.ReadDir(filepath.Dir(dst))
			for _, e := range dirEntries {
				if strings.HasSuffix(e.Name(), ".tmp") {
					rt.Fatalf("leftover .tmp file after publishStudioReport: %s", e.Name())
				}
			}
		}

		// UnsupportedTrialReason for omlx extra_args gate.
		extraArgs := rapid.SliceOfN(rapid.StringMatching(`--[a-z0-9-]{1,10}`), 0, 5).Draw(rt, "extraArgs")
		omlxFamily := rapid.SampledFrom([]string{"omlx", "OMLX", " omlx "}).Draw(rt, "omlxFamily")
		params := map[string]any{
			"engine_family": omlxFamily,
			"extra_args":    extraArgs,
		}
		gotReason := UnsupportedTrialReason(params)
		if len(extraArgs) > 0 {
			if gotReason != "omlx_extra_args_unsupported" {
				rt.Fatalf("UnsupportedTrialReason(omlx, extraArgs=%v)=%q, want omlx_extra_args_unsupported", extraArgs, gotReason)
			}
		} else if gotReason != "" {
			rt.Fatalf("UnsupportedTrialReason(omlx, empty extraArgs)=%q, want empty", gotReason)
		}
	})
}
