package reporting

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
	"testing"

	"pgregory.net/rapid"
)

func TestPropStrictIntAndStrictFiniteFloatNumericContract(t *testing.T) {
	nonFiniteGen := rapid.SampledFrom([]any{
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		float32(math.NaN()),
		float32(math.Inf(1)),
		float32(math.Inf(-1)),
		json.Number("NaN"),
		json.Number("Inf"),
		json.Number("-Inf"),
		json.Number("1e999"),
		json.Number("bad"),
		"123",
		true,
		false,
		nil,
	})

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.Int64Range(-(1 << 50), 1<<50).Draw(rt, "safeInt")
		asFloat := float64(n)
		gotInt, okInt := strictInt(asFloat)
		if !okInt || gotInt != n {
			rt.Fatalf("strictInt(float64(%d)) = (%d, %v), want (%d, true)", n, gotInt, okInt, n)
		}
		if gotF, okF := strictFiniteFloat(asFloat); !okF || gotF != asFloat {
			rt.Fatalf("strictFiniteFloat(float64(%d)) = (%v, %v)", n, gotF, okF)
		}

		frac := rapid.Float64Range(0.01, 0.99).Draw(rt, "frac")
		fracVal := float64(rapid.Int64Range(-10_000, 10_000).Draw(rt, "base")) + frac
		if got, ok := strictInt(fracVal); ok || got != 0 {
			rt.Fatalf("strictInt(fractional %v) = (%d, %v), want (0, false)", fracVal, got, ok)
		}
		if got, ok := strictInt(math.Ldexp(1, 63)); ok || got != 0 {
			rt.Fatalf("strictInt(2^63) = (%d, %v), want (0, false)", got, ok)
		}

		bad := nonFiniteGen.Draw(rt, "bad")
		if f, ok := strictFiniteFloat(bad); ok || f != 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			rt.Fatalf("strictFiniteFloat(%#v) = (%v, %v), want (0, false)", bad, f, ok)
		}
		if p := optFloat64Ptr(bad); p != nil {
			rt.Fatalf("optFloat64Ptr(%#v) = %v, want nil", bad, *p)
		}
		if p := reqInt64Ptr(bad); p != nil {
			rt.Fatalf("reqInt64Ptr(%#v) = %d, want nil", bad, *p)
		}

		neg := rapid.Int64Range(-1_000_000, -1).Draw(rt, "neg")
		if p := reqInt64Ptr(neg); p != nil {
			rt.Fatalf("reqInt64Ptr(%d) = %d, want nil", neg, *p)
		}
		if p := reqInt64Ptr(float64(neg)); p != nil {
			rt.Fatalf("reqInt64Ptr(float64(%d)) = %d, want nil", neg, *p)
		}
	})
}

func TestPropStudioDashboardFloat64CountsMissingCountsAndCustomCategories(t *testing.T) {
	canonicalIDs := make([]string, len(studioCategories))
	canonicalSet := make(map[string]bool, len(studioCategories))
	for i, c := range studioCategories {
		canonicalIDs[i] = c[0]
		canonicalSet[c[0]] = true
	}

	customIDGen := rapid.StringMatching(`custom_[a-z]{2,8}`).Filter(func(s string) bool {
		return !canonicalSet[s]
	})
	badCountGen := rapid.SampledFrom([]any{
		nil, "bad", 1.5, -1, float64(-2), math.NaN(), math.Inf(1), true,
	})

	rapid.Check(t, func(rt *rapid.T) {
		pickedCanonical := make([]string, 0, len(canonicalIDs))
		for _, id := range canonicalIDs {
			if rapid.Bool().Draw(rt, "use_"+id) {
				pickedCanonical = append(pickedCanonical, id)
			}
		}
		pickedCustom := rapid.SliceOfNDistinct(customIDGen, 1, 4, rapid.ID[string]).Draw(rt, "customIDs")
		sort.Strings(pickedCustom)
		wantOrder := append(slices.Clone(pickedCanonical), pickedCustom...)

		q01 := make(map[string]any, len(wantOrder))
		var wantNum, wantDen, wantExcl int64
		for _, id := range wantOrder {
			den := rapid.Int64Range(1, 50).Draw(rt, "den_"+id)
			num := rapid.Int64Range(0, den).Draw(rt, "num_"+id)
			excl := rapid.Int64Range(0, 10).Draw(rt, "excl_"+id)
			wantNum += num
			wantDen += den
			wantExcl += excl

			enc := func(v int64, name string) any {
				switch rapid.IntRange(0, 2).Draw(rt, name) {
				case 0:
					return v
				case 1:
					return float64(v)
				default:
					b, _ := json.Marshal(v)
					return json.Number(b)
				}
			}
			q01[id] = map[string]any{
				"rate": map[string]any{
					"value":       float64(num) / float64(den),
					"numerator":   enc(num, "encN_"+id),
					"denominator": enc(den, "encD_"+id),
					"excluded":    enc(excl, "encE_"+id),
				},
			}
		}

		summary := map[string]any{"quality": map[string]any{"Q01": q01}}
		dash := buildStudioDashboard(summary, nil, nil)
		if !dash.Quality.Complete || dash.Quality.Reason != nil {
			rt.Fatalf("expected complete dashboard for valid counts, got %+v", dash.Quality)
		}
		if len(dash.Categories) != len(wantOrder) {
			rt.Fatalf("category count = %d, want %d (%v)", len(dash.Categories), len(wantOrder), wantOrder)
		}
		for i, wantID := range wantOrder {
			if dash.Categories[i].ID != wantID {
				rt.Fatalf("category[%d].ID = %q, want %q", i, dash.Categories[i].ID, wantID)
			}
		}
		if *dash.Quality.Numerator != wantNum || *dash.Quality.Denominator != wantDen || *dash.Quality.Excluded != wantExcl {
			rt.Fatalf("totals = (%d,%d,%d), want (%d,%d,%d)",
				*dash.Quality.Numerator, *dash.Quality.Denominator, *dash.Quality.Excluded,
				wantNum, wantDen, wantExcl)
		}

		rawJSON, err := json.Marshal(summary)
		if err != nil {
			rt.Fatalf("marshal summary: %v", err)
		}
		var stdDecoded map[string]any
		if err := json.Unmarshal(rawJSON, &stdDecoded); err != nil {
			rt.Fatalf("unmarshal summary: %v", err)
		}
		view := DashboardView(stdDecoded, nil, nil)
		qual := view["quality"].(map[string]any)
		if qual["complete"] != true || qual["numerator"] != float64(wantNum) || qual["denominator"] != float64(wantDen) || qual["excluded"] != float64(wantExcl) {
			rt.Fatalf("DashboardView(std json.Unmarshal) = %#v, want complete=true (%d,%d,%d)", qual, wantNum, wantDen, wantExcl)
		}

		badCat := wantOrder[rapid.IntRange(0, len(wantOrder)-1).Draw(rt, "badIdx")]
		badField := rapid.SampledFrom([]string{"numerator", "denominator", "excluded", "value"}).Draw(rt, "badField")
		badRate := map[string]any{"value": 0.5, "numerator": float64(1), "denominator": float64(2), "excluded": float64(0)}
		if badField == "value" {
			badRate["value"] = rapid.SampledFrom([]any{math.NaN(), math.Inf(1), math.Inf(-1), "bad", nil}).Draw(rt, "badRateVal")
		} else {
			badRate[badField] = badCountGen.Draw(rt, "badCountVal")
		}
		dashBad := buildStudioDashboard(map[string]any{"quality": map[string]any{"Q01": map[string]any{badCat: map[string]any{"rate": badRate}}}}, nil, nil)
		if dashBad.Quality.Complete || dashBad.Quality.Reason == nil {
			rt.Fatalf("corrupt field %s=%#v must mark quality incomplete: %+v", badField, badRate[badField], dashBad.Quality)
		}
		if badField != "value" {
			gotRate := dashBad.Categories[0].Rate
			var ptrField *int64
			switch badField {
			case "numerator":
				ptrField = gotRate.Numerator
			case "denominator":
				ptrField = gotRate.Denominator
			case "excluded":
				ptrField = gotRate.Excluded
			}
			if ptrField != nil {
				rt.Fatalf("unparseable %s=%#v must stay nil, got %d", badField, badRate[badField], *ptrField)
			}
		}

		trailing := rapid.StringMatching(`[a-z0-9{}\[\]]{1,12}`).Draw(rt, "trailing")
		if parseStrictJSONMap(`{"ok":1} ` + trailing) != nil {
			rt.Fatalf("parseStrictJSONMap accepted trailing token %q", trailing)
		}
	})
}
