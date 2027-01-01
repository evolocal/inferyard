package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/engines"

	"pgregory.net/rapid"
)

func TestPropLocalMLXMissingTiktokenFlagsUpdate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		venvRoot := filepath.Join(root, "mlx-venv")
		binDir := filepath.Join(venvRoot, "bin")
		siteDir := filepath.Join(venvRoot, "lib", "python3.12", "site-packages")
		pyName := "python3"
		if runtime.GOOS == "windows" {
			binDir = filepath.Join(venvRoot, "Scripts")
			siteDir = filepath.Join(venvRoot, "Lib", "site-packages")
			pyName = "python.exe"
		}
		propUEMkdir(t, binDir, siteDir)
		mustWriteFile(t, filepath.Join(venvRoot, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600)
		pyPath := filepath.Join(binDir, pyName)
		mustWriteFile(t, pyPath, []byte("#!/bin/sh\n"), 0o755)

		hasTiktoken := rapid.Bool().Draw(rt, "hasTiktoken")
		hasVLM := rapid.Bool().Draw(rt, "hasVLM")
		remoteNode := rapid.Bool().Draw(rt, "remoteNode")

		if hasTiktoken {
			dist := filepath.Join(siteDir, "tiktoken-0.9.0.dist-info")
			propUEMkdir(t, dist)
			mustWriteFile(t, filepath.Join(dist, "METADATA"), []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o600)
		}
		if hasVLM {
			dist := filepath.Join(siteDir, "mlx_vlm-0.3.12.dist-info")
			propUEMkdir(t, dist)
			mustWriteFile(t, filepath.Join(dist, "METADATA"), []byte("Name: mlx-vlm\nVersion: 0.3.12\n"), 0o600)
		}

		if gotHas := engines.HasVenvPackage(venvRoot, "tiktoken"); gotHas != hasTiktoken {
			rt.Fatalf("HasVenvPackage(tiktoken) = %v, want %v", gotHas, hasTiktoken)
		}

		entry := registryEntry{
			path:   pyPath,
			family: "mlx-lm",
			engine: EngineAsset{Name: "mlx-test", Family: "mlx-lm", Path: pyPath, InstallMode: "managed_venv", Deletable: true},
		}
		updates := evaluateEngineUpdates(engineUpdateEvalInput{
			engines:       []registryEntry{entry},
			versionByName: map[string]string{"mlx-test": "99.99.99"},
			platform:      CurrentPlatform(),
			remoteNode:    remoteNode,
		})
		info := updates["mlx-test"]

		hasTiktokenFlag := slices.Contains(info.MissingComponents, "tiktoken")
		wantTiktokenFlag := !remoteNode && !hasTiktoken
		if hasTiktokenFlag != wantTiktokenFlag {
			rt.Fatalf("evaluateEngineUpdates(remote=%v, hasTiktoken=%v) MissingComponents=%v, want tiktoken=%v",
				remoteNode, hasTiktoken, info.MissingComponents, wantTiktokenFlag)
		}
		if wantTiktokenFlag && (!info.HasUpdate || info.Action != EngineUpdateActionVenv) {
			rt.Fatalf("expected HasUpdate=true and Action=venv when local mlx-lm lacks tiktoken, got %+v", info)
		}

		modelDir := filepath.Join(root, "model-tok")
		propUEMkdir(t, modelDir)
		mustWriteFile(t, filepath.Join(modelDir, "tiktoken.model"), []byte("tok"), 0o600)
		if !engines.ModelNeedsTiktoken(modelDir) {
			rt.Fatalf("ModelNeedsTiktoken returned false for model dir with tiktoken.model")
		}
	})
}

func propUEMakeUVArchive(t *testing.T, isZip bool, binName string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	content := []byte("#!/bin/sh\necho uv " + uvRelease + "\n")
	if isZip {
		zw := zip.NewWriter(&buf)
		w, err := zw.Create(binName)
		must(t, err)
		_, err = w.Write(content)
		must(t, err)
		must(t, zw.Close())
	} else {
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		must(t, tw.WriteHeader(&tar.Header{Name: binName, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}))
		_, err := tw.Write(content)
		must(t, err)
		must(t, tw.Close())
		must(t, gz.Close())
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestPropUVParsingCompatibilityAndPolystrataFallback(t *testing.T) {
	uvBin := "uv"
	if runtime.GOOS == "windows" {
		uvBin = "uv.exe"
	}

	t.Run("find_uv_version_parsing", func(t *testing.T) {
		origLookPath, origStat, origOut := installLookPath, installStat, installCommandOutput
		t.Cleanup(func() {
			installLookPath, installStat, installCommandOutput = origLookPath, origStat, origOut
		})

		rapid.Check(t, func(rt *rapid.T) {
			root := t.TempDir()
			toolsDir := filepath.Join(root, "tools")
			propUEMkdir(t, toolsDir)
			uvPath := filepath.Join(toolsDir, uvBin)
			mustWriteFile(t, uvPath, []byte("bin"), 0o755)

			maj := rapid.IntRange(0, 5).Draw(rt, "maj")
			minV := rapid.IntRange(0, 30).Draw(rt, "min")
			pat := rapid.IntRange(0, 30).Draw(rt, "pat")
			exe := rapid.SampledFrom([]string{"uv", "UV", "uv.exe", "UV.EXE", "pip", "python"}).Draw(rt, "exe")
			buildSuffix := rapid.SampledFrom([]string{"", "+abc123", " (deadbeef 2026-11-24)"}).Draw(rt, "suffix")
			raw := fmt.Sprintf("  %s %d.%d.%d%s  ", exe, maj, minV, pat, buildSuffix)

			installLookPath = func(string) (string, error) { return "", errors.New("not in path") }
			installStat = func(p string) (os.FileInfo, error) {
				if p == uvPath {
					return os.Stat(p)
				}
				return nil, os.ErrNotExist
			}
			installCommandOutput = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte(raw), nil
			}

			got, sawBad := findUV(context.Background(), toolsDir, false)
			wantOK := strings.EqualFold(exe, "uv") || strings.EqualFold(exe, "uv.exe")
			if (got != "") != wantOK || sawBad == wantOK {
				rt.Fatalf("findUV(%q) = (%q, sawBad=%v), want ok=%v", raw, got, sawBad, wantOK)
			}
		})
	})

	t.Run("find_compatible_working_and_polystrata_uv", func(t *testing.T) {
		origLookPath, origStat, origOut, origHTTP := installLookPath, installStat, installCommandOutput, installHTTPDo
		plat := runtime.GOOS + "/" + runtime.GOARCH
		asset := map[string]string{
			"darwin/arm64":  "uv-aarch64-apple-darwin.tar.gz",
			"darwin/amd64":  "uv-x86_64-apple-darwin.tar.gz",
			"linux/amd64":   "uv-x86_64-unknown-linux-gnu.tar.gz",
			"linux/arm64":   "uv-aarch64-unknown-linux-gnu.tar.gz",
			"windows/amd64": "uv-x86_64-pc-windows-msvc.zip",
		}[plat]
		archiveKey := uvRelease + "/" + asset
		origHash, hadHash := pinnedUVAssetSHA256[archiveKey]
		t.Cleanup(func() {
			installLookPath, installStat, installCommandOutput, installHTTPDo = origLookPath, origStat, origOut, origHTTP
			if asset != "" {
				if hadHash {
					pinnedUVAssetSHA256[archiveKey] = origHash
				} else {
					delete(pinnedUVAssetSHA256, archiveKey)
				}
			}
		})

		uvArchive, uvArchiveSHA := propUEMakeUVArchive(t, strings.HasSuffix(asset, ".zip"), uvBin)
		if asset != "" {
			pinnedUVAssetSHA256[archiveKey] = uvArchiveSHA
		}

		rapid.Check(t, func(rt *rapid.T) {
			root := t.TempDir()
			pathDir := filepath.Join(root, "pathbin")
			toolsDir := filepath.Join(root, "tools")
			propUEMkdir(t, pathDir, toolsDir)
			t.Setenv("PATH", pathDir)

			c0 := filepath.Join(pathDir, uvBin)
			c1 := filepath.Join(toolsDir, uvBin)
			mustWriteFile(t, c0, []byte("0"), 0o755)
			mustWriteFile(t, c1, []byte("1"), 0o755)

			state0 := rapid.SampledFrom([]string{"broken", "old", "compat"}).Draw(rt, "state0")
			state1 := rapid.SampledFrom([]string{"broken", "old", "compat"}).Draw(rt, "state1")
			allowDownload := rapid.Bool().Draw(rt, "allowDownload")
			dlSucceeds := rapid.Bool().Draw(rt, "dlSucceeds")

			stateByPath := map[string]string{c0: state0, c1: state1}
			installLookPath = func(string) (string, error) { return c0, nil }
			installStat = func(p string) (os.FileInfo, error) {
				if _, ok := stateByPath[p]; ok {
					return os.Stat(p)
				}
				return nil, os.ErrNotExist
			}
			installCommandOutput = func(_ context.Context, path string, _ ...string) ([]byte, error) {
				switch stateByPath[path] {
				case "old":
					return []byte("uv 0.5.0"), nil
				case "compat":
					return []byte("uv " + uvRelease), nil
				default:
					return nil, errors.New("broken shim")
				}
			}

			gotCompat, sawIncompat := findUV(context.Background(), toolsDir, true)
			switch {
			case state0 == "compat":
				if gotCompat != c0 || sawIncompat {
					rt.Fatalf("state0=compat: got=(%q, %v), want (%q, false)", gotCompat, sawIncompat, c0)
				}
			case state1 == "compat":
				if gotCompat != c1 || !sawIncompat {
					rt.Fatalf("state0=%s state1=compat: got=(%q, %v), want (%q, true)", state0, gotCompat, sawIncompat, c1)
				}
			default:
				if gotCompat != "" || !sawIncompat {
					rt.Fatalf("no compat (%s,%s): got=(%q, %v), want (\"\", true)", state0, state1, gotCompat, sawIncompat)
				}
			}

			gotWork, sawBroken := findUV(context.Background(), toolsDir, false)
			switch {
			case state0 != "broken":
				if gotWork != c0 || sawBroken {
					rt.Fatalf("findUV(false)(%s,%s) = (%q, %v), want (%q, false)", state0, state1, gotWork, sawBroken, c0)
				}
			case state1 != "broken":
				if gotWork != c1 || !sawBroken {
					rt.Fatalf("findUV(false)(%s,%s) = (%q, %v), want (%q, true)", state0, state1, gotWork, sawBroken, c1)
				}
			default:
				if gotWork != "" || !sawBroken {
					rt.Fatalf("findUV(false)(broken,broken) = (%q, %v), want (\"\", true)", gotWork, sawBroken)
				}
			}

			dlCalled := false
			installHTTPDo = func(req *http.Request) (*http.Response, error) {
				dlCalled = true
				if !dlSucceeds || asset == "" {
					return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(uvArchive)),
					Body:          io.NopCloser(bytes.NewReader(uvArchive)),
					Request:       req,
				}, nil
			}

			svc := &Service{settingsPath: filepath.Join(root, "settings.json")}
			uvPath, resIncompat, _ := svc.resolveUVForSetup(context.Background(), allowDownload, "")
			switch {
			case gotCompat != "":
				if uvPath != gotCompat || dlCalled {
					rt.Fatalf("compatible UV should win without download: uvPath=%q dlCalled=%v", uvPath, dlCalled)
				}
			case allowDownload && dlSucceeds && asset != "":
				if filepath.Clean(uvPath) != filepath.Clean(c1) || !dlCalled {
					rt.Fatalf("expected downloaded UV %q, got %q (dlCalled=%v)", c1, uvPath, dlCalled)
				}
			default:
				if uvPath != "" {
					rt.Fatalf("expected empty resolveUVForSetup, got %q", uvPath)
				}
			}

			dlDir := svc.polystrataUVDir(context.Background(), allowDownload)
			if gotCompat != "" && resIncompat {
				t.Setenv("PATH", filepath.Dir(gotCompat))
				if dir := svc.polystrataUVDir(context.Background(), allowDownload); dir == "" {
					rt.Fatalf("polystrataUVDir returned \"\" despite sawIncompatible=true for %q", gotCompat)
				}
			} else if gotCompat == "" && (!allowDownload || !dlSucceeds) && gotWork != "" && state0 == "broken" {
				t.Setenv("PATH", filepath.Dir(gotWork))
				if dir := svc.polystrataUVDir(context.Background(), allowDownload); dir == "" {
					rt.Fatalf("polystrataUVDir returned \"\" on fallback working UV %q after broken candidate", gotWork)
				}
			} else if gotCompat == "" && (!allowDownload || !dlSucceeds) && gotWork == "" && dlDir != "" {
				rt.Fatalf("expected empty polystrataUVDir when all candidates broken and download unavailable, got %q", dlDir)
			}
		})
	})
}

func TestPropUVCNMirrorEnvFallbackPrecedence(t *testing.T) {
	uvIndexKeys := []string{"UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_INDEX", "UV_EXTRA_INDEX_URL"}
	const wantMirror = "https://mirrors.aliyun.com/pypi/simple/"
	const wantStrategy = "unsafe-first-match"

	rapid.Check(t, func(rt *rapid.T) {
		source := rapid.SampledFrom([]string{DownloadSourceModelScope, DownloadSourceHuggingFace, "", "auto"}).Draw(rt, "source")
		explicitProxy := rapid.SampledFrom([]string{"", "   ", "http://127.0.0.1:7890"}).Draw(rt, "proxy")

		env := []string{"PATH=/usr/bin", "HOME=/tmp/home"}
		userHasIndex := false
		userHasStrategy := false

		for _, k := range uvIndexKeys {
			mode := rapid.SampledFrom([]string{"absent", "empty", "spaces", "value"}).Draw(rt, "mode_"+k)
			keyCase := k
			if rapid.Bool().Draw(rt, "lower_"+k) {
				keyCase = strings.ToLower(k)
			}
			switch mode {
			case "empty":
				env = append(env, keyCase+"=")
			case "spaces":
				env = append(env, keyCase+"=   ")
			case "value":
				env = append(env, keyCase+"=https://custom.pypi/simple/")
				userHasIndex = true
			}
		}
		stratMode := rapid.SampledFrom([]string{"absent", "empty", "value"}).Draw(rt, "stratMode")
		switch stratMode {
		case "empty":
			env = append(env, "UV_INDEX_STRATEGY=")
		case "value":
			env = append(env, "UV_INDEX_STRATEGY=first-index")
			userHasStrategy = true
		}

		orig := slices.Clone(env)
		out := applyInstallMirrorEnv(env, source, explicitProxy)

		shouldSkip := NormalizeInstallMirrorSource(source) != DownloadSourceModelScope ||
			strings.TrimSpace(explicitProxy) != "" || userHasIndex
		if shouldSkip {
			if !reflect.DeepEqual(out, orig) {
				rt.Fatalf("expected env unchanged when skipped (source=%q proxy=%q userIndex=%v):\ngot=%v\nwant=%v",
					source, explicitProxy, userHasIndex, out, orig)
			}
			return
		}

		var gotIndex, gotStrat []string
		for _, entry := range out {
			k, v, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			if strings.EqualFold(k, "UV_INDEX") {
				if strings.TrimSpace(v) == "" {
					rt.Fatalf("empty UV_INDEX entry remained: %q", entry)
				}
				gotIndex = append(gotIndex, v)
			}
			if strings.EqualFold(k, "UV_INDEX_STRATEGY") {
				if strings.TrimSpace(v) == "" {
					rt.Fatalf("empty UV_INDEX_STRATEGY entry remained: %q", entry)
				}
				gotStrat = append(gotStrat, v)
			}
		}
		if len(gotIndex) != 1 || gotIndex[0] != wantMirror {
			rt.Fatalf("UV_INDEX values = %v, want [%q]", gotIndex, wantMirror)
		}
		if userHasStrategy {
			if len(gotStrat) != 1 || gotStrat[0] != "first-index" {
				rt.Fatalf("user UV_INDEX_STRATEGY not preserved without duplication: %v", gotStrat)
			}
		} else if len(gotStrat) != 1 || gotStrat[0] != wantStrategy {
			rt.Fatalf("UV_INDEX_STRATEGY = %v, want [%q]", gotStrat, wantStrategy)
		}
		if out[0] != "PATH=/usr/bin" || out[1] != "HOME=/tmp/home" {
			rt.Fatalf("unrelated env entries disturbed: %v", out)
		}
	})
}

func TestPropRegistryDropsOnlyDeclaredBareBinaries(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		declExe := filepath.Join(root, "eng-a", "llama-server")
		otherExe := filepath.Join(root, "eng-b", "llama-server")
		propUEMkdir(t, filepath.Dir(declExe), filepath.Dir(otherExe))
		mustWriteFile(t, declExe, []byte("a"), 0o755)
		mustWriteFile(t, otherExe, []byte("b"), 0o755)

		instPath := filepath.Join(root, "eng-a", "installation.json")
		relOrAbs := declExe
		if rapid.Bool().Draw(rt, "useRelExe") {
			relOrAbs = "llama-server"
		}
		propUEWriteJSON(t, instPath, map[string]any{
			"family": "llama-cpp", "executable": relOrAbs,
		})
		badInst := filepath.Join(root, "bad-installation.json")
		mustWriteFile(t, badInst, []byte("{not-json"), 0o600)

		canonDecl := cleanOrCanonical(declExe)
		canonOther := cleanOrCanonical(otherExe)

		entries := []registryEntry{
			{path: canonDecl},
			{path: canonDecl, receipt: filepath.Join(root, "r.json")},
			{path: canonDecl, installation: instPath},
			{path: canonOther},
		}
		perm := rapid.Permutation(entries).Draw(rt, "perm")
		once := dropInstalledBareBinaries(perm, []string{instPath, badInst})
		twice := dropInstalledBareBinaries(once, []string{instPath, badInst})
		if !reflect.DeepEqual(once, twice) {
			rt.Fatalf("dropInstalledBareBinaries is not idempotent")
		}
		if len(once) != 3 {
			rt.Fatalf("expected 3 kept entries, got %d: %+v", len(once), once)
		}
		for _, e := range once {
			if e.installation == "" && e.receipt == "" && sameFileOrPath(e.path, canonDecl) {
				rt.Fatalf("bare entry for declared executable was not dropped")
			}
		}
	})
}
