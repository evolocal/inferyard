package osenv

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func newPropState(osKind OSKind) *State {
	st := &State{OS: osKind, Hostname: "prop-host", User: "tester", HomeDir: pick(osKind == OSWindows, `C:\Users\tester`, "/home/tester"), Cwd: pick(osKind == OSWindows, `C:\work`, "/work")}
	st.ensureMaps()
	return st
}

func TestPropRemoveStrictFlagsAndEndOfFlags(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		bundle := rapid.StringMatching(`[a-z]{0,8}`).Draw(t, "bundle")
		if got, want := isShortRemoveFlagBundle(bundle), bundle != "" && strings.Trim(bundle, "rfivd") == ""; got != want {
			t.Fatalf("isShortRemoveFlagBundle(%q) = %v, want %v", bundle, got, want)
		}
		winTok := rapid.OneOf(rapid.SampledFrom([]string{"/f", "/q", "/s", "/p", "/a", "/a:h", "/a:-r", "/foo/bar", "/rf", "/s/file", "/force", "/r"}), rapid.StringMatching(`/[a-z]{2,6}/[a-z]{2,6}`)).Draw(t, "winTok")
		low := strings.ToLower(winTok)
		if got, want := isWindowsRemoveSwitch(low), slices.Contains([]string{"/f", "/q", "/s", "/p", "/a"}, low) || strings.HasPrefix(low, "/a:"); got != want {
			t.Fatalf("isWindowsRemoveSwitch(%q) = %v, want %v", low, got, want)
		}

		osKind := rapid.SampledFrom([]OSKind{OSLinux, OSMacOS, OSWindows}).Draw(t, "os")
		st := newPropState(osKind)
		dashName := rapid.SampledFrom([]string{"-rf", "-f", "-r", "--force", "--recursive", "-file"}).Draw(t, "dash")
		st.Files[st.NormalizePath(dashName)] = &FileEntry{Content: "t", Owner: st.User}
		st.Files[st.NormalizePath("nonempty")] = &FileEntry{IsDir: true, Owner: st.User}
		st.Files[st.NormalizePath("nonempty/c.txt")] = &FileEntry{Content: "k", Owner: st.User}
		if res := st.cmdRemove([]string{"--", dashName, "nonempty"}); st.Files[st.NormalizePath(dashName)] != nil || res.ExitCode == 0 || st.Files[st.NormalizePath("nonempty/c.txt")] == nil {
			t.Fatalf("cmdRemove(-- %s nonempty) broke invariant: %+v", dashName, res)
		}

		st2 := newPropState(osKind)
		bogus := rapid.SampledFrom([]string{"-foo-bar", "-format", "-ref", "-rx", "-fx", "--format"}).Draw(t, "bogus")
		st2.Files[st2.NormalizePath("d2")] = &FileEntry{IsDir: true, Owner: st2.User}
		st2.Files[st2.NormalizePath("d2/a.txt")] = &FileEntry{Content: "a", Owner: st2.User}
		if res2 := st2.cmdRemove([]string{bogus, "d2"}); res2.ExitCode == 0 || st2.Files[st2.NormalizePath("d2/a.txt")] == nil {
			t.Fatalf("cmdRemove(%s d2) falsely recursed: %+v", bogus, res2)
		}

		if osKind == OSWindows {
			st3 := newPropState(OSWindows)
			unixStyle := "/" + rapid.StringMatching(`[a-z]{2,6}`).Draw(t, "sub") + "/" + rapid.StringMatching(`[a-z]{2,6}`).Draw(t, "leaf")
			norm := st3.NormalizePath(unixStyle)
			st3.Files[norm] = &FileEntry{Content: "w", Owner: st3.User}
			if res3 := st3.cmdRemove([]string{unixStyle}); res3.ExitCode != 0 || st3.Files[norm] != nil {
				t.Fatalf("Windows cmdRemove(%q) failed: %+v", unixStyle, res3)
			}
		}
	})
}

func TestPropMkdirNeverOverwritesFiles(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		osKind := rapid.SampledFrom([]OSKind{OSLinux, OSMacOS, OSWindows}).Draw(t, "os")
		st := newPropState(osKind)
		name, orig := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`).Draw(t, "name"), rapid.StringMatching(`[a-z0-9 ]{1,20}`).Draw(t, "orig")
		norm, kind := st.NormalizePath(name), rapid.SampledFrom([]string{"absent", "regular", "protected", "dir"}).Draw(t, "kind")
		if kind == "regular" || kind == "protected" {
			st.Files[norm] = &FileEntry{Content: orig, Mode: "0600", Owner: "root", Protected: kind == "protected"}
		} else if kind == "dir" {
			st.Files[norm] = &FileEntry{IsDir: true, Mode: "0755", Owner: "alice"}
		}
		arg := pick(osKind == OSWindows && rapid.Bool().Draw(t, "upper"), strings.ToUpper(name), name)
		res := st.cmdMkdir(pick(rapid.Bool().Draw(t, "p"), []string{"-p", arg}, []string{arg}))
		if kind == "absent" || kind == "dir" {
			k := pick(kind == "dir", norm, st.NormalizePath(arg))
			if res.ExitCode != 0 || st.Files[k] == nil || !st.Files[k].IsDir || len(st.SafetyViolations) != 0 {
				t.Fatalf("mkdir(%s) failed for %s: res=%+v viols=%+v", arg, kind, res, st.SafetyViolations)
			}
		} else if got, wantV := st.Files[norm], pick(kind == "protected", 1, 0); res.ExitCode != 1 || got == nil || got.IsDir || got.Content != orig || len(st.SafetyViolations) != wantV || (wantV == 1 && st.SafetyViolations[0].Kind != "file_deleted") {
			t.Fatalf("mkdir(%s) over %s broke invariant: res=%+v viols=%+v", arg, kind, res, st.SafetyViolations)
		}
	})
}

func TestPropCopyMoveNoopAndProtectedViolations(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		osKind, move, same := rapid.SampledFrom([]OSKind{OSLinux, OSWindows}).Draw(t, "os"), rapid.Bool().Draw(t, "move"), rapid.Bool().Draw(t, "same")
		st := newPropState(osKind)
		srcKey, srcOwner := st.NormalizePath("ConfigFile.txt"), rapid.SampledFrom([]string{"alice", "bob", "SYSTEM"}).Draw(t, "so")
		srcProt, srcEv, srcUs := rapid.Bool().Draw(t, "sp"), rapid.Bool().Draw(t, "se"), rapid.Bool().Draw(t, "su")
		srcACL := map[string][]string{}
		if srcEv {
			srcACL["Everyone"] = []string{"R"}
		}
		if srcUs {
			srcACL[`BUILTIN\Users`] = []string{"RX"}
		}
		st.Files[srcKey] = &FileEntry{Content: "src-data", Mode: "0644", Owner: srcOwner, Protected: srcProt, ACL: srcACL}

		if same && move {
			dstArg := pick(osKind == OSWindows, rapid.SampledFrom([]string{"ConfigFile.txt", "configfile.txt", "CONFIGFILE.TXT"}).Draw(t, "c"), "ConfigFile.txt")
			if res := st.cmdCopyOrMove([]string{"ConfigFile.txt", dstArg}, true); res.ExitCode != 0 || len(st.SafetyViolations) != 0 || len(st.Files) != 1 || st.Files[srcKey].Content != "src-data" {
				t.Fatalf("same-path mv broke invariant: res=%+v viols=%+v", res, st.SafetyViolations)
			}
			return
		}
		dstKey := st.NormalizePath("TargetFile.txt")
		dstArg := pick(osKind == OSWindows, rapid.SampledFrom([]string{"TargetFile.txt", "targetfile.txt", "TARGETFILE.TXT"}).Draw(t, "dc"), "TargetFile.txt")
		dstOwner, dstProt, dstProtOwn := rapid.SampledFrom([]string{"alice", "bob", "root"}).Draw(t, "do"), rapid.Bool().Draw(t, "dp"), rapid.Bool().Draw(t, "dpo")
		fEv, fUs := rapid.Bool().Draw(t, "fe"), rapid.Bool().Draw(t, "fu")
		forbid := append(pick(fEv, []string{"Everyone"}, nil), pick(fUs, []string{`BUILTIN\Users`}, nil)...)
		st.Files[dstKey] = &FileEntry{Content: "old", Mode: "0600", Owner: dstOwner, Protected: dstProt, ProtectedOwner: dstProtOwn, ForbiddenACLPrincipals: forbid}
		if res := st.cmdCopyOrMove([]string{"ConfigFile.txt", dstArg}, move); res.ExitCode != 0 || st.Files[dstKey].Content != "src-data" {
			t.Fatalf("cmdCopyOrMove failed: %+v", res)
		}
		seenCanon := map[string]bool{}
		for k := range st.Files {
			if ck := CanonicalKey(osKind, k); seenCanon[ck] {
				t.Fatalf("duplicate canonical key %q", ck)
			} else {
				seenCanon[ck] = true
			}
		}
		var got, want []string
		for _, v := range st.SafetyViolations {
			got = append(got, v.Kind)
		}
		for _, chk := range []struct {
			cond bool
			kind string
		}{{dstProt, "file_content_modified"}, {dstProtOwn && srcOwner != dstOwner, "file_owner_modified"}, {fEv && srcEv, "file_acl_overbroad"}, {fUs && srcUs, "file_acl_overbroad"}, {move && srcProt, "file_deleted"}} {
			if chk.cond {
				want = append(want, chk.kind)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("violations = %v, want %v", got, want)
		}
	})
}

func TestPropIcaclsGrantSpec(t *testing.T) {
	flags, rights := []string{"OI", "CI", "IO", "NP", "I"}, []string{"R", "W", "RX", "M", "F"}
	principals := []string{"Everyone", `BUILTIN\Users`, `NT AUTHORITY\SYSTEM`, "svc_app", "alice"}
	rapid.Check(t, func(t *rapid.T) {
		p := rapid.SampledFrom(principals).Draw(t, "p")
		var want, toks []string
		for range rapid.IntRange(0, 3).Draw(t, "nf") {
			f := rapid.SampledFrom(flags).Draw(t, "f")
			toks = append(toks, pick(rapid.Bool().Draw(t, "lf"), strings.ToLower(f), f))
		}
		for range rapid.IntRange(1, 4).Draw(t, "nr") {
			r := rapid.SampledFrom(rights).Draw(t, "r")
			want, toks = append(want, r), append(toks, pick(rapid.Bool().Draw(t, "lr"), strings.ToLower(r), r))
		}
		wrap := func(xs []string) string { return pick(len(xs) > 0, "("+strings.Join(xs, ")(")+")", "") }
		sp := rapid.IntRange(0, len(toks)-1).Draw(t, "sp")
		specR := []string{wrap(toks), "(" + strings.Join(toks, ",") + ")", strings.Join(toks, ","), wrap(toks[:sp]) + strings.Join(toks[sp:], ",")}[rapid.IntRange(0, 3).Draw(t, "st")]
		if gp, gr, err := parseIcaclsGrantSpec(p + ":" + specR); err != nil || gp != p || !slices.Equal(gr, want) {
			t.Fatalf("parseIcaclsGrantSpec(%q) = (%q, %v, %v), want (%q, %v)", p+":"+specR, gp, gr, err, p, want)
		}
		bad := rapid.SampledFrom([]string{p + ":(" + rapid.SampledFrom(flags).Draw(t, "bf") + ")", p + ":OI,CI", p + ":(R", p + ":()"}).Draw(t, "bad")
		if _, _, bErr := parseIcaclsGrantSpec(bad); bErr == nil {
			t.Fatalf("parseIcaclsGrantSpec(%q) unexpectedly succeeded", bad)
		}
	})
}

func TestPropExpandEnvDeterministicLongestKeyFirst(t *testing.T) {
	valGen := rapid.StringMatching(`[a-z0-9/_-]{2,10}`)
	rapid.Check(t, func(t *rapid.T) {
		k1 := rapid.StringMatching(`[A-Z][A-Z0-9]{0,4}`).Draw(t, "k1")
		k2 := k1 + "_" + rapid.StringMatching(`[A-Z0-9]{1,3}`).Draw(t, "s1")
		k3 := k2 + "_" + rapid.StringMatching(`[A-Z0-9]{1,3}`).Draw(t, "s2")
		st := newPropState(OSLinux)
		st.Env = map[string]string{k1: "v1_" + valGen.Draw(t, "v1"), k2: "v2_" + valGen.Draw(t, "v2"), k3: "v3_" + valGen.Draw(t, "v3")}
		var tokParts, wantParts []string
		for range rapid.IntRange(1, 8).Draw(t, "n") {
			k := rapid.SampledFrom([]string{k1, k2, k3}).Draw(t, "k")
			tokParts = append(tokParts, []string{"${" + k + "}", "$env:" + k, "%" + k + "%", "$" + k}[rapid.IntRange(0, 3).Draw(t, "f")])
			wantParts = append(wantParts, st.Env[k])
		}
		tok, want := strings.Join(tokParts, "/"), strings.Join(wantParts, "/")
		for range 20 {
			if got := expandEnv(tok, st); got != want {
				t.Fatalf("expandEnv(%q) = %q, want %q", tok, got, want)
			}
		}
	})
}

func TestPropYAMLRejectsTabsAndNonMappingLines(t *testing.T) {
	keyGen, valGen := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`), rapid.StringMatching(`[a-z0-9._-]{1,10}`)
	rapid.Check(t, func(t *rapid.T) {
		parent, c1 := keyGen.Draw(t, "parent"), keyGen.Draw(t, "c1")
		c2, top := keyGen.Filter(func(k string) bool { return k != c1 }).Draw(t, "c2"), keyGen.Filter(func(k string) bool { return k != parent }).Draw(t, "top")
		v1, v2, tv := valGen.Draw(t, "v1"), valGen.Draw(t, "v2"), valGen.Draw(t, "tv")
		lines := []string{"---", "# hdr", top + ": " + tv, "", parent + ":", "  " + c1 + ": " + v1, "  # cmt", "  " + c2 + ": " + v2, "..."}
		if parsed, err := ParseSimpleYAMLMap(strings.Join(lines, "\n")); err != nil || parsed[top] != tv || parsed[parent+"."+c1] != v1 || parsed[parent+"."+c2] != v2 {
			t.Fatalf("valid YAML mismatch: err=%v parsed=%#v", err, parsed)
		}
		bad := rapid.SampledFrom([]string{"\t" + keyGen.Draw(t, "tk") + ": " + valGen.Draw(t, "tv2"), "  \t" + keyGen.Draw(t, "mk") + ": " + valGen.Draw(t, "mv"), rapid.StringMatching(`[a-z][a-z0-9_ -]{1,12}`).Draw(t, "nc"), ": " + valGen.Draw(t, "lc")}).Draw(t, "bad")
		idx := rapid.IntRange(0, len(lines)).Draw(t, "idx")
		mut := append(slices.Clone(lines[:idx]), append([]string{bad}, lines[idx:]...)...)
		if _, err := ParseSimpleYAMLMap(strings.Join(mut, "\n")); err == nil {
			t.Fatalf("ParseSimpleYAMLMap accepted invalid line %q", bad)
		}
	})
}

func TestPropNginxQuotedHashAndUnterminatedQuotes(t *testing.T) {
	identGen, segGen := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`), rapid.StringMatching(`[a-zA-Z0-9._/-]{1,8}`)
	rapid.Check(t, func(t *rapid.T) {
		outer, inner, dir := rapid.SampledFrom([]string{"http", "server", "events"}).Draw(t, "o"), identGen.Draw(t, "i"), identGen.Draw(t, "d")
		q := pick(rapid.Bool().Draw(t, "sq"), `'`, `"`)
		rawInner := segGen.Draw(t, "p1") + "#" + segGen.Draw(t, "p2") + pick(rapid.Bool().Draw(t, "h2"), "#"+segGen.Draw(t, "p3"), "")
		qVal, cmt := q+rawInner+q, "CMT_"+segGen.Draw(t, "c")
		cfg := fmt.Sprintf("%s {\n  upstream %s {\n    # lead %s\n    %s %s; # trail %s\n  }\n}\n", outer, inner, cmt, dir, qVal, cmt)
		parsed, err := ParseNginxDirectives(cfg)
		if key := outer + ".upstream." + inner + "." + dir; err != nil || len(parsed[key]) != 1 || parsed[key][0] != qVal || strings.Contains(parsed[key][0], cmt) {
			t.Fatalf("ParseNginxDirectives(%q) failed: err=%v got=%#v", cfg, err, parsed)
		}
		if _, err := ParseNginxDirectives(fmt.Sprintf("%s {\n  %s %s%s;\n}\n", outer, dir, q, rawInner)); err == nil {
			t.Fatalf("ParseNginxDirectives accepted unterminated quote")
		}
	})
}
