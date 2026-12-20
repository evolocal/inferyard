package scoring

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// TestPropInstructionScoringRejectsWhitespaceOnlyAnswers verifies INF-696-scoring-01:
// Under every scoring policy (legacy and v3 declared-line-policy, with any
// combination of strip_line_edges / ignore_empty_lines), whitespace-only answers
// ALWAYS fail nonempty_final_answer, and answers containing any non-whitespace
// rune ALWAYS pass nonempty_final_answer.
func TestPropInstructionScoringRejectsWhitespaceOnlyAnswers(t *testing.T) {
	wsToken := rapid.SampledFrom([]string{
		" ", "\t", "\r", "\n", "\r\n", "\u00a0", "\u2003", "\u3000", "\v", "\f",
	})
	nonWSToken := rapid.SampledFrom([]string{
		"a", "Z", "0", "中", "!", ".", "-", "ok",
	})

	rapid.Check(t, func(t *rapid.T) {
		isWSOnly := rapid.Bool().Draw(t, "isWSOnly")
		var answer string
		if isWSOnly {
			parts := rapid.SliceOfN(wsToken, 0, 12).Draw(t, "wsParts")
			answer = strings.Join(parts, "")
		} else {
			pre := strings.Join(rapid.SliceOfN(wsToken, 0, 4).Draw(t, "pre"), "")
			mid := strings.Join(rapid.SliceOfN(nonWSToken, 1, 5).Draw(t, "mid"), "")
			post := strings.Join(rapid.SliceOfN(wsToken, 0, 4).Draw(t, "post"), "")
			answer = pre + mid + post
		}

		policy := map[string]any{
			"strip_line_edges":   rapid.Bool().Draw(t, "stripLineEdges"),
			"ignore_empty_lines": rapid.Bool().Draw(t, "ignoreEmptyLines"),
		}
		useDeclared := rapid.Bool().Draw(t, "declaredLinePolicy")

		rules, err := scoreInstructionRules(map[string]any{}, answer, policy, useDeclared, nil)
		if err != nil {
			t.Fatalf("scoreInstructionRules returned unexpected error: %v", err)
		}
		if len(rules) == 0 || rules[0]["rule"] != "nonempty_final_answer" {
			t.Fatalf("expected nonempty_final_answer as first rule, got %#v", rules)
		}
		gotPassed, ok := rules[0]["passed"].(bool)
		if !ok {
			t.Fatalf("nonempty_final_answer passed is not bool: %#v", rules[0]["passed"])
		}
		wantPassed := strings.TrimSpace(answer) != ""
		if gotPassed != wantPassed {
			t.Fatalf(
				"nonempty_final_answer(%q, policy=%v, declared=%v) = %v, want %v",
				answer, policy, useDeclared, gotPassed, wantPassed,
			)
		}
	})
}

// TestPropScorerV3DeclaredLinePolicyInvariance verifies INF-CORE-f4695471-01:
// phase2.v3 enables declaredLinePolicy while phase2.v2/v1 keep it false; under
// declaredLinePolicy=true, per-line edge whitespace (when strip_line_edges),
// blank-line insertions (when ignore_empty_lines), and CRLF/LF swaps leave
// instructionText and EVERY rule in scoreInstructionRules strictly invariant,
// and instructionText is always idempotent.
func TestPropScorerV3DeclaredLinePolicyInvariance(t *testing.T) {
	if !declaredLinePolicy(ScorerVersion) {
		t.Fatalf("declaredLinePolicy(%q) = false, want true", ScorerVersion)
	}
	if declaredLinePolicy(RevisionVersion) || declaredLinePolicy(LegacyVersion) {
		t.Fatalf("declaredLinePolicy unexpectedly true for legacy/revision version")
	}

	lineGen := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9_-]{0,10}[A-Za-z0-9]`)
	edgeWS := rapid.SampledFrom([]string{"", " ", "  ", "\t", " \t "})

	rapid.Check(t, func(t *rapid.T) {
		stripEdges := rapid.Bool().Draw(t, "stripEdges")
		ignoreEmpty := rapid.Bool().Draw(t, "ignoreEmpty")
		policy := map[string]any{
			"strip_line_edges":   stripEdges,
			"ignore_empty_lines": ignoreEmpty,
		}

		baseLines := rapid.SliceOfN(lineGen, 1, 5).Draw(t, "baseLines")
		baseAnswer := strings.Join(baseLines, "\n")

		// Build a policy-equivalent mutated answer.
		mutLines := make([]string, 0, len(baseLines)*2+2)
		if ignoreEmpty && rapid.Bool().Draw(t, "leadingBlank") {
			if stripEdges {
				mutLines = append(mutLines, edgeWS.Draw(t, "leadBlankWS"))
			} else {
				mutLines = append(mutLines, "")
			}
		}
		for i, line := range baseLines {
			l := line
			if stripEdges {
				l = edgeWS.Draw(t, "lpad") + l + edgeWS.Draw(t, "rpad")
			}
			mutLines = append(mutLines, l)
			if ignoreEmpty && i < len(baseLines)-1 && rapid.Bool().Draw(t, "midBlank") {
				if stripEdges {
					mutLines = append(mutLines, edgeWS.Draw(t, "midBlankWS"))
				} else {
					mutLines = append(mutLines, "")
				}
			}
		}
		if ignoreEmpty && rapid.Bool().Draw(t, "trailingBlank") {
			if stripEdges {
				mutLines = append(mutLines, edgeWS.Draw(t, "trailBlankWS"))
			} else {
				mutLines = append(mutLines, "")
			}
		}

		var mutBuilder strings.Builder
		for i, l := range mutLines {
			if i > 0 {
				if rapid.Bool().Draw(t, "useCRLF") {
					mutBuilder.WriteString("\r\n")
				} else {
					mutBuilder.WriteString("\n")
				}
			}
			mutBuilder.WriteString(l)
		}
		mutatedAnswer := mutBuilder.String()

		baseText := instructionText(baseAnswer, policy)
		mutText := instructionText(mutatedAnswer, policy)
		if baseText != mutText {
			t.Fatalf("instructionText mismatch under policy %v: base=%q vs mut=%q", policy, baseText, mutText)
		}
		// Idempotence on arbitrary strings too.
		if again := instructionText(mutText, policy); again != mutText {
			t.Fatalf("instructionText not idempotent: first=%q second=%q (policy=%v)", mutText, again, policy)
		}

		firstPrefix := baseLines[0][:1]
		firstSuffix := baseLines[0][len(baseLines[0])-1:]
		spec := map[string]any{
			"literal_contains":    []any{baseLines[0]},
			"literal_forbidden":   []any{"FORBIDDEN_MARKER"},
			"nonempty_line_count": len(baseLines),
			"min_chars":           len(baseText),
			"max_chars":           len(baseText),
			"regex_matches":       []any{`^` + baseLines[0] + `$`, `(?m)^` + baseLines[len(baseLines)-1] + `$`},
			"regex_forbidden":     []any{`^\s+$`},
			"line_prefixes":       []any{firstPrefix},
			"line_suffixes":       []any{firstSuffix},
		}

		baseRules, err := scoreInstructionRules(spec, baseAnswer, policy, true, nil)
		if err != nil {
			t.Fatalf("scoreInstructionRules(base) err: %v", err)
		}
		mutRules, err := scoreInstructionRules(spec, mutatedAnswer, policy, true, nil)
		if err != nil {
			t.Fatalf("scoreInstructionRules(mutated) err: %v", err)
		}
		if len(baseRules) != len(mutRules) {
			t.Fatalf("rule count mismatch: base=%d mut=%d", len(baseRules), len(mutRules))
		}
		for i := range baseRules {
			if baseRules[i]["rule"] != mutRules[i]["rule"] || baseRules[i]["passed"] != mutRules[i]["passed"] {
				t.Fatalf(
					"rule[%d] %v diverged under declaredLinePolicy: base=%v mut=%v (policy=%v)",
					i, baseRules[i]["rule"], baseRules[i]["passed"], mutRules[i]["passed"], policy,
				)
			}
		}
	})
}

// TestPropScorerContextIdentityConcurrentReadSafety verifies INF-CORE-d414806e-01:
// Concurrent calls to Context.Identity across multiple goroutines with valid,
// empty, and unsupported version strings never race or panic and return exact
// ScorerHash digests or ErrUnsupportedVer.
func TestPropScorerContextIdentityConcurrentReadSafety(t *testing.T) {
	supportedSet := make(map[string]bool, len(SupportedVersions))
	for _, v := range SupportedVersions {
		supportedSet[v] = true
	}

	rapid.Check(t, func(t *rapid.T) {
		ctx := NewContext()
		numGoroutines := rapid.IntRange(2, 8).Draw(t, "numGoroutines")
		queriesPerG := rapid.IntRange(10, 30).Draw(t, "queriesPerG")

		versionGen := rapid.OneOf(
			rapid.SampledFrom([]string{"", ScorerVersion, RevisionVersion, LegacyVersion}),
			rapid.StringMatching(`[a-z0-9._-]{0,16}`),
		)
		plan := make([][]string, numGoroutines)
		for g := range numGoroutines {
			plan[g] = rapid.SliceOfN(versionGen, queriesPerG, queriesPerG).Draw(t, "queries")
		}

		errCh := make(chan string, numGoroutines)
		var wg sync.WaitGroup
		for g := range numGoroutines {
			wg.Add(1)
			go func(versions []string) {
				defer wg.Done()
				for _, v := range versions {
					gotID, err := ctx.Identity(v)
					effective := v
					if effective == "" {
						effective = ScorerVersion
					}
					if supportedSet[effective] {
						wantID := ScorerHash(effective)
						if err != nil || gotID != wantID {
							errCh <- "supported version " + v + " returned (" + gotID + ", err)"
							return
						}
					} else {
						if gotID != "" || !errors.Is(err, ErrUnsupportedVer) {
							errCh <- "unsupported version " + v + " returned (" + gotID + ", non-ErrUnsupportedVer)"
							return
						}
					}
				}
			}(plan[g])
		}
		wg.Wait()
		close(errCh)
		for msg := range errCh {
			t.Fatalf("concurrent Context.Identity failure: %s", msg)
		}
	})
}
