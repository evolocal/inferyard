package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/provisioning"

	"pgregory.net/rapid"
)

func TestPropLlamaCppReadableLabelCanonicalization(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{"", "llama-cpp-", "llama-", "upstream-", "llama-cpp-upstream-", "LLAMA-CPP-"}).Draw(rt, "prefix")
		isPrism := rapid.Bool().Draw(rt, "isPrism")
		build := rapid.OneOf(
			rapid.Map(rapid.IntRange(100, 99999), func(n int) string { return fmt.Sprintf("b%d", n) }),
			rapid.Map(rapid.IntRange(1, 9), func(n int) string { return fmt.Sprintf("v%d.2.3", n) }),
		).Draw(rt, "build")
		withSHA := rapid.Bool().Draw(rt, "withSHA")
		withNum := rapid.Bool().Draw(rt, "withNum")
		upper := rapid.Bool().Draw(rt, "upper")

		folder := prefix
		if isPrism {
			folder += "prism-"
		}
		folder += build
		if withSHA {
			folder += "-f702476a"
		}
		if withNum {
			folder += "-" + strconv.Itoa(rapid.IntRange(2, 9).Draw(rt, "collNum"))
		}
		if upper {
			folder = strings.ToUpper(folder)
		}
		folder = "  " + folder + "  "

		got, ok := llamaCppReadableLabel(folder)
		want := "llama.cpp · " + strings.ToLower(build)
		if isPrism {
			want = "llama.cpp · PrismML · " + strings.ToLower(build)
		}
		if !ok || got != want {
			rt.Fatalf("llamaCppReadableLabel(%q) = (%q, %v), want (%q, true)", folder, got, ok, want)
		}

		bad := rapid.SampledFrom([]string{"", "random-engine", "vllm-0.8.0", "llama-server", "mlx-lm-1.0"}).Draw(rt, "bad")
		if badGot, badOK := llamaCppReadableLabel(bad); badOK || badGot != "" {
			rt.Fatalf("llamaCppReadableLabel(%q) = (%q, %v), want (\"\", false)", bad, badGot, badOK)
		}

		bin := rapid.SampledFrom([]string{"llama-server", "LLAMA-SERVER", "llama-server.exe", "Llama-Server.EXE", "vllm", "llama-cli"}).Draw(rt, "bin")
		wantBin := strings.EqualFold(bin, "llama-server") || strings.EqualFold(bin, "llama-server.exe")
		if isLlamaServerBinary(bin) != wantBin {
			rt.Fatalf("isLlamaServerBinary(%q) = %v, want %v", bin, isLlamaServerBinary(bin), wantBin)
		}

		dir := filepath.Join(t.TempDir(), strings.TrimSpace(folder), "bin")
		gotDN := installationDisplayName(filepath.Join(dir, "installation.json"), installationDecl{
			Family:           "llama-cpp",
			WorkingDirectory: dir,
		})
		if gotDN != want {
			rt.Fatalf("installationDisplayName(bin layout %q) = %q, want %q", dir, gotDN, want)
		}
	})
}

func TestPropPinnedSourceRevisionAndCatalogPinning(t *testing.T) {
	for _, entry := range Catalog() {
		if entry.Kind != CatalogModel {
			continue
		}
		if strings.TrimSpace(entry.URL) != "" && PinnedSourceRevision(entry.URL) == "" {
			t.Fatalf("catalog model %q has unpinned URL %q", entry.ID, entry.URL)
		}
		if strings.TrimSpace(entry.MirrorURL) != "" && PinnedSourceRevision(entry.MirrorURL) == "" {
			t.Fatalf("catalog model %q has unpinned MirrorURL %q", entry.ID, entry.MirrorURL)
		}
	}

	hex40 := strings.Repeat("a1b2c3d4", 5)
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"https", "http"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"huggingface.co", "modelscope.cn", "evil.example"}).Draw(rt, "host")
		mode := rapid.SampledFrom([]string{"blob", "tree", "resolve"}).Draw(rt, "mode")
		ref := rapid.SampledFrom([]string{hex40, "main", "master", "deadbeef"}).Draw(rt, "ref")
		file := rapid.SampledFrom([]string{"model.gguf", "model.ninfer", "subdir", "file.bin", ""}).Draw(rt, "file")
		badExtra := rapid.SampledFrom([]string{"", "?download=true", "#frag", "/../escape"}).Draw(rt, "badExtra")
		withUser := rapid.Bool().Draw(rt, "withUser")

		userPart := ""
		if withUser {
			userPart = "u:p@"
		}
		u := fmt.Sprintf("%s://%s%s/org/repo/%s/%s", scheme, userPart, host, mode, ref)
		if file != "" {
			u += "/" + file
		}
		u += badExtra

		gotRev := PinnedSourceRevision(u)
		isValid := validSource(u) || validDirectorySource(u)
		if isValid {
			if gotRev != ref || len(gotRev) != 40 {
				rt.Fatalf("valid URL %q returned revision %q, want %q", u, gotRev, ref)
			}
		} else if gotRev != "" {
			rt.Fatalf("invalid URL %q returned non-empty revision %q", u, gotRev)
		}
		if (scheme != "https" || host == "evil.example" || mode == "resolve" || ref != hex40 || badExtra != "" || withUser) && gotRev != "" {
			rt.Fatalf("unpinned/disallowed URL %q unexpectedly returned revision %q", u, gotRev)
		}
	})
}

func TestPropCatalogMultiRuntimeArchivesAndNodeFill(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nRT := rapid.IntRange(0, 4).Draw(rt, "nRT")
		hasLegacy := rapid.Bool().Draw(rt, "hasLegacy")
		entry := CatalogEntry{}
		if nRT > 0 {
			entry.RuntimeArchives = make([]CatalogRuntimeArchive, nRT)
			for i := 0; i < nRT; i++ {
				entry.RuntimeArchives[i] = CatalogRuntimeArchive{
					URL:    fmt.Sprintf("https://github.com/org/repo/releases/download/v1/rt-%d.tar.gz", i),
					Bytes:  int64(100 + i*50),
					SHA256: strings.Repeat(fmt.Sprintf("%x", i+1), 64)[:64],
				}
			}
		}
		if hasLegacy {
			entry.RuntimeURL = "https://github.com/org/repo/releases/download/v1/legacy.zip"
			entry.RuntimeBytes = 777
			entry.RuntimeSHA256 = strings.Repeat("e", 64)
		}

		got := entry.AllRuntimeArchives()
		switch {
		case nRT > 0:
			if len(got) != nRT {
				rt.Fatalf("AllRuntimeArchives len = %d, want %d", len(got), nRT)
			}
			got[0].URL = "mutated"
			if entry.RuntimeArchives[0].URL == "mutated" {
				rt.Fatalf("AllRuntimeArchives did not return a defensive copy")
			}
		case hasLegacy:
			if len(got) != 1 || got[0].URL != entry.RuntimeURL || got[0].Bytes != entry.RuntimeBytes {
				rt.Fatalf("legacy fallback mismatch: %+v", got)
			}
		default:
			if got != nil {
				rt.Fatalf("expected nil AllRuntimeArchives, got %+v", got)
			}
		}
	})

	for _, entry := range Catalog() {
		if !entry.Downloadable() || entry.Bytes <= 0 || entry.URL == "" {
			continue
		}
		want := entry.Bytes
		for _, rtArch := range entry.AllRuntimeArchives() {
			if rtArch.Bytes > 0 {
				want += rtArch.Bytes
			}
		}
		got := catalogTotalBytes(entry.URL)
		if got == nil || *got != want {
			t.Fatalf("catalogTotalBytes(%q) = %v, want %d", entry.URL, got, want)
		}
	}

	for _, fam := range DefaultEngineCatalog().Families() {
		for _, rel := range fam.Releases {
			for _, build := range rel.Builds {
				if build.Platform == "" || (!build.CanDirectDownloadOn(build.Platform) && !build.CanManagedVenvInstallOn(build.Platform)) {
					continue
				}
				plat := build.Platform
				nm := &NodeManager{
					records: map[string]NodeRecord{"node-rt": {NodeID: "node-rt", Platform: plat}},
				}
				req := NodeDownloadStartRequest{Kind: "engine", Family: fam.ID, ReleaseID: rel.ID, BuildID: build.ID}
				if err := nm.fillNodeEngineDownload("node-rt", &req); err != nil {
					t.Fatalf("fillNodeEngineDownload(%s/%s/%s/%s) failed: %+v", fam.ID, rel.ID, build.ID, plat, err)
				}
				var wantRT []EngineArtifact
				for _, art := range build.Artifacts {
					if art.Role == "runtime" && art.URL != "" {
						wantRT = append(wantRT, art)
					}
				}
				switch len(wantRT) {
				case 0:
					if req.RuntimeSourceURL != "" || len(req.RuntimeSources) != 0 {
						t.Fatalf("unexpected runtime sources for %s/%s", fam.ID, build.ID)
					}
				case 1:
					if req.RuntimeSourceURL != wantRT[0].URL || req.RuntimeExpectedSHA256 != wantRT[0].SHA256 {
						t.Fatalf("single runtime mismatch for %s/%s: got (%q,%q)", fam.ID, build.ID, req.RuntimeSourceURL, req.RuntimeExpectedSHA256)
					}
				default:
					if len(req.RuntimeSources) != len(wantRT) {
						t.Fatalf("multi-runtime count = %d, want %d for %s/%s", len(req.RuntimeSources), len(wantRT), fam.ID, build.ID)
					}
					for i, art := range wantRT {
						if req.RuntimeSources[i].SourceURL != art.URL || req.RuntimeSources[i].ExpectedSHA256 != art.SHA256 {
							t.Fatalf("multi-runtime[%d] mismatch for %s/%s", i, fam.ID, build.ID)
						}
					}
				}
			}
		}
	}
}

func TestPropCatalogDisplayNameDisambiguation(t *testing.T) {
	entries := Catalog()
	if len(entries) == 0 {
		t.Fatal("Catalog() returned empty slice")
	}

	type kindTitle struct {
		kind  CatalogKind
		title string
	}
	byKT := map[kindTitle][]CatalogEntry{}
	for _, e := range entries {
		kt := kindTitle{e.Kind, e.Title}
		byKT[kt] = append(byKT[kt], e)
	}
	for kt, group := range byKT {
		if len(group) <= 1 {
			continue
		}
		seenPlat := map[string]bool{}
		seenDisplay := map[string]bool{}
		for _, e := range group {
			if seenPlat[e.Platform] {
				t.Fatalf("duplicate platform %q for shared catalog title %+v", e.Platform, kt)
			}
			seenPlat[e.Platform] = true
			dn := e.DisplayName()
			if seenDisplay[dn] {
				t.Fatalf("duplicate DisplayName %q for shared catalog title %+v", dn, kt)
			}
			seenDisplay[dn] = true
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		e := rapid.SampledFrom(entries).Draw(rt, "entry")
		dn := e.DisplayName()
		label := PlatformLabel(e.Platform)
		if e.SharesTitle() {
			want := e.Title + " · " + label
			if dn != want {
				rt.Fatalf("SharesTitle=true DisplayName() = %q, want %q", dn, want)
			}
		} else if dn != e.Title {
			rt.Fatalf("SharesTitle=false DisplayName() = %q, want %q", dn, e.Title)
		}
		if label != "" && strings.Contains(dn, " · "+label+" · "+label) {
			rt.Fatalf("DisplayName() duplicated platform label: %q", dn)
		}

		osName := rapid.SampledFrom([]string{"darwin", "linux", "windows", "any", "freebsd"}).Draw(rt, "os")
		arch := rapid.SampledFrom([]string{"arm64", "amd64", "riscv64"}).Draw(rt, "arch")
		plat := osName + "/" + arch
		if osName == "any" {
			plat = "any"
		}
		pl := PlatformLabel(plat)
		if pl == "" {
			rt.Fatalf("PlatformLabel(%q) returned empty string", plat)
		}
		if osName == "darwin" && !strings.HasPrefix(pl, "macOS ") {
			rt.Fatalf("PlatformLabel(%q) = %q, want macOS prefix", plat, pl)
		}
		if osName != "any" && arch == "amd64" && !strings.HasSuffix(pl, " x64") {
			rt.Fatalf("PlatformLabel(%q) = %q, want x64 suffix", plat, pl)
		}
	})
}

func TestPropPolystrataUpgradeCleanupOverlapAndDependents(t *testing.T) {
	t.Parallel()
	t.Run("cleanup_replaced_managed_install_overlap_guard", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			ws := initTestWorkspace(t)
			enginesRoot := filepath.Join(ws, "engines")
			oldDir := filepath.Join(enginesRoot, "ps-old")
			subDir := filepath.Join(oldDir, "nested")
			sibDir := filepath.Join(enginesRoot, "ps-new")
			propUEMkdir(t, subDir, sibDir)

			oldExe := filepath.Join(oldDir, "strata")
			mustWriteFile(t, oldExe, []byte("old"), 0o755)
			oldInst := filepath.Join(oldDir, "installation.json")
			propUEWriteJSON(t, oldInst, map[string]any{
				"family": "polystrata", "executable": oldExe, "working_directory": oldDir,
			})
			propUEWriteJSON(t, filepath.Join(oldDir, ".inferyard-runtime.json"), map[string]any{
				"definition": provisioning.PolystrataRuntimeReceiptDef,
				"source":     "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/v0.2.20-poly.5.tar.gz",
			})

			symToOld := filepath.Join(enginesRoot, "ps-link")
			requireSymlink(t, oldDir, symToOld)

			relation := rapid.SampledFrom([]string{"equal", "descendant", "ancestor", "symlink_alias", "disjoint"}).Draw(rt, "relation")
			var newInstPath string
			switch relation {
			case "equal":
				newInstPath = oldInst
			case "descendant":
				newInstPath = filepath.Join(subDir, "installation.json")
				mustWriteFile(t, newInstPath, []byte("{}"), 0o600)
			case "ancestor":
				newInstPath = filepath.Join(enginesRoot, "installation.json")
				mustWriteFile(t, newInstPath, []byte("{}"), 0o600)
			case "symlink_alias":
				newInstPath = filepath.Join(symToOld, "installation.json")
			case "disjoint":
				newInstPath = filepath.Join(sibDir, "installation.json")
				mustWriteFile(t, newInstPath, []byte("{}"), 0o600)
			}

			canonOld, err := canonical(oldDir)
			must(t, err)
			canonOldInst, err := canonical(oldInst)
			must(t, err)

			svc := &Service{
				Bus:          NewEventBus(),
				settingsPath: filepath.Join(t.TempDir(), "settings.json"),
				settings:     UserSettings{WorkspaceRoot: ptr(ws), EngineInstallations: []string{oldInst}},
			}
			replaced := &replacedEngineTarget{
				name:    "ps-old",
				dir:     canonOld,
				exePath: oldExe,
				entry: registryEntry{
					rawPath:      oldInst,
					path:         canonOldInst,
					installation: canonOldInst,
					family:       "polystrata",
					engine:       EngineAsset{Name: "ps-old", Family: "polystrata", Path: canonOldInst},
				},
			}
			svc.cleanupReplacedManagedInstallEngine(replaced, newInstPath)

			_, statErr := os.Stat(oldDir)
			removed := os.IsNotExist(statErr)
			wantRemoved := relation == "disjoint"
			if removed != wantRemoved {
				rt.Fatalf("cleanupReplacedManagedInstallEngine(%s) removed=%v, want %v (statErr=%v)", relation, removed, wantRemoved, statErr)
			}
		})
	})

	t.Run("polystrata_external_dependents_shared_data_dir_vs_install_ref", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			ws := t.TempDir()
			enginesRoot := filepath.Join(ws, "engines")
			dataDir := filepath.Join(ws, "models", "polystrata-data")
			oldDir := filepath.Join(enginesRoot, "polystrata-old")
			newDir := filepath.Join(enginesRoot, "polystrata-new")
			propUEMkdir(t, oldDir, newDir, dataDir)

			oldExe := filepath.Join(oldDir, "strata")
			newExe := filepath.Join(newDir, "strata")
			mustWriteFile(t, oldExe, []byte("old"), 0o755)
			mustWriteFile(t, newExe, []byte("new"), 0o755)

			sharedWeight := filepath.Join(dataDir, "shared.gguf")
			localWeight := filepath.Join(oldDir, "local.gguf")
			mustWriteFile(t, sharedWeight, []byte("shared"), 0o600)
			mustWriteFile(t, localWeight, []byte("local"), 0o600)

			oldInst := filepath.Join(oldDir, "installation.json")
			newInst := filepath.Join(newDir, "installation.json")
			propUEWriteJSON(t, oldInst, map[string]any{
				"family": "polystrata", "executable": oldExe, "working_directory": oldDir, "data_dir": dataDir,
			})
			propUEWriteJSON(t, newInst, map[string]any{
				"family": "polystrata", "executable": newExe, "working_directory": newDir, "data_dir": dataDir,
			})

			depMode := rapid.SampledFrom([]string{"clean_shared_data", "refs_old_install_weight"}).Draw(rt, "depMode")
			weightTarget := sharedWeight
			if depMode == "refs_old_install_weight" {
				weightTarget = localWeight
			}
			propUEWriteJSON(t, filepath.Join(dataDir, "strata-model.json"), map[string]any{
				"exe":  oldExe,
				"args": []string{"--model", weightTarget},
			})

			u := UserSettings{WorkspaceRoot: ptr(ws), EngineInstallations: []string{oldInst, newInst}}
			known := allKnownEngineInstallations(u, enginesRoot)
			if len(known) < 2 {
				rt.Fatalf("allKnownEngineInstallations missed installs: %v", known)
			}
			canonOldInst, _ := canonical(oldInst)
			canonOldDir, _ := canonical(oldDir)
			hasDep := installDirHasExternalDependents(u, nil, enginesRoot, canonOldInst, canonOldDir, nil, true)
			wantDep := depMode == "refs_old_install_weight"
			if hasDep != wantDep {
				rt.Fatalf("installDirHasExternalDependents(%s) = %v, want %v", depMode, hasDep, wantDep)
			}
		})
	})
}
