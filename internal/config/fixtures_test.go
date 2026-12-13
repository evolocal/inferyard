package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

type localCandidateFixture struct {
	candidatePath string
	runtimePath   string
	modelPath     string
	templatePath  string
	psConfigPath  string
	exePath       string
	workDir       string
}

func buildMLXCandidateFixture(t *testing.T, root string, startupArgs []string) localCandidateFixture {
	t.Helper()
	resRoot, err := resolvePath(root)
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(resRoot, "venv")
	exePath := makeExecutable(t, filepath.Join(workDir, "bin", "python3"), "#!/bin/sh\nexit 0\n")
	exeID, err := HashFile(context.Background(), exePath, "")
	if err != nil {
		t.Fatal(err)
	}
	modelDir := filepath.Join(resRoot, "mlx-model")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tplPath := filepath.Join(resRoot, "chat.jinja")
	tplBytes := []byte("{{ messages[0].content }}")
	if err := os.WriteFile(tplPath, tplBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	tplSHA := evidence.SHA256Bytes(tplBytes)
	bundlePath, _ := writeTestBundle(t, resRoot)

	runtimeDoc := map[string]any{
		"schema_version": int64(3),
		"definition":     LocalRuntimeDefinition,
		"installation": map[string]any{
			"schema_version":    int64(3),
			"definition":        LocalInstallationDefinition,
			"family":            "mlx-lm",
			"executable":        exePath,
			"working_directory": workDir,
			"runtime_roots":     []any{workDir},
			"environment":       map[string]any{},
		},
		"python": nil,
		"roots": []any{
			map[string]any{
				"path": exePath,
				"entries": []any{
					map[string]any{"path": filepath.Base(exePath), "sha256": exeID.SHA256, "size": exeID.Size, "symlink": nil},
				},
			},
		},
		"unresolved_libraries": []any{},
	}
	rtPath, rtSHA := writeCanonicalJSONFile(t, filepath.Join(resRoot, "runtime.json"), runtimeDoc)
	resolvedArgs := make([]string, len(startupArgs))
	for i, a := range startupArgs {
		resolvedArgs[i] = strings.ReplaceAll(a, "$MODEL", modelDir)
	}
	candTOML := fmt.Sprintf(`schema_version = 3
definition = "local-engine-config.v1"

[device]
id = "DEV-MLX-1"
client_position = "same_host_native"

[model]
display_name = "Fixture MLX"
repo = "fixture/mlx"
revision = "v1"
kind = "directory"
local_path = %s
packing = "4bit"
template_path = %s
template_sha256 = %s

[engine]
adapter = "local_openai_v1"
family = "mlx-lm"
backend = "metal"
installation_path = %s
installation_sha256 = %s
startup_args = %s
working_directory = %s
served_model = "fixture-mlx"
[engine.environment]

[endpoint]
url = "http://127.0.0.1:48857"
server_pid = 12345
process_start_ticks = 67890

[bundle]
path = %s
version = "fixture-v1"

[generation]
temperature = 0
max_tokens = 256
reasoning_mode = "off"

[conditions]
context_size = 8192
cache_policy = "unknown"
ac_online = true
profile = "balanced"
governor = "unknown"
epp = "unknown"
model_loaded = true
background_load = "idle"

[safety]
interval_seconds = 1.0
check_environment = false

[output]
root = "results"
`,
		quoteTOML(modelDir), quoteTOML(tplPath), quoteTOML(tplSHA),
		quoteTOML(rtPath), quoteTOML(rtSHA), stringsJoinTOML(resolvedArgs), quoteTOML(workDir),
		quoteTOML(bundlePath),
	)
	candPath := filepath.Join(resRoot, "candidate.toml")
	if err := os.WriteFile(candPath, []byte(candTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	return localCandidateFixture{
		candidatePath: candPath, runtimePath: rtPath, modelPath: modelDir,
		templatePath: tplPath, exePath: exePath, workDir: workDir,
	}
}

func buildQwen4StrataCandidateFixture(t *testing.T, root string) localCandidateFixture {
	t.Helper()
	resRoot, err := resolvePath(root)
	if err != nil {
		t.Fatal(err)
	}
	strataRoot := filepath.Join(resRoot, "strata-dist")
	serverPy := makeExecutable(t, filepath.Join(strataRoot, "serve", "server.py"), "# server\n")
	_ = makeExecutable(t, filepath.Join(strataRoot, "setup.py"), "# setup\n")
	strataName, pyRel := "strata", filepath.Join(".venv", "bin", "python")
	if currentPlatformSystem() == "Windows" {
		strataName, pyRel = "strata.exe", filepath.Join(".venv", "Scripts", "python.exe")
	}
	strataBin := makeExecutable(t, filepath.Join(strataRoot, "engine", strataName), "#!/bin/sh\nexit 0\n")
	pyExe := makeExecutable(t, filepath.Join(strataRoot, pyRel), "#!/bin/sh\nexit 0\n")
	pyID, err := HashFile(context.Background(), pyExe, "")
	if err != nil {
		t.Fatal(err)
	}

	modelDir := filepath.Join(resRoot, "qwen4-pack")
	if err := os.MkdirAll(filepath.Join(modelDir, "pack"), 0o755); err != nil {
		t.Fatal(err)
	}
	expertsPath := filepath.Join(modelDir, "Qwen4-35B-A3B-Balanced.strata")
	if err := os.WriteFile(expertsPath, []byte("strata-experts"), 0o644); err != nil {
		t.Fatal(err)
	}
	densePath := filepath.Join(modelDir, "dense.gguf")
	plePath := filepath.Join(modelDir, "ple.gguf")
	mtpPath := filepath.Join(modelDir, "mtp.gguf")
	for _, p := range []string{densePath, plePath, mtpPath} {
		if err := os.WriteFile(p, []byte("weights"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ggufPath := filepath.Join(modelDir, "qwen4-main.gguf")
	if err := os.WriteFile(ggufPath, buildSyntheticGGUF(t, 3, 8, []ggufKV{
		{key: "general.name", kind: 8, val: "Qwen4-35B-A3B"},
		{key: "general.architecture", kind: 8, val: "qwen4exp"},
		{key: "qwen4exp.strata_experts", kind: 8, val: "Qwen4-35B-A3B-Balanced.strata"},
		{key: "qwen4exp.strata_tier", kind: 8, val: "balanced"},
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	psPayload := map[string]any{
		"arch":       "qwen4exp_q4_lite",
		"model_name": "qwen4-35b-a3b-balanced",
		"exe":        strataBin,
		"cwd":        strataRoot,
		"args": []any{
			"--model", ggufPath,
			"--native-dense-gguf", densePath,
			"--pack", filepath.Join(modelDir, "pack"),
			"--ple-gguf", plePath,
			"--max-context", "8192",
		},
		"qwen4_mtp": mtpPath,
	}
	psPath, psSHA := writeCanonicalJSONFile(t, filepath.Join(resRoot, "strata-qwen4.json"), psPayload)

	tplPath := filepath.Join(resRoot, "chat.jinja")
	tplBytes := []byte("{{ messages[0].content }}")
	if err := os.WriteFile(tplPath, tplBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	tplSHA := evidence.SHA256Bytes(tplBytes)
	bundlePath, _ := writeTestBundle(t, resRoot)

	runtimeDoc := map[string]any{
		"schema_version": int64(3),
		"definition":     LocalRuntimeDefinition,
		"installation": map[string]any{
			"schema_version":    int64(3),
			"definition":        LocalInstallationDefinition,
			"family":            "strata",
			"executable":        pyExe,
			"working_directory": strataRoot,
			"runtime_roots":     []any{strataRoot},
			"environment":       map[string]any{},
		},
		"python": nil,
		"roots": []any{
			map[string]any{
				"path": pyExe,
				"entries": []any{
					map[string]any{"path": filepath.Base(pyExe), "sha256": pyID.SHA256, "size": pyID.Size, "symlink": nil},
				},
			},
		},
		"unresolved_libraries": []any{},
	}
	rtPath, rtSHA := writeCanonicalJSONFile(t, filepath.Join(resRoot, "runtime.json"), runtimeDoc)
	startupArgs := []string{serverPy, "--engine", "strata", "--config", psPath, "--host", "127.0.0.1", "--port", "48857"}
	candTOML := fmt.Sprintf(`schema_version = 3
definition = "local-engine-config.v1"

[device]
id = "DEV-STRATA-1"
client_position = "same_host_native"

[model]
display_name = "Qwen4 Strata"
repo = "fixture/qwen4"
revision = "v1"
kind = "gguf"
local_path = %s
packing = "q4_lite"
template_path = %s
template_sha256 = %s

[engine]
adapter = "local_openai_v1"
family = "strata"
backend = "metal"
installation_path = %s
installation_sha256 = %s
polystrata_config_path = %s
polystrata_config_sha256 = %s
startup_args = %s
working_directory = %s
served_model = "qwen4-35b-a3b-balanced"
[engine.environment]

[endpoint]
url = "http://127.0.0.1:48857"
server_pid = 12345
process_start_ticks = 67890

[bundle]
path = %s
version = "fixture-v1"

[generation]
temperature = 0
max_tokens = 256
reasoning_mode = "off"

[conditions]
context_size = 8192
cache_policy = "unknown"
ac_online = true
profile = "balanced"
governor = "unknown"
epp = "unknown"
model_loaded = true
background_load = "idle"

[safety]
interval_seconds = 1.0
check_environment = false

[output]
root = "results"
`,
		quoteTOML(ggufPath), quoteTOML(tplPath), quoteTOML(tplSHA),
		quoteTOML(rtPath), quoteTOML(rtSHA), quoteTOML(psPath), quoteTOML(psSHA),
		stringsJoinTOML(startupArgs), quoteTOML(strataRoot), quoteTOML(bundlePath),
	)
	candPath := filepath.Join(resRoot, "candidate.toml")
	if err := os.WriteFile(candPath, []byte(candTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	return localCandidateFixture{
		candidatePath: candPath, runtimePath: rtPath, modelPath: ggufPath,
		templatePath: tplPath, psConfigPath: psPath, exePath: pyExe, workDir: strataRoot,
	}
}
