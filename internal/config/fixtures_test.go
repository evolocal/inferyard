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
	candidatePath, runtimePath, modelPath, templatePath, psConfigPath, exePath, workDir string
}

func writeLocalRuntimeAndCandidate(t *testing.T, resRoot, family, exePath, workDir, modelKind, modelPath, packing, servedModel, psPath, psSHA string, startupArgs []string) localCandidateFixture {
	t.Helper()
	exeID, err := HashFile(context.Background(), exePath, "")
	if err != nil {
		t.Fatal(err)
	}
	tplPath := filepath.Join(resRoot, "chat.jinja")
	tplBytes := []byte("{{ messages[0].content }}")
	_ = os.WriteFile(tplPath, tplBytes, 0o644)
	tplSHA := evidence.SHA256Bytes(tplBytes)
	bundlePath, _ := writeTestBundle(t, resRoot)
	rtPath, rtSHA := writeCanonicalJSONFile(t, filepath.Join(resRoot, "runtime.json"), map[string]any{
		"schema_version": int64(3), "definition": LocalRuntimeDefinition,
		"installation": map[string]any{
			"schema_version": int64(3), "definition": LocalInstallationDefinition,
			"family": family, "executable": exePath, "working_directory": workDir,
			"runtime_roots": []any{workDir}, "environment": map[string]any{},
		},
		"python": nil,
		"roots": []any{map[string]any{
			"path":    exePath,
			"entries": []any{map[string]any{"path": filepath.Base(exePath), "sha256": exeID.SHA256, "size": exeID.Size, "symlink": nil}},
		}},
		"unresolved_libraries": []any{},
	})
	extraPS := ""
	if psPath != "" {
		extraPS = fmt.Sprintf("polystrata_config_path = %s\npolystrata_config_sha256 = %s\n", quoteTOML(psPath), quoteTOML(psSHA))
	}
	candTOML := fmt.Sprintf(`schema_version = 3
definition = "local-engine-config.v1"
[device]
id = "DEV-%s"
client_position = "same_host_native"
[model]
display_name = "Fixture %s"
repo = "fixture/%s"
revision = "v1"
kind = %s
local_path = %s
packing = %s
template_path = %s
template_sha256 = %s
[engine]
adapter = "local_openai_v1"
family = %s
backend = "metal"
installation_path = %s
installation_sha256 = %s
%sstartup_args = %s
working_directory = %s
served_model = %s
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
`, strings.ToUpper(family), family, family, quoteTOML(modelKind), quoteTOML(modelPath), quoteTOML(packing), quoteTOML(tplPath), quoteTOML(tplSHA),
		quoteTOML(family), quoteTOML(rtPath), quoteTOML(rtSHA), extraPS, stringsJoinTOML(startupArgs), quoteTOML(workDir), quoteTOML(servedModel), quoteTOML(bundlePath))
	candPath := filepath.Join(resRoot, "candidate.toml")
	if err := os.WriteFile(candPath, []byte(candTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	return localCandidateFixture{candPath, rtPath, modelPath, tplPath, psPath, exePath, workDir}
}

func buildMLXCandidateFixture(t *testing.T, root string, startupArgs []string) localCandidateFixture {
	t.Helper()
	resRoot, err := resolvePath(root)
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(resRoot, "venv")
	exePath := makeExecutable(t, filepath.Join(workDir, "bin", "python3"), "#!/bin/sh\nexit 0\n")
	modelDir := filepath.Join(resRoot, "mlx-model")
	_ = os.MkdirAll(modelDir, 0o755)
	resolvedArgs := make([]string, len(startupArgs))
	for i, a := range startupArgs {
		resolvedArgs[i] = strings.ReplaceAll(a, "$MODEL", modelDir)
	}
	return writeLocalRuntimeAndCandidate(t, resRoot, "mlx-lm", exePath, workDir, "directory", modelDir, "4bit", "fixture-mlx", "", "", resolvedArgs)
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
	modelDir := filepath.Join(resRoot, "qwen4-pack")
	_ = os.MkdirAll(filepath.Join(modelDir, "pack"), 0o755)
	_ = os.WriteFile(filepath.Join(modelDir, "Qwen4-35B-A3B-Balanced.strata"), []byte("strata-experts"), 0o644)
	densePath, plePath, mtpPath := filepath.Join(modelDir, "dense.gguf"), filepath.Join(modelDir, "ple.gguf"), filepath.Join(modelDir, "mtp.gguf")
	for _, p := range []string{densePath, plePath, mtpPath} {
		_ = os.WriteFile(p, []byte("weights"), 0o644)
	}
	ggufPath := filepath.Join(modelDir, "qwen4-main.gguf")
	_ = os.WriteFile(ggufPath, buildSyntheticGGUF(t, 3, 8, []ggufKV{
		{key: "general.name", kind: 8, val: "Qwen4-35B-A3B"}, {key: "general.architecture", kind: 8, val: "qwen4exp"},
		{key: "qwen4exp.strata_experts", kind: 8, val: "Qwen4-35B-A3B-Balanced.strata"}, {key: "qwen4exp.strata_tier", kind: 8, val: "balanced"},
	}), 0o644)
	psPath, psSHA := writeCanonicalJSONFile(t, filepath.Join(resRoot, "strata-qwen4.json"), map[string]any{
		"arch": "qwen4exp_q4_lite", "model_name": "qwen4-35b-a3b-balanced", "exe": strataBin, "cwd": strataRoot,
		"args":      []any{"--model", ggufPath, "--native-dense-gguf", densePath, "--pack", filepath.Join(modelDir, "pack"), "--ple-gguf", plePath, "--max-context", "8192"},
		"qwen4_mtp": mtpPath,
	})
	return writeLocalRuntimeAndCandidate(t, resRoot, "strata", pyExe, strataRoot, "gguf", ggufPath, "q4_lite", "qwen4-35b-a3b-balanced", psPath, psSHA,
		[]string{serverPy, "--engine", "strata", "--config", psPath, "--host", "127.0.0.1", "--port", "48857"})
}
