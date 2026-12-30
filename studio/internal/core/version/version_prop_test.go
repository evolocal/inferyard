package version

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPropLlamaServerVersionOutputAndBuildComparison(t *testing.T) {
	noiseLineGen := rapid.SampledFrom([]string{
		"",
		"   ",
		"ggml_metal_init: allocating",
		"system_info: n_threads = 8",
		"built with clang for arm64-apple-darwin",
		"compiler: Apple clang",
	})

	rapid.Check(t, func(rt *rapid.T) {
		buildNum := rapid.IntRange(100, 999999).Draw(rt, "buildNum")
		prefixLines := rapid.SliceOfN(noiseLineGen, 0, 4).Draw(rt, "prefixLines")
		suffixLines := rapid.SliceOfN(noiseLineGen, 0, 4).Draw(rt, "suffixLines")
		kind := rapid.IntRange(0, 2).Draw(rt, "kind")

		var verLine string
		var want string
		switch kind {
		case 0:
			spaces := rapid.SampledFrom([]string{"", " ", "  "}).Draw(rt, "sp")
			label := rapid.SampledFrom([]string{"version:", "Version:", "VERSION:"}).Draw(rt, "lbl")
			verLine = fmt.Sprintf("%s%s%d (abcdef01)", label, spaces, buildNum)
			want = "b" + strconv.Itoa(buildNum)
		case 1:
			spaces := rapid.SampledFrom([]string{" ", "  "}).Draw(rt, "sp")
			label := rapid.SampledFrom([]string{"build", "Build", "BUILD"}).Draw(rt, "lbl")
			verLine = fmt.Sprintf("llama-server %s%s%d (deadbeef)", label, spaces, buildNum)
			want = "b" + strconv.Itoa(buildNum)
		default:
			hexHash := rapid.StringMatching(`[0-9a-f]{7}`).Draw(rt, "hex")
			tok := fmt.Sprintf("prism-b%d-%s", buildNum, hexHash)
			verLine = fmt.Sprintf("llama-server (%s)", tok)
			want = tok
		}

		lines := make([]string, 0, len(prefixLines)+1+len(suffixLines))
		lines = append(lines, prefixLines...)
		lines = append(lines, verLine)
		lines = append(lines, suffixLines...)
		output := strings.Join(lines, "\n")

		got := ParseLlamaServerVersionOutput(output)
		if got != want {
			rt.Fatalf("ParseLlamaServerVersionOutput(%q) = %q, want %q", output, got, want)
		}

		parsedNum, ok := ParseBuildVersion(got)
		if !ok || parsedNum != buildNum {
			rt.Fatalf("ParseBuildVersion(%q) = (%d, %v), want (%d, true)", got, parsedNum, ok, buildNum)
		}

		a := rapid.IntRange(100, 999999).Draw(rt, "a")
		b := rapid.IntRange(100, 999999).Draw(rt, "b")
		c := rapid.IntRange(100, 999999).Draw(rt, "c")
		sa, sb, sc := "b"+strconv.Itoa(a), "b"+strconv.Itoa(b), "b"+strconv.Itoa(c)

		ab, okAB := CompareEngineVersions(sa, sb)
		ba, okBA := CompareEngineVersions(sb, sa)
		aa, okAA := CompareEngineVersions(sa, sa)
		if !okAB || !okBA || !okAA {
			rt.Fatalf("CompareEngineVersions failed on valid build tags %q, %q", sa, sb)
		}
		if ab != cmp.Compare(a, b) {
			rt.Fatalf("CompareEngineVersions(%q, %q) = %d, want %d", sa, sb, ab, cmp.Compare(a, b))
		}
		if ab != -ba {
			rt.Fatalf("antisymmetry violated: cmp(%q,%q)=%d, cmp(%q,%q)=%d", sa, sb, ab, sb, sa, ba)
		}
		if aa != 0 {
			rt.Fatalf("reflexivity violated: cmp(%q,%q)=%d", sa, sa, aa)
		}
		bc, okBC := CompareEngineVersions(sb, sc)
		ac, okAC := CompareEngineVersions(sa, sc)
		if !okBC || !okAC {
			rt.Fatalf("CompareEngineVersions failed on %q, %q, %q", sa, sb, sc)
		}
		if ab <= 0 && bc <= 0 && ac > 0 {
			rt.Fatalf("transitivity violated for %q, %q, %q", sa, sb, sc)
		}
	})
}

func TestPropCLISemverPEP440AndBuildMetadata(t *testing.T) {
	validBuildSegGen := rapid.StringMatching(`[0-9A-Za-z-]{1,6}`)
	validBuildGen := rapid.Custom(func(rt *rapid.T) string {
		segs := rapid.SliceOfN(validBuildSegGen, 1, 3).Draw(rt, "segs")
		return strings.Join(segs, ".")
	})
	invalidBuildGen := rapid.OneOf(
		rapid.Just(""),
		rapid.Just("."),
		rapid.Just(".abc"),
		rapid.Just("abc."),
		rapid.Just("a..b"),
		rapid.Just("a_b"),
		rapid.Just("a/b"),
		rapid.Just("a+b"),
		rapid.Just("a b"),
		rapid.Just("meta!1"),
	)

	rapid.Check(t, func(rt *rapid.T) {
		maj := rapid.IntRange(0, 99).Draw(rt, "maj")
		minV := rapid.IntRange(0, 99).Draw(rt, "min")
		pat := rapid.IntRange(0, 99).Draw(rt, "pat")
		wantVer := Semver{Major: maj, Minor: minV, Patch: pat}
		base := fmt.Sprintf("%d.%d.%d", maj, minV, pat)
		prefix := rapid.SampledFrom([]string{"", "v", "  ", " v", "\tv"}).Draw(rt, "prefix")
		trail := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "trail")

		hasBuild := rapid.Bool().Draw(rt, "hasBuild")
		buildSuffix := ""
		if hasBuild {
			buildSuffix = "+" + validBuildGen.Draw(rt, "build")
		}
		plainRaw := prefix + base + buildSuffix + trail
		gotVer, gotPre, gotOK := ParseCLISemver(plainRaw)
		if !gotOK || gotPre || gotVer != wantVer {
			rt.Fatalf("ParseCLISemver(%q) = (%+v, pre=%v, ok=%v), want (%+v, false, true)",
				plainRaw, gotVer, gotPre, gotOK, wantVer)
		}
		if !hasBuild {
			sVer, sOK := ParseSemver(plainRaw)
			if !sOK || sVer != gotVer {
				rt.Fatalf("ParseSemver(%q) = (%+v, %v) disagrees with ParseCLISemver %+v", plainRaw, sVer, sOK, gotVer)
			}
		}

		preKind := rapid.IntRange(0, 4).Draw(rt, "preKind")
		preNum := rapid.IntRange(0, 99).Draw(rt, "preNum")
		var preSuffix string
		switch preKind {
		case 0:
			preSuffix = "-" + rapid.StringMatching(`[0-9A-Za-z][0-9A-Za-z.-]{0,7}`).Draw(rt, "dashPre")
		case 1:
			preSuffix = fmt.Sprintf(".dev%d", preNum)
		case 2:
			preSuffix = fmt.Sprintf("a%d", preNum)
		case 3:
			preSuffix = fmt.Sprintf("b%d", preNum)
		default:
			preSuffix = fmt.Sprintf("rc%d", preNum)
		}
		preRaw := prefix + base + preSuffix + buildSuffix + trail
		pVer, pPre, pOK := ParseCLISemver(preRaw)
		if !pOK || !pPre || pVer != wantVer {
			rt.Fatalf("ParseCLISemver(%q) = (%+v, pre=%v, ok=%v), want (%+v, true, true)",
				preRaw, pVer, pPre, pOK, wantVer)
		}

		if _, _, ok := ParseCLISemver(prefix + base + "-" + buildSuffix + trail); ok {
			rt.Fatalf("ParseCLISemver accepted empty '-' prerelease for %q", prefix+base+"-"+buildSuffix+trail)
		}

		badBuild := invalidBuildGen.Draw(rt, "badBuild")
		if _, _, ok := ParseCLISemver(prefix + base + "+" + badBuild); ok {
			rt.Fatalf("ParseCLISemver accepted invalid build metadata %q", prefix+base+"+"+badBuild)
		}
		if _, _, ok := ParseCLISemver(prefix + base + preSuffix + "+" + badBuild); ok {
			rt.Fatalf("ParseCLISemver accepted prerelease with invalid build metadata %q", prefix+base+preSuffix+"+"+badBuild)
		}
	})
}
