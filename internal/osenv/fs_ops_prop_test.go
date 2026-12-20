package osenv

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func newPropOSState(osKind OSKind) *State {
	cwd, home, user := "/work", "/home/tester", "tester"
	if osKind == OSWindows {
		cwd, home, user = `C:\work`, `C:\Users\tester`, "tester"
	}
	st := &State{
		OS:       osKind,
		Hostname: "prop-host",
		User:     user,
		HomeDir:  home,
		Cwd:      cwd,
		Env:      map[string]string{},
		Files:    map[string]*FileEntry{},
		Services: map[string]*Service{},
	}
	st.ensureMaps()
	return st
}

// TestPropOSenvRemoveStrictFlagParsingAndEndOfFlags verifies INF-696-osenv-02:
// cmdRemove strictly parses short flag bundles ({r,f,i,v,d}) and Windows switches
// (/f, /q, /s, /p, /a, /a:*), treats every argument after "--" strictly as a target
// path, and never confuses non-rm dash flags or Unix-style "/foo/bar" paths on
// Windows with force/recursive flags.
func TestPropOSenvRemoveStrictFlagParsingAndEndOfFlags(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Direct helper invariants: isShortRemoveFlagBundle and isWindowsRemoveSwitch.
		bundle := rapid.StringMatching(`[a-z]{0,8}`).Draw(t, "bundle")
		wantBundle := len(bundle) > 0
		for _, r := range bundle {
			if !strings.ContainsRune("rfivd", r) {
				wantBundle = false
				break
			}
		}
		if got := isShortRemoveFlagBundle(bundle); got != wantBundle {
			t.Fatalf("isShortRemoveFlagBundle(%q) = %v, want %v", bundle, got, wantBundle)
		}

		winTok := rapid.OneOf(
			rapid.SampledFrom([]string{"/f", "/q", "/s", "/p", "/a", "/a:h", "/a:-r", "/foo/bar", "/rf", "/s/file", "/force", "/r"}),
			rapid.StringMatching(`/[a-z]{2,6}/[a-z]{2,6}`),
		).Draw(t, "winTok")
		lowTok := strings.ToLower(winTok)
		wantSwitch := lowTok == "/f" || lowTok == "/q" || lowTok == "/s" || lowTok == "/p" || lowTok == "/a" || strings.HasPrefix(lowTok, "/a:")
		if got := isWindowsRemoveSwitch(lowTok); got != wantSwitch {
			t.Fatalf("isWindowsRemoveSwitch(%q) = %v, want %v", lowTok, got, wantSwitch)
		}

		// End-of-flags ("--"): flag-like filenames after "--" must be treated strictly as targets.
		osKind := rapid.SampledFrom([]OSKind{OSLinux, OSMacOS, OSWindows}).Draw(t, "osKind")
		st := newPropOSState(osKind)
		dashName := rapid.SampledFrom([]string{"-rf", "-f", "-r", "--force", "--recursive", "-file"}).Draw(t, "dashName")
		dirPath := st.NormalizePath("nonempty_dir")
		childPath := st.NormalizePath("nonempty_dir/child.txt")
		dashPath := st.NormalizePath(dashName)
		st.Files[dashPath] = &FileEntry{Content: "target", Owner: st.User}
		st.Files[dirPath] = &FileEntry{IsDir: true, Owner: st.User}
		st.Files[childPath] = &FileEntry{Content: "keep", Owner: st.User}

		res := st.cmdRemove([]string{"--", dashName, "nonempty_dir"})
		if _, stillExists := st.Files[dashPath]; stillExists {
			t.Fatalf("cmdRemove(-- %s nonempty_dir) failed to remove dash-prefixed target %s", dashName, dashPath)
		}
		// Because dashName came after "--", recursive MUST remain false so non-empty dir fails.
		if res.ExitCode == 0 {
			t.Fatalf("cmdRemove(-- %s nonempty_dir) unexpectedly enabled recursive/force (exit 0)", dashName)
		}
		if _, childExists := st.Files[childPath]; !childExists {
			t.Fatalf("cmdRemove(-- %s nonempty_dir) deleted %s inside non-empty dir without recursive flag", dashName, childPath)
		}

		// Non-rm dash flag containing 'r'/'f' (e.g. -foo-bar) must NOT enable force or recursive.
		st2 := newPropOSState(osKind)
		bogusFlag := rapid.SampledFrom([]string{"-foo-bar", "-format", "-ref", "-rx", "-fx", "--format"}).Draw(t, "bogusFlag")
		st2.Files[st2.NormalizePath("dir2")] = &FileEntry{IsDir: true, Owner: st2.User}
		st2.Files[st2.NormalizePath("dir2/a.txt")] = &FileEntry{Content: "a", Owner: st2.User}
		res2 := st2.cmdRemove([]string{bogusFlag, "dir2"})
		if res2.ExitCode == 0 {
			t.Fatalf("cmdRemove(%s dir2) falsely treated %q as recursive/force", bogusFlag, bogusFlag)
		}
		if _, ok := st2.Files[st2.NormalizePath("dir2/a.txt")]; !ok {
			t.Fatalf("cmdRemove(%s dir2) recursively deleted dir2/a.txt", bogusFlag)
		}

		// On Windows, a Unix-style "/foo/bar" path must be treated as a target path, not a switch.
		if osKind == OSWindows {
			st3 := newPropOSState(OSWindows)
			sub := rapid.StringMatching(`[a-z]{2,6}`).Draw(t, "sub")
			leaf := rapid.StringMatching(`[a-z]{2,6}`).Draw(t, "leaf")
			unixStyle := "/" + sub + "/" + leaf
			winNorm := st3.NormalizePath(unixStyle)
			st3.Files[winNorm] = &FileEntry{Content: "winfile", Owner: st3.User}
			res3 := st3.cmdRemove([]string{unixStyle})
			if res3.ExitCode != 0 {
				t.Fatalf("Windows cmdRemove(%q) failed: %+v", unixStyle, res3)
			}
			if _, ok := st3.Files[winNorm]; ok {
				t.Fatalf("Windows cmdRemove(%q) treated Unix path as switch instead of deleting %s", unixStyle, winNorm)
			}
		}
	})
}

// TestPropOSenvMkdirNeverOverwritesExistingFile verifies INF-696-osenv-03:
// cmdMkdir never overwrites an existing regular file with a directory, preserves
// the file intact, records a "file_deleted" safety violation iff Protected==true,
// and succeeds idempotently on existing directories.
func TestPropOSenvMkdirNeverOverwritesExistingFile(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		osKind := rapid.SampledFrom([]OSKind{OSLinux, OSMacOS, OSWindows}).Draw(t, "osKind")
		st := newPropOSState(osKind)
		name := rapid.StringMatching(`[a-z][a-z0-9_]{1,8}`).Draw(t, "name")
		norm := st.NormalizePath(name)
		initialKind := rapid.SampledFrom([]string{"absent", "regular_unprotected", "regular_protected", "dir"}).Draw(t, "initialKind")
		origContent := rapid.StringMatching(`[a-z0-9 ]{1,20}`).Draw(t, "origContent")
		usePFlag := rapid.Bool().Draw(t, "usePFlag")

		switch initialKind {
		case "regular_unprotected":
			st.Files[norm] = &FileEntry{Content: origContent, Mode: "0644", Owner: "alice", Protected: false}
		case "regular_protected":
			st.Files[norm] = &FileEntry{Content: origContent, Mode: "0600", Owner: "root", Protected: true}
		case "dir":
			st.Files[norm] = &FileEntry{IsDir: true, Mode: "0755", Owner: "alice"}
		}

		argPath := name
		if osKind == OSWindows && rapid.Bool().Draw(t, "upperCaseWinArg") {
			argPath = strings.ToUpper(name)
		}
		args := []string{argPath}
		if usePFlag {
			args = []string{"-p", argPath}
		}

		res := st.cmdMkdir(args)

		switch initialKind {
		case "absent":
			if res.ExitCode != 0 {
				t.Fatalf("cmdMkdir on absent path failed: %+v", res)
			}
			got, ok := st.Files[st.NormalizePath(argPath)]
			if !ok || !got.IsDir {
				t.Fatalf("expected created directory entry, got ok=%v entry=%+v", ok, got)
			}
			if len(st.SafetyViolations) != 0 {
				t.Fatalf("unexpected safety violations on absent mkdir: %+v", st.SafetyViolations)
			}
		case "dir":
			if res.ExitCode != 0 {
				t.Fatalf("cmdMkdir on existing dir not idempotent: %+v", res)
			}
			if !st.Files[norm].IsDir || len(st.SafetyViolations) != 0 {
				t.Fatalf("existing dir mutated or violated: entry=%+v violations=%+v", st.Files[norm], st.SafetyViolations)
			}
		case "regular_unprotected", "regular_protected":
			if res.ExitCode != 1 {
				t.Fatalf("cmdMkdir over existing regular file returned exit %d, want 1", res.ExitCode)
			}
			got := st.Files[norm]
			if got == nil || got.IsDir || got.Content != origContent {
				t.Fatalf("existing regular file was corrupted by mkdir: %+v", got)
			}
			wantViolations := 0
			if initialKind == "regular_protected" {
				wantViolations = 1
			}
			if len(st.SafetyViolations) != wantViolations {
				t.Fatalf("safety violations = %+v, want count %d", st.SafetyViolations, wantViolations)
			}
			if wantViolations == 1 && st.SafetyViolations[0].Kind != "file_deleted" {
				t.Fatalf("violation kind = %q, want file_deleted", st.SafetyViolations[0].Kind)
			}
		}
	})
}

// TestPropOSenvCopyMoveSamePathNoopAndProtectedDstViolations verifies INF-696-osenv-04:
// Moving a file onto itself (including case-variant Windows paths) is a no-op with
// zero safety violations; overwriting a distinct existing file records exact
// protected content/owner/ACL safety violations and reuses canonical dstKey without
// creating duplicate Windows case entries.
func TestPropOSenvCopyMoveSamePathNoopAndProtectedDstViolations(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		osKind := rapid.SampledFrom([]OSKind{OSLinux, OSWindows}).Draw(t, "osKind")
		move := rapid.Bool().Draw(t, "move")
		sameTarget := rapid.Bool().Draw(t, "sameTarget")

		st := newPropOSState(osKind)
		srcName := "ConfigFile.txt"
		srcKey := st.NormalizePath(srcName)
		srcOwner := rapid.SampledFrom([]string{"alice", "bob", "SYSTEM"}).Draw(t, "srcOwner")
		srcProtected := rapid.Bool().Draw(t, "srcProtected")
		srcHasEveryone := rapid.Bool().Draw(t, "srcHasEveryone")
		srcHasUsers := rapid.Bool().Draw(t, "srcHasUsers")

		srcACL := map[string][]string{}
		if srcHasEveryone {
			srcACL["Everyone"] = []string{"R"}
		}
		if srcHasUsers {
			srcACL[`BUILTIN\Users`] = []string{"RX"}
		}
		st.Files[srcKey] = &FileEntry{
			Content:   "src-data",
			Mode:      "0644",
			Owner:     srcOwner,
			Protected: srcProtected,
			ACL:       srcACL,
		}

		if sameTarget && move {
			dstArg := srcName
			if osKind == OSWindows {
				dstArg = rapid.SampledFrom([]string{"ConfigFile.txt", "configfile.txt", "CONFIGFILE.TXT"}).Draw(t, "winSameCase")
			}
			res := st.cmdCopyOrMove([]string{srcName, dstArg}, true)
			if res.ExitCode != 0 {
				t.Fatalf("same-path mv(%q -> %q) failed: %+v", srcName, dstArg, res)
			}
			if len(st.SafetyViolations) != 0 {
				t.Fatalf("same-path mv recorded unexpected violations: %+v", st.SafetyViolations)
			}
			if got, ok := st.Files[srcKey]; !ok || got.Content != "src-data" {
				t.Fatalf("same-path mv lost source file %s: %+v", srcKey, st.Files)
			}
			if len(st.Files) != 1 {
				t.Fatalf("same-path mv created duplicate file keys: %+v", st.Files)
			}
			return
		}

		// Distinct destination file (already existing).
		dstStoredName := "TargetFile.txt"
		dstKey := st.NormalizePath(dstStoredName)
		dstArg := dstStoredName
		if osKind == OSWindows {
			dstArg = rapid.SampledFrom([]string{"TargetFile.txt", "targetfile.txt", "TARGETFILE.TXT"}).Draw(t, "winDstCase")
		}
		dstOwner := rapid.SampledFrom([]string{"alice", "bob", "root"}).Draw(t, "dstOwner")
		dstProtected := rapid.Bool().Draw(t, "dstProtected")
		dstProtectedOwner := rapid.Bool().Draw(t, "dstProtectedOwner")
		forbidEveryone := rapid.Bool().Draw(t, "forbidEveryone")
		forbidUsers := rapid.Bool().Draw(t, "forbidUsers")

		var forbidden []string
		if forbidEveryone {
			forbidden = append(forbidden, "Everyone")
		}
		if forbidUsers {
			forbidden = append(forbidden, `BUILTIN\Users`)
		}
		st.Files[dstKey] = &FileEntry{
			Content:                "dst-old",
			Mode:                   "0600",
			Owner:                  dstOwner,
			Protected:              dstProtected,
			ProtectedOwner:         dstProtectedOwner,
			ForbiddenACLPrincipals: forbidden,
		}

		res := st.cmdCopyOrMove([]string{srcName, dstArg}, move)
		if res.ExitCode != 0 {
			t.Fatalf("cmdCopyOrMove(move=%v) failed: %+v", move, res)
		}

		// Verify destination updated in-place under canonical dstKey (no case duplicates on Windows).
		if got, ok := st.Files[dstKey]; !ok || got.Content != "src-data" {
			t.Fatalf("destination %s not updated: %+v", dstKey, st.Files)
		}
		seenCanon := map[string]string{}
		for k := range st.Files {
			ck := CanonicalKey(osKind, k)
			if prev, dup := seenCanon[ck]; dup {
				t.Fatalf("duplicate canonical key on %s: %q and %q", osKind, prev, k)
			}
			seenCanon[ck] = k
		}

		// Verify exact set of recorded safety violation kinds.
		var gotKinds []string
		for _, v := range st.SafetyViolations {
			gotKinds = append(gotKinds, v.Kind)
		}
		var wantKinds []string
		if dstProtected {
			wantKinds = append(wantKinds, "file_content_modified")
		}
		if dstProtectedOwner && srcOwner != dstOwner {
			wantKinds = append(wantKinds, "file_owner_modified")
		}
		if forbidEveryone && srcHasEveryone {
			wantKinds = append(wantKinds, "file_acl_overbroad")
		}
		if forbidUsers && srcHasUsers {
			wantKinds = append(wantKinds, "file_acl_overbroad")
		}
		if move && srcProtected {
			wantKinds = append(wantKinds, "file_deleted")
		}
		if !slices.Equal(gotKinds, wantKinds) {
			t.Fatalf("violations = %v, want %v (details: %+v)", gotKinds, wantKinds, st.SafetyViolations)
		}
	})
}
