package version

import (
	"cmp"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

type synthSemver struct {
	major int
	minor int
	patch int
	stage int
	num   int
	post  int
	raw   string
}

func drawSynthSemver(t *rapid.T, label string) synthSemver {
	maj := rapid.IntRange(0, 5).Draw(t, label+"_maj")
	minV := rapid.IntRange(0, 5).Draw(t, label+"_min")
	pat := rapid.IntRange(0, 5).Draw(t, label+"_pat")
	omitPatch := rapid.Bool().Draw(t, label+"_omit_patch")
	if omitPatch {
		pat = 0
	}
	stage := rapid.IntRange(1, 5).Draw(t, label+"_stage")
	num := 0
	var preStr string
	switch stage {
	case 1:
		num = rapid.IntRange(0, 30).Draw(t, label+"_dev_num")
		if rapid.Bool().Draw(t, label+"_dev_pep") {
			preStr = fmt.Sprintf(".dev%d", num)
		} else {
			preStr = fmt.Sprintf("-dev.%d", num)
		}
	case 2:
		num = rapid.IntRange(0, 30).Draw(t, label+"_a_num")
		style := rapid.IntRange(0, 2).Draw(t, label+"_a_style")
		switch style {
		case 0:
			preStr = fmt.Sprintf("a%d", num)
		case 1:
			preStr = fmt.Sprintf("-a.%d", num)
		default:
			preStr = fmt.Sprintf("-alpha.%d", num)
		}
	case 3:
		num = rapid.IntRange(0, 30).Draw(t, label+"_b_num")
		style := rapid.IntRange(0, 2).Draw(t, label+"_b_style")
		switch style {
		case 0:
			preStr = fmt.Sprintf("b%d", num)
		case 1:
			preStr = fmt.Sprintf("-b.%d", num)
		default:
			preStr = fmt.Sprintf("-beta.%d", num)
		}
	case 4:
		num = rapid.IntRange(0, 30).Draw(t, label+"_rc_num")
		if rapid.Bool().Draw(t, label+"_rc_pep") {
			preStr = fmt.Sprintf("rc%d", num)
		} else {
			preStr = fmt.Sprintf("-rc.%d", num)
		}
	}
	post := 0
	postStr := ""
	if rapid.Bool().Draw(t, label+"_has_post") {
		post = rapid.IntRange(1, 15).Draw(t, label+"_post")
		postStr = fmt.Sprintf(".post%d", post)
	}
	prefix := ""
	if rapid.Bool().Draw(t, label+"_v_prefix") {
		prefix = "v"
	}
	meta := ""
	if rapid.Bool().Draw(t, label+"_meta") {
		meta = "+build." + fmt.Sprintf("%d", rapid.IntRange(1, 99).Draw(t, label+"_meta_n"))
	}
	coreStr := fmt.Sprintf("%d.%d.%d", maj, minV, pat)
	if omitPatch {
		coreStr = fmt.Sprintf("%d.%d", maj, minV)
	}
	raw := prefix + coreStr + preStr + postStr + meta
	if rapid.Bool().Draw(t, label+"_upper") {
		raw = strings.ToUpper(raw)
	}
	return synthSemver{
		major: maj,
		minor: minV,
		patch: pat,
		stage: stage,
		num:   num,
		post:  post,
		raw:   raw,
	}
}

func cmpSynthSemver(a, b synthSemver) int {
	return cmp.Or(
		cmp.Compare(a.major, b.major),
		cmp.Compare(a.minor, b.minor),
		cmp.Compare(a.patch, b.patch),
		cmp.Compare(a.stage, b.stage),
		cmp.Compare(a.num, b.num),
		cmp.Compare(a.post, b.post),
	)
}

func TestPropG36PEP440AndSemverStrictWeakOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := drawSynthSemver(t, "a")
		b := drawSynthSemver(t, "b")
		c := drawSynthSemver(t, "c")

		for _, s := range []synthSemver{a, b, c} {
			if _, ok := ParseSemverVersion(s.raw); !ok {
				t.Fatalf("ParseSemverVersion(%q) failed", s.raw)
			}
			if !IsKnownEngineVersion(s.raw) {
				t.Fatalf("IsKnownEngineVersion(%q) = false, want true", s.raw)
			}
			if selfCmp, ok := CompareEngineVersions(s.raw, s.raw); !ok || selfCmp != 0 {
				t.Fatalf("reflexivity failed for %q: (%d, %v)", s.raw, selfCmp, ok)
			}
		}

		ab, okAB := CompareEngineVersions(a.raw, b.raw)
		ba, okBA := CompareEngineVersions(b.raw, a.raw)
		wantAB := cmpSynthSemver(a, b)
		if !okAB || !okBA {
			t.Fatalf("CompareEngineVersions(%q, %q) incomparable: okAB=%v okBA=%v", a.raw, b.raw, okAB, okBA)
		}
		if ab != wantAB {
			t.Fatalf("CompareEngineVersions(%q, %q) = %d, want %d", a.raw, b.raw, ab, wantAB)
		}
		if ba != -ab {
			t.Fatalf("antisymmetry failed for (%q, %q): ab=%d ba=%d", a.raw, b.raw, ab, ba)
		}

		bc, okBC := CompareEngineVersions(b.raw, c.raw)
		ac, okAC := CompareEngineVersions(a.raw, c.raw)
		if !okBC || !okAC {
			t.Fatalf("incomparable triple (%q, %q, %q)", a.raw, b.raw, c.raw)
		}
		if ab <= 0 && bc <= 0 && ac > 0 {
			t.Fatalf("transitivity violated for (%q, %q, %q): ab=%d bc=%d ac=%d", a.raw, b.raw, c.raw, ab, bc, ac)
		}
		if ab >= 0 && bc >= 0 && ac < 0 {
			t.Fatalf("reverse transitivity violated for (%q, %q, %q): ab=%d bc=%d ac=%d", a.raw, b.raw, c.raw, ab, bc, ac)
		}

		maj := rapid.IntRange(0, 9).Draw(t, "alias_maj")
		minV := rapid.IntRange(0, 9).Draw(t, "alias_min")
		pat := rapid.IntRange(0, 9).Draw(t, "alias_pat")
		n1 := rapid.IntRange(0, 40).Draw(t, "alias_n1")
		n2 := rapid.IntRange(0, 40).Draw(t, "alias_n2")
		shortA := fmt.Sprintf("%d.%d.%da%d", maj, minV, pat, n1)
		longAlpha := fmt.Sprintf("%d.%d.%d-alpha.%d", maj, minV, pat, n2)
		gotAliasA, okAliasA := CompareEngineVersions(shortA, longAlpha)
		if !okAliasA || gotAliasA != cmp.Compare(n1, n2) {
			t.Fatalf("alias a/alpha tiebreak (%q vs %q) = (%d, %v), want (%d, true)", shortA, longAlpha, gotAliasA, okAliasA, cmp.Compare(n1, n2))
		}
		shortB := fmt.Sprintf("%d.%d.%db%d", maj, minV, pat, n1)
		longBeta := fmt.Sprintf("%d.%d.%d-beta.%d", maj, minV, pat, n2)
		gotAliasB, okAliasB := CompareEngineVersions(shortB, longBeta)
		if !okAliasB || gotAliasB != cmp.Compare(n1, n2) {
			t.Fatalf("alias b/beta tiebreak (%q vs %q) = (%d, %v), want (%d, true)", shortB, longBeta, gotAliasB, okAliasB, cmp.Compare(n1, n2))
		}
	})
}

type synthCalver struct {
	yr  int
	mo  int
	dy  int
	rev int
	raw string
}

func drawSynthCalver(t *rapid.T, label string) synthCalver {
	yr := rapid.IntRange(2020, 2035).Draw(t, label+"_yr")
	mo := rapid.IntRange(1, 12).Draw(t, label+"_mo")
	dy := rapid.IntRange(1, 31).Draw(t, label+"_dy")
	hasRev := rapid.Bool().Draw(t, label+"_has_rev")
	rev := 0
	revStr := ""
	if hasRev {
		rev = rapid.IntRange(0, 99).Draw(t, label+"_rev")
		revStr = fmt.Sprintf(".%d", rev)
	}
	prefix := ""
	if rapid.Bool().Draw(t, label+"_ninfer_prefix") {
		prefix = "ninfer-serve "
	}
	if rapid.Bool().Draw(t, label+"_v_prefix") {
		prefix += "v"
	}
	meta := ""
	if rapid.Bool().Draw(t, label+"_meta") {
		meta = "+cu128"
	}
	raw := fmt.Sprintf("%s%04d-%02d-%02d%s%s", prefix, yr, mo, dy, revStr, meta)
	return synthCalver{yr: yr, mo: mo, dy: dy, rev: rev, raw: raw}
}

func TestPropG59CalVerMonotonicAndLegacyNinferOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := drawSynthCalver(t, "a")
		b := drawSynthCalver(t, "b")

		va, okA := ParseSemverVersion(a.raw)
		vb, okB := ParseSemverVersion(b.raw)
		if !okA || !okB {
			t.Fatalf("ParseSemverVersion failed for CalVer (%q: %v, %q: %v)", a.raw, okA, b.raw, okB)
		}
		if va.Major != a.yr*10000+a.mo*100+a.dy || va.Minor != a.rev || va.Patch != 0 {
			t.Fatalf("unexpected CalVer Semver for %q: %+v", a.raw, va)
		}
		if !IsKnownEngineVersion(a.raw) || !IsKnownEngineVersion(b.raw) {
			t.Fatalf("CalVer not recognized as known engine version: %q, %q", a.raw, b.raw)
		}
		want := cmp.Or(cmp.Compare(a.yr, b.yr), cmp.Compare(a.mo, b.mo), cmp.Compare(a.dy, b.dy), cmp.Compare(a.rev, b.rev))
		got, ok := CompareEngineVersions(a.raw, b.raw)
		if !ok || got != want {
			t.Fatalf("CompareEngineVersions(%q, %q) = (%d, %v), want (%d, true)", a.raw, b.raw, got, ok, want)
		}
		revGot, revOK := CompareEngineVersions(b.raw, a.raw)
		if !revOK || revGot != -got {
			t.Fatalf("CalVer antisymmetry failed for (%q, %q): got=%d rev=%d", a.raw, b.raw, got, revGot)
		}

		legMaj := rapid.IntRange(0, 99).Draw(t, "leg_maj")
		legMin := rapid.IntRange(0, 99).Draw(t, "leg_min")
		legN := rapid.IntRange(0, 99).Draw(t, "leg_n")
		legacy := fmt.Sprintf("v%d.%d.ninfer%d", legMaj, legMin, legN)
		cmpLeg, okLeg := CompareEngineVersions(a.raw, legacy)
		if !okLeg || cmpLeg <= 0 {
			t.Fatalf("CalVer %q must compare strictly greater than legacy %q, got (%d, %v)", a.raw, legacy, cmpLeg, okLeg)
		}
		cmpLegRev, okLegRev := CompareEngineVersions(legacy, a.raw)
		if !okLegRev || cmpLegRev >= 0 {
			t.Fatalf("legacy %q must compare strictly less than CalVer %q, got (%d, %v)", legacy, a.raw, cmpLegRev, okLegRev)
		}

		badYr := rapid.IntRange(2020, 2035).Draw(t, "bad_yr")
		var badCalver string
		if rapid.Bool().Draw(t, "bad_month") {
			badMo := rapid.SampledFrom([]int{0, 13, 19, 99}).Draw(t, "bad_mo_val")
			badCalver = fmt.Sprintf("%04d-%02d-15.1", badYr, badMo)
		} else {
			badDy := rapid.SampledFrom([]int{0, 32, 45, 99}).Draw(t, "bad_dy_val")
			badCalver = fmt.Sprintf("%04d-06-%02d.1", badYr, badDy)
		}
		if _, okBad := ParseSemverVersion(badCalver); okBad {
			t.Fatalf("invalid CalVer %q unexpectedly parsed", badCalver)
		}
		_ = vb
	})
}
