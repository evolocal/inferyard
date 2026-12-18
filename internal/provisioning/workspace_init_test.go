package provisioning

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

func assertPrepErr(t *testing.T, err error, wantReason string, wantCode int) {
	t.Helper()
	var pe *PreparationError
	if !errors.As(err, &pe) || pe.Reason != wantReason || pe.Code != wantCode {
		t.Fatalf("got err %T (%v), want *PreparationError(%q, %d)", err, err, wantReason, wantCode)
	}
}

func withPlatformHook(t *testing.T, pair PlatformPair) {
	t.Helper()
	orig := requirePlatformFn
	requirePlatformFn = func(allowed ...PlatformPair) (PlatformPair, error) {
		if slices.Contains(allowed, pair) {
			return pair, nil
		}
		return pair, NewPrepError("unsupported_platform", 2, nil)
	}
	t.Cleanup(func() { requirePlatformFn = orig })
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable on Windows: %v", err)
		}
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func writeCustomBundleFile(t *testing.T, path, bundleID string) []byte {
	t.Helper()
	doc := map[string]any{
		"schema_version": 3, "bundle_id": bundleID, "version": "1.0.0",
		"language": "en-US", "license_note": "Synthetic custom test bundle.", "task_protocol": "quality",
		"answer_policy": map[string]any{
			"instruction_newlines": "crlf_to_lf", "strip_line_edges": true,
			"ignore_empty_lines": true, "unicode_normalization": "none",
			"reasoning": "separate_channel_excluded_content_unchanged",
		},
		"cases": []map[string]any{{
			"case_id": "inst-01", "category": "instruction",
			"prompt": "Write hello.", "reference_answer": "hello",
			"rules": map[string]any{"literal_contains": []string{"hello"}, "literal_forbidden": []string{}, "nonempty_line_count": 1},
		}},
	}
	raw, err := marshalIndentedJSON(doc)
	if err != nil || os.WriteFile(path, raw, 0o600) != nil {
		t.Fatalf("write custom bundle: %v", err)
	}
	return raw
}

func writeSyntheticGGUF(t *testing.T, path string, kvs map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for k, v := range kvs {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(k)))
		buf.WriteString(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(v)))
		buf.WriteString(v)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInitWorkspacePreexistingSubdirsSymlinksAndDotDot(t *testing.T) {
	withPlatformHook(t, PlatformPair{System: "Darwin", Arch: "arm64"})
	tmp := t.TempDir()

	ws := filepath.Join(tmp, "preexisting-ws")
	for _, sub := range []string{"models", "engines", "results", "reports"} {
		_ = os.MkdirAll(filepath.Join(ws, sub), 0o755)
	}
	keepFile := filepath.Join(ws, "models", "keep.gguf")
	_ = os.WriteFile(keepFile, []byte("weights"), 0o600)
	details, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: ws})
	if err != nil {
		t.Fatalf("preexisting managed subdirs: %v", err)
	}
	if got, _ := os.ReadFile(keepFile); string(got) != "weights" {
		t.Fatalf("existing file altered: %q", string(got))
	}
	if details["ready_to_run"] != false || details["model_requests_sent"] != 0 {
		t.Fatalf("unexpected base details: %#v", details)
	}

	badDir := filepath.Join(tmp, "has-extra")
	_ = os.MkdirAll(filepath.Join(badDir, "notes"), 0o755)
	fileOut := filepath.Join(tmp, "afile")
	_ = os.WriteFile(fileOut, []byte("x"), 0o600)
	dangling := filepath.Join(tmp, "dangling")
	symlinkOrSkip(t, filepath.Join(tmp, "missing-target"), dangling)
	symSubWS, realModels := filepath.Join(tmp, "sym-sub-ws"), filepath.Join(tmp, "real-models")
	_ = os.MkdirAll(symSubWS, 0o755)
	_ = os.MkdirAll(realModels, 0o755)
	symlinkOrSkip(t, realModels, filepath.Join(symSubWS, "models"))
	for _, bad := range []string{ws, badDir, fileOut, dangling, dangling + string(os.PathSeparator), symSubWS} {
		_, err = InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: bad})
		assertPrepErr(t, err, "output_exists", 2)
	}

	nested := filepath.Join(tmp, "real", "nested")
	_ = os.MkdirAll(nested, 0o755)
	link := filepath.Join(tmp, "link")
	symlinkOrSkip(t, nested, link)
	sep := string(os.PathSeparator)
	res, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: link + sep + ".." + sep + "via-link", Bundles: []string{"zh-smoke"}})
	if err != nil {
		t.Fatalf("symlink/..: %v", err)
	}
	wantOut, _ := evidence.ResolvePathStrict(filepath.Join(tmp, "real", "via-link"))
	if res["out"] != wantOut {
		t.Fatalf("symlink/.. out = %v, want %s", res["out"], wantOut)
	}
}

func TestInitWorkspaceCustomDuplicateReviewAndPlatformGate(t *testing.T) {
	withPlatformHook(t, PlatformPair{System: "Linux", Arch: "x64"})
	tmp := t.TempDir()

	customPath := filepath.Join(tmp, "my-custom.json")
	customRaw := writeCustomBundleFile(t, customPath, "en-custom-v1")
	ws := filepath.Join(tmp, "custom-ws")
	details, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: ws, Bundles: []string{"zh-smoke", customPath}})
	if err != nil {
		t.Fatalf("InitWorkspace custom: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "bundles", "my-custom.json")); !bytes.Equal(got, customRaw) {
		t.Fatal("custom bundle copy mismatch")
	}
	if def, _ := details["default_bundles"].([]string); !slices.Equal(def, []string{"zh-smoke", "my-custom"}) {
		t.Fatalf("default_bundles = %#v", details["default_bundles"])
	}

	// Duplicate explicit bundle rejected with PreparationError wrapping ContractError.
	_, err = InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: filepath.Join(tmp, "dup-ws"), Bundles: []string{"zh-smoke", "zh-smoke"}})
	assertPrepErr(t, err, "invalid_input", 2)
	var ce *evidence.ContractError
	if !errors.As(err, &ce) {
		t.Fatalf("expected *evidence.ContractError wrap, got %T", err)
	}

	// Review gate: human_corpus_review_required (exit 4) and package_resource_invalid (exit 4).
	origReview := requireReviewFn
	t.Cleanup(func() { requireReviewFn = origReview })
	requireReviewFn = func(map[string]any) error {
		return &evidence.ContractError{Field: "bundle.review_records", Reason: "human_corpus_review_required"}
	}
	_, err = InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: filepath.Join(tmp, "rev1"), Bundles: []string{"zh-smoke"}})
	assertPrepErr(t, err, "human_corpus_review_required", 4)

	requireReviewFn = func(map[string]any) error { return errors.New("corrupt") }
	_, err = InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: filepath.Join(tmp, "rev2"), Bundles: []string{"zh-smoke"}})
	assertPrepErr(t, err, "package_resource_invalid", 4)
	requireReviewFn = origReview

	// Unsupported platform rejected.
	withPlatformHook(t, PlatformPair{System: "Linux", Arch: "arm64"})
	_, err = InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: filepath.Join(tmp, "bad-plat")})
	assertPrepErr(t, err, "unsupported_platform", 2)
}

func downgradeWorkspaceBundle(t *testing.T, ws, name string, dropSource bool) string {
	t.Helper()
	bPath := filepath.Join(ws, "bundles", name+".json")
	stale := []byte("{\"stale\":\"" + name + "\"}\n")
	if err := os.WriteFile(bPath, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	staleSHA := evidence.SHA256Bytes(stale)
	prepPath := filepath.Join(ws, "preparation.json")
	raw, err := os.ReadFile(prepPath)
	if err != nil {
		t.Fatal(err)
	}
	var prep map[string]any
	if err := json.Unmarshal(raw, &prep); err != nil {
		t.Fatal(err)
	}
	for _, it := range prep["bundles"].([]any) {
		if m := it.(map[string]any); m["bundle"] == name {
			m["bundle_sha256"] = staleSHA
			if dropSource {
				delete(m, "bundle_source")
			}
		}
	}
	if prep["bundle"] == name {
		prep["bundle_sha256"] = staleSHA
	}
	out, err := marshalIndentedJSON(prep)
	if err != nil || os.WriteFile(prepPath, out, 0o600) != nil {
		t.Fatalf("write prep: %v", err)
	}
	return staleSHA
}

func TestSyncWorkspaceBundlesManagedManualLegacySymlinkAndReadOnly(t *testing.T) {
	withPlatformHook(t, PlatformPair{System: "Darwin", Arch: "arm64"})
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "ws")
	if _, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: ws}); err != nil {
		t.Fatal(err)
	}
	wantCore, _ := bundles.BundleBytes("zh-core")
	wantPelican, _ := bundles.BundleBytes("zh-svg-pelican")

	if SyncWorkspaceBundles(ws) {
		t.Fatal("fresh workspace should not need sync")
	}

	// Single-path sync refreshes only the targeted stale managed builtin.
	downgradeWorkspaceBundle(t, ws, "zh-core", false)
	downgradeWorkspaceBundle(t, ws, "zh-svg-pelican", false)
	if !SyncWorkspaceBundlePath(filepath.Join(ws, "bundles", "zh-core.json")) {
		t.Fatal("expected SyncWorkspaceBundlePath to refresh zh-core")
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "bundles", "zh-core.json")); !bytes.Equal(got, wantCore) {
		t.Fatal("zh-core not restored")
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "bundles", "zh-svg-pelican.json")); bytes.Equal(got, wantPelican) {
		t.Fatal("zh-svg-pelican should remain untouched by single-path sync")
	}

	// Legacy workspace without bundle_source refreshes only known legacy SHAs.
	unknownSHA := downgradeWorkspaceBundle(t, ws, "zh-svg-pelican", true)
	if SyncWorkspaceBundles(ws) {
		t.Fatal("unknown legacy SHA must not be overwritten")
	}
	legacyBuiltinBundleSHA256["zh-svg-pelican"][unknownSHA] = true
	t.Cleanup(func() { delete(legacyBuiltinBundleSHA256["zh-svg-pelican"], unknownSHA) })
	if !SyncWorkspaceBundles(ws) {
		t.Fatal("known legacy SHA should refresh")
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "bundles", "zh-svg-pelican.json")); !bytes.Equal(got, wantPelican) {
		t.Fatal("zh-svg-pelican legacy bytes not restored")
	}

	// Same-name local bundle (bundle_source == "local") is never overwritten.
	localSrc := filepath.Join(tmp, "zh-core.json")
	localRaw := writeCustomBundleFile(t, localSrc, "local-zh-core")
	localWS := filepath.Join(tmp, "local-ws")
	if _, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: localWS, Bundles: []string{localSrc}}); err != nil {
		t.Fatal(err)
	}
	if SyncWorkspaceBundles(localWS) {
		t.Fatal("local same-name bundle must not sync")
	}
	if got, _ := os.ReadFile(filepath.Join(localWS, "bundles", "zh-core.json")); !bytes.Equal(got, localRaw) {
		t.Fatal("local same-name bundle overwritten")
	}

	// Manual edit and symlinked bundle are both preserved.
	manual := []byte("{\"manual\":true}\n")
	_ = os.WriteFile(filepath.Join(ws, "bundles", "zh-core.json"), manual, 0o600)
	outside := filepath.Join(tmp, "outside.json")
	outsideRaw := []byte("{\"outside\":true}\n")
	_ = os.WriteFile(outside, outsideRaw, 0o600)
	downgradeWorkspaceBundle(t, ws, "zh-svg-pelican", false)
	pelPath := filepath.Join(ws, "bundles", "zh-svg-pelican.json")
	_ = os.Remove(pelPath)
	symlinkOrSkip(t, outside, pelPath)
	if SyncWorkspaceBundles(ws) {
		t.Fatal("manual edit / symlink must not sync")
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "bundles", "zh-core.json")); !bytes.Equal(got, manual) {
		t.Fatal("manual edit overwritten")
	}
	if got, _ := os.ReadFile(outside); !bytes.Equal(got, outsideRaw) {
		t.Fatal("symlink target overwritten")
	}

	// Read-only bundles dir silently returns false.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		roWS := filepath.Join(tmp, "ro-ws")
		_, _ = InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: roWS, Bundles: []string{"zh-smoke"}})
		downgradeWorkspaceBundle(t, roWS, "zh-smoke", false)
		bDir := filepath.Join(roWS, "bundles")
		if err := os.Chmod(bDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(bDir, 0o755) })
		if SyncWorkspaceBundles(roWS) {
			t.Fatal("read-only bundles dir must return false")
		}
	}
}

func TestExportConfigAssetsSuccessAndErrors(t *testing.T) {
	tmp := t.TempDir()
	modelPath := filepath.Join(tmp, "models", "demo.gguf")
	writeSyntheticGGUF(t, modelPath, map[string]string{"tokenizer.chat_template.default": "{{ messages }}"})
	engDir := filepath.Join(tmp, "engine")
	_ = os.MkdirAll(engDir, 0o755)
	enginePath := filepath.Join(engDir, "llama-server")
	_ = os.WriteFile(enginePath, []byte("ELF-bin"), 0o755)
	_ = os.WriteFile(filepath.Join(engDir, "libggml.so"), []byte("so-data"), 0o644)
	_ = os.WriteFile(filepath.Join(engDir, "libllama.so.0"), []byte("so0-data"), 0o644)
	_ = os.WriteFile(filepath.Join(engDir, "README.txt"), []byte("ignored"), 0o644)

	withPlatformHook(t, PlatformPair{System: "Darwin", Arch: "arm64"})
	_, err := ExportConfigAssets(t.Context(), ConfigAssetsOptions{ModelPath: modelPath, EnginePath: enginePath, OutDir: filepath.Join(tmp, "denied")})
	assertPrepErr(t, err, "unsupported_platform", 2)

	withPlatformHook(t, PlatformPair{System: "Linux", Arch: "x64"})
	outDir := filepath.Join(tmp, "assets-out")
	details, err := ExportConfigAssets(t.Context(), ConfigAssetsOptions{ModelPath: modelPath, EnginePath: enginePath, OutDir: outDir})
	if err != nil {
		t.Fatalf("ExportConfigAssets: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(outDir, "chat-template.jinja")); string(got) != "{{ messages }}" {
		t.Fatalf("chat-template.jinja = %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(outDir, "assets.json")); !os.IsNotExist(err) {
		t.Fatalf("assets.json must not be written, got err=%v", err)
	}
	if libs, _ := details["libraries"].(map[string]any); len(libs) != 3 || libs["llama-server"] == nil || libs["libggml.so"] == nil || libs["libllama.so.0"] == nil {
		t.Fatalf("unexpected libraries: %#v", libs)
	}
	if modelMap, _ := details["model"].(map[string]any); modelMap["sha256"] != nil {
		t.Fatalf("model record must not hash weights: %#v", modelMap)
	}

	runAssets := func(m, out string) error {
		_, err := ExportConfigAssets(t.Context(), ConfigAssetsOptions{ModelPath: m, EnginePath: enginePath, OutDir: out})
		return err
	}
	assertPrepErr(t, runAssets(modelPath, outDir), "output_exists", 2)
	nestedOut := filepath.Join(tmp, "new-parent")
	assertPrepErr(t, runAssets(filepath.Join(nestedOut, "m.gguf"), nestedOut), "invalid_input", 2)

	noTpl := filepath.Join(tmp, "models", "notpl.gguf")
	writeSyntheticGGUF(t, noTpl, map[string]string{"general.name": "demo"})
	assertPrepErr(t, runAssets(noTpl, filepath.Join(tmp, "no-tpl")), "model_chat_template_required", 2)

	badGGUF := filepath.Join(tmp, "models", "bad.gguf")
	_ = os.WriteFile(badGGUF, []byte("not-gguf"), 0o600)
	assertPrepErr(t, runAssets(badGGUF, filepath.Join(tmp, "bad-gguf")), "invalid_input", 2)

	badDirLib := filepath.Join(engDir, "dir.so")
	_ = os.Mkdir(badDirLib, 0o755)
	assertPrepErr(t, runAssets(modelPath, filepath.Join(tmp, "dir-so")), "invalid_library_manifest", 2)
	_ = os.Remove(badDirLib)

	danglingLib := filepath.Join(engDir, "broken.so")
	symlinkOrSkip(t, filepath.Join(engDir, "missing.so"), danglingLib)
	assertPrepErr(t, runAssets(modelPath, filepath.Join(tmp, "broken-so")), "invalid_library_manifest", 2)
	_ = os.Remove(danglingLib)

	outsideLib := filepath.Join(tmp, "escape.so")
	_ = os.WriteFile(outsideLib, []byte("evil"), 0o644)
	symlinkOrSkip(t, outsideLib, filepath.Join(engDir, "libescape.so"))
	assertPrepErr(t, runAssets(modelPath, filepath.Join(tmp, "escape-so")), "invalid_library_manifest", 2)
}
