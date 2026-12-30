package provisioning

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/bundles"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/evidence"
)

func TestPropWorkspaceBundleSyncProvenanceAndIdempotence(t *testing.T) {
	wsNames, err := bundles.WorkspaceBundles()
	if err != nil || len(wsNames) == 0 {
		t.Fatalf("bundles.WorkspaceBundles failed: %v", err)
	}
	canonicalBytes := make(map[string][]byte, len(wsNames))
	canonicalSHA := make(map[string]string, len(wsNames))
	for _, name := range wsNames {
		raw, rErr := bundles.BundleBytes(name)
		if rErr != nil {
			t.Fatalf("bundles.BundleBytes(%q): %v", name, rErr)
		}
		canonicalBytes[name] = raw
		canonicalSHA[name] = evidence.SHA256Bytes(raw)
	}

	t.Run("single_bundle_provenance_table", func(t *testing.T) {
		baseTmp := t.TempDir()
		seq := 0

		rapid.Check(t, func(rt *rapid.T) {
			seq++
			ws := filepath.Join(baseTmp, "single_"+strconv.Itoa(seq))
			bundlesDir := filepath.Join(ws, "bundles")
			if err := os.MkdirAll(bundlesDir, 0o755); err != nil {
				rt.Fatalf("mkdir bundles: %v", err)
			}
			name := rapid.SampledFrom(wsNames).Draw(rt, "bundle")
			staleBytes := []byte(`{"bundle_id":"` + name + `","version":"0.0.1-stale"}`)
			staleSHA := evidence.SHA256Bytes(staleBytes)
			state := rapid.SampledFrom([]string{
				"builtin_matching",
				"builtin_modified",
				"omitted_source_matching",
				"local_matching",
			}).Draw(rt, "state")

			target := filepath.Join(bundlesDir, name+".json")
			if err := os.WriteFile(target, staleBytes, 0o600); err != nil {
				rt.Fatalf("write target: %v", err)
			}
			var item map[string]any
			wantUpdated := false
			switch state {
			case "builtin_matching":
				item = map[string]any{"bundle": name, "bundle_source": "builtin", "bundle_sha256": staleSHA}
				wantUpdated = true
			case "builtin_modified":
				item = map[string]any{"bundle": name, "bundle_source": "builtin", "bundle_sha256": strings.Repeat("1", 64)}
			case "omitted_source_matching":
				item = map[string]any{"bundle": name, "bundle_sha256": staleSHA}
			case "local_matching":
				item = map[string]any{"bundle": name, "bundle_source": "local", "bundle_sha256": staleSHA}
			}
			prep := map[string]any{"kind": communityInitKind, "bundles": []any{item}}
			prepBytes, mErr := marshalIndentedJSON(prep)
			if mErr != nil {
				rt.Fatalf("marshal prep: %v", mErr)
			}
			if err := os.WriteFile(filepath.Join(ws, "preparation.json"), prepBytes, 0o600); err != nil {
				rt.Fatalf("write prep: %v", err)
			}

			got := SyncWorkspaceBundlePath(target)
			if got != wantUpdated {
				rt.Fatalf("SyncWorkspaceBundlePath(state=%s, name=%s) = %v, want %v", state, name, got, wantUpdated)
			}
			afterRaw, rErr := os.ReadFile(target)
			if rErr != nil {
				rt.Fatalf("read target: %v", rErr)
			}
			if wantUpdated && !bytes.Equal(afterRaw, canonicalBytes[name]) {
				rt.Fatalf("state=%s expected canonical bundle bytes", state)
			}
			if !wantUpdated && !bytes.Equal(afterRaw, staleBytes) {
				rt.Fatalf("state=%s unexpectedly modified bundle bytes", state)
			}
		})
	})

	t.Run("sync_workspace_bundles_provenance_and_idempotence", func(t *testing.T) {
		baseTmp := t.TempDir()
		seq := 0

		rapid.Check(t, func(rt *rapid.T) {
			seq++
			ws := filepath.Join(baseTmp, "ws_"+strconv.Itoa(seq))
			bundlesDir := filepath.Join(ws, "bundles")
			if err := os.MkdirAll(bundlesDir, 0o755); err != nil {
				rt.Fatalf("mkdir bundles: %v", err)
			}

			entries := make([]any, 0, len(wsNames))
			wantFinal := make(map[string][]byte, len(wsNames))
			expectAnyUpdate := false

			for _, name := range wsNames {
				state := rapid.SampledFrom([]string{
					"builtin_current",
					"builtin_stale_unmodified",
					"builtin_user_modified",
					"legacy_unknown_sha",
					"local_same_name",
				}).Draw(rt, "state_"+name)

				target := filepath.Join(bundlesDir, name+".json")
				staleBytes := []byte(`{"bundle_id":"` + name + `","version":"0.0.1-stale"}`)
				customBytes := []byte(`{"bundle_id":"` + name + `","version":"9.9.9-user-edited"}`)

				switch state {
				case "builtin_current":
					_ = os.WriteFile(target, canonicalBytes[name], 0o600)
					entries = append(entries, map[string]any{
						"bundle": name, "bundle_source": "builtin", "bundle_sha256": canonicalSHA[name],
					})
					wantFinal[name] = canonicalBytes[name]
				case "builtin_stale_unmodified":
					_ = os.WriteFile(target, staleBytes, 0o600)
					entries = append(entries, map[string]any{
						"bundle": name, "bundle_source": "builtin", "bundle_sha256": evidence.SHA256Bytes(staleBytes),
					})
					wantFinal[name] = canonicalBytes[name]
					expectAnyUpdate = true
				case "builtin_user_modified":
					_ = os.WriteFile(target, customBytes, 0o600)
					entries = append(entries, map[string]any{
						"bundle": name, "bundle_source": "builtin", "bundle_sha256": evidence.SHA256Bytes(staleBytes),
					})
					wantFinal[name] = customBytes
				case "legacy_unknown_sha":
					_ = os.WriteFile(target, customBytes, 0o600)
					entries = append(entries, map[string]any{
						"bundle": name, "bundle_sha256": evidence.SHA256Bytes(customBytes),
					})
					wantFinal[name] = customBytes
				case "local_same_name":
					_ = os.WriteFile(target, customBytes, 0o600)
					entries = append(entries, map[string]any{
						"bundle": name, "bundle_source": "local", "bundle_sha256": evidence.SHA256Bytes(customBytes),
					})
					wantFinal[name] = customBytes
				}
			}

			prep := map[string]any{
				"kind":    communityInitKind,
				"bundles": entries,
			}
			prepBytes, mErr := marshalIndentedJSON(prep)
			if mErr != nil {
				rt.Fatalf("marshal prep: %v", mErr)
			}
			prepPath := filepath.Join(ws, "preparation.json")
			if err := os.WriteFile(prepPath, prepBytes, 0o600); err != nil {
				rt.Fatalf("write prep: %v", err)
			}

			changed1 := SyncWorkspaceBundles(ws)
			if changed1 != expectAnyUpdate {
				rt.Fatalf("first SyncWorkspaceBundles = %v, want %v", changed1, expectAnyUpdate)
			}
			for _, name := range wsNames {
				gotRaw, rErr := os.ReadFile(filepath.Join(bundlesDir, name+".json"))
				if rErr != nil {
					rt.Fatalf("read %s: %v", name, rErr)
				}
				if !bytes.Equal(gotRaw, wantFinal[name]) {
					rt.Fatalf("bundle %s bytes mismatch after sync:\ngot:  %q\nwant: %q", name, string(gotRaw), string(wantFinal[name]))
				}
			}

			prepAfter1, _ := os.ReadFile(prepPath)
			if changed2 := SyncWorkspaceBundles(ws); changed2 {
				rt.Fatalf("second SyncWorkspaceBundles returned true (not idempotent)")
			}
			if changedPath := SyncWorkspaceBundlePath(filepath.Join(bundlesDir, wsNames[0]+".json")); changedPath {
				rt.Fatalf("SyncWorkspaceBundlePath after full sync returned true")
			}
			prepAfter2, _ := os.ReadFile(prepPath)
			if !bytes.Equal(prepAfter1, prepAfter2) {
				rt.Fatalf("preparation.json mutated on second idempotent sync")
			}
		})
	})
}

func TestPropMergeNoProxyPrecedenceUniquenessAndIdempotence(t *testing.T) {
	tokenPool := []string{
		"localhost", "LOCALHOST", "127.0.0.1", "hf-mirror.com", "HF-MIRROR.COM",
		".hf.co", "huggingface.co", "modelscope.cn", " *", "*", "  ", "",
	}

	rapid.Check(t, func(rt *rapid.T) {
		nUp := rapid.IntRange(0, 6).Draw(rt, "nUp")
		upParts := make([]string, nUp)
		for i := 0; i < nUp; i++ {
			upParts[i] = rapid.SampledFrom(tokenPool).Draw(rt, "up_"+strconv.Itoa(i))
		}
		existingUpper := strings.Join(upParts, ",")
		if rapid.Bool().Draw(rt, "upperStarOnly") {
			existingUpper = "*"
		}

		nLow := rapid.IntRange(0, 6).Draw(rt, "nLow")
		lowParts := make([]string, nLow)
		for i := 0; i < nLow; i++ {
			lowParts[i] = rapid.SampledFrom(tokenPool).Draw(rt, "low_"+strconv.Itoa(i))
		}
		existingLower := strings.Join(lowParts, ",")
		if rapid.Bool().Draw(rt, "lowerStarOnly") {
			existingLower = "*"
		}

		nAdd := rapid.IntRange(0, 5).Draw(rt, "nAdd")
		additions := make([]string, nAdd)
		for i := 0; i < nAdd; i++ {
			additions[i] = rapid.SampledFrom([]string{
				"hf-mirror.com", ".hf-mirror.com", "hf.co", ".hf.co", "LOCALHOST", "  ", "", "example.internal",
			}).Draw(rt, "add_"+strconv.Itoa(i))
		}

		merged := mergeNoProxy(existingUpper, existingLower, additions...)

		active := existingUpper
		hasLower := existingLower != ""
		if hasLower {
			active = existingLower
		}
		if strings.TrimSpace(active) == "*" {
			if merged != "*" {
				rt.Fatalf("active '*' (upper=%q lower=%q) returned %q, want '*'", existingUpper, existingLower, merged)
			}
			return
		}

		var outTokens []string
		if merged != "" {
			outTokens = strings.Split(merged, ",")
		}
		seenLower := map[string]bool{}
		for _, tok := range outTokens {
			if tok == "" || strings.TrimSpace(tok) != tok {
				rt.Fatalf("untrimmed or empty token %q in %q", tok, merged)
			}
			low := strings.ToLower(tok)
			if seenLower[low] {
				rt.Fatalf("duplicate case-insensitive token %q in %q", tok, merged)
			}
			seenLower[low] = true
		}
		lowerHasStar := false
		for _, p := range strings.Split(existingLower, ",") {
			if strings.TrimSpace(p) == "*" {
				lowerHasStar = true
			}
		}
		if hasLower && !lowerHasStar && slices.Contains(outTokens, "*") {
			rt.Fatalf("existingUpper '*' leaked despite non-empty existingLower=%q: merged=%q", existingLower, merged)
		}
		for _, a := range additions {
			if trimmed := strings.TrimSpace(a); trimmed != "" && !seenLower[strings.ToLower(trimmed)] {
				rt.Fatalf("addition %q missing from merged=%q", trimmed, merged)
			}
		}

		remerged := mergeNoProxy("", merged, additions...)
		if remerged != merged {
			rt.Fatalf("mergeNoProxy not idempotent: merged=%q remerged=%q", merged, remerged)
		}
	})
}

func TestPropPolystrataPythonVersionRange(t *testing.T) {
	if isSupportedPolystrataPython(nil) {
		t.Fatal("isSupportedPolystrataPython(nil) = true, want false")
	}

	rapid.Check(t, func(rt *rapid.T) {
		major := rapid.IntRange(-1, 5).Draw(rt, "major")
		minor := rapid.IntRange(-1, 20).Draw(rt, "minor")
		ver := [2]int{major, minor}

		got := isSupportedPolystrataPython(&ver)
		want := major == 3 && minor >= 10 && minor <= 13
		if got != want {
			rt.Fatalf("isSupportedPolystrataPython(%d.%d) = %v, want %v", major, minor, got, want)
		}

		py3Ver := [2]int{3, minor}
		got3 := isSupportedPolystrataPython(&py3Ver)
		want3 := minor >= 10 && minor <= 13
		if got3 != want3 {
			rt.Fatalf("isSupportedPolystrataPython(3.%d) = %v, want %v", minor, got3, want3)
		}
	})
}

func TestPropStrataLinkCurrentWindowsGuard(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		outPath := filepath.Join(baseTmp, "st_"+strconv.Itoa(seq))
		termVer := "0.1." + strconv.Itoa(rapid.IntRange(1, 99).Draw(rt, "patch"))
		if err := os.MkdirAll(filepath.Join(outPath, "terminal", termVer), 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		strataLinkCurrent(outPath, termVer, "Windows")
		linkPath := filepath.Join(outPath, "terminal", "current")
		if _, err := os.Lstat(linkPath); !os.IsNotExist(err) {
			rt.Fatalf("strataLinkCurrent(Windows) created %s (err=%v)", linkPath, err)
		}
	})
}

func TestPropIsModelAssetPathMultimodalClassification(t *testing.T) {
	trackedFiles := []string{
		"config.json",
		"preprocessor_config.json",
		"processor_config.json",
		"video_preprocessor_config.json",
		"audio_tokenizer_config.json",
		"quantize_config.json",
		"quantization_config.json",
		"generation_config.json",
		"tokenizer_config.json",
		"chat_template.jinja",
		"custom.jinja2",
		"qwen.tiktoken",
		"model.safetensors",
		"model.safetensors.index.json",
		"pytorch_model-00001-of-00002.bin",
	}
	nonAssetFiles := []string{
		"README.md",
		"LICENSE.txt",
		"preview.png",
		"notes.pdf",
		"diagram.svg",
		"random.bin",
	}

	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{"", "sub/", "nested/deep/"}).Draw(rt, "prefix")
		upper := rapid.Bool().Draw(rt, "upper")

		asset := rapid.SampledFrom(trackedFiles).Draw(rt, "asset")
		if upper {
			asset = strings.ToUpper(asset)
		}
		if !isModelAssetPath(prefix + asset) {
			rt.Fatalf("isModelAssetPath(%q) = false, want true", prefix+asset)
		}

		nonAsset := rapid.SampledFrom(nonAssetFiles).Draw(rt, "nonAsset")
		if upper {
			nonAsset = strings.ToUpper(nonAsset)
		}
		if isModelAssetPath(prefix + nonAsset) {
			rt.Fatalf("isModelAssetPath(%q) = true, want false", prefix+nonAsset)
		}
	})
}

func TestPropStrataPinnedArchiveSHAConsistencyAndMismatchRejection(t *testing.T) {
	type platTarget struct {
		key, goos, goarch, sys, arch string
	}
	targets := []platTarget{
		{"darwin/arm64", "darwin", "arm64", "Darwin", "arm64"},
		{"linux/amd64", "linux", "amd64", "Linux", "x64"},
		{"windows/amd64", "windows", "amd64", "Windows", "x64"},
	}
	_, embRel := enginecatalog.Embedded().MustTrack("strata")
	manifest := BuildTier2MirrorManifest("")
	byURL := make(map[string]EngineMirrorAsset, len(manifest.Assets))
	for _, a := range manifest.Assets {
		byURL[a.UpstreamURL] = a
	}

	rapid.Check(t, func(rt *rapid.T) {
		tgt := rapid.SampledFrom(targets).Draw(rt, "target")
		pinURL, spec, ok := defaultStrataTerminal(tgt.key)
		if !ok {
			rt.Fatalf("defaultStrataTerminal(%q) not found", tgt.key)
		}
		if !sha256RE.MatchString(spec.sha256) || spec.bytes <= 0 || spec.filename == "" {
			rt.Fatalf("invalid pinned strata spec for %s: %+v", tgt.key, spec)
		}

		embBuild, okBuild := embRel.FindBuild(tgt.key, "")
		embArt, okArt := embBuild.PrimaryArtifact()
		if !okBuild || !okArt || embArt.URL != pinURL || embArt.SHA256 != spec.sha256 || embArt.Bytes != spec.bytes || embArt.Filename != spec.filename {
			rt.Fatalf("defaultStrataTerminal(%s) diverged from embedded catalog", tgt.key)
		}

		autoRes := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "strata_pack", PreferredEngine: "strata", GOOS: tgt.goos, GOARCH: tgt.goarch,
		})
		if autoRes.Build.SourceURL != pinURL || autoRes.Build.ExpectedSHA256 != spec.sha256 {
			rt.Fatalf("ResolveAutoInstallEngine(%s) = (%q, %q), want (%q, %q)",
				tgt.key, autoRes.Build.SourceURL, autoRes.Build.ExpectedSHA256, pinURL, spec.sha256)
		}
		if mir, hasMir := byURL[pinURL]; !hasMir || mir.SHA256 != spec.sha256 || mir.Bytes != spec.bytes || mir.Filename != spec.filename {
			rt.Fatalf("Tier2 mirror manifest(%s) diverged from defaultStrataTerminal: %+v", tgt.key, mir)
		}

		idx := rapid.IntRange(0, 63).Draw(rt, "flipIdx")
		b := []byte(spec.sha256)
		if b[idx] == 'c' {
			b[idx] = 'd'
		} else {
			b[idx] = 'c'
		}
		badSHA := string(b)

		noNet := newMockClient(t, func(*http.Request) (*http.Response, error) {
			return nil, errors.New("unexpected network call")
		})
		_, prepErr := PrepareStrata(context.Background(), StrataPrepareOptions{
			OutDir:         filepath.Join(t.TempDir(), "out"),
			TerminalSource: pinURL,
			ExpectedSHA256: badSHA,
			SkipEngine:     true,
			PlatformInfo:   &[2]string{tgt.sys, tgt.arch},
			DiskFreeFn:     func(string) (int64, error) { return 200 << 30, nil },
			Client:         noNet,
		})
		var pe *PreparationError
		if !errors.As(prepErr, &pe) || pe.Reason != engineChecksumMismatch {
			rt.Fatalf("PrepareStrata(%s) with 1-char mutated SHA got %v, want %q", tgt.key, prepErr, engineChecksumMismatch)
		}
	})
}
