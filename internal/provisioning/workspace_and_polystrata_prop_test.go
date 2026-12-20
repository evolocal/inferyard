package provisioning

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

// Bug ID: INF-CORE-d9decab2-01
// Property: workspace_bundle_sync_provenance_idempotence_and_readonly_progress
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

	// Sub-property 1: isManagedBuiltinCopy exact provenance table (including legacy known SHAs).
	t.Run("is_managed_builtin_copy_provenance", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			name := rapid.SampledFrom([]string{"zh-core", "zh-svg-pelican", "zh-smoke", "zh-context-speed"}).Draw(rt, "bundle")
			var knownLegacy string
			for sha := range legacyBuiltinBundleSHA256[name] {
				knownLegacy = sha
				break
			}
			unknownSHA := strings.Repeat("f", 64)
			state := rapid.SampledFrom([]string{
				"builtin_matching",
				"builtin_modified",
				"legacy_known_matching",
				"legacy_known_modified",
				"legacy_unknown_matching",
				"local_matching",
			}).Draw(rt, "state")

			prep := map[string]any{"kind": communityInitKind}
			var item map[string]any
			var curSHA string
			var want bool

			switch state {
			case "builtin_matching":
				curSHA = unknownSHA
				item = map[string]any{"bundle": name, "bundle_source": "builtin", "bundle_sha256": curSHA}
				want = true
			case "builtin_modified":
				curSHA = unknownSHA
				item = map[string]any{"bundle": name, "bundle_source": "builtin", "bundle_sha256": strings.Repeat("1", 64)}
				want = false
			case "legacy_known_matching":
				curSHA = knownLegacy
				item = map[string]any{"bundle": name, "bundle_sha256": curSHA}
				want = true
			case "legacy_known_modified":
				curSHA = unknownSHA
				item = map[string]any{"bundle": name, "bundle_sha256": knownLegacy}
				want = false
			case "legacy_unknown_matching":
				curSHA = unknownSHA
				item = map[string]any{"bundle": name, "bundle_sha256": curSHA}
				want = false
			case "local_matching":
				curSHA = knownLegacy
				item = map[string]any{"bundle": name, "bundle_source": "local", "bundle_sha256": curSHA}
				want = false
			}

			if got := isManagedBuiltinCopy(prep, item, name, curSHA); got != want {
				rt.Fatalf("isManagedBuiltinCopy(state=%s, name=%s) = %v, want %v", state, name, got, want)
			}
		})
	})

	// Sub-property 2: SyncWorkspaceBundles & SyncWorkspaceBundlePath update ONLY unmodified
	// managed built-in bundles, NEVER alter local/user-modified files, and are strictly idempotent.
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

			// First sync updates exactly unmodified managed built-ins.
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

			// Second sync is strictly idempotent (returns false and leaves preparation.json untouched).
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

// Bug ID: INF-SUI2-1b728acb-14
// Property: no_proxy_merge_and_polystrata_source_pinning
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

		merged := MergeNoProxy(existingUpper, existingLower, additions...)

		active := existingUpper
		hasLower := existingLower != ""
		if hasLower {
			active = existingLower
		}
		// 1. Active '*' returns '*'.
		if strings.TrimSpace(active) == "*" {
			if merged != "*" {
				rt.Fatalf("active '*' (upper=%q lower=%q) returned %q, want '*'", existingUpper, existingLower, merged)
			}
			return
		}

		// 2. Output tokens are trimmed, non-empty, case-insensitively unique,
		// suppress '*' from existingUpper when existingLower is non-empty,
		// and contain every non-empty addition.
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
		// If existingLower has no '*' token and is non-empty, '*' from existingUpper must be suppressed.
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
			if t := strings.TrimSpace(a); t != "" && !seenLower[strings.ToLower(t)] {
				rt.Fatalf("addition %q missing from merged=%q", t, merged)
			}
		}

		// 3. Idempotent under re-merging the same additions.
		remerged := MergeNoProxy("", merged, additions...)
		if remerged != merged {
			rt.Fatalf("MergeNoProxy not idempotent: merged=%q remerged=%q", merged, remerged)
		}
	})
}

// Bug ID: INF-SUI2-46d1edc0-15
// Property: polystrata_python_version_range_and_path_membership
func TestPropPolystrataPythonVersionRange(t *testing.T) {
	if IsSupportedPolystrataPythonVersion(nil) {
		t.Fatal("IsSupportedPolystrataPythonVersion(nil) = true, want false")
	}

	rapid.Check(t, func(rt *rapid.T) {
		major := rapid.IntRange(-1, 5).Draw(rt, "major")
		minor := rapid.IntRange(-1, 20).Draw(rt, "minor")
		ver := [2]int{major, minor}

		got := IsSupportedPolystrataPythonVersion(&ver)
		want := major == 3 && minor >= 10 && minor <= 13
		if got != want {
			rt.Fatalf("IsSupportedPolystrataPythonVersion(%d.%d) = %v, want %v", major, minor, got, want)
		}
	})
}

// Companion check for Bug ID: INF-CORE-49a74342-01
// Property: strataLinkCurrent Windows guard never creates terminal/current symlink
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

// Companion check for Bug ID: INF-CORE-b0a958a5-01
// Property: directory_chat_template_and_multimodal_asset_classification (IsModelAssetPath)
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
		if !IsModelAssetPath(prefix + asset) {
			rt.Fatalf("IsModelAssetPath(%q) = false, want true", prefix+asset)
		}

		nonAsset := rapid.SampledFrom(nonAssetFiles).Draw(rt, "nonAsset")
		if upper {
			nonAsset = strings.ToUpper(nonAsset)
		}
		if IsModelAssetPath(prefix + nonAsset) {
			rt.Fatalf("IsModelAssetPath(%q) = true, want false", prefix+nonAsset)
		}
	})
}
