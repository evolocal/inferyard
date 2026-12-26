package scoring

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPropExtractBalancedSVGHandlesPIsAndQuotedAttributes(t *testing.T) {
	decoyGen := rapid.SampledFrom([]string{
		"</svg>", "<svg>", "<svg/>", "<svg id='x'>", "a>b</svg>", "<?pi?>", "plain",
	})
	proseGen := rapid.StringMatching(`[A-Za-z0-9 .,;:!?_-]{0,20}`)

	rapid.Check(t, func(t *rapid.T) {
		nestedDepth := rapid.IntRange(0, 2).Draw(t, "nestedDepth")
		var inner strings.Builder

		itemCount := rapid.IntRange(1, 5).Draw(t, "itemCount")
		for range itemCount {
			kind := rapid.IntRange(0, 3).Draw(t, "itemKind")
			decoy := decoyGen.Draw(t, "decoy")
			switch kind {
			case 0:
				target := rapid.SampledFrom([]string{"xml-stylesheet", "custom-pi", "render"}).Draw(t, "piTarget")
				safeDecoy := strings.ReplaceAll(decoy, "?>", "")
				fmt.Fprintf(&inner, `<?%s data="%s"?>`, target, safeDecoy)
			case 1:
				tag := rapid.SampledFrom([]string{"g", "rect", "text", "title", "path"}).Draw(t, "childTag")
				useSingle := rapid.Bool().Draw(t, "useSingleQuote")
				if useSingle {
					safe := strings.ReplaceAll(decoy, "'", "")
					fmt.Fprintf(&inner, `<%s data-tip='%s'/>`, tag, safe)
				} else {
					safe := strings.ReplaceAll(decoy, `"`, "")
					fmt.Fprintf(&inner, `<%s data-tip="%s"></%s>`, tag, safe, tag)
				}
			case 2:
				safe := strings.ReplaceAll(decoy, "--", "-")
				fmt.Fprintf(&inner, `<!-- %s -->`, safe)
			case 3:
				safe := strings.ReplaceAll(decoy, "]]>", "")
				fmt.Fprintf(&inner, `<![CDATA[%s]]>`, safe)
			}
		}

		body := inner.String()
		for range nestedDepth {
			body = `<svg viewBox="0 0 10 10">` + body + `</svg>`
		}
		wantSVG := `<svg xmlns="http://www.w3.org/2000/svg">` + body + `</svg>`
		prefix := proseGen.Draw(t, "prefix")
		suffix := proseGen.Draw(t, "suffix")
		doc := prefix + wantSVG + suffix

		got, ok := extractBalancedSVG(doc, len(prefix))
		if !ok || got != wantSVG {
			t.Fatalf("extractBalancedSVG failed:\n got ok=%v %q\n want %q", ok, got, wantSVG)
		}

		brokenKind := rapid.IntRange(0, 2).Draw(t, "brokenKind")
		var broken string
		switch brokenKind {
		case 0:
			broken = `<svg><?unclosed pi </svg>`
		case 1:
			broken = `<svg><rect data-x="</svg>`
		case 2:
			broken = `<svg>` + body
		}
		if bGot, bOK := extractBalancedSVG(broken, 0); bOK || bGot != "" {
			t.Fatalf("extractBalancedSVG(%q) = (%q, %v), want (\"\", false)", broken, bGot, bOK)
		}
	})
}

func TestPropValidSVGXMLEnforcesNamespacesAndUniqueAttributes(t *testing.T) {
	prefixGen := rapid.StringMatching(`[a-z][a-z0-9]{1,5}`).Filter(func(p string) bool {
		return p != "xml" && p != "xmlns"
	})
	localGen := rapid.StringMatching(`[a-z][a-z0-9]{1,6}`).Filter(func(s string) bool {
		return s != "xmlns" && s != "id" && s != "lang"
	})

	rapid.Check(t, func(t *rapid.T) {
		p1 := prefixGen.Draw(t, "p1")
		p2 := prefixGen.Filter(func(p string) bool { return p != p1 }).Draw(t, "p2")
		attrName := localGen.Draw(t, "attrName")
		elemName := localGen.Draw(t, "elemName")
		nsURI1 := "https://example.invalid/ns/" + p1
		nsURI2 := "https://example.invalid/ns/" + p2

		validDoc := fmt.Sprintf(
			`<svg xmlns="%s" xmlns:%s="%s" xmlns:%s="%s" xml:lang="en"><%s:%s %s:%s="1" %s:%s="2"/></svg>`,
			svgNamespaceURI, p1, nsURI1, p2, nsURI2, p1, elemName, p1, attrName, p2, attrName,
		)
		if !validSVGXML(validDoc) {
			t.Fatalf("validSVGXML rejected valid document: %s", validDoc)
		}

		dupRaw := fmt.Sprintf(
			`<svg xmlns="%s" xmlns:%s="%s"><g %s:%s="1" %s:%s="2"/></svg>`,
			svgNamespaceURI, p1, nsURI1, p1, attrName, p1, attrName,
		)
		if validSVGXML(dupRaw) {
			t.Fatalf("validSVGXML accepted duplicate raw attribute: %s", dupRaw)
		}

		dupExpanded := fmt.Sprintf(
			`<svg xmlns="%s" xmlns:%s="%s" xmlns:%s="%s"><g %s:%s="1" %s:%s="2"/></svg>`,
			svgNamespaceURI, p1, nsURI1, p2, nsURI1, p1, attrName, p2, attrName,
		)
		if validSVGXML(dupExpanded) {
			t.Fatalf("validSVGXML accepted expanded namespace attribute collision: %s", dupExpanded)
		}

		unboundElem := fmt.Sprintf(`<svg xmlns="%s"><%s:%s/></svg>`, svgNamespaceURI, p1, elemName)
		if validSVGXML(unboundElem) {
			t.Fatalf("validSVGXML accepted unbound element prefix: %s", unboundElem)
		}
		unboundAttr := fmt.Sprintf(`<svg xmlns="%s"><g %s:%s="1"/></svg>`, svgNamespaceURI, p1, attrName)
		if validSVGXML(unboundAttr) {
			t.Fatalf("validSVGXML accepted unbound attribute prefix: %s", unboundAttr)
		}

		illegalRebind := rapid.SampledFrom([]string{
			fmt.Sprintf(`<svg xmlns="%s" xmlns:xmlns="%s"/>`, svgNamespaceURI, nsURI1),
			fmt.Sprintf(`<svg xmlns="%s" xmlns:xml="%s"/>`, svgNamespaceURI, nsURI1),
			fmt.Sprintf(`<svg xmlns="%s" xmlns:%s="%s"/>`, svgNamespaceURI, p1, xmlNamespaceURI),
			fmt.Sprintf(`<svg xmlns="%s" xmlns:%s="%s"/>`, svgNamespaceURI, p1, xmlnsNamespaceURI),
			fmt.Sprintf(`<svg xmlns="%s"/>`, xmlNamespaceURI),
			fmt.Sprintf(`<svg xmlns="%s"/>`, xmlnsNamespaceURI),
		}).Draw(t, "illegalRebind")
		if validSVGXML(illegalRebind) {
			t.Fatalf("validSVGXML accepted illegal namespace rebinding: %s", illegalRebind)
		}

		mismatchEnd := fmt.Sprintf(
			`<svg xmlns="%s" xmlns:%s="%s" xmlns:%s="%s"><%s:%s></%s:%s></svg>`,
			svgNamespaceURI, p1, nsURI1, p2, nsURI1, p1, elemName, p2, elemName,
		)
		if validSVGXML(mismatchEnd) {
			t.Fatalf("validSVGXML accepted mismatched end-tag prefix: %s", mismatchEnd)
		}

		forbiddenDecl := rapid.SampledFrom([]string{
			fmt.Sprintf(`<!DOCTYPE svg><svg xmlns="%s"/>`, svgNamespaceURI),
			fmt.Sprintf(`<!ENTITY x "y"><svg xmlns="%s"/>`, svgNamespaceURI),
		}).Draw(t, "forbiddenDecl")
		if validSVGXML(forbiddenDecl) {
			t.Fatalf("validSVGXML accepted forbidden declaration: %s", forbiddenDecl)
		}
	})
}
