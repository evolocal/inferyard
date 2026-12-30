package scoring

import (
	"errors"
	"io/fs"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/embedded"
)

func TestPropRescorePreservesRequestedVersionIdentityAndSHA(t *testing.T) {
	type bundleFixture struct {
		ctx    *Context
		policy map[string]any
		cases  []struct {
			id  string
			cat string
			ref string
		}
	}

	var fixtures []bundleFixture
	for _, path := range []string{"benchmarks/bundles/zh-smoke.json", "benchmarks/bundles/zh-core.json"} {
		rawBundle, err := fs.ReadFile(embedded.BenchmarksFS(), path)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", path, err)
		}
		ctx := NewContext()
		doc, err := ctx.PrepareBundleBytes(rawBundle)
		if err != nil {
			t.Fatalf("PrepareBundleBytes %s: %v", path, err)
		}
		rawCases, _ := doc["cases"].([]any)
		fx := bundleFixture{ctx: ctx, policy: mapField(doc, "answer_policy")}
		for _, rc := range rawCases {
			cm, ok := rc.(map[string]any)
			if !ok {
				continue
			}
			cid := stringField(cm, "case_id")
			cat := stringField(cm, "category")
			if cid == "" || cat == "" {
				continue
			}
			fx.cases = append(fx.cases, struct {
				id  string
				cat string
				ref string
			}{id: cid, cat: cat, ref: stringField(cm, "reference_answer")})
		}
		if len(fx.cases) == 0 {
			t.Fatalf("bundle %s yielded no cases", path)
		}
		fixtures = append(fixtures, fx)
	}

	supportedSet := make(map[string]bool, len(SupportedVersions))
	for _, v := range SupportedVersions {
		supportedSet[v] = true
	}

	versionGen := rapid.SampledFrom(append([]string{""}, SupportedVersions...))
	finishGen := rapid.SampledFrom([]string{"", "stop", "length"})
	noiseGen := rapid.StringMatching(`[A-Za-z0-9 \t\n.,:-]{0,24}`)
	badVerGen := rapid.StringMatching(`[a-z0-9._-]{1,18}`).Filter(func(v string) bool {
		return !supportedSet[v]
	})

	rapid.Check(t, func(rt *rapid.T) {
		fx := fixtures[rapid.IntRange(0, len(fixtures)-1).Draw(rt, "bundleIdx")]
		c := fx.cases[rapid.IntRange(0, len(fx.cases)-1).Draw(rt, "caseIdx")]
		ver := versionGen.Draw(rt, "version")
		finishReason := finishGen.Draw(rt, "finishReason")

		var answer string
		switch rapid.IntRange(0, 3).Draw(rt, "answerMode") {
		case 0:
			answer = c.ref
		case 1:
			answer = "  " + c.ref + "\n"
		case 2:
			answer = ""
		default:
			answer = noiseGen.Draw(rt, "noise")
		}

		res, err := fx.ctx.Score(c.id, answer, fx.policy, ver, finishReason)
		if err != nil {
			rt.Fatalf("Score(%s@%q): %v", c.id, ver, err)
		}

		effectiveVer := ver
		if effectiveVer == "" {
			effectiveVer = ScorerVersion
		}
		wantID := c.cat + "." + effectiveVer
		wantSHA := ScorerHash(effectiveVer)

		if res["scorer_version"] != effectiveVer {
			rt.Fatalf("Score(%s@%q) scorer_version = %v, want %q", c.id, ver, res["scorer_version"], effectiveVer)
		}
		if res["scorer_id"] != wantID {
			rt.Fatalf("Score(%s@%q) scorer_id = %v, want %q", c.id, ver, res["scorer_id"], wantID)
		}
		if res["scorer_sha256"] != wantSHA {
			rt.Fatalf("Score(%s@%q) scorer_sha256 = %v, want %q", c.id, ver, res["scorer_sha256"], wantSHA)
		}

		miss, err := fx.ctx.Missing(c.cat, "empty_response", ver)
		if err != nil {
			rt.Fatalf("Missing(%s@%q): %v", c.cat, ver, err)
		}
		if miss["scorer_version"] != effectiveVer || miss["scorer_id"] != wantID || miss["scorer_sha256"] != wantSHA {
			rt.Fatalf("Missing(%s@%q) identity = (%v,%v,%v), want (%q,%q,%q)",
				c.cat, ver, miss["scorer_version"], miss["scorer_id"], miss["scorer_sha256"], effectiveVer, wantID, wantSHA)
		}

		badVer := badVerGen.Draw(rt, "badVer")
		if _, badErr := fx.ctx.Score(c.id, answer, fx.policy, badVer, finishReason); !errors.Is(badErr, ErrUnsupportedVer) {
			rt.Fatalf("Score(%s@%q) = %v, want ErrUnsupportedVer", c.id, badVer, badErr)
		}
	})
}
