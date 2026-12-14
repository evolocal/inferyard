package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func buildTestNInferContainer(t *testing.T, dir string, artifactID []byte, components map[string]any) (modelPath, ledgerPath, modelSHA string, modelBytes int64) {
	t.Helper()
	payload := bytes.Repeat([]byte("N"), 4096)
	dirDoc := map[string]any{
		"components": components,
		"objects":    []any{map[string]any{"id": "weights-0", "offset": int64(0), "bytes": int64(len(payload))}},
		"bindings":   map[string]any{"text": "weights-0"},
		"uses":       []any{"weights-0"},
		"files":      []any{map[string]any{"path": nil, "payload_bytes": int64(len(payload))}},
	}
	dirRaw, err := canonicaljson.MarshalCompact(dirDoc)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.WriteString("NINFER\x00\x03")
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(dirRaw)))
	buf.Write(artifactID)
	buf.Write(dirRaw)
	padded := ((32 + len(dirRaw) + 4095) / 4096) * 4096
	if pad := padded - buf.Len(); pad > 0 {
		buf.Write(make([]byte, pad))
	}
	buf.Write(payload)
	modelPath = filepath.Join(dir, "model.ninfer")
	if err := os.WriteFile(modelPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	modelSHA = hex.EncodeToString(sum[:])
	modelBytes = int64(buf.Len())

	compRaw, err := canonicaljson.MarshalCompact(components)
	if err != nil {
		t.Fatal(err)
	}
	ledgerDoc := map[string]any{
		"artifact_id":       hex.EncodeToString(artifactID),
		"model_sha256":      modelSHA,
		"components_sha256": evidence.SHA256Bytes(compRaw),
	}
	ledgerRaw, err := canonicaljson.MarshalCompact(ledgerDoc)
	if err != nil {
		t.Fatal(err)
	}
	ledgerPath = filepath.Join(dir, "component-ledger.json")
	if err := os.WriteFile(ledgerPath, ledgerRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	return modelPath, ledgerPath, modelSHA, modelBytes
}

func TestReviewLabPreflightNInferComponentLedgerAndPositionalArg(t *testing.T) {
	dir := t.TempDir()
	artID := bytes.Repeat([]byte{0xab}, 16)
	components := map[string]any{"text": map[string]any{"config": map[string]any{"max_context": int64(4096)}}}
	modelPath, ledgerPath, modelSHA, modelBytes := buildTestNInferContainer(t, dir, artID, components)
	enginePath := filepath.Join(dir, "ninfer-serve.exe")
	tmplPath := filepath.Join(dir, "chat.jinja")
	libPath := filepath.Join(dir, "cudart64.dll")
	writeFile := func(p string, data []byte) (string, int64) {
		if err := os.WriteFile(p, data, 0o755); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(data)
		return hex.EncodeToString(h[:]), int64(len(data))
	}
	engSHA, engBytes := writeFile(enginePath, []byte("ninfer-bin"))
	tmplSHA, tmplBytes := writeFile(tmplPath, []byte("{{ messages }}"))
	libSHA, libBytes := writeFile(libPath, []byte("cuda-dll"))
	ledgerData, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	ledgerSHA := evidence.SHA256Bytes(ledgerData)

	libManifestPath := filepath.Join(dir, "engine-sha256.json")
	libManifestRaw, _ := canonicaljson.MarshalCompact(map[string]any{"cudart64.dll": libSHA})
	if err := os.WriteFile(libManifestPath, libManifestRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	makeCfg := func(startupArgs []string) map[string]any {
		argsAny := make([]any, len(startupArgs))
		for i, a := range startupArgs {
			argsAny[i] = a
		}
		return map[string]any{
			"schema_version": int64(3),
			"endpoint": map[string]any{
				"url": "http://127.0.0.1:48991", "server_pid": int64(7100), "process_start_ticks": int64(990001),
			},
			"engine": map[string]any{
				"adapter":                  "ninfer",
				"backend":                  "cpu",
				"binary_path":              enginePath,
				"binary_sha256":            engSHA,
				"working_directory":        dir,
				"runtime_library_manifest": libManifestPath,
				"startup_args":             argsAny,
				"asset_manifest": []any{
					map[string]any{"role": "model", "path": modelPath, "sha256": modelSHA, "bytes": modelBytes},
					map[string]any{"role": "engine", "path": enginePath, "sha256": engSHA, "bytes": engBytes},
					map[string]any{"role": "template", "path": tmplPath, "sha256": tmplSHA, "bytes": tmplBytes},
					map[string]any{"role": "component_ledger", "path": ledgerPath, "sha256": ledgerSHA, "bytes": int64(len(ledgerData))},
					map[string]any{"role": "library", "path": libPath, "sha256": libSHA, "bytes": libBytes},
				},
			},
			"model": map[string]any{
				"kind": "ninfer", "local_path": modelPath, "sha256": modelSHA, "bytes": modelBytes,
				"component_ledger_path": ledgerPath, "template_path": tmplPath, "template_sha256": tmplSHA,
			},
			"conditions": map[string]any{"context_size": int64(4096), "allow_unknown_environment": true, "ac_online": true},
			"output":     map[string]any{"root": filepath.Join(dir, "out"), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		}
	}
	makeOpts := func(args []string) PreflightOptions {
		return PreflightOptions{
			PlatformSystem: "Windows",
			ProcessStartTicks: func(pid int) (int64, error) {
				return 990001, nil
			},
			InspectLiveProcess: func(pid int) (platforms.LiveProcessSnapshot, error) {
				return platforms.LiveProcessSnapshot{
					PID: pid, StartTicks: 990001, Executable: enginePath,
					Argv: append([]string{enginePath}, args...), CWD: dir, SameUser: true,
				}, nil
			},
			VerifyListener: func(host string, port, rootPID int, _ bool) (int, string, error) {
				return rootPID, fmt.Sprintf("tcp://%s:%d/pid:%d", host, port, rootPID), nil
			},
			EnvironmentFn: func(context.Context, map[string]any) (map[string]any, error) {
				return map[string]any{"platform": "Windows", "ac_online": true, "mem_available_bytes": int64(4 * 1024 * 1024)}, nil
			},
			DiskFreeFn: func(string) (int64, error) { return 4 * 1024 * 1024, nil },
		}
	}

	// 1. Positional NInfer model path succeeds.
	posArgs := []string{modelPath, "--host", "127.0.0.1", "--port", "48991"}
	res, err := StaticPreflight(context.Background(), makeCfg(posArgs), makeOpts(posArgs))
	if err != nil {
		t.Fatalf("NInfer positional StaticPreflight failed: %v", err)
	}
	if res.Process["model_binding"] != "verified_startup_native_file_identity" {
		t.Fatalf("unexpected lab process model_binding: %+v", res.Process)
	}

	// 2. Flag --model NInfer path also succeeds.
	flagArgs := []string{"--model", modelPath, "--host", "127.0.0.1", "--port", "48991"}
	if _, err := StaticPreflight(context.Background(), makeCfg(flagArgs), makeOpts(flagArgs)); err != nil {
		t.Fatalf("NInfer --model StaticPreflight failed: %v", err)
	}

	// 3. Dual positional + --model rejected as service_model_mapping_unverified.
	dualArgs := []string{modelPath, "--model", modelPath, "--port", "48991"}
	_, err = StaticPreflight(context.Background(), makeCfg(dualArgs), makeOpts(dualArgs))
	assertPreflightCode(t, err, "service_model_mapping_unverified")

	// 4. Mismatched component_ledger (even with matching asset_manifest hash) -> lab_component_ledger_mismatch.
	badLedger := []byte(`{"artifact_id":"00000000000000000000000000000000","model_sha256":"` + modelSHA + `","components_sha256":"` + strings.Repeat("0", 64) + `"}`)
	badLedgerPath := filepath.Join(dir, "bad-ledger.json")
	badLedgerSHA, badLedgerBytes := writeFile(badLedgerPath, badLedger)
	badCfg := makeCfg(posArgs)
	badCfg["model"].(map[string]any)["component_ledger_path"] = badLedgerPath
	badCfg["engine"].(map[string]any)["asset_manifest"].([]any)[3] = map[string]any{
		"role": "component_ledger", "path": badLedgerPath, "sha256": badLedgerSHA, "bytes": badLedgerBytes,
	}
	_, err = StaticPreflight(context.Background(), badCfg, makeOpts(posArgs))
	assertPreflightCode(t, err, "lab_component_ledger_mismatch")

	// 5. Library manifest mismatch -> lab_library_manifest_mismatch.
	badLibManifest := filepath.Join(dir, "bad-libs.json")
	_ = os.WriteFile(badLibManifest, []byte(`{"other.dll":"`+libSHA+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "other.dll"), []byte("other"), 0o600)
	libCfg := makeCfg(posArgs)
	libCfg["engine"].(map[string]any)["runtime_library_manifest"] = badLibManifest
	_, err = StaticPreflight(context.Background(), libCfg, makeOpts(posArgs))
	assertPreflightCode(t, err, "lab_library_manifest_mismatch")

	// 6. Working directory mismatch -> lab_windows_hash_mismatch.
	wrongCWDCfg := makeCfg(posArgs)
	wrongCWDCfg["engine"].(map[string]any)["working_directory"] = filepath.Join(dir, "other-cwd")
	_, err = StaticPreflight(context.Background(), wrongCWDCfg, makeOpts(posArgs))
	assertPreflightCode(t, err, "lab_windows_hash_mismatch")
}
