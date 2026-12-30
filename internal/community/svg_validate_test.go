package community

import (
	"testing"

	"inferyard/internal/analysis"
)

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
		if !isAcceptableSubmissionSVG(tc.svg) {
			t.Errorf("expected accepted for %s", tc.name)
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
	}
	for _, tc := range rejected {
		if isAcceptableSubmissionSVG(tc.svg) {
			t.Errorf("expected rejected for %s", tc.name)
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

	got := selectSubmissionSVGs(outputs)
	if len(got) != 2 {
		t.Fatalf("expected 2 valid SVGs, got %d: %+v", len(got), got)
	}
	if got[0].CaseID != "case-good-cdata" || got[1].CaseID != "case-good-plain" {
		t.Fatalf("unexpected selected case IDs: %+v", got)
	}
	if cnt := ShareableSVGCount("zh-svg-pelican · 1.0.0", outputs); cnt != 2 {
		t.Fatalf("ShareableSVGCount=%d want 2", cnt)
	}
}
