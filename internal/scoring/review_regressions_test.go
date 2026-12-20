package scoring

import (
	"encoding/json"
	"io/fs"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
)

func TestReviewRegressionsFloatOrderASCIIStructuredAndSVG(t *testing.T) {
	rawBundle, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-core.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := NewContext()
	bundleDoc, err := ctx.PrepareBundleBytes(rawBundle)
	if err != nil {
		t.Fatal(err)
	}
	policy := mapField(bundleDoc, "answer_policy")

	// 1. JSON float rounding (6.5000000000000001 -> pass) and overflow (1e309 -> json_parse_ok=false).
	var ext02Raw []byte
	var rawTop struct {
		Cases []json.RawMessage `json:"cases"`
	}
	if err := json.Unmarshal(rawBundle, &rawTop); err != nil {
		t.Fatal(err)
	}
	for _, rc := range rawTop.Cases {
		if strings.Contains(string(rc), `"case_id": "extraction-02"`) || strings.Contains(string(rc), `"case_id":"extraction-02"`) {
			ext02Raw = rc
			break
		}
	}
	if len(ext02Raw) == 0 {
		t.Fatal("extraction-02 not found in zh-core.json")
	}
	var ext02Meta struct {
		ReferenceAnswer string `json:"reference_answer"`
	}
	if err := json.Unmarshal(ext02Raw, &ext02Meta); err != nil {
		t.Fatal(err)
	}
	ansNear := strings.Replace(ext02Meta.ReferenceAnswer, "6.5", "6.5000000000000001", 1)
	resNear, err := ScoreCaseBytes(ext02Raw, ansNear, policy, ScorerVersion, "")
	if err != nil {
		t.Fatalf("ScoreCaseBytes near float: %v", err)
	}
	if resNear["quality_state"] != "pass" {
		t.Errorf("extraction-02 6.5000000000000001 quality_state = %v, want pass", resNear["quality_state"])
	}
	// Verify ScoreCaseBytes preserves declaration order identical to PrepareBundleBytes (/product_name first).
	resRefOneShot, err := ScoreCaseBytes(ext02Raw, ext02Meta.ReferenceAnswer, policy, ScorerVersion, "")
	if err != nil {
		t.Fatal(err)
	}
	resRefBundle, err := ctx.Score("extraction-02", ext02Meta.ReferenceAnswer, policy, ScorerVersion, "")
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := canonicaljson.MarshalCompact(resRefOneShot)
	b2, _ := canonicaljson.MarshalCompact(resRefBundle)
	if string(b1) != string(b2) {
		t.Errorf("ScoreCaseBytes differs from PrepareBundleBytes:\n  oneshot: %s\n  bundle:  %s", b1, b2)
	}
	ansOverflow := strings.Replace(ext02Meta.ReferenceAnswer, "6.5", "1e309", 1)
	resOverflow, err := ctx.Score("extraction-02", ansOverflow, policy, ScorerVersion, "")
	if err != nil {
		t.Fatalf("Score overflow float: %v", err)
	}
	if resOverflow["json_parse_ok"] != false {
		t.Errorf("extraction-02 1e309 json_parse_ok = %v, want false", resOverflow["json_parse_ok"])
	}

	// 2. Python (?a) ASCII regex flag must compile and match ASCII-only classes.
	asciiRe, err := CompilePythonRegex(`(?a)^\w+$`)
	if err != nil {
		t.Fatalf("CompilePythonRegex((?a)^\\w+$) failed: %v", err)
	}
	if ok, _ := asciiRe.MatchString("abc_1"); !ok {
		t.Error("(?a)^\\w+$ should match abc_1")
	}
	if ok, _ := asciiRe.MatchString("中文"); ok {
		t.Error("(?a)^\\w+$ must not match 中文")
	}
	asciiIC, err := CompilePythonRegex(`(?ai)^api$`)
	if err != nil {
		t.Fatalf("CompilePythonRegex((?ai)^api$) failed: %v", err)
	}
	if ok, _ := asciiIC.MatchString("apı"); ok {
		t.Error("(?ai)^api$ must not match Unicode dotless-i apı")
	}
	// Verify ASCII \b, \B, and negated classes [\W], [\D], [\S] match Python on mixed CJK+ASCII text.
	for _, tc := range []struct {
		pat  string
		text string
		want bool
	}{
		{`(?a)\bHTTP\b`, "标准HTTP协议", true},
		{`(?a)\bHTTP\b`, "xHTTPy", false},
		{`(?a)\BHTTP\B`, "xHTTPy", true},
		{`(?a)\BHTTP\B`, "标准HTTP协议", false},
		{`(?a)^[\W]`, "标准HTTP协议", true},
		{`(?a)^[\W]`, "A标准", false},
		{`(?a)^[\D]`, "９全角数字", true},
		{`(?a)^[\S]`, "\u3000全角空格", true},
		{`(?a)^[\W]`, "😀emoji", true},
		{`(?a)^[\W]$`, `\`, true},
		{`(?a)^[\W]$`, `]`, true},
		{`(?a)^[\W]$`, `[`, true},
		{`(?a)^[\W]$`, `^`, true},
		{`(?a)^[\W]$`, `_`, false},
		{`(?a)^[^\W]$`, `_`, true},
		{`(?a)^[^\W]$`, "中", false},
	} {
		re, cErr := CompilePythonRegex(tc.pat)
		if cErr != nil {
			t.Fatalf("CompilePythonRegex(%q): %v", tc.pat, cErr)
		}
		if ok, _ := re.MatchString(tc.text); ok != tc.want {
			t.Errorf("pattern %q on %q = %v, want %v", tc.pat, tc.text, ok, tc.want)
		}
	}
	// End-to-end score regressions on instruction-16 with appended (?a)/(?ai)/comment/charclass regexes.
	var inst16Raw []byte
	for _, rc := range rawTop.Cases {
		if strings.Contains(string(rc), `"case_id": "instruction-16"`) || strings.Contains(string(rc), `"case_id":"instruction-16"`) {
			inst16Raw = rc
			break
		}
	}
	if len(inst16Raw) == 0 {
		t.Fatal("instruction-16 not found in zh-core.json")
	}
	for _, probe := range []struct {
		extraPat  string
		replace   [2]string
		wantState string
	}{
		{extraPat: `(?a)\bHTTP\b`, wantState: "pass"},
		{extraPat: `(?a)^[\W]`, wantState: "pass"},
		{extraPat: `(?ai)SQL[\W]te`, wantState: "fail"},
		{extraPat: `(?ai)SQL[\W]te`, replace: [2]string{"SQLite", "SQLKte"}, wantState: "fail"},
		{extraPat: `(?ai)SQL[^\W]te`, wantState: "pass"},
		{extraPat: `(?ai)SQL[^\W]te`, replace: [2]string{"SQLite", "SQLKte"}, wantState: "fail"},
		{extraPat: `(?ai)\b300\b`, replace: [2]string{"传感器报文", "传感器300K报文"}, wantState: "pass"},
		{extraPat: `(?ai)(?P<fmt>json)`, wantState: "pass"},
		{extraPat: `(?ai)(json)/\1`, replace: [2]string{"JSON记录", "JSON/json记录"}, wantState: "pass"},
		{extraPat: `(?ai)[\x61-\x7a]{4}`, wantState: "pass"},
		{extraPat: `(?ai)\x68ttp`, wantState: "pass"},
		{extraPat: `(?ai)300[a-z]`, replace: [2]string{"传感器报文", "传感器300K报文"}, wantState: "fail"},
		{extraPat: `(?ai)300[a-z]`, replace: [2]string{"传感器报文", "传感器300K报文"}, wantState: "pass"},
		{extraPat: `(?ai)café`, replace: [2]string{"传感器报文", "传感器CAFÉ报文"}, wantState: "fail"},
		{extraPat: `(?ai)café`, replace: [2]string{"传感器报文", "传感器CAFé报文"}, wantState: "pass"},
		{extraPat: `(?ai)300[a-\xff]`, replace: [2]string{"传感器报文", "传感器300K报文"}, wantState: "pass"},
		{extraPat: `(?ai)300[^a-\xff]`, replace: [2]string{"传感器报文", "传感器300K报文"}, wantState: "fail"},
		{extraPat: `(?ai)300[\t-Z]`, replace: [2]string{"传感器报文", "传感器300k报文"}, wantState: "pass"},
		{extraPat: `(?ai)300[A-\]]`, replace: [2]string{"传感器报文", "传感器300K报文"}, wantState: "pass"},
		{extraPat: `(?ai)300[a-z-0]`, replace: [2]string{"传感器报文", "传感器300-报文"}, wantState: "pass"},
		{extraPat: `(?ai)300[A-B-z]`, replace: [2]string{"传感器报文", "传感器300c报文"}, wantState: "fail"},
		{extraPat: `(?ai)300[\w-]`, replace: [2]string{"传感器报文", "传感器300-报文"}, wantState: "pass"},
		{extraPat: `300[--/]`, replace: [2]string{"传感器报文", "传感器300.报文"}, wantState: "pass"},
		{extraPat: `300[!--]`, replace: [2]string{"传感器报文", "传感器300+报文"}, wantState: "pass"},
		{extraPat: `(?ai)300[\--a]`, replace: [2]string{"传感器报文", "传感器300k报文"}, wantState: "pass"},
		{extraPat: `(?x)300  # old rule: 300[a-\d]`, replace: [2]string{"传感器报文", "传感器300报文"}, wantState: "pass"},
		{extraPat: `300(?#old rule: 300[a-\d])`, replace: [2]string{"传感器报文", "传感器300报文"}, wantState: "pass"},
		{extraPat: `(?#a\)b)300`, replace: [2]string{"传感器报文", "传感器300报文"}, wantState: "pass"},
	} {
		var item map[string]any
		if err := json.Unmarshal(inst16Raw, &item); err != nil {
			t.Fatal(err)
		}
		rules := item["rules"].(map[string]any)
		origMatches, _ := rules["regex_matches"].([]any)
		rules["regex_matches"] = append(origMatches, probe.extraPat)
		modRaw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		refAns := stringField(item, "reference_answer")
		if probe.replace[0] != "" {
			refAns = strings.Replace(refAns, probe.replace[0], probe.replace[1], 1)
		}
		gotMap, err := ScoreCaseBytes(modRaw, refAns, policy, ScorerVersion, "")
		if err != nil {
			t.Fatalf("ScoreCaseBytes(%s): %v", probe.extraPat, err)
		}
		if gotMap["quality_state"] != probe.wantState {
			t.Errorf("instruction-16 + %s (replace=%v) quality_state = %v, want %s (details=%+v)",
				probe.extraPat, probe.replace, gotMap["quality_state"], probe.wantState, gotMap)
		}
	}

	for _, badPat := range []string{`300[a-\d]`, `300[\w-0]`, `(?ai)300[a-\s]`} {
		if _, err := CompilePythonRegex(badPat); err == nil {
			t.Errorf("CompilePythonRegex(%q) unexpectedly succeeded; Python rejects shorthand range", badPat)
		}
	}

	// 3. Structured case referencing missing pointer path in rules.fields must fail Prepare.
	badStructured := map[string]any{
		"case_id":  "structured-bad",
		"category": "structured",
		"rules": map[string]any{
			"json_schema":    map[string]any{"type": "object"},
			"expected":       map[string]any{"present": "ok"},
			"fields":         []any{"/missing"},
			"array_matching": "ordered",
		},
	}
	if err := NewContext().Prepare([]map[string]any{badStructured}); err == nil {
		t.Error("Prepare accepted structured case with absent rules.fields path /missing")
	}

	// 4. SVG validation rejects multiple root elements and unbound XML namespace prefixes.
	for _, bad := range []string{
		"```svg\n<svg/><svg/>\n```",
		"```svg\n<svg><use xlink:href=\"#a\"/></svg>\n```",
	} {
		if got := InspectSVGContent(bad); got.Status != "malformed" {
			t.Errorf("InspectSVGContent(%q) = %q, want malformed", bad, got.Status)
		}
	}
	goodNS := "```svg\n<svg xmlns=\"http://www.w3.org/2000/svg\" xmlns:xlink=\"http://www.w3.org/1999/xlink\"><use xlink:href=\"#a\"/></svg>\n```"
	if got := InspectSVGContent(goodNS); got.Status != "ok" {
		t.Errorf("InspectSVGContent(valid xlink ns) = %q, want ok", got.Status)
	}
}

func TestContextConcurrentScoreAndIdentity(t *testing.T) {
	rawBundle, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-core.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := NewContext()
	bundleDoc, err := ctx.PrepareBundleBytes(rawBundle)
	if err != nil {
		t.Fatal(err)
	}
	policy := mapField(bundleDoc, "answer_policy")
	rawCases, _ := bundleDoc["cases"].([]any)
	type sample struct {
		id, ref string
	}
	var samples []sample
	for _, rc := range rawCases {
		cm, ok := rc.(map[string]any)
		if !ok {
			continue
		}
		cat := stringField(cm, "category")
		if cat == "structured" || cat == "instruction" || cat == "extraction" {
			if ref := stringField(cm, "reference_answer"); ref != "" {
				samples = append(samples, sample{id: stringField(cm, "case_id"), ref: ref})
			}
		}
	}
	if len(samples) == 0 {
		t.Fatal("expected prepared scoring cases")
	}

	const workers = 16
	start := make(chan struct{})
	errCh := make(chan error, workers*3)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(worker int) {
			defer wg.Done()
			<-start
			ver := SupportedVersions[worker%len(SupportedVersions)]
			if _, idErr := ctx.Identity(ver); idErr != nil {
				errCh <- idErr
				return
			}
			s := samples[worker%len(samples)]
			if _, scoreErr := ctx.Score(s.id, s.ref, policy, ver, "stop"); scoreErr != nil {
				errCh <- scoreErr
				return
			}
			if _, missErr := ctx.Missing("qa", "empty", ver); missErr != nil {
				errCh <- missErr
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent scoring failed: %v", e)
	}
}

func TestWave2AMathUnitsAndSVGRewindParity(t *testing.T) {
	// Math unit matching with precompiled regex + prefix scan: longest valid numeric prefix wins.
	if got, ok := matchNumberWithUnits("42.5元", []string{"元", "人民币"}); !ok || got != "42.5" {
		t.Fatalf("matchNumberWithUnits(42.5元) = (%q, %v), want (42.5, true)", got, ok)
	}
	if got, ok := matchNumberWithUnits("100 %", []string{"%"}); !ok || got != "100" {
		t.Fatalf("matchNumberWithUnits(100 %%) = (%q, %v), want (100, true)", got, ok)
	}
	if _, ok := matchNumberWithUnits("42.5kg", []string{"元"}); ok {
		t.Fatal("matchNumberWithUnits unexpectedly matched mismatched unit")
	}
	if !hasClosingTag("<html><body><svg></svg></body></html \t\n>", "html") {
		t.Fatal("hasClosingTag failed exact tag with trailing whitespace")
	}
	if hasClosingTag("<html><svg></svg></HTML>", "html") {
		t.Fatal("hasClosingTag must remain case-sensitive like XML closing regex")
	}
	if hasClosingTag("<html><svg></svg></htmlx>", "html") {
		t.Fatal("hasClosingTag unexpectedly matched prefix tag name")
	}
	if got := rewindDocStart("prefix <html><svg></svg></html>", 13); got != 7 {
		t.Fatalf("rewindDocStart = %d, want 7", got)
	}
	if got := rewindDocStart("prefix <g>noise <svg></svg></g>", 16); got != 7 {
		t.Fatalf("rewindDocStart(wrapped non-chained) = %d, want 7", got)
	}
}

func TestSVGNamespacePrefixesAndQuotedTagExtraction(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"undeclared_attr_prefix_matching_uri", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="foo"><g foo:x="1"/></svg>`, "malformed"},
		{"undeclared_elem_prefix_matching_uri", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="foo"><foo:g/></svg>`, "malformed"},
		{"declared_attr_prefix", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="foo"><g a:x="1"/></svg>`, "ok"},
		{"clear_default_ns", `<svg xmlns="http://www.w3.org/2000/svg"><g xmlns=""><circle r="1"/></g></svg>`, "ok"},
		{"clear_default_ns_keeps_prefixes", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><g xmlns=""><use xlink:href="#a"/></g></svg>`, "ok"},
		{"prefix_out_of_scope", `<svg xmlns="http://www.w3.org/2000/svg"><g xmlns:a="http://ex.com"><a:rect/></g><a:circle/></svg>`, "malformed"},
		{"mismatched_prefix_close", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="u" xmlns:b="u"><a:g></b:g></svg>`, "malformed"},
		{"duplicate_expanded_attr", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="u" xmlns:b="u" a:x="1" b:x="2"/>`, "malformed"},
		{"duplicate_raw_attr", `<svg xmlns="http://www.w3.org/2000/svg"><g x="1" x="2"/></svg>`, "malformed"},
		{"rebind_xml_wrong_uri", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xml="http://wrong.example"/>`, "malformed"},
		{"declare_xmlns_prefix", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xmlns="http://ex.com"/>`, "malformed"},
		{"bind_other_to_xml_uri", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="http://www.w3.org/XML/1998/namespace"/>`, "malformed"},
		{"builtin_xml_prefix", `<svg xmlns="http://www.w3.org/2000/svg"><text xml:space="preserve">ok</text></svg>`, "ok"},
		{"rebind_prefix_in_child", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="foo"><g xmlns:a="bar"><a:rect/></g></svg>`, "ok"},
		{"child_default_ns", `<svg xmlns="http://www.w3.org/2000/svg"><g xmlns="http://example.com"><circle/></g></svg>`, "ok"},
		{"wrong_root_default_ns", `<svg xmlns="http://example.com"><circle/></svg>`, "malformed"},
		{"prefixed_svg_root_fenced", "```svg\n<s:svg xmlns:s=\"http://www.w3.org/2000/svg\"><s:circle r=\"1\"/></s:svg>\n```", "ok"},
		{"escaped_close_svg_in_attr", `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="&lt;/svg&gt;">ok</desc><circle r="1"/></svg>`, "ok"},
		{"escaped_open_svg_in_attr", `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="&lt;svg&gt;">ok</desc><circle r="1"/></svg>`, "ok"},
		{"quoted_gt_in_attr", `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="a > b">ok</desc><circle r="1"/></svg>`, "ok"},
		{"pi_with_close_svg", `<svg xmlns="http://www.w3.org/2000/svg"><?pi data="</svg>"?><circle r="1"/></svg>`, "ok"},
		{"double_colon_attr", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a="foo"><g a:b:c="1"/></svg>`, "malformed"},
	} {
		got := InspectSVGContent(tc.raw)
		if got.Status != tc.want {
			t.Errorf("%s: InspectSVGContent = %q, want %q (raw=%s)", tc.name, got.Status, tc.want, tc.raw)
		}
		if tc.want == "ok" && !strings.HasPrefix(tc.raw, "```") && got.SVG != nil && *got.SVG != tc.raw {
			t.Errorf("%s: extracted SVG = %q, want %q", tc.name, *got.SVG, tc.raw)
		}
	}

	// Verify ExtractSVG keeps balanced extraction on quoted <svg> / </svg> across non-svg tags,
	// while InspectSVGContent keeps strict XML validation (unescaped '<' in attr values is malformed XML 1.0).
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"quoted_close_svg_in_attr", `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="</svg>">ok</desc><circle r="1"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="</svg>">ok</desc><circle r="1"/></svg>`},
		{"single_quoted_close_svg_in_attr", `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note='</svg>'>ok</desc><circle r="1"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note='</svg>'>ok</desc><circle r="1"/></svg>`},
		{"quoted_gt_and_close_svg", `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="a > b </svg>">ok</desc><circle r="1"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="a > b </svg>">ok</desc><circle r="1"/></svg>`},
		{"nested_svg_with_quoted_close", `<svg xmlns="http://www.w3.org/2000/svg"><svg><desc data-note="</svg>">ok</desc></svg></svg>`, `<svg xmlns="http://www.w3.org/2000/svg"><svg><desc data-note="</svg>">ok</desc></svg></svg>`},
		{"quoted_open_svg_trailing", `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="<svg>">ok</desc></svg> trailing <svg/>`, `<svg xmlns="http://www.w3.org/2000/svg"><desc data-note="<svg>">ok</desc></svg>`},
	} {
		extracted, ok := ExtractSVG(tc.raw)
		if !ok || extracted != tc.want {
			t.Errorf("%s: ExtractSVG = (%q, %v), want (%q, true)", tc.name, extracted, ok, tc.want)
		}
		if got := InspectSVGContent(tc.raw); got.Status != "malformed" {
			t.Errorf("%s: InspectSVGContent = %q, want malformed under strict XML 1.0", tc.name, got.Status)
		}
	}
}

func TestInstructionWhitespaceOnlyFailsNonEmptyInV3(t *testing.T) {
	rules, err := scoreInstructionRules(map[string]any{}, "   \n\t  ", map[string]any{
		"strip_line_edges":   false,
		"ignore_empty_lines": false,
	}, true, nil)
	if err != nil {
		t.Fatalf("scoreInstructionRules: %v", err)
	}
	if len(rules) == 0 || rules[0]["rule"] != "nonempty_final_answer" || rules[0]["passed"] != false {
		t.Fatalf("expected nonempty_final_answer=false for whitespace-only answer in v3, got %+v", rules)
	}
}
