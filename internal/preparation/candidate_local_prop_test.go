package preparation

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
)

func TestPropCandidateLocalModelKindAndPackingSupportsNinfer(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "c_"+strconv.Itoa(seq))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		stem := rapid.StringMatching(`[a-zA-Z0-9_-]{1,12}`).Draw(rt, "stem")
		ext := rapid.SampledFrom([]string{
			".gguf", ".GGUF", ".strata", ".STRATA", ".ninfer", ".NINFER", ".bin", ".txt", ".json",
		}).Draw(rt, "ext")
		isDirEntry := rapid.Bool().Draw(rt, "isDir")

		modelPath := filepath.Join(caseDir, stem+ext)
		if isDirEntry {
			if err := os.MkdirAll(modelPath, 0o755); err != nil {
				rt.Fatalf("mkdir model dir: %v", err)
			}
		} else {
			if err := os.WriteFile(modelPath, []byte("stub"), 0o644); err != nil {
				rt.Fatalf("write model file: %v", err)
			}
		}

		kind, err := candModelKind(modelPath)
		lowerExt := strings.ToLower(ext)
		var wantKind, wantPacking string
		if isDirEntry {
			wantKind, wantPacking = "directory", "directory"
		} else {
			switch lowerExt {
			case ".gguf":
				wantKind, wantPacking = "gguf", "GGUF"
			case ".strata":
				wantKind, wantPacking = "strata", "Strata"
			case ".ninfer":
				wantKind, wantPacking = "ninfer", "NInfer"
			}
		}

		if wantKind == "" {
			if err == nil {
				rt.Fatalf("candModelKind(%q) = %q, want error for unknown extension", modelPath, kind)
			}
			return
		}
		if err != nil || kind != wantKind {
			rt.Fatalf("candModelKind(%q) = (%q, %v), want (%q, nil)", modelPath, kind, err, wantKind)
		}

		var family, backend, exeName string
		var args []string
		var psCfgPath, psCfgSHA string
		switch wantKind {
		case "gguf":
			family, backend, exeName = "llama-cpp", "cpu", "llama-server"
			args = []string{"-m", modelPath, "-c", "4096", "--host", "127.0.0.1", "--port", "8080"}
		case "strata":
			family, backend, exeName = "strata", "cpu", "python3"
			psCfgPath = filepath.Join(caseDir, "strata-model.json")
			if err := os.WriteFile(psCfgPath, []byte(`{}`), 0o644); err != nil {
				rt.Fatalf("write strata cfg: %v", err)
			}
			psCfgSHA = evidence.SHA256Bytes([]byte(`{}`))
			args = []string{filepath.Join(caseDir, "server.py"), "--config", psCfgPath}
		case "ninfer":
			family = "ninfer"
			backend = rapid.SampledFrom([]string{"cpu", "cuda"}).Draw(rt, "ninferBackend")
			exeName = "ninfer-serve"
			args = []string{modelPath, "--max-context", "4096", "--model-id", "nf", "--host", "127.0.0.1", "--port", "8080"}
		case "directory":
			family, backend, exeName = "vllm", "cpu", "python3"
			args = []string{"-m", "vllm.entrypoints.openai.api_server", "--model", modelPath, "--max-model-len", "4096"}
		}

		instMap := map[string]any{
			"schema_version":    int64(SchemaVersion),
			"definition":        "local-engine-installation.v1",
			"family":            family,
			"executable":        filepath.Join(caseDir, exeName),
			"working_directory": caseDir,
			"runtime_roots":     []any{caseDir},
			"environment":       map[string]any{},
		}
		bctx := &candBatchContext{
			family:       family,
			system:       "Linux",
			results:      filepath.Join(caseDir, "results"),
			port:         8080,
			environment:  map[string]any{},
			installation: instMap,
			runtime:      map[string]any{"installation": instMap},
		}
		target := candBundleTarget{
			resolvedPath: filepath.Join(caseDir, "bundle.json"),
			bundle:       map[string]any{"version": "1"},
			out:          filepath.Join(caseDir, "out"),
		}
		spec := candPreparedLaunch{
			model:             modelPath,
			args:              args,
			cwd:               caseDir,
			context:           4096,
			served:            "test-model",
			backend:           backend,
			polystrataCfgPath: psCfgPath,
			polystrataCfgSHA:  psCfgSHA,
		}
		cfg, _, _, bErr := candBuildLocalConfig(bctx, target, spec, "Test Model", evidence.SHA256Bytes([]byte("tmpl")))
		if bErr != nil {
			rt.Fatalf("candBuildLocalConfig(kind=%s) failed: %v", wantKind, bErr)
		}
		modelSec := cfg["model"].(map[string]any)
		if modelSec["kind"] != wantKind || modelSec["packing"] != wantPacking {
			rt.Fatalf("model section mismatch: got kind=%v packing=%v, want kind=%q packing=%q",
				modelSec["kind"], modelSec["packing"], wantKind, wantPacking)
		}
	})
}

func TestPropLlamaCppBackendInferenceNGLAndBundledFallback(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	noGPUOpts := CreateCandidateOptions{
		DarwinNoMetal: BoolPtr(false),
		NVIDIAProbe:   func(context.Context) map[string]any { return map[string]any{"status": "unavailable"} },
		AMDProbe:      func(context.Context, string) map[string]any { return map[string]any{"status": "unavailable"} },
	}

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		exeDir := filepath.Join(baseTmp, "bin_"+strconv.Itoa(seq))
		if err := os.MkdirAll(exeDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		sys := rapid.SampledFrom([]string{"Darwin", "Linux", "Windows"}).Draw(rt, "system")
		exeName := "llama-server"
		if sys == "Windows" {
			exeName = "llama-server.exe"
		}
		exePath := filepath.Join(exeDir, exeName)
		if err := os.WriteFile(exePath, []byte("bin"), 0o755); err != nil {
			rt.Fatalf("write exe: %v", err)
		}

		hasCUDA := rapid.Bool().Draw(rt, "hasCUDA")
		hasHIP := rapid.Bool().Draw(rt, "hasHIP")
		hasVulkan := rapid.Bool().Draw(rt, "hasVulkan")
		hasMetal := rapid.Bool().Draw(rt, "hasMetal")
		switch sys {
		case "Windows":
			if hasCUDA {
				_ = os.WriteFile(filepath.Join(exeDir, "ggml-cuda.dll"), []byte("x"), 0o644)
			}
			if hasHIP {
				_ = os.WriteFile(filepath.Join(exeDir, "ggml-hip.dll"), []byte("x"), 0o644)
			}
			if hasVulkan {
				_ = os.WriteFile(filepath.Join(exeDir, "ggml-vulkan.dll"), []byte("x"), 0o644)
			}
		case "Linux":
			if hasCUDA {
				_ = os.WriteFile(filepath.Join(exeDir, "libggml-cuda.so"), []byte("x"), 0o644)
			}
			if hasHIP {
				_ = os.WriteFile(filepath.Join(exeDir, "libggml-hip.so.1"), []byte("x"), 0o644)
			}
			if hasVulkan {
				_ = os.WriteFile(filepath.Join(exeDir, "libggml-vulkan.so"), []byte("x"), 0o644)
			}
		case "Darwin":
			if hasMetal {
				_ = os.WriteFile(filepath.Join(exeDir, "libggml-metal.dylib"), []byte("x"), 0o644)
			}
			if hasVulkan {
				_ = os.WriteFile(filepath.Join(exeDir, "libggml-cpu.dylib"), []byte("x"), 0o644)
			}
		}

		nglKind := rapid.SampledFrom([]string{"omitted", "zero", "none", "positive"}).Draw(rt, "nglKind")
		flagName := rapid.SampledFrom([]string{"-ngl", "--gpu-layers", "--n-gpu-layers"}).Draw(rt, "flagName")
		useInline := rapid.Bool().Draw(rt, "useInline")

		args := []string{"-m", "/tmp/model.gguf", "-c", "4096"}
		var wantNGL string
		wantHasNGL := false
		switch nglKind {
		case "zero":
			wantNGL = rapid.SampledFrom([]string{"0", " 0 "}).Draw(rt, "zeroVal")
			wantHasNGL = true
		case "none":
			wantNGL = rapid.SampledFrom([]string{"none", "NONE", " None "}).Draw(rt, "noneVal")
			wantHasNGL = true
		case "positive":
			wantNGL = strconv.Itoa(rapid.IntRange(1, 999).Draw(rt, "posVal"))
			wantHasNGL = true
		}
		if wantHasNGL {
			if useInline {
				args = append(args, flagName+"="+wantNGL)
			} else {
				args = append(args, flagName, wantNGL)
			}
		}

		gotVal, gotFound := startupOptionValue(args, []string{"-ngl", "--gpu-layers", "--n-gpu-layers"})
		if gotFound != wantHasNGL || gotVal != wantNGL {
			rt.Fatalf("startupOptionValue(%v) = (%q, %v), want (%q, %v)", args, gotVal, gotFound, wantNGL, wantHasNGL)
		}

		gotBackend := candInferLlamaCppBackend(context.Background(), args, sys, exePath, noGPUOpts)
		switch {
		case nglKind == "zero" || nglKind == "none":
			if gotBackend != "cpu" {
				rt.Fatalf("expected cpu for ngl=%q on %s, got %q", wantNGL, sys, gotBackend)
			}
		case sys != "Darwin" && nglKind == "omitted":
			if gotBackend != "cpu" {
				rt.Fatalf("expected cpu for omitted -ngl on %s, got %q", sys, gotBackend)
			}
		case sys != "Darwin" && nglKind == "positive":
			wantBackend := "cpu"
			if hasCUDA && !hasHIP {
				wantBackend = "cuda"
			} else if hasHIP && !hasCUDA {
				wantBackend = "hip"
			}
			if gotBackend != wantBackend {
				rt.Fatalf("non-Darwin positive ngl=%s (cuda=%v hip=%v): got %q, want %q",
					wantNGL, hasCUDA, hasHIP, gotBackend, wantBackend)
			}
		case sys == "Darwin":
			wantBackend := "metal"
			if !hasMetal && hasVulkan {
				wantBackend = "cpu"
			}
			if gotBackend != wantBackend {
				rt.Fatalf("Darwin ngl=%s (metal=%v cpuLib=%v): got %q, want %q",
					nglKind, hasMetal, hasVulkan, gotBackend, wantBackend)
			}
		}
	})
}

func TestPropLinuxEnvironmentAdmissionRequiredFieldsSubset(t *testing.T) {
	baseTmp := t.TempDir()
	modelPath := filepath.Join(baseTmp, "model.gguf")
	if err := os.WriteFile(modelPath, []byte("stub"), 0o644); err != nil {
		t.Fatalf("write model: %v", err)
	}
	tmplSHA := evidence.SHA256Bytes([]byte("tmpl"))
	instMap := map[string]any{
		"schema_version":    int64(SchemaVersion),
		"definition":        "local-engine-installation.v1",
		"family":            "llama-cpp",
		"executable":        filepath.Join(baseTmp, "llama-server"),
		"working_directory": baseTmp,
		"runtime_roots":     []any{baseTmp},
		"environment":       map[string]any{},
	}
	target := candBundleTarget{
		resolvedPath: filepath.Join(baseTmp, "bundle.json"),
		bundle:       map[string]any{"version": "1"},
		out:          filepath.Join(baseTmp, "out"),
	}
	spec := candPreparedLaunch{
		model:   modelPath,
		args:    []string{"-m", modelPath, "-c", "4096", "--host", "127.0.0.1", "--port", "8080"},
		cwd:     baseTmp,
		context: 4096,
		served:  "test-model",
		backend: "cpu",
	}

	rapid.Check(t, func(rt *rapid.T) {
		sys := rapid.SampledFrom([]string{"Linux", "Darwin", "Windows"}).Draw(rt, "system")
		env := map[string]any{}

		var wantFields []any
		acState := rapid.SampledFrom([]string{"missing", "nil", "string", "true", "false"}).Draw(rt, "acState")
		switch acState {
		case "nil":
			env["ac_online"] = nil
		case "string":
			env["ac_online"] = "true"
		case "true":
			env["ac_online"] = true
			wantFields = append(wantFields, "ac_online")
		case "false":
			env["ac_online"] = false
			wantFields = append(wantFields, "ac_online")
		}

		for _, k := range []string{"profile", "governor", "epp"} {
			st := rapid.SampledFrom([]string{"missing", "nil", "empty", "int", "valid"}).Draw(rt, "state_"+k)
			switch st {
			case "nil":
				env[k] = nil
			case "empty":
				env[k] = ""
			case "int":
				env[k] = 42
			case "valid":
				env[k] = rapid.StringMatching(`[a-z_]{2,12}`).Draw(rt, "val_"+k)
				wantFields = append(wantFields, k)
			}
		}

		bctx := &candBatchContext{
			family:       "llama-cpp",
			system:       sys,
			results:      filepath.Join(baseTmp, "results"),
			port:         8080,
			environment:  env,
			installation: instMap,
			runtime:      map[string]any{"installation": instMap},
		}
		cfg, _, _, err := candBuildLocalConfig(bctx, target, spec, "Test Model", tmplSHA)
		if err != nil {
			rt.Fatalf("candBuildLocalConfig(sys=%s, env=%+v): %v", sys, env, err)
		}
		cond := cfg["conditions"].(map[string]any)
		got, _ := cond["environment_admission"].(map[string]any)

		if sys != "Linux" {
			if got != nil {
				rt.Fatalf("non-Linux (%s) must not set environment_admission, got %+v", sys, got)
			}
			return
		}
		if len(wantFields) == 4 {
			if got != nil {
				rt.Fatalf("all 4 fields observed on Linux must omit environment_admission, got %+v", got)
			}
			return
		}
		if got == nil {
			rt.Fatalf("partial Linux env (observed=%v) omitted environment_admission, want environment-admission.v2", wantFields)
		}
		if got["definition"] != "environment-admission.v2" {
			rt.Fatalf("definition = %v, want environment-admission.v2", got["definition"])
		}
		gotFields, ok := got["required_fields"].([]any)
		if !ok || !slices.Equal(gotFields, wantFields) {
			rt.Fatalf("required_fields = %v, want %v", got["required_fields"], wantFields)
		}
	})
}

func TestPropBundleTimeoutDefaultsAndReasoningSVG(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nCases := rapid.IntRange(0, 8).Draw(rt, "nCases")
		cases := make([]any, 0, nCases)
		wantSVG := false
		for i := 0; i < nCases; i++ {
			kind := rapid.SampledFrom([]string{"svg", "code", "qa", "math", "nonmap"}).Draw(rt, "cat_"+strconv.Itoa(i))
			if kind == "nonmap" {
				cases = append(cases, "not-a-case")
				continue
			}
			if kind == "svg" {
				wantSVG = true
			}
			cases = append(cases, map[string]any{"category": kind})
		}
		bundle := map[string]any{"cases": cases}
		if nCases == 0 && rapid.Bool().Draw(rt, "omitCasesKey") {
			bundle = map[string]any{}
		}
		mode := rapid.SampledFrom([]string{"on", "off", "auto", ""}).Draw(rt, "resolvedMode")

		if gotSVG := candBundleHasSVG(bundle); gotSVG != wantSVG {
			rt.Fatalf("candBundleHasSVG = %v, want %v (bundle=%+v)", gotSVG, wantSVG, bundle)
		}
		timeout := candDefaultBundleTimeoutSeconds(bundle, mode)
		if timeout < 600 || timeout <= 180 {
			rt.Fatalf("timeout %d must be >= 600 and strictly > 180", timeout)
		}
		wantTimeout := 600
		if mode == "on" && wantSVG {
			wantTimeout = 1200
		}
		if timeout != wantTimeout {
			rt.Fatalf("candDefaultBundleTimeoutSeconds(svg=%v, mode=%q) = %d, want %d", wantSVG, mode, timeout, wantTimeout)
		}
	})
}
