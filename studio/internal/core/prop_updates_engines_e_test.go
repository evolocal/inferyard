package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/engines"
	"inferyard/internal/provisioning"

	"pgregory.net/rapid"
)

func TestPropMacOSEngineAssetAndVLLMWheelPrecedence(t *testing.T) {
	t.Run("llama_asset_and_archive_presence", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			hasRegular := rapid.Bool().Draw(rt, "hasRegular")
			hasKleidiai := rapid.Bool().Draw(rt, "hasKleidiai")
			assets := []remoteReleaseAsset{
				{Name: "SHA256SUMS.txt", URL: "https://github.com/a/SHA256SUMS.txt"},
				{Name: "llama-b1000-xcframework.zip", URL: "https://github.com/a/xc.zip"},
				{Name: "llama-b1000-bin-ubuntu-x64.tar.gz", URL: "https://github.com/a/lin.tar.gz"},
			}
			if hasRegular {
				assets = append(assets, remoteReleaseAsset{Name: "llama-b1000-bin-macos-arm64.tar.gz", URL: "https://github.com/a/reg.tar.gz"})
			}
			if hasKleidiai {
				assets = append(assets, remoteReleaseAsset{Name: "llama-b1000-bin-macos-arm64-kleidiai.tar.gz", URL: "https://github.com/a/klei.tar.gz"})
			}
			perm := rapid.Permutation(assets).Draw(rt, "perm")
			hasArch := slices.ContainsFunc(perm, func(a remoteReleaseAsset) bool { return isEngineArchive(strings.ToLower(a.Name)) })
			if !hasArch {
				rt.Fatalf("isEngineArchive missed archive entries in %+v", perm)
			}
			if slices.ContainsFunc([]string{"sha256sums.txt", "notes.md"}, isEngineArchive) {
				rt.Fatalf("isEngineArchive accepted non-archive")
			}

			got, ok := matchLlamaReleaseAsset(perm, "darwin/arm64", false)
			switch {
			case hasRegular:
				if !ok || strings.Contains(strings.ToLower(got.Name), "kleidiai") {
					rt.Fatalf("expected non-kleidiai macos-arm64 archive, got (%+v, %v)", got, ok)
				}
			case hasKleidiai:
				if !ok || !strings.Contains(strings.ToLower(got.Name), "kleidiai") {
					rt.Fatalf("expected kleidiai fallback when no regular archive exists, got (%+v, %v)", got, ok)
				}
			default:
				if ok {
					rt.Fatalf("expected no darwin/arm64 match, got %+v", got)
				}
			}
		})
	})

	t.Run("darwin_vllm_tag_normalization_parity", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			verCore := fmt.Sprintf("%d.%d.%d", rapid.IntRange(0, 3).Draw(rt, "maj"), rapid.IntRange(0, 20).Draw(rt, "min"), rapid.IntRange(0, 20).Draw(rt, "pat"))
			corePrefix := rapid.SampledFrom([]string{"", "v", "V"}).Draw(rt, "corePrefix")
			metalPrefix := rapid.SampledFrom([]string{"", "v", "V"}).Draw(rt, "metalPrefix")
			coreTag := corePrefix + verCore
			metalTag := metalPrefix + verCore

			corePayload := githubReleasePayload{
				TagName: coreTag,
				Assets:  []githubReleaseAsset{{Name: fmt.Sprintf("vllm-%s-cp312-cp312-macosx_11_0_arm64.whl", verCore), BrowserDownloadURL: "https://github.com/vllm-project/vllm/releases/download/" + coreTag + "/core.whl"}},
			}
			metalPayload := githubReleasePayload{
				TagName: metalTag,
				Assets:  []githubReleaseAsset{{Name: fmt.Sprintf("vllm_metal-%s-cp312-cp312-macosx_15_0_arm64.whl", verCore), BrowserDownloadURL: "https://github.com/vllm-project/vllm-metal/releases/download/" + metalTag + "/metal.whl"}},
			}
			client := &http.Client{Transport: propUERoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/vllm-project/vllm/releases/latest") {
					raw, _ := json.Marshal(corePayload)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Request: req}, nil
				}
				if strings.Contains(req.URL.Path, "/releases/latest") {
					raw, _ := json.Marshal(metalPayload)
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Request: req}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			})}
			mgr := &engineUpdateManager{opts: EngineUpdateOptions{GitHubAPIBase: "https://api.github.com", Platform: "darwin/arm64"}, remote: map[string]remoteEngineRelease{}}
			rel, err := mgr.fetchUpstreamRelease(context.Background(), client, engineCheckUpstreamTarget{
				key: "vllm:darwin/arm64:py312", family: "vllm", platform: "darwin/arm64", pyMinor: "12",
			})
			if err != nil || len(rel.WheelURLs) != 2 {
				rt.Fatalf("fetchUpstreamRelease failed to match normalized tags %q vs %q: rel=%+v err=%v", coreTag, metalTag, rel, err)
			}
		})
	})

	t.Run("darwin_vllm_paired_wheel_matching", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			verCore := fmt.Sprintf("%d.%d.%d", rapid.IntRange(0, 3).Draw(rt, "maj"), rapid.IntRange(0, 20).Draw(rt, "min"), rapid.IntRange(0, 20).Draw(rt, "pat"))
			pyMinor := rapid.SampledFrom([]string{"12", "13"}).Draw(rt, "pyMinor")
			hasExactCore := rapid.Bool().Draw(rt, "hasExactCore")
			hasCompatABI3Core := rapid.Bool().Draw(rt, "hasCompatABI3Core")
			hasExactMetal := rapid.Bool().Draw(rt, "hasExactMetal")
			hasCompatABI3Metal := rapid.Bool().Draw(rt, "hasCompatABI3Metal")
			versionsMatch := rapid.Bool().Draw(rt, "versionsMatch")

			coreAssets := []remoteReleaseAsset{
				{Name: fmt.Sprintf("vllm-%s-cp314-abi3-macosx_11_0_arm64.whl", verCore), URL: "https://github.com/too-new-abi3"},
				{Name: fmt.Sprintf("vllm-%s-cp3%s-cp3%s-manylinux_2_17_x86_64.whl", verCore, pyMinor, pyMinor), URL: "https://github.com/linux"},
			}
			if hasCompatABI3Core {
				coreAssets = append(coreAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm-%s-cp38-abi3-macosx_11_0_arm64.whl", verCore), URL: "https://github.com/core-abi3"})
			}
			if hasExactCore {
				coreAssets = append(coreAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm-%s-cp3%s-cp3%s-macosx_11_0_arm64.whl", verCore, pyMinor, pyMinor), URL: "https://github.com/core-exact"})
			}

			metalAssets := []remoteReleaseAsset{
				{Name: fmt.Sprintf("vllm_metal-%s-cp315-abi3-macosx_15_0_arm64.whl", verCore), URL: "https://github.com/metal-too-new"},
			}
			if hasCompatABI3Metal {
				metalAssets = append(metalAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm_metal-%s-cp38-abi3-macosx_15_0_arm64.whl", verCore), URL: "https://github.com/metal-abi3"})
			}
			if hasExactMetal {
				metalAssets = append(metalAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm_metal-%s-cp3%s-cp3%s-macosx_15_0_arm64.whl", verCore, pyMinor, pyMinor), URL: "https://github.com/metal-exact"})
			}

			corePerm := rapid.Permutation(coreAssets).Draw(rt, "corePerm")
			metalPerm := rapid.Permutation(metalAssets).Draw(rt, "metalPerm")

			gotCore, okCore := matchMacOSWheel(corePerm, "vllm-", "_arm64.whl", pyMinor, false)
			switch {
			case hasExactCore:
				if !okCore || gotCore.URL != "https://github.com/core-exact" {
					rt.Fatalf("expected exact cp3%s core wheel, got (%+v, %v)", pyMinor, gotCore, okCore)
				}
			case hasCompatABI3Core:
				if !okCore || gotCore.URL != "https://github.com/core-abi3" {
					rt.Fatalf("expected abi3 core wheel fallback, got (%+v, %v)", gotCore, okCore)
				}
			default:
				if okCore {
					rt.Fatalf("unexpected core wheel match: %+v", gotCore)
				}
			}

			toGH := func(xs []remoteReleaseAsset) []githubReleaseAsset {
				out := make([]githubReleaseAsset, len(xs))
				for i, a := range xs {
					out[i] = githubReleaseAsset{Name: a.Name, BrowserDownloadURL: a.URL}
				}
				return out
			}
			metalTag := "v" + verCore
			if !versionsMatch {
				metalTag = "v99.99.99"
			}
			client := &http.Client{Transport: propUERoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/vllm-project/vllm/releases/latest"):
					raw, _ := json.Marshal(githubReleasePayload{TagName: verCore, Assets: toGH(corePerm)})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Request: req}, nil
				case strings.Contains(req.URL.Path, "/releases/latest"):
					raw, _ := json.Marshal(githubReleasePayload{TagName: metalTag, Assets: toGH(metalPerm)})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), Request: req}, nil
				case strings.Contains(req.URL.Path, "/releases?"):
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				}
			})}
			mgr := &engineUpdateManager{opts: EngineUpdateOptions{GitHubAPIBase: "https://api.github.com", Platform: "darwin/arm64"}, remote: map[string]remoteEngineRelease{}}
			matched, err := mgr.fetchUpstreamRelease(context.Background(), client, engineCheckUpstreamTarget{
				key: "vllm:darwin/arm64:py3" + pyMinor, family: "vllm", platform: "darwin/arm64", pyMinor: pyMinor,
			})
			wantMatched := versionsMatch && (hasExactCore || hasCompatABI3Core) && (hasExactMetal || hasCompatABI3Metal)
			if (err == nil) != wantMatched {
				rt.Fatalf("fetchUpstreamRelease matched=%v (err=%v), want %v", err == nil, err, wantMatched)
			}
			if wantMatched && (len(matched.WheelURLs) != 2 || matched.Distribution != "GitHub") {
				rt.Fatalf("matched release invalid: %+v", matched)
			}
		})
	})
}

func TestPropPolystrataReceiptVersionAndTerminalVenvSymlinkGuard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		installDir := filepath.Join(root, "ps-install")
		resultsRoot := filepath.Join(root, "results")
		propUEMkdir(t, installDir, resultsRoot)

		tag := fmt.Sprintf("v0.%d.%d-poly.%d",
			rapid.IntRange(2, 9).Draw(rt, "min"),
			rapid.IntRange(1, 30).Draw(rt, "pat"),
			rapid.IntRange(1, 9).Draw(rt, "poly"),
		)
		receiptMode := rapid.SampledFrom([]string{"valid", "wrong_def", "non_semver", "symlink"}).Draw(rt, "receiptMode")

		propUEWriteJSON(t, filepath.Join(installDir, "BUILD.json"), map[string]any{"version": "0.2.20"})
		receiptPath := filepath.Join(installDir, ".inferyard-runtime.json")
		srcURL := "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tag + ".tar.gz"
		switch receiptMode {
		case "valid":
			propUEWriteJSON(t, receiptPath, map[string]any{"definition": provisioning.PolystrataRuntimeReceiptDef, "source": srcURL})
		case "wrong_def":
			propUEWriteJSON(t, receiptPath, map[string]any{"definition": "wrong.v1", "source": srcURL})
		case "non_semver":
			propUEWriteJSON(t, receiptPath, map[string]any{"definition": provisioning.PolystrataRuntimeReceiptDef, "source": "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/not-a-version.tar.gz"})
		case "symlink":
			realReceipt := filepath.Join(root, "ext-receipt.json")
			propUEWriteJSON(t, realReceipt, map[string]any{"definition": provisioning.PolystrataRuntimeReceiptDef, "source": srcURL})
			requireSymlink(t, realReceipt, receiptPath)
		}

		gotReceipt := readPolystrataReceiptVersion(installDir)
		instPath := filepath.Join(installDir, "installation.json")
		propUEWriteJSON(t, instPath, map[string]any{
			"family": "polystrata", "working_directory": installDir, "executable": filepath.Join(installDir, "strata"),
		})
		gotInstVer := readInstallationVersion(instPath)

		if receiptMode == "valid" {
			if gotReceipt != tag || gotInstVer != tag {
				rt.Fatalf("valid receipt masked: receipt=%q inst=%q want=%q", gotReceipt, gotInstVer, tag)
			}
		} else if gotReceipt != "" {
			rt.Fatalf("invalid receipt (%s) unexpectedly returned %q", receiptMode, gotReceipt)
		}

		if receiptMode == "symlink" {
			_ = os.Remove(receiptPath)
		}

		useTerminal := rapid.Bool().Draw(rt, "useTerminal")
		venvLinkMode := rapid.SampledFrom([]string{"valid_python", "sealed_target", "results_target", "symlink_parent"}).Draw(rt, "venvLinkMode")

		canonInstall, _ := canonical(installDir)
		pyReal := filepath.Join(root, "python3.12")
		mustWriteFile(t, pyReal, []byte("#!/bin/sh\n"), 0o755)
		sealedTarget := filepath.Join(root, "manifest.json")
		mustWriteFile(t, sealedTarget, []byte("{}"), 0o600)
		resultsPy := filepath.Join(resultsRoot, "python3.12")
		mustWriteFile(t, resultsPy, []byte("#!/bin/sh\n"), 0o755)

		venvDir := filepath.Join(canonInstall, ".venv")
		if useTerminal {
			termDir := filepath.Join(canonInstall, "terminal")
			if venvLinkMode == "symlink_parent" {
				realTerm := filepath.Join(root, "real-term")
				propUEMkdir(t, filepath.Join(realTerm, ".venv", "bin"))
				mustWriteFile(t, filepath.Join(realTerm, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600)
				requireSymlink(t, realTerm, termDir)
				venvDir = filepath.Join(termDir, ".venv")
			} else {
				propUEMkdir(t, termDir)
				venvDir = filepath.Join(termDir, ".venv")
			}
		} else if venvLinkMode == "symlink_parent" {
			realVenv := filepath.Join(root, "real-venv")
			propUEMkdir(t, filepath.Join(realVenv, "bin"))
			mustWriteFile(t, filepath.Join(realVenv, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600)
			requireSymlink(t, realVenv, venvDir)
		}

		binDir := filepath.Join(venvDir, "bin")
		if venvLinkMode != "symlink_parent" {
			propUEMkdir(t, binDir)
			mustWriteFile(t, filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600)
		}
		linkPath := filepath.Join(binDir, "python3")
		linkTarget := pyReal
		switch venvLinkMode {
		case "sealed_target":
			linkTarget = sealedTarget
		case "results_target":
			linkTarget = resultsPy
		}
		requireSymlink(t, linkTarget, linkPath)

		err := verifyAssetTreeSafeOpts(canonInstall, true, &resultsRoot, true, false)
		wantAllowed := venvLinkMode == "valid_python"
		if (err == nil) != wantAllowed {
			rt.Fatalf("verifyAssetTreeSafeOpts(term=%v mode=%s) err=%v, wantAllowed=%v", useTerminal, venvLinkMode, err, wantAllowed)
		}
	})
}

func TestPropEngineReceiptResolutionAndCandidateArgs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "engine", "bin")
		propUEMkdir(t, binDir)
		engBin := filepath.Join(binDir, "llama-server")
		mustWriteFile(t, engBin, []byte("bin"), 0o755)

		siblingMode := rapid.SampledFrom([]string{"absent", "file", "dir"}).Draw(rt, "siblingMode")
		parentMode := rapid.SampledFrom([]string{"absent", "file", "dir"}).Draw(rt, "parentMode")
		sibPath := filepath.Join(binDir, "runtime-receipt.json")
		parPath := filepath.Join(filepath.Dir(binDir), "runtime-receipt.json")

		switch siblingMode {
		case "file":
			mustWriteFile(t, sibPath, []byte(`{}`), 0o600)
		case "dir":
			propUEMkdir(t, sibPath)
		}
		switch parentMode {
		case "file":
			mustWriteFile(t, parPath, []byte(`{}`), 0o600)
		case "dir":
			propUEMkdir(t, parPath)
		}

		gotReceipt := engineReceipt(engBin)
		switch {
		case siblingMode == "file":
			want, _ := canonical(sibPath)
			if gotReceipt != want {
				rt.Fatalf("expected sibling receipt %q, got %q", want, gotReceipt)
			}
		case parentMode == "file":
			want, _ := canonical(parPath)
			if gotReceipt != want {
				rt.Fatalf("expected parent receipt %q, got %q", want, gotReceipt)
			}
		default:
			if gotReceipt != "" {
				rt.Fatalf("expected empty receipt, got %q", gotReceipt)
			}
		}

		platform := rapid.SampledFrom([]string{"windows", "darwin", "linux"}).Draw(rt, "platform")
		hasReceipt := rapid.Bool().Draw(rt, "hasReceipt")
		ws := filepath.Join(root, "ws")
		candDir := filepath.Join(ws, "engines", "cand-eng")
		propUEMkdir(t, candDir)
		candBin := filepath.Join(candDir, "llama-server")
		mustWriteFile(t, candBin, []byte("#!/bin/sh\n"), 0o755)
		if hasReceipt {
			mustWriteFile(t, filepath.Join(candDir, "runtime-receipt.json"), []byte(`{"mode":"cpu"}`), 0o600)
		}
		svc := &Service{
			Bus:      NewEventBus(),
			settings: UserSettings{WorkspaceRoot: ptr(ws)},
		}
		reg := svc.registry()
		if len(reg.engines) != 1 {
			rt.Fatalf("expected 1 engine in registry, got %d", len(reg.engines))
		}
		engName := reg.engines[0].engine.Name
		inArgs := []string{"--other", "val", "--engine", "/old/bin", "--runtime-receipt", "/old/receipt.json", "--extra", "1"}

		outArgs, apiErr := svc.candidateEngineArgs(inArgs, engName, platform)
		if platform == "windows" && !hasReceipt {
			if apiErr == nil || apiErr.Code != "runtime_receipt_missing" {
				rt.Fatalf("windows without receipt returned (%v, %+v), want runtime_receipt_missing", outArgs, apiErr)
			}
			return
		}
		if apiErr != nil {
			rt.Fatalf("candidateEngineArgs(%s, hasReceipt=%v) unexpected err: %+v", platform, hasReceipt, apiErr)
		}
		if platform == "windows" {
			if slices.Contains(outArgs, "--engine") || !slices.Contains(outArgs, "--runtime-receipt") {
				rt.Fatalf("windows args invalid: %v", outArgs)
			}
		} else {
			if slices.Contains(outArgs, "--runtime-receipt") || !slices.Contains(outArgs, "--engine") {
				rt.Fatalf("unix args invalid: %v", outArgs)
			}
		}
	})
}

func TestPropLibraryFingerprintSymlinkLibsAndReceiptChanges(t *testing.T) {
	libExt := map[string]string{"windows": ".dll", "linux": ".so"}[runtime.GOOS]
	if libExt == "" {
		libExt = ".dylib"
	}

	var checkCalls atomic.Int32
	t.Cleanup(SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		checkCalls.Add(1)
		return &engines.CheckExecution{
			ExitCode: 0,
			Result:   &engines.EngineCheck{Eligible: true, ReportedVersion: ptr("b1000"), ExpectedRelease: "b1000", Mode: ptr("cpu"), Family: ptr("llama-cpp")},
		}, nil
	}))

	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		engDir := filepath.Join(ws, "engines", "eng")
		propUEMkdir(t, engDir)
		engBin := filepath.Join(engDir, pickStr(runtime.GOOS == "windows", "llama-server.exe", "llama-server"))
		mustWriteFile(t, engBin, []byte("bin"), 0o755)
		receiptPath := filepath.Join(engDir, "runtime-receipt.json")

		fp0 := libraryFingerprint(engBin)
		if fp0 != libraryFingerprint(engBin) {
			rt.Fatalf("libraryFingerprint non-deterministic on unchanged dir")
		}

		targetA := filepath.Join(root, "liba-real"+libExt)
		targetB := filepath.Join(root, "libb-real"+libExt)
		mustWriteFile(t, targetA, []byte("libA-content"), 0o600)
		mustWriteFile(t, targetB, []byte("libB-different-size"), 0o600)
		symLib := filepath.Join(engDir, "libggml"+libExt)
		requireSymlink(t, targetA, symLib)
		fp1 := libraryFingerprint(engBin)
		if fp1 == fp0 {
			rt.Fatalf("adding symlinked shared library did not change libraryFingerprint")
		}

		_ = os.Remove(symLib)
		requireSymlink(t, targetB, symLib)
		fp2 := libraryFingerprint(engBin)
		if fp2 == fp1 {
			rt.Fatalf("retargeting symlinked shared library did not change libraryFingerprint")
		}

		extra := rapid.SliceOfN(rapid.Byte(), 5, 32).Draw(rt, "extra")
		mustWriteFile(t, targetB, append([]byte("libB-different-size"), extra...), 0o600)
		fp3 := libraryFingerprint(engBin)
		if fp3 == fp2 {
			rt.Fatalf("mutating symlink target size did not change libraryFingerprint")
		}

		_ = os.Remove(targetB)
		fp4 := libraryFingerprint(engBin)
		if fp4 == fp3 {
			rt.Fatalf("dangling symlink did not change libraryFingerprint")
		}

		checkCalls.Store(0)
		svc := &Service{
			Bus:           NewEventBus(),
			ctx:           context.Background(),
			settings:      UserSettings{WorkspaceRoot: ptr(ws)},
			checkSem:      make(chan struct{}, 2),
			checkRetry:    time.Hour,
			checks:        map[string]engineCheckEntry{},
			checkInflight: map[string]bool{},
		}
		waitChecks := func(want int32) {
			svc.VerifyEngines()
			svc.execWG.Wait()
			if got := checkCalls.Load(); got != want {
				rt.Fatalf("VerifyEngines checkCalls = %d, want %d", got, want)
			}
		}

		initialCalls := int32(1)
		if runtime.GOOS == "windows" {
			initialCalls = 0
		}
		waitChecks(initialCalls)
		waitChecks(initialCalls)

		mustWriteFile(t, receiptPath, []byte(`{"mode":"cpu"}`), 0o600)
		waitChecks(initialCalls + 1)
		waitChecks(initialCalls + 1)

		mustWriteFile(t, receiptPath, []byte(`{"mode":"cuda","extra":true}`), 0o600)
		waitChecks(initialCalls + 2)
	})
}
