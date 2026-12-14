package scoring

import (
	"io/fs"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/embedded"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestRegexCompatAllBundlePatternsAndDotlessI(t *testing.T) {
	entries, err := fs.Glob(embedded.BenchmarksFS(), "benchmarks/bundles/*.json")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(entries)
	totalPatterns := 0
	for _, entry := range entries {
		raw, err := fs.ReadFile(embedded.BenchmarksFS(), entry)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := canonicaljson.ParseStrict(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", entry, err)
		}
		doc := parsed.(map[string]any)
		for _, rawCase := range doc["cases"].([]any) {
			c := rawCase.(map[string]any)
			rules := mapField(c, "rules")
			for _, key := range []string{"regex_matches", "regex_forbidden"} {
				for _, pat := range stringSliceField(rules, key) {
					totalPatterns++
					if _, err := CompilePythonRegex(pat); err != nil {
						t.Errorf("%s case %s %s failed to compile %q: %v", entry, c["case_id"], key, pat, err)
					}
				}
			}
		}
	}
	if totalPatterns < 64 {
		t.Fatalf("expected >= 64 bundle regex patterns, got %d", totalPatterns)
	}

	// Explicitly verify Round-2 dotless-i anti-example (instruction-16 pattern).
	re, err := CompilePythonRegex(`(?i)(?<![A-Za-z])api`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"apı", true},
		{"APİ", true},
		{"ıapi", false},
		{"xapi", false},
		{"中文API接口", true},
	} {
		got, err := re.MatchString(tc.text)
		if err != nil {
			t.Fatalf("match %q: %v", tc.text, err)
		}
		if got != tc.want {
			t.Errorf("(?i)(?<![A-Za-z])api on %q = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestGoldenBundlesEvidenceSchemasAndScorers(t *testing.T) {
	// 1. Verify all 10 source-of-truth schemas in root schemas/ compile and match embedded bytes.
	stale, err := schemas.CheckParity(filepath.Join(repoRoot(t), "schemas"))
	if err != nil || len(stale) > 0 {
		t.Fatalf("schema drift detected: stale=%v err=%v", stale, err)
	}

	// 2. Verify all 4 built-in bundles parse cleanly and match their recorded review content_sha256.
	bundleEntries, err := fs.Glob(embedded.BenchmarksFS(), "benchmarks/bundles/*.json")
	if err != nil || len(bundleEntries) != 4 {
		t.Fatalf("expected 4 embedded bundles, got %v (err=%v)", bundleEntries, err)
	}
	for _, entry := range bundleEntries {
		raw, err := fs.ReadFile(embedded.BenchmarksFS(), entry)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := canonicaljson.ParseStrict(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", entry, err)
		}
		doc := parsed.(map[string]any)
		noRev := map[string]any{}
		for k, v := range doc {
			if k != "review_records" {
				noRev[k] = v
			}
		}
		gotContent, err := canonicaljson.Digest(noRev, false)
		if err != nil || len(gotContent) != 64 {
			t.Fatalf("bundle %s content_hash failed: %q err=%v", entry, gotContent, err)
		}
		if recs, ok := doc["review_records"].([]any); ok && len(recs) > 0 {
			last := recs[len(recs)-1].(map[string]any)
			if wantSHA := stringField(last, "content_sha256"); wantSHA != "" && wantSHA != gotContent {
				t.Errorf("bundle %s content_hash = %s, want review_record %s", entry, gotContent, wantSHA)
			}
		}
	}

	// Verify all embedded models/evidence/*.json parse strictly and hash deterministically.
	evEntries, err := fs.Glob(embedded.ModelsFS(), "models/evidence/*.json")
	if err != nil || len(evEntries) == 0 {
		t.Fatalf("expected embedded models/evidence/*.json, got %d (err=%v)", len(evEntries), err)
	}
	for _, entry := range evEntries {
		raw, err := fs.ReadFile(embedded.ModelsFS(), entry)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := canonicaljson.ParseStrict(raw)
		if err != nil {
			t.Fatalf("parse evidence %s: %v", entry, err)
		}
		d1, err := canonicaljson.Digest(parsed, true)
		if err != nil || len(d1) != 64 {
			t.Fatalf("digest evidence %s: %q err=%v", entry, d1, err)
		}
	}

	// 3. Score all reference answers in zh-core (120 cases) + zh-smoke (24 cases) across all 3 versions.
	bundlesData := map[string]map[string]any{}
	contexts := map[string]*Context{}
	totalCases := 0
	for _, bname := range []string{"zh-core.json", "zh-smoke.json"} {
		raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/"+bname)
		if err != nil {
			t.Fatal(err)
		}
		ctx := NewContext()
		doc, err := ctx.PrepareBundleBytes(raw)
		if err != nil {
			t.Fatalf("PrepareBundleBytes %s: %v", bname, err)
		}
		bundlesData[bname] = doc
		contexts[bname] = ctx
		policy := mapField(doc, "answer_policy")
		for _, rc := range doc["cases"].([]any) {
			totalCases++
			c := rc.(map[string]any)
			cid := stringField(c, "case_id")
			refAns := stringField(c, "reference_answer")
			for _, ver := range SupportedVersions {
				res, err := ctx.Score(cid, refAns, policy, ver, "")
				if err != nil {
					t.Fatalf("Score(%s, %s, %s): %v", bname, cid, ver, err)
				}
				if res["quality_state"] != "pass" {
					t.Errorf("reference answer failed: %s/%s@%s => %+v", bname, cid, ver, res)
				}
				wantVer := ver
				if ver == LegacyVersion {
					wantVer = RevisionVersion
				}
				if res["scorer_version"] != wantVer || res["scorer_sha256"] != ScorerHash(ver) {
					t.Errorf("scorer identity mismatch on %s/%s@%s: %+v", bname, cid, ver, res)
				}
			}
		}
	}
	if totalCases != 144 {
		t.Fatalf("expected 144 cases (120 zh-core + 24 zh-smoke), got %d", totalCases)
	}

	// 4. Explicit phase2.v1/.v2/.v3 divergence and adversarial edge regressions.
	corePolicy := mapField(bundlesData["zh-core.json"], "answer_policy")
	coreCtx := contexts["zh-core.json"]

	// Indented instruction-17 reference answer: phase2.v3 strips line edges per answer_policy -> pass;
	// phase2.v1 and phase2.v2 keep leading spaces -> fail!
	indentedInst17 := "  稳筑根基护服务畅行\n  快推迭代促目标早成\n  省简流程使协作更轻\n  安守底线让变更透明\n"
	for _, tc := range []struct {
		ver, wantState string
	}{
		{LegacyVersion, "fail"},
		{RevisionVersion, "fail"},
		{ScorerVersion, "pass"},
	} {
		res, err := coreCtx.Score("instruction-17", indentedInst17, corePolicy, tc.ver, "")
		if err != nil {
			t.Fatalf("instruction-17@%s: %v", tc.ver, err)
		}
		if res["quality_state"] != tc.wantState {
			t.Errorf("instruction-17 indented @%s = %v, want %s", tc.ver, res["quality_state"], tc.wantState)
		}
	}

	for _, tc := range []struct {
		caseID, answer, ver, finishReason, wantState string
	}{
		{"instruction-17", "  1. 第一步\n  2. 第二步\n  3. 第三步\n", LegacyVersion, "", "fail"},
		{"instruction-17", "  1. 第一步\n  2. 第二步\n  3. 第三步\n", RevisionVersion, "", "fail"},
		{"instruction-17", "  1. 第一步\n  2. 第二步\n  3. 第三步\n", ScorerVersion, "", "fail"},
		{"instruction-16", "apı 文档", ScorerVersion, "", "fail"},
		{"instruction-16", "ıapi 文档", ScorerVersion, "", "fail"},
		{"math-01", "+12.30 元。", LegacyVersion, "", "fail"},
		{"math-01", "1e-7", RevisionVersion, "", "fail"},
		{"math-01", "not-a-number", ScorerVersion, "length", "fail"},
		{"structured-01", `{"bad": 1}`, ScorerVersion, "", "fail"},
		{"qa-01", "**错误答案**。", ScorerVersion, "", "fail"},
		{"classification-01", "「错误」", ScorerVersion, "", "fail"},
	} {
		res, err := coreCtx.Score(tc.caseID, tc.answer, corePolicy, tc.ver, tc.finishReason)
		if err != nil {
			t.Fatalf("Score(%+v): %v", tc, err)
		}
		if res["quality_state"] != tc.wantState {
			t.Errorf("Score(%s@%s) = %v, want %s", tc.caseID, tc.ver, res["quality_state"], tc.wantState)
		}
	}
}

func TestSVGInspectionContract(t *testing.T) {
	cases := []struct {
		name       string
		input      string
		wantStatus string
		wantSubstr string
	}{
		{"empty", "", "not_found", ""},
		{"no_svg", "no svg here", "not_found", ""},
		{
			"strip_think_and_fenced_svg",
			"<think><svg></svg></think>\n```svg\n<svg xmlns=\"http://www.w3.org/2000/svg\"><circle r=\"5\"/></svg>\n```",
			"ok",
			`<circle r="5"/>`,
		},
		{
			"xml_pi_and_bad_comment",
			"Here is your diagram:\n<?xml version=\"1.0\"?>\n<!-- bad -- comment --->\n<svg width=\"10\" height=\"10\"><rect/></svg>\ntrailing text",
			"ok",
			`<svg width="10" height="10"><rect/></svg>`,
		},
		{"doctype_svg", "<!DOCTYPE svg><svg></svg>", "malformed", ""},
		{"nested_in_div", "<div><span><svg></svg></span></div>", "malformed", ""},
		{"malformed_unclosed", "<svg><unclosed></svg>", "malformed", ""},
		{"xhtml_wrapped", "<html xmlns=\"http://www.w3.org/1999/xhtml\"><svg/></html>", "malformed", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := InspectSVGContent(tc.input)
			if got.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q (full=%+v)", got.Status, tc.wantStatus, got)
			}
			if tc.wantStatus == "ok" {
				if got.SVG == nil || !strings.Contains(*got.SVG, tc.wantSubstr) || got.Bytes != len(*got.SVG) {
					t.Fatalf("unexpected ok SVG result: %+v", got)
				}
			} else if got.SVG != nil {
				t.Fatalf("expected nil SVG for status %q, got %q", got.Status, *got.SVG)
			}
		})
	}
	big := "<svg>" + strings.Repeat("a", MaxSVGBytes) + "</svg>"
	if got := InspectSVGContent(big); got.Status != "too_large" {
		t.Errorf("oversized SVG status = %q, want too_large", got.Status)
	}
}
