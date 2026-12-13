package pages

import (
	"encoding/base64"
	"strings"
	"testing"

	"inferyard/studio/internal/inferyard"
)

func decodeEmbeddedSVG(t *testing.T, html string) string {
	t.Helper()
	const marker = `src="data:image/svg+xml;base64,`
	_, rest, ok := strings.Cut(html, marker)
	if !ok {
		t.Fatalf("missing svg data URI in %s", html)
	}
	b64, _, ok := strings.Cut(rest, `"`)
	if !ok {
		t.Fatalf("unterminated data URI in %s", html)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode embedded base64: %v", err)
	}
	return string(raw)
}

func TestBuildSVGPreviewHTMLSandboxNamespaceAndSizeLimit(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><circle r="6"><animate attributeName="r" values="6;9;6" dur="1s" repeatCount="indefinite"/></circle></svg>`
	html, ok := buildSVGPreviewHTML(svg)
	if !ok || !strings.Contains(html, "default-src 'none'; img-src data:; style-src 'unsafe-inline';") {
		t.Fatalf("invalid SVG preview HTML / CSP: ok=%v html=%s", ok, html)
	}
	if got := decodeEmbeddedSVG(t, html); got != svg {
		t.Fatalf("expected existing xmlns SVG preserved verbatim, got %q", got)
	}
	if strings.Contains(html, "<svg") || strings.Contains(html, "<script>") {
		t.Fatalf("raw SVG markup must never be embedded directly in HTML: %s", html)
	}

	for _, tc := range []struct {
		name, input, want string
		wantOK            bool
	}{
		{"existing default SVG namespace preserved", `<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`, true},
		{"prefixed SVG namespace preserved", `<svg:svg xmlns:svg="http://www.w3.org/2000/svg"><svg:circle r="4"/></svg:svg>`, `<svg:svg xmlns:svg="http://www.w3.org/2000/svg"><svg:circle r="4"/></svg:svg>`, true},
		{"bare svg injects default namespace", `<svg viewBox="0 0 64 64"><circle r="6"><animate attributeName="r" values="6;9;6" dur="1s"/></circle></svg>`, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle r="6"><animate attributeName="r" values="6;9;6" dur="1s"/></circle></svg>`, true},
		{"empty double-quoted xmlns replaced in place", `<svg xmlns="" viewBox="0 0 64 64"><circle r="4"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle r="4"/></svg>`, true},
		{"empty single-quoted xmlns replaced while preserving xmlns:xlink", `<svg xmlns:xlink="http://www.w3.org/1999/xlink" xmlns=''><circle r="4"/></svg>`, `<svg xmlns:xlink="http://www.w3.org/1999/xlink" xmlns='http://www.w3.org/2000/svg'><circle r="4"/></svg>`, true},
		{"xmlns inside another attribute value is never corrupted", `<svg aria-label="sample xmlns=''"><circle r="6"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg" aria-label="sample xmlns=''"><circle r="6"/></svg>`, true},
		{"utf8 BOM bare svg injects namespace after BOM", "\ufeff<svg><circle r=\"4\"/></svg>", "\ufeff<svg xmlns=\"http://www.w3.org/2000/svg\"><circle r=\"4\"/></svg>", true},
		{"xml decl and comment prolog injects namespace on root svg", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- pelican -->\n<svg xmlns:xlink=\"http://www.w3.org/1999/xlink\"><circle r=\"4\"/></svg>", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- pelican -->\n<svg xmlns=\"http://www.w3.org/2000/svg\" xmlns:xlink=\"http://www.w3.org/1999/xlink\"><circle r=\"4\"/></svg>", true},
		{"non-SVG namespace rejected without rewriting", `<svg xmlns="http://example.com"><circle r="4"/></svg>`, "", false},
		{"ISO-8859-1 bare svg still gets SVG namespace", `<?xml version="1.0" encoding="ISO-8859-1"?><svg><circle r="4"/></svg>`, `<?xml version="1.0" encoding="ISO-8859-1"?><svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`, true},
		{"US-ASCII bare svg still gets SVG namespace", `<?xml version="1.0" encoding="US-ASCII"?><svg><circle r="4"/></svg>`, `<?xml version="1.0" encoding="US-ASCII"?><svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, ok := buildSVGPreviewHTML(tc.input)
			if ok != tc.wantOK {
				t.Fatalf("buildSVGPreviewHTML ok=%v, want %v", ok, tc.wantOK)
			}
			if ok {
				if got := decodeEmbeddedSVG(t, doc); got != tc.want {
					t.Fatalf("embedded svg = %q, want %q", got, tc.want)
				}
			}
		})
	}
	if _, ok := buildSVGPreviewHTML(""); ok {
		t.Fatal("empty SVG must be rejected")
	}
	if _, ok := buildSVGPreviewHTML(strings.Repeat("a", inferyard.StudioMaxSVGBytes+1)); ok {
		t.Fatal("oversized SVG must be rejected")
	}
}
