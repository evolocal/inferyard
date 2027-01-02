package community

import (
	"context"
	"encoding/json"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/store"
)

func projectStoreRunWithSVGs(t *testing.T, runID string, outputs []analysis.SVGRequestOutput) SubmissionPayload {
	t.Helper()
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })
	type svgRow struct {
		CaseID       string `json:"case_id"`
		ResponseText string `json:"response_text"`
	}
	rows := make([]svgRow, 0, len(outputs))
	for _, item := range outputs {
		resp := ""
		if item.SVG != nil {
			resp = *item.SVG
		}
		rows = append(rows, svgRow{CaseID: item.CaseID, ResponseText: resp})
	}
	svgJSON, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal svg outputs: %v", err)
	}
	cfgJSON := `{"model":{"display_name":"Qwen3-4B-Q4_K_M","artifact_id":"Qwen3-4B-Q4_K_M.gguf"},"engine":{"adapter":"prism_llama_server_v1","family":"llama-cpp","backend":"metal"},"conditions":{"context_size":8192},"generation":{"reasoning_mode":"off"}}`
	envJSON := `{"gpu_model":"Apple M3 Max","cpu_model":"Apple M3 Max","memory_total_bytes":68719476736}`
	totalCases := int64(max(len(rows), 1))
	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID: runID, RunPath: "db://runs/" + runID, BundleID: "zh-svg-pelican", BundleVersion: "1.0.0",
		ModelName: "Qwen3-4B-Q4_K_M", EngineName: "prism_llama_server_v1", EngineFamily: "llama-cpp", Backend: "metal",
		ContextSize: 8192, TotalCases: totalCases, ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: envJSON,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	decodeTPS := 50.0
	if _, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID: runID, Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		ScorerVersion: "phase2.v3", BundleVersion: "1.0.0", TotalCases: totalCases,
		DecodeTPS: &decodeTPS, ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: envJSON, SVGOutputsJSON: string(svgJSON),
	}); err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	sub, err := ProjectStoreRun(ctx, wdb, runID, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	return sub
}

func TestIsAcceptableSubmissionSVGWhitelistAndCDATA(t *testing.T) {
	accepted := []struct {
		name string
		svg  string
	}{
		{
			name: "style_cdata_basic",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><style><![CDATA[.wing { fill: #fff; } g > path { stroke: #111; }]]></style><g><path d="M0 0 L10 10"/></g></svg>`,
		},
		{
			name: "style_cdata_multiline_with_xml_decl",
			svg:  "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 200 200\"><style>\n  <![CDATA[\n    .wheel { stroke: #2563eb; }\n  ]]>\n</style><circle class=\"wheel\" cx=\"50\" cy=\"50\" r=\"20\"/></svg>",
		},
		{
			name: "safe_smil_animation",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g><circle r="10"/><animateTransform attributeName="transform" type="rotate" from="0 50 50" to="360 50 50" dur="2s" repeatCount="indefinite"/></g></svg>`,
		},
	}
	for _, tc := range accepted {
		svg := tc.svg
		if got := ShareableSVGCount("zh-svg-pelican · 1.0.0", []analysis.SVGRequestOutput{{CaseID: "case-1", Status: "ok", SVG: &svg}}); got != 1 {
			t.Errorf("expected accepted for %s, ShareableSVGCount=%d", tc.name, got)
		}
	}

	rejected := []struct {
		name string
		svg  string
	}{
		{name: "script_tag", svg: `<svg><script>alert(1)</script></svg>`},
		{name: "foreign_object", svg: `<svg><foreignObject><body/></foreignObject></svg>`},
		{name: "set_tag", svg: `<svg><set attributeName="onbegin" to="alert(1)"/></svg>`},
		{name: "event_handler", svg: `<svg onload="alert(1)"><circle r="5"/></svg>`},
		{name: "javascript_href", svg: `<svg><a href="javascript:alert(1)"><rect width="10" height="10"/></a></svg>`},
		{name: "data_uri_use", svg: `<svg><use href="data:image/svg+xml;base64,PHN2Zy8+"/></svg>`},
		{name: "style_cdata_unsafe_url", svg: `<svg><style><![CDATA[a { background: url(javascript:alert(1)); }]]></style></svg>`},
		{name: "style_cdata_data_url", svg: `<svg><style><![CDATA[a { background: url(data:image/svg+xml,foo); }]]></style></svg>`},
		{name: "style_cdata_import", svg: `<svg><style><![CDATA[@import url("https://evil.example/a.css");]]></style></svg>`},
		{name: "style_cdata_tag_breakout", svg: `<svg><style><![CDATA[</style><script>alert(1)</script>]]></style></svg>`},
		{name: "style_split_cdata_js", svg: `<svg><style>a{background:url(java<![CDATA[script:alert(1)]]>)}</style></svg>`},
		{name: "style_cdata_unclosed", svg: `<svg><style><![CDATA[.a{fill:red;}</style></svg>`},
		{name: "style_comment_lt", svg: `<svg><style><!-- <script>alert(1)</script> --></style></svg>`},
		{name: "mixed_case_css_lpar", svg: `<svg><style>a{background:url&Lpar;javascript&CoLoN;alert(1)&Rpar;}</style></svg>`},
		{name: "mixed_case_tab_space", svg: `<svg><a href="java&Tab;script&NewLine;&Colon;alert(1)"><rect width="1" height="1"/></a></svg>`},
	}
	for _, tc := range rejected {
		svg := tc.svg
		if got := ShareableSVGCount("zh-svg-pelican · 1.0.0", []analysis.SVGRequestOutput{{CaseID: "case-1", Status: "ok", SVG: &svg}}); got != 0 {
			t.Errorf("expected rejected for %s, ShareableSVGCount=%d", tc.name, got)
		}
	}
}

func TestSelectSubmissionSVGsFiltersUnsafeWithoutDroppingValid(t *testing.T) {
	goodCDATA := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 120"><style><![CDATA[g > circle { fill: #2563eb; }]]></style><g><circle cx="60" cy="60" r="24"/></g></svg>`
	badScript := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><circle r="10"/></svg>`
	badForeign := `<svg xmlns="http://www.w3.org/2000/svg"><foreignObject width="10" height="10"><div/></foreignObject></svg>`
	badSet := `<svg xmlns="http://www.w3.org/2000/svg"><set attributeName="onbegin" to="alert(1)"/></svg>`
	badEvent := `<svg xmlns="http://www.w3.org/2000/svg" onclick="alert(1)"><rect width="10" height="10"/></svg>`
	badData := `<svg xmlns="http://www.w3.org/2000/svg"><use href="data:image/svg+xml;base64,PHN2Zy8+"/></svg>`
	goodPlain := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" fill="#10b981"/></svg>`

	outputs := []analysis.SVGRequestOutput{
		{CaseID: "case-bad-script", Status: "ok", SVG: &badScript},
		{CaseID: "case-good-cdata", Status: "ok", SVG: &goodCDATA},
		{CaseID: "case-bad-foreign", Status: "ok", SVG: &badForeign},
		{CaseID: "case-bad-set", Status: "ok", SVG: &badSet},
		{CaseID: "case-bad-event", Status: "ok", SVG: &badEvent},
		{CaseID: "case-bad-data", Status: "ok", SVG: &badData},
		{CaseID: "case-good-plain", Status: "ok", SVG: &goodPlain},
	}

	if cnt := ShareableSVGCount("zh-svg-pelican · 1.0.0", outputs); cnt != 2 {
		t.Fatalf("ShareableSVGCount=%d want 2", cnt)
	}
	sub := projectStoreRunWithSVGs(t, "db-svg-filter", outputs)
	if len(sub.SVGOutputs) != 2 {
		t.Fatalf("expected 2 valid SVGs, got %d: %+v", len(sub.SVGOutputs), sub.SVGOutputs)
	}
	if sub.SVGOutputs[0].CaseID != "case-good-cdata" || sub.SVGOutputs[1].CaseID != "case-good-plain" {
		t.Fatalf("unexpected selected case IDs: %+v", sub.SVGOutputs)
	}
}

func TestShareableSVGCountRejectsAdvancedXSSVectorsAndAcceptsClean(t *testing.T) {
	malicious := []struct {
		name string
		svg  string
	}{
		{name: "css_hex_escape_url", svg: `<svg xmlns="http://www.w3.org/2000/svg"><style>body{background:\75 rl(javascript:alert(1))}</style><rect width="10" height="10"/></svg>`},
		{name: "css_hex_escape_data_url", svg: `<svg xmlns="http://www.w3.org/2000/svg"><style>rect{fill:url(\64 ata:text/html,x)}</style><rect width="10" height="10"/></svg>`},
		{name: "css_hex_escape_import", svg: `<svg xmlns="http://www.w3.org/2000/svg"><style>@im\70 ort url(https://evil.invalid/a.css);</style><rect width="10" height="10"/></svg>`},
		{name: "css_comment_expression", svg: `<svg xmlns="http://www.w3.org/2000/svg"><style>rect{width:ex/*c*/pression(alert(1))}</style><rect width="10" height="10"/></svg>`},
		{name: "inline_style_css_hex_escape", svg: `<svg xmlns="http://www.w3.org/2000/svg"><rect style="background:\75 rl(javascript:alert(1))" width="10" height="10"/></svg>`},
		{name: "doctype_entity_decl", svg: `<!DOCTYPE svg [<!ENTITY x "y">]><svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>`},
		{name: "animate_attributename_href", svg: `<svg xmlns="http://www.w3.org/2000/svg"><animate attributeName="href" to="https://evil.invalid"/></svg>`},
		{name: "xhtml_namespace", svg: `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><rect width="10" height="10"/></svg>`},
		{name: "numeric_entity_js_scheme", svg: `<svg xmlns="http://www.w3.org/2000/svg"><a href="&#106;avascript:alert(1)"><rect width="10" height="10"/></a></svg>`},
		{name: "hex_and_named_entity_js", svg: `<svg xmlns="http://www.w3.org/2000/svg"><a href="&#x6a;avascript&colon;alert(1)"><rect width="10" height="10"/></a></svg>`},
		{name: "mixed_case_named_entity", svg: `<svg xmlns="http://www.w3.org/2000/svg"><a href="javascript&CoLoN;alert(1)"><rect width="10" height="10"/></a></svg>`},
		{name: "tab_in_js_scheme", svg: "<svg xmlns=\"http://www.w3.org/2000/svg\"><a href=\"java\tscript:alert(1)\"><rect width=\"10\" height=\"10\"/></a></svg>"},
		{name: "vbscript_scheme", svg: `<svg xmlns="http://www.w3.org/2000/svg"><a href="vbscript:msgbox(1)"><rect width="10" height="10"/></a></svg>`},
		{name: "namespaced_event_attr", svg: `<svg xmlns="http://www.w3.org/2000/svg"><rect x:onload="alert(1)" width="10" height="10"/></svg>`},
		{name: "forbidden_iframe_tag", svg: `<svg xmlns="http://www.w3.org/2000/svg"><iframe>alert(1)</iframe></svg>`},
		{name: "forbidden_portal_tag", svg: `<svg xmlns="http://www.w3.org/2000/svg"><portal>alert(1)</portal></svg>`},
	}

	for _, tc := range malicious {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.svg
			got := ShareableSVGCount("zh-svg-pelican · 1.0.0", []analysis.SVGRequestOutput{{
				CaseID: "case_01",
				Status: "ok",
				SVG:    &raw,
			}})
			if got != 0 {
				t.Fatalf("ShareableSVGCount accepted malicious SVG %s: %s", tc.name, raw)
			}
		})
	}

	cleanPlain := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 160"><style>.c{fill:#112233;}</style><g><rect class="c" width="100" height="80"/></g></svg>`
	cleanWithDecl := `<?xml version="1.0" encoding="UTF-8"?>` + cleanPlain
	for _, tc := range []struct {
		name string
		svg  string
	}{
		{name: "clean_plain", svg: cleanPlain},
		{name: "clean_with_xml_decl", svg: cleanWithDecl},
	} {
		raw := tc.svg
		if got := ShareableSVGCount("zh-svg-pelican · 1.0.0", []analysis.SVGRequestOutput{{CaseID: "case_ok", Status: "ok", SVG: &raw}}); got != 1 {
			t.Fatalf("ShareableSVGCount(%s) = %d, want 1", tc.name, got)
		}
	}
	if got := ShareableSVGCount("zh-core · 3.1.0", []analysis.SVGRequestOutput{{CaseID: "case_ok", Status: "ok", SVG: &cleanPlain}}); got != 0 {
		t.Fatalf("ShareableSVGCount(non-svg suite) = %d, want 0", got)
	}
}
