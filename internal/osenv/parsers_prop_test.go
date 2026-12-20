package osenv

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestPropIcaclsGrantSpecCommaRightsAndInheritanceFlags verifies INF-696-osenv-01:
// parseIcaclsGrantSpec splits comma-separated access rights in both parenthesized
// and bare forms, strips all inheritance flags (OI, CI, IO, NP, I), preserves
// normalized access-right order, and rejects specs with only inheritance flags or
// malformed parentheses.
func TestPropIcaclsGrantSpecCommaRightsAndInheritanceFlags(t *testing.T) {
	inheritFlags := []string{"OI", "CI", "IO", "NP", "I"}
	accessRights := []string{"R", "W", "RX", "M", "F"}
	principals := []string{"Everyone", `BUILTIN\Users`, `NT AUTHORITY\SYSTEM`, "svc_app", "alice"}

	rapid.Check(t, func(t *rapid.T) {
		principal := rapid.SampledFrom(principals).Draw(t, "principal")
		nRights := rapid.IntRange(1, 4).Draw(t, "nRights")
		nFlags := rapid.IntRange(0, 3).Draw(t, "nFlags")

		var wantRights []string
		var rawTokens []string
		for range nFlags {
			f := rapid.SampledFrom(inheritFlags).Draw(t, "flag")
			if rapid.Bool().Draw(t, "lowerFlag") {
				f = strings.ToLower(f)
			}
			rawTokens = append(rawTokens, f)
		}
		for range nRights {
			r := rapid.SampledFrom(accessRights).Draw(t, "right")
			wantRights = append(wantRights, r)
			tok := r
			if rapid.Bool().Draw(t, "lowerRight") {
				tok = strings.ToLower(r)
			}
			// Interleave at random position while keeping access-right order deterministic.
			rawTokens = append(rawTokens, tok)
		}

		// Format tokens using one of the supported icacls styles.
		style := rapid.IntRange(0, 3).Draw(t, "style")
		var specRights string
		switch style {
		case 0:
			// Separate parenthesized tokens: (OI)(CI)(R)(W)
			var b strings.Builder
			for _, tok := range rawTokens {
				b.WriteString("(" + tok + ")")
			}
			specRights = b.String()
		case 1:
			// Single comma-grouped parenthesized block: (OI,R,CI,W)
			specRights = "(" + strings.Join(rawTokens, ",") + ")"
		case 2:
			// Bare comma-separated rights: OI,R,W
			specRights = strings.Join(rawTokens, ",")
		case 3:
			// Parenthesized prefix followed by bare comma-separated suffix: (OI)(CI)R,W
			split := rapid.IntRange(0, len(rawTokens)-1).Draw(t, "split")
			var b strings.Builder
			for _, tok := range rawTokens[:split] {
				b.WriteString("(" + tok + ")")
			}
			b.WriteString(strings.Join(rawTokens[split:], ","))
			specRights = b.String()
		}

		spec := principal + ":" + specRights
		gotPrincipal, gotRights, err := parseIcaclsGrantSpec(spec)
		if err != nil {
			t.Fatalf("parseIcaclsGrantSpec(%q) returned unexpected error: %v", spec, err)
		}
		if gotPrincipal != principal {
			t.Fatalf("principal = %q, want %q", gotPrincipal, principal)
		}
		if !slices.Equal(gotRights, wantRights) {
			t.Fatalf("parseIcaclsGrantSpec(%q) rights = %v, want %v", spec, gotRights, wantRights)
		}
		for _, r := range gotRights {
			if slices.Contains(inheritFlags, r) {
				t.Fatalf("inheritance flag %q leaked into parsed rights %v", r, gotRights)
			}
		}

		// Inheritance-only specs or malformed parentheses MUST fail.
		badKind := rapid.IntRange(0, 3).Draw(t, "badKind")
		var badSpec string
		switch badKind {
		case 0:
			f := rapid.SampledFrom(inheritFlags).Draw(t, "onlyFlag")
			badSpec = principal + ":(" + f + ")"
		case 1:
			badSpec = principal + ":OI,CI"
		case 2:
			badSpec = principal + ":(R"
		case 3:
			badSpec = principal + ":()"
		}
		if _, _, badErr := parseIcaclsGrantSpec(badSpec); badErr == nil {
			t.Fatalf("parseIcaclsGrantSpec(%q) succeeded, want error", badSpec)
		}
	})
}

// TestPropOSenvExpandEnvDeterministicLongestKeyFirst verifies INF-696-osenv-05:
// expandEnv is 100% deterministic across repeated invocations and expands longer
// keys before shorter prefix keys (and ${K}/$env:K/%K% before bare $K) so longer
// variable names are never partially mangled by shorter prefixes.
func TestPropOSenvExpandEnvDeterministicLongestKeyFirst(t *testing.T) {
	baseGen := rapid.StringMatching(`[A-Z][A-Z0-9]{0,4}`)
	valGen := rapid.StringMatching(`[a-z0-9/_-]{2,10}`)

	rapid.Check(t, func(t *rapid.T) {
		base := baseGen.Draw(t, "base")
		suf1 := rapid.StringMatching(`[A-Z0-9]{1,3}`).Draw(t, "suf1")
		suf2 := rapid.StringMatching(`[A-Z0-9]{1,3}`).Draw(t, "suf2")

		k1 := base
		k2 := base + "_" + suf1
		k3 := k2 + "_" + suf2

		v1 := "v1_" + valGen.Draw(t, "v1")
		v2 := "v2_" + valGen.Draw(t, "v2")
		v3 := "v3_" + valGen.Draw(t, "v3")

		st := newPropOSState(OSLinux)
		st.Env = map[string]string{
			k1: v1,
			k2: v2,
			k3: v3,
		}

		// Build token referencing all three keys across all four placeholder forms.
		keys := []string{k1, k2, k3}
		vals := map[string]string{k1: v1, k2: v2, k3: v3}
		nParts := rapid.IntRange(1, 8).Draw(t, "nParts")
		var tokParts []string
		var wantParts []string
		for range nParts {
			k := rapid.SampledFrom(keys).Draw(t, "refKey")
			form := rapid.IntRange(0, 3).Draw(t, "form")
			switch form {
			case 0:
				tokParts = append(tokParts, "${"+k+"}")
			case 1:
				tokParts = append(tokParts, "$env:"+k)
			case 2:
				tokParts = append(tokParts, "%"+k+"%")
			case 3:
				tokParts = append(tokParts, "$"+k)
			}
			wantParts = append(wantParts, vals[k])
		}
		token := strings.Join(tokParts, "/")
		want := strings.Join(wantParts, "/")

		first := expandEnv(token, st)
		if first != want {
			t.Fatalf("expandEnv(%q) = %q, want %q (env=%v)", token, first, want, st.Env)
		}
		// Repeat 20 times to guard against nondeterministic Go map iteration.
		for i := range 20 {
			if again := expandEnv(token, st); again != first {
				t.Fatalf("expandEnv(%q) nondeterministic on iteration %d: %q != %q", token, i, again, first)
			}
		}
	})
}

// TestPropParseSimpleYAMLMapRejectsTabsAndNonMappingLines verifies INF-696-osenv-06:
// ParseSimpleYAMLMap parses valid space-indented mappings cleanly and ALWAYS returns
// a non-nil error whenever any non-empty, non-comment, non-marker line has leading
// tab indentation or lacks a ':' after position 0.
func TestPropParseSimpleYAMLMapRejectsTabsAndNonMappingLines(t *testing.T) {
	keyGen := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`)
	valGen := rapid.StringMatching(`[a-z0-9._-]{1,10}`)

	rapid.Check(t, func(t *rapid.T) {
		parent := keyGen.Draw(t, "parent")
		child1 := keyGen.Draw(t, "child1")
		child2 := keyGen.Filter(func(k string) bool { return k != child1 }).Draw(t, "child2")
		v1 := valGen.Draw(t, "v1")
		v2 := valGen.Draw(t, "v2")
		topKey := keyGen.Filter(func(k string) bool { return k != parent }).Draw(t, "topKey")
		topVal := valGen.Draw(t, "topVal")

		lines := []string{
			"---",
			"# header comment",
			fmt.Sprintf("%s: %s", topKey, topVal),
			"",
			parent + ":",
			fmt.Sprintf("  %s: %s", child1, v1),
			"  # nested comment",
			fmt.Sprintf("  %s: %s", child2, v2),
			"...",
		}
		validDoc := strings.Join(lines, "\n")

		parsed, err := ParseSimpleYAMLMap(validDoc)
		if err != nil {
			t.Fatalf("ParseSimpleYAMLMap rejected valid YAML:\n%s\nerr=%v", validDoc, err)
		}
		if parsed[topKey] != topVal || parsed[parent+"."+child1] != v1 || parsed[parent+"."+child2] != v2 {
			t.Fatalf("ParseSimpleYAMLMap parsed values mismatch: %#v", parsed)
		}

		// Inject a malformed line (tab indentation, no colon, or leading colon) at a random position.
		defectKind := rapid.IntRange(0, 3).Draw(t, "defectKind")
		var badLine string
		switch defectKind {
		case 0:
			badLine = "\t" + keyGen.Draw(t, "tabKey") + ": " + valGen.Draw(t, "tabVal")
		case 1:
			badLine = "  \t" + keyGen.Draw(t, "mixedTabKey") + ": " + valGen.Draw(t, "mixedTabVal")
		case 2:
			badLine = rapid.StringMatching(`[a-z][a-z0-9_ -]{1,12}`).Draw(t, "noColonLine")
		case 3:
			badLine = ": " + valGen.Draw(t, "leadingColonVal")
		}
		insertIdx := rapid.IntRange(0, len(lines)).Draw(t, "insertIdx")
		mutated := make([]string, 0, len(lines)+1)
		mutated = append(mutated, lines[:insertIdx]...)
		mutated = append(mutated, badLine)
		mutated = append(mutated, lines[insertIdx:]...)

		badDoc := strings.Join(mutated, "\n")
		if _, err := ParseSimpleYAMLMap(badDoc); err == nil {
			t.Fatalf("ParseSimpleYAMLMap accepted invalid YAML with line %q:\n%s", badLine, badDoc)
		}
	})
}

// TestPropParseNginxDirectivesQuotedHashAndUnterminatedQuotes verifies INF-696-osenv-07:
// ParseNginxDirectives preserves '#' inside single- and double-quoted directive
// values while stripping unquoted '# ...' comments, and returns a non-nil error
// whenever any single or double quote is unterminated.
func TestPropParseNginxDirectivesQuotedHashAndUnterminatedQuotes(t *testing.T) {
	identGen := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`)
	segGen := rapid.StringMatching(`[a-zA-Z0-9._/-]{1,8}`)

	rapid.Check(t, func(t *rapid.T) {
		outerBlock := rapid.SampledFrom([]string{"http", "server", "events"}).Draw(t, "outerBlock")
		innerName := identGen.Draw(t, "innerName")
		dirName := identGen.Draw(t, "dirName")
		useSingle := rapid.Bool().Draw(t, "useSingle")
		quote := `"`
		if useSingle {
			quote = `'`
		}
		// Build a quoted value containing one or more '#' characters.
		part1 := segGen.Draw(t, "part1")
		part2 := segGen.Draw(t, "part2")
		part3 := segGen.Draw(t, "part3")
		rawInner := part1 + "#" + part2
		if rapid.Bool().Draw(t, "secondHash") {
			rawInner += "#" + part3
		}
		quotedVal := quote + rawInner + quote
		commentText := "COMMENT_MARKER_" + segGen.Draw(t, "comment")

		cfg := fmt.Sprintf(
			"%s {\n  upstream %s {\n    # leading comment %s\n    %s %s; # trailing %s\n  }\n}\n",
			outerBlock, innerName, commentText, dirName, quotedVal, commentText,
		)

		parsed, err := ParseNginxDirectives(cfg)
		if err != nil {
			t.Fatalf("ParseNginxDirectives rejected valid quoted-# config:\n%s\nerr=%v", cfg, err)
		}
		scopedKey := outerBlock + ".upstream." + innerName + "." + dirName
		got := parsed[scopedKey]
		if len(got) != 1 || got[0] != quotedVal {
			t.Fatalf("parsed[%q] = %#v, want [%q] (cfg=%s)", scopedKey, got, quotedVal, cfg)
		}
		if strings.Contains(got[0], commentText) {
			t.Fatalf("unquoted comment leaked into directive value: %q", got[0])
		}

		// Unterminated single or double quote MUST return an error.
		unclosedCfg := fmt.Sprintf(
			"%s {\n  %s %s%s;\n}\n",
			outerBlock, dirName, quote, rawInner,
		)
		if _, err := ParseNginxDirectives(unclosedCfg); err == nil {
			t.Fatalf("ParseNginxDirectives accepted unterminated quote:\n%s", unclosedCfg)
		}
	})
}
