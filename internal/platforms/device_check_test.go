package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/evidence"
)

func writeTestGGUF(t *testing.T, path string, kvs map[string]any, tensors uint64) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, tensors)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	for k, v := range kvs {
		writeStr(k)
		switch val := v.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			writeStr(val)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, val)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverModelsGGUFAndShards(t *testing.T) {
	root := t.TempDir()
	writeTestGGUF(t, filepath.Join(root, "valid.gguf"), map[string]any{
		"general.name":            "Valid Model",
		"general.architecture":    "llama",
		"llama.context_length":    uint32(8192),
		"general.file_type":       uint32(15),
		"tokenizer.chat_template": "{{ messages }}",
	}, 16)
	writeTestGGUF(t, filepath.Join(root, "no-chat.gguf"), map[string]any{
		"general.name":         "No Chat",
		"general.architecture": "llama",
		"llama.context_length": uint32(4096),
	}, 16)
	if err := os.WriteFile(filepath.Join(root, "corrupt.gguf"), []byte("NOT_GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestGGUF(t, filepath.Join(root, "sharded-00001-of-00002.gguf"), map[string]any{
		"general.architecture":    "llama",
		"split.count":             uint32(2),
		"tokenizer.chat_template": "ok",
	}, 8)
	writeTestGGUF(t, filepath.Join(root, "sharded-00002-of-00002.gguf"), map[string]any{
		"general.architecture": "llama",
		"split.count":          uint32(2),
	}, 8)
	writeTestGGUF(t, filepath.Join(root, "partial-00001-of-00003.gguf"), map[string]any{
		"general.architecture": "llama",
	}, 8)
	// Ignored paths: PolyStrata aux, hidden dir, skipped dir, >depth 4, dir symlink.
	writeTestGGUF(t, filepath.Join(root, "polystrata-data", "mtp", "aux.gguf"), map[string]any{"general.architecture": "llama"}, 4)
	writeTestGGUF(t, filepath.Join(root, ".hidden", "secret.gguf"), map[string]any{"general.architecture": "llama"}, 4)
	writeTestGGUF(t, filepath.Join(root, "node_modules", "pkg.gguf"), map[string]any{"general.architecture": "llama"}, 4)
	writeTestGGUF(t, filepath.Join(root, "a", "b", "c", "d", "e", "too-deep.gguf"), map[string]any{"general.architecture": "llama"}, 4)
	outside := t.TempDir()
	writeTestGGUF(t, filepath.Join(outside, "sym.gguf"), map[string]any{"general.architecture": "llama"}, 4)
	_ = os.Symlink(outside, filepath.Join(root, "linked-dir"))

	models, err := DiscoverModels(context.Background(), []string{root}, "")
	if err != nil {
		t.Fatalf("DiscoverModels failed: %v", err)
	}
	byName := map[string]map[string]any{}
	for _, m := range models {
		key := asString(m["name"])
		if key == "" {
			key = filepath.Base(asString(m["path"]))
		}
		byName[key] = m
	}
	if len(models) != 5 {
		t.Fatalf("expected 5 entries, got %d: %+v", len(models), models)
	}
	if byName["Valid Model"]["status"] != "available" || byName["Valid Model"]["chat_template_available"] != true {
		t.Fatalf("unexpected valid entry: %+v", byName["Valid Model"])
	}
	if byName["No Chat"]["status"] != "available" || byName["No Chat"]["chat_template_available"] != false {
		t.Fatalf("unexpected no-chat entry: %+v", byName["No Chat"])
	}
	if byName["corrupt.gguf"]["status"] != "unavailable" || byName["corrupt.gguf"]["reason"] != "invalid_or_unreadable_gguf" {
		t.Fatalf("unexpected corrupt entry: %+v", byName["corrupt.gguf"])
	}
	if byName["sharded"]["status"] != "available" || asInt64Default(byName["sharded"]["size_bytes"], 0) <= 0 {
		t.Fatalf("unexpected sharded entry: %+v", byName["sharded"])
	}
	if byName["partial"]["status"] != "unavailable" || byName["partial"]["reason"] != "split_gguf_incomplete" {
		t.Fatalf("unexpected partial entry: %+v", byName["partial"])
	}

	// Direct MTP auxiliary GGUF check via modelPath.
	mtpPath := filepath.Join(root, "mtp-sidecar.gguf")
	writeTestGGUF(t, mtpPath, map[string]any{"general.architecture": "llama"}, 4)
	mtpRes, err := DiscoverModels(context.Background(), nil, mtpPath)
	if err != nil || len(mtpRes) != 1 || mtpRes[0]["reason"] != "auxiliary_gguf_not_standalone" {
		t.Fatalf("expected auxiliary_gguf_not_standalone, got %+v err=%v", mtpRes, err)
	}
}

func TestDeviceCheckOutDirMultiRootAndCancel(t *testing.T) {
	tmp := t.TempDir()
	emptyModels := filepath.Join(tmp, "empty-models")
	if err := os.Mkdir(emptyModels, 0o755); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(tmp, "out-blocked")
	execRes, err := InspectDevice(context.Background(), InspectDeviceOptions{
		ModelsRoots: []string{emptyModels},
		OutDir:      outDir,
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if execRes.ExitCode != 2 || execRes.Status != "blocked" {
		t.Fatalf("expected exit 2 blocked, got %+v", execRes)
	}
	assertStringSlice(t, execRes.Limitations, []string{"no_local_model"})
	raw, err := os.ReadFile(evidence.JoinRaw(outDir, "device-preflight.json"))
	if err != nil {
		t.Fatalf("expected device-preflight.json written on blocked exit 2: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || asString(doc["kind"]) != PreflightKind {
		t.Fatalf("invalid preflight json: err=%v doc=%+v", err, doc)
	}

	// Existing --out directory must be rejected with exit 4 io_error.
	dupRes, dupErr := InspectDevice(context.Background(), InspectDeviceOptions{
		NoModelsRoots: true,
		OutDir:        outDir,
	})
	if dupErr == nil || !errors.Is(dupErr, os.ErrExist) {
		t.Fatalf("expected os.ErrExist for existing OutDir, got %v", dupErr)
	}
	if dupRes == nil || dupRes.ExitCode != 4 || !stringSliceContains(dupRes.Limitations, "io_error") {
		t.Fatalf("expected exit 4 io_error result, got %+v", dupRes)
	}

	// Multi-root different devices -> multiple_models_roots_unselected.
	hw := map[string]any{
		"platform": "Linux", "memory_total_bytes": 16 * GIB, "disk_free_bytes": 100 * GIB,
		"sources": map[string]any{}, "missing": map[string]any{},
	}
	r1, r2 := filepath.Join(tmp, "r1"), filepath.Join(tmp, "r2")
	_ = os.Mkdir(r1, 0o755)
	_ = os.Mkdir(r2, 0o755)
	devCall := uint64(10)
	attachModelsDisk(hw, []string{r1, r2}, "", "", func(string) (any, string) { return 50 * GIB, "" }, func(string) (uint64, bool) {
		devCall++
		return devCall, true
	})
	if hw["models_disk_free_bytes"] != nil || asMap(hw["missing"])["models_disk_free_bytes"] != "multiple_models_roots_unselected" {
		t.Fatalf("expected multiple_models_roots_unselected, got hw=%+v", hw)
	}
	blockedStarter := RecommendStarter(hw, nil)
	if blockedStarter["status"] != "blocked" || blockedStarter["reason"] != "disk_space_unavailable" ||
		!stringSliceContains(asStringSlice(blockedStarter["notes"]), "multiple_models_roots_unselected") {
		t.Fatalf("expected blocked starter for unselected multi-root disk, got %+v", blockedStarter)
	}

	// Context cancellation.
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := InspectDevice(cCtx, InspectDeviceOptions{NoModelsRoots: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from InspectDevice, got %v", err)
	}
	if _, err := DiscoverModels(cCtx, []string{tmp}, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from DiscoverModels, got %v", err)
	}
}

func TestDeviceRecommendModesAndNVIDIAParser(t *testing.T) {
	model := map[string]any{
		"path": "/m/test.gguf", "name": "Test", "size_bytes": 2 * GIB,
		"context_length": int64(16384), "status": "available", "chat_template_available": true,
	}
	rec := Recommend(darwinM5Pro64G(), []map[string]any{model}, false)
	if rec["status"] != "recommended" || asString(asMap(rec["selected"])["mode"]) != "metal" {
		t.Fatalf("expected metal recommendation: %+v", rec)
	}
	noChat := map[string]any{"path": "/m/nc.gguf", "name": "NC", "size_bytes": GIB, "status": "available", "chat_template_available": false}
	recNC := Recommend(darwinM5Pro64G(), []map[string]any{noChat}, false)
	if recNC["status"] != "blocked" || recNC["reason"] != "chat_template_unavailable" {
		t.Fatalf("expected chat_template_unavailable: %+v", recNC)
	}
	incA := map[string]any{"path": "/m/a-00001-of-00002.gguf", "status": "unavailable", "reason": "split_gguf_incomplete"}
	corruptB := map[string]any{"path": "/m/bad.gguf", "status": "unavailable", "reason": "invalid_or_unreadable_gguf"}
	if recInc := Recommend(darwinM5Pro64G(), []map[string]any{incA}, false); recInc["status"] != "blocked" || recInc["reason"] != "split_gguf_incomplete" {
		t.Fatalf("expected split_gguf_incomplete for homogeneous unavailable models: %+v", recInc)
	}
	if recMix := Recommend(darwinM5Pro64G(), []map[string]any{incA, corruptB}, false); recMix["status"] != "blocked" || recMix["reason"] != "invalid_or_unreadable_gguf" {
		t.Fatalf("expected invalid_or_unreadable_gguf for mixed unavailable models: %+v", recMix)
	}
	lowDiskHW := darwinM5Pro64G()
	lowDiskHW["disk_free_bytes"] = GIB
	recDisk := Recommend(lowDiskHW, []map[string]any{model}, false)
	if recDisk["status"] != "blocked" || recDisk["reason"] != "insufficient_output_disk" {
		t.Fatalf("expected insufficient_output_disk: %+v", recDisk)
	}

	rows, err := ParseNVIDIARows("0, NVIDIA GeForce RTX 4060, 595.79, 8188, 7500, 12, 42, [N/A], 8.9\n", true)
	if err != nil || len(rows) != 1 {
		t.Fatalf("unexpected parse err=%v rows=%+v", err, rows)
	}
	if rows[0]["compute_capability"] != "8.9" || rows[0]["power_w"] != nil ||
		asMap(rows[0]["missing"])["power_w"] != "not_reported" {
		t.Fatalf("unexpected nvidia row: %+v", rows[0])
	}
	if _, err := ParseNVIDIARows("bad,row\n", false); err == nil {
		t.Fatalf("expected error for malformed nvidia-smi output")
	}
}

func TestWindowsDiskFreeQueryPath(t *testing.T) {
	winDir := func(p string) string {
		switch p {
		case `C:\models\sample.gguf`:
			return `C:\models`
		case `C:\sample.gguf`:
			return `C:\`
		case `sample.gguf`:
			return `.`
		case `\\server\share\sample.gguf`:
			return `\\server\share`
		case `\\?\UNC\server\share\sample.gguf`:
			return `\\?\UNC\server\share`
		default:
			return p
		}
	}
	winVol := func(p string) string {
		switch p {
		case `C:\models`, `C:\`:
			return `C:`
		case `\\server\share`:
			return `\\server\share`
		case `\\?\UNC\server\share`:
			return `\\?\UNC\server\share`
		default:
			return ""
		}
	}

	cases := []struct {
		name    string
		path    string
		isDir   bool
		statErr error
		want    string
	}{
		{"regular_file", `C:\models\sample.gguf`, false, nil, `C:\models`},
		{"drive_root_file", `C:\sample.gguf`, false, nil, `C:\`},
		{"relative_file", `sample.gguf`, false, nil, `.`},
		{"existing_dir", `C:\models`, true, nil, `C:\models`},
		{"unc_file", `\\server\share\sample.gguf`, false, nil, `\\server\share\`},
		{"unc_root_dir", `\\server\share`, true, nil, `\\server\share\`},
		{"extended_unc_file", `\\?\UNC\server\share\sample.gguf`, false, nil, `\\?\UNC\server\share\`},
		{"missing_path", `C:\models\missing.gguf`, false, os.ErrNotExist, `C:\models\missing.gguf`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := windowsDiskFreeQueryPath(tc.path, tc.isDir, tc.statErr, winDir, winVol)
			if got != tc.want {
				t.Fatalf("windowsDiskFreeQueryPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestDeviceCheckModelFileDiskSpaceAndStarter(t *testing.T) {
	modelsDir := t.TempDir()
	ggufPath := filepath.Join(modelsDir, "sample.gguf")
	writeTestGGUF(t, ggufPath, map[string]any{
		"general.name":            "Sample",
		"general.architecture":    "llama",
		"llama.context_length":    uint32(8192),
		"general.file_type":       uint32(15),
		"tokenizer.chat_template": "{{ messages }}",
	}, 16)
	resolvedGGUF := ExistingAncestor(ggufPath)

	// Simulate Windows GetDiskFreeSpaceExW directory-only requirement via windowsDiskFreeQueryPath.
	strictDirDiskFn := func(p string) (any, string) {
		info, err := os.Stat(p)
		q := windowsDiskFreeQueryPath(p, err == nil && info.IsDir(), err, filepath.Dir, filepath.VolumeName)
		qInfo, qErr := os.Stat(q)
		if qErr != nil || !qInfo.IsDir() {
			return nil, "disk_usage_unavailable"
		}
		return int64(64 * GIB), ""
	}
	for _, mode := range []string{"explicit_model", "models_root_selected"} {
		t.Run("dir_only_api_"+mode, func(t *testing.T) {
			hw := darwinM5Pro64G()
			hw["sources"] = map[string]any{}
			hw["missing"] = map[string]any{}
			if mode == "explicit_model" {
				attachModelsDisk(hw, nil, ggufPath, "", strictDirDiskFn, statDeviceID)
			} else {
				attachModelsDisk(hw, []string{modelsDir}, "", ggufPath, strictDirDiskFn, statDeviceID)
			}
			if asString(hw["models_disk_path"]) != resolvedGGUF {
				t.Fatalf("models_disk_path = %v, want %q", hw["models_disk_path"], resolvedGGUF)
			}
			if asInt64Default(hw["models_disk_free_bytes"], 0) != int64(64*GIB) {
				t.Fatalf("models_disk_free_bytes = %v, want %d", hw["models_disk_free_bytes"], int64(64*GIB))
			}
			if _, exists := asMap(hw["missing"])["models_disk_free_bytes"]; exists {
				t.Fatalf("unexpected missing models_disk_free_bytes: %+v", hw["missing"])
			}
			starter := RecommendStarter(hw, nil)
			if asString(starter["reason"]) == "disk_space_unavailable" {
				t.Fatalf("starter unexpectedly blocked by disk_space_unavailable: %+v", starter)
			}
		})
	}

	// Real InspectDevice end-to-end check for both --model and --models-root (exercises real DiskFreeBytes on all OSes).
	for _, tc := range []struct {
		name string
		opts InspectDeviceOptions
	}{
		{"model_flag", InspectDeviceOptions{ModelPath: ggufPath}},
		{"models_root_flag", InspectDeviceOptions{ModelsRoots: []string{modelsDir}}},
	} {
		t.Run("inspect_"+tc.name, func(t *testing.T) {
			execRes, err := InspectDevice(context.Background(), tc.opts)
			if err != nil {
				t.Fatalf("InspectDevice failed: %v", err)
			}
			hw := asMap(execRes.Details["hardware"])
			wantDiskPath := resolvedGGUF
			if tc.name == "models_root_flag" {
				selectedModelPath := asString(asMap(asMap(execRes.Details["recommendation"])["selected"])["model_path"])
				if selectedModelPath != "" {
					wantDiskPath = selectedModelPath
				} else {
					wantDiskPath = ExistingAncestor(modelsDir)
				}
			}
			if asString(hw["models_disk_path"]) != wantDiskPath {
				t.Fatalf("models_disk_path = %v, want %q", hw["models_disk_path"], wantDiskPath)
			}
			if asInt64Default(hw["models_disk_free_bytes"], 0) <= 0 {
				t.Fatalf("expected positive models_disk_free_bytes, got %v (missing=%+v)", hw["models_disk_free_bytes"], hw["missing"])
			}
			if _, exists := asMap(hw["missing"])["models_disk_free_bytes"]; exists {
				t.Fatalf("unexpected missing models_disk_free_bytes: %+v", hw["missing"])
			}
			starter := asMap(execRes.Details["starter_recommendation"])
			if asString(starter["reason"]) == "disk_space_unavailable" {
				t.Fatalf("starter_recommendation unexpectedly blocked by disk_space_unavailable: %+v", starter)
			}
		})
	}
}
