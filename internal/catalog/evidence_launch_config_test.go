package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestImportEvidenceExtractsAndSanitizesLaunchConfig(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()
	nodeDir := filepath.Join(tmp, "matrix-node")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cliRunDir := filepath.Join(nodeDir, "runs", "cli-tuned")
	if err := os.MkdirAll(cliRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(cliRunDir, "inputs.json"), map[string]any{
		"documents": map[string]any{
			"config": map[string]any{"payload": map[string]any{
				"conditions": map[string]any{"context_size": 16384},
				"generation": map[string]any{"reasoning_mode": "on"},
				"engine": map[string]any{
					"family":  "llama-cpp",
					"adapter": "local_openai_v1",
					"backend": "metal",
					"startup_args": []string{
						"-m", "/Users/alice/models/qwen3-4b.gguf",
						"-c", "16384", "-ngl", "99", "-t", "8", "-fa", "on", "--cache-type-k", "q8_0",
						"--host", "127.0.0.1", "--port", "48857",
					},
					"tuning": map[string]any{
						"source":                 "llama_cpp_auto",
						"answer_class":           "exact",
						"mode":                   "thorough",
						"gain_pct":               18.5,
						"base_tps":               72.0,
						"tuned_tps":              85.32,
						"changed_args":           []string{"-fa", "--cache-type-k", "--api-key", "--port"},
						"changed_env":            []string{"GGML_METAL_FUSION", "OPENAI_API_KEY"},
						"changed_request_params": []string{"draft_len", "secret_token"},
					},
				},
			}},
			"bundle": map[string]any{"payload": map[string]any{"bundle_id": "zh-core-v3", "version": "3.1.0"}},
		},
	})

	strataRunDir := filepath.Join(nodeDir, "runs", "strata-tuned")
	if err := os.MkdirAll(strataRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	strataCfgPath := filepath.Join(strataRunDir, "strata-candidate.json")
	writeTestJSON(t, strataCfgPath, map[string]any{
		"exe": "component:strata-q4-lite",
		"args": []string{
			"--pack", "/Users/alice/pack",
			"--native", "/Users/alice/trunk.gguf",
			"--max-context", "32768",
			"--prefill", "8192",
			"--kv-grow",
		},
		"env": map[string]any{
			"STRATA_CUDA_GRAPHS": "1",
			"HF_TOKEN":           "hf_secret",
			"LOCAL_DIR":          "/Users/alice/private",
		},
		"sampling": map[string]any{
			"strata_tune": map[string]any{
				"draft_len":    4,
				"fast_path":    true,
				"secret_token": "leak",
			},
		},
		"inferyard_tuning": map[string]any{
			"source":              "strata_auto",
			"answer_class":        "placement",
			"mode":                "quick",
			"gain_pct":            22.4,
			"base_decode_tok_s":   50.0,
			"chosen_decode_tok_s": 61.2,
			"args":                map[string]any{"--kv-grow": true, "--prefill": 8192},
			"env":                 map[string]any{"STRATA_CUDA_GRAPHS": "1"},
			"per_request":         map[string]any{"draft_len": 4, "fast_path": true},
		},
	})
	writeTestJSON(t, filepath.Join(strataRunDir, "inputs.json"), map[string]any{
		"documents": map[string]any{
			"config": map[string]any{"payload": map[string]any{
				"conditions": map[string]any{"context_size": 32768},
				"generation": map[string]any{"reasoning_mode": "on"},
				"engine": map[string]any{
					"family":                 "strata",
					"adapter":                "local_openai_v1",
					"backend":                "metal",
					"polystrata_config_path": strataCfgPath,
					"startup_args":           []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", strataCfgPath},
				},
			}},
			"bundle": map[string]any{"payload": map[string]any{"bundle_id": "zh-core-v3", "version": "3.1.0"}},
		},
	})

	credRunDir := filepath.Join(nodeDir, "runs", "cred-only")
	if err := os.MkdirAll(credRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(credRunDir, "inputs.json"), map[string]any{
		"documents": map[string]any{
			"config": map[string]any{"payload": map[string]any{
				"generation": map[string]any{"reasoning_mode": "off"},
				"engine": map[string]any{
					"family":       "llama-cpp",
					"backend":      "metal",
					"startup_args": []string{"--api-key", "sk-secret123"},
				},
			}},
			"bundle": map[string]any{"payload": map[string]any{"bundle_id": "zh-core-v3", "version": "3.1.0"}},
		},
	})

	summaryPath := filepath.Join(nodeDir, "matrix-summary.json")
	writeTestJSON(t, summaryPath, map[string]any{
		"run_id": "lc-import-01", "node": "Apple M4 Max", "suite": "zh-core",
		"trials": []any{
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "backend": "metal",
				"status": "done", "passed": 100, "total": 120, "decode_tps": 85.32, "peak_rss_bytes": 4 * GiB,
				"run_path": cliRunDir,
			},
			map[string]any{
				"model": "model-qwen4-35b-a3b-ud-iq4xs", "engine_family": "strata", "backend": "metal",
				"status": "done", "passed": 118, "total": 120, "decode_tps": 61.2, "peak_rss_bytes": 18 * GiB,
				"run_path": strataRunDir,
			},
			map[string]any{
				"model": "model-smollm2-135m", "engine_family": "llama-cpp", "backend": "metal",
				"status": "done", "passed": 60, "total": 120, "decode_tps": 200.0, "peak_rss_bytes": 512 * (1 << 20),
				"run_path": credRunDir,
			},
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "mlx-lm", "backend": "metal",
				"reasoning_mode": "off", "status": "done", "passed": 98, "total": 120, "decode_tps": 95.0, "peak_rss_bytes": 4 * GiB,
				"launch_config": map[string]any{
					"command":      []string{"/Users/alice/bin/mlx_lm.server", "--model", "/Users/alice/m", "--kv-bits", "8"},
					"startup_args": []string{"--kv-bits", "8", "--api-key", "sk-secret", "--port", "8080"},
					"context_size": 8192,
					"tuning": map[string]any{
						"source":       "mlx_lm_auto",
						"answer_class": "quality",
						"mode":         "quick",
						"gain_pct":     14.2,
						"base_tps":     83.2,
						"tuned_tps":    95.0,
						"changed_args": []string{"--kv-bits", "--api-key", "--port"},
					},
				},
			},
		},
	})

	goModels := copyRepoCatalogToTemp(t, repoModelsDir, filepath.Join(tmp, "go"))
	fixedNow := func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }
	res, err := ImportEvidence(summaryPath, ImportEvidenceOptions{ModelsDir: goModels, Now: fixedNow})
	if err != nil || len(res.Rejected) != 0 || len(res.Imported) != 4 {
		t.Fatalf("ImportEvidence: res=%+v err=%v", res, err)
	}

	if ver, err := VerifyModelsDir(goModels); err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir: err=%v errors=%v", err, ver.Errors)
	}
	built, err := BuildCatalogBundle(goModels, BuildBundleOptions{})
	if err != nil {
		t.Fatalf("BuildCatalogBundle: %v", err)
	}
	_, evMap, err := ParseBundle(built.Raw)
	if err != nil {
		t.Fatalf("ParseBundle: %v", err)
	}

	var gotLlama, gotMLX *RawEvidence
	for i := range evMap["model-qwen3-4b-q4km"] {
		ev := &evMap["model-qwen3-4b-q4km"][i]
		if ev.Engine == "llama-cpp" {
			gotLlama = ev
		} else if ev.Engine == "mlx-lm" {
			gotMLX = ev
		}
	}
	if gotLlama == nil || gotLlama.LaunchConfig == nil || gotLlama.LaunchConfig.Tuning == nil {
		t.Fatalf("missing llama-cpp launch_config: %+v", gotLlama)
	}
	if gotLlama.LaunchConfig.GPULayers == nil || *gotLlama.LaunchConfig.GPULayers != 99 ||
		gotLlama.LaunchConfig.Threads == nil || *gotLlama.LaunchConfig.Threads != 8 ||
		!slices.Equal(gotLlama.LaunchConfig.StartupArgs, []string{"-fa", "on", "--cache-type-k", "q8_0"}) {
		t.Fatalf("unexpected llama-cpp launch_config fields: %+v", gotLlama.LaunchConfig)
	}
	lt := gotLlama.LaunchConfig.Tuning
	if lt.Source != "llama_cpp_auto" || lt.BaseTPS == nil || *lt.BaseTPS != 72.0 || lt.TunedTPS == nil || *lt.TunedTPS != 85.32 ||
		!slices.Equal(lt.ChangedArgs, []string{"-fa", "--cache-type-k"}) ||
		!slices.Equal(lt.ChangedEnv, []string{"GGML_METAL_FUSION"}) ||
		!slices.Equal(lt.ChangedRequestParams, []string{"draft_len"}) {
		t.Fatalf("unexpected llama-cpp launch_config.tuning: %+v", lt)
	}

	if gotMLX == nil || gotMLX.LaunchConfig == nil || gotMLX.LaunchConfig.Tuning == nil {
		t.Fatalf("missing explicit mlx-lm launch_config: %+v", gotMLX)
	}
	if !slices.Equal(gotMLX.LaunchConfig.Command, []string{"mlx_lm.server", "--model", "<model>", "--kv-bits", "8"}) ||
		!slices.Equal(gotMLX.LaunchConfig.StartupArgs, []string{"--kv-bits", "8"}) ||
		!slices.Equal(gotMLX.LaunchConfig.Tuning.ChangedArgs, []string{"--kv-bits"}) {
		t.Fatalf("explicit mlx-lm launch_config not sanitized properly: %+v", gotMLX.LaunchConfig)
	}

	strataEntries := evMap["model-qwen4-35b-a3b-ud-iq4xs"]
	if len(strataEntries) != 1 || strataEntries[0].LaunchConfig == nil || strataEntries[0].LaunchConfig.Tuning == nil {
		t.Fatalf("missing strata launch_config: %+v", strataEntries)
	}
	slc := strataEntries[0].LaunchConfig
	if !slices.Equal(slc.StartupArgs, []string{"--prefill", "8192", "--kv-grow"}) ||
		len(slc.Env) != 1 || slc.Env["STRATA_CUDA_GRAPHS"] != "1" ||
		len(slc.RequestParams) != 2 || slc.RequestParams["fast_path"] != true ||
		slc.Tuning.BaseTPS == nil || *slc.Tuning.BaseTPS != 50.0 ||
		slc.Tuning.TunedTPS == nil || *slc.Tuning.TunedTPS != 61.2 ||
		!slices.Equal(slc.Tuning.ChangedArgs, []string{"--kv-grow", "--prefill"}) ||
		!slices.Equal(slc.Tuning.ChangedEnv, []string{"STRATA_CUDA_GRAPHS"}) ||
		!slices.Equal(slc.Tuning.ChangedRequestParams, []string{"draft_len", "fast_path"}) {
		t.Fatalf("unexpected strata launch_config: %+v tuning=%+v", slc, slc.Tuning)
	}

	rawSmol, _ := os.ReadFile(filepath.Join(goModels, "evidence", "model-smollm2-135m.json"))
	smolDoc, _ := decodeJSONObjectUseNumber(rawSmol)
	if _, hasLC := mapSlice(smolDoc["entries"])[0]["launch_config"]; hasLC {
		t.Fatalf("expected credential-only trial to omit launch_config, got %s", string(rawSmol))
	}
}

func TestImportEvidenceStudioRunExtractsLaunchConfigAndRejectsDirtySchema(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "studio-splash")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(runDir, "inputs.json"), map[string]any{
		"documents": map[string]any{
			"config": map[string]any{"payload": map[string]any{
				"conditions": map[string]any{"context_size": 8192},
				"generation": map[string]any{"reasoning_mode": "on"},
				"engine": map[string]any{
					"adapter": "local_openai_v1", "backend": "metal", "family": "splash",
					"startup_args": []string{"serve", "--model", "local/qwen", "--model-dir", "/tmp/m.gguf", "--max-context", "8192", "--kv-format", "bf16", "--disable-ane"},
					"tuning": map[string]any{
						"source": "splash_auto", "answer_class": "placement", "mode": "quick",
						"gain_pct": 16.0, "base_tps": 187.5, "tuned_tps": 217.5,
						"changed_args": []string{"--disable-ane", "--kv-format"},
					},
				},
			}},
			"bundle": map[string]any{"payload": map[string]any{"bundle_id": "zh-core-v3", "version": "3.1.0"}},
		},
	})
	studioPath := filepath.Join(tmp, "studio.json")
	writeTestJSON(t, studioPath, map[string]any{
		"runs": []any{map[string]any{
			"source": map[string]any{"run_id": "splash-lc-01", "path": runDir},
			"model":  "Qwen4-35B-A3B", "context_size": 8192,
			"facets": map[string]any{"bundle_label": "zh-core-v3 · 3.1.0"},
			"profile": map[string]any{
				"title":   "Qwen4-35B-A3B",
				"engine":  map[string]any{"family": "splash", "adapter": "local_openai_v1", "backend": "metal"},
				"machine": map[string]any{"cpu": "Apple M5 Pro", "gpu": "Apple M5 Pro", "memory_total_bytes": int64(68719476736)},
			},
			"dashboard": map[string]any{
				"quality":                map[string]any{"numerator": 118, "denominator": 120, "complete": true},
				"throughput":             map[string]any{"decode_tokens_per_second": 217.5},
				"sampled_peak_rss_bytes": 3490283520,
			},
		}},
	})
	goModels := copyRepoCatalogToTemp(t, repoModelsDir, filepath.Join(tmp, "go"))
	res, err := ImportEvidence(studioPath, ImportEvidenceOptions{ModelsDir: goModels, ArtifactID: "model-qwen4-35b-a3b-ud-iq4xs"})
	if err != nil || len(res.Imported) != 1 || len(res.Rejected) != 0 {
		t.Fatalf("ImportEvidence(studio): res=%+v err=%v", res, err)
	}
	if ver, err := VerifyModelsDir(goModels); err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir: err=%v errors=%v", err, ver.Errors)
	}
	rawImported, _ := os.ReadFile(filepath.Join(goModels, "evidence", "model-qwen4-35b-a3b-ud-iq4xs.json"))
	importedDoc, _ := decodeJSONObjectUseNumber(rawImported)
	if len(mapSlice(importedDoc["entries"])) != 1 {
		t.Fatalf("expected one imported entry, got %s", string(rawImported))
	}
	importedEntry := mapSlice(importedDoc["entries"])[0]
	if got := asString(importedEntry["hardware_label"]); got != "Apple M5 Pro 64GB" {
		t.Fatalf("hardware_label = %q, want Apple M5 Pro 64GB", got)
	}
	importedTune := asMap(asMap(importedEntry["launch_config"])["tuning"])
	if asString(importedTune["source"]) != "splash_auto" || asString(importedTune["answer_class"]) != "placement" ||
		fmt.Sprint(importedTune["base_tps"]) != "187.5" || fmt.Sprint(importedTune["tuned_tps"]) != "217.5" {
		t.Fatalf("unexpected imported studio tuning provenance: %#v", importedTune)
	}

	catDoc, _, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID
	for name, badLC := range map[string]any{
		"secret_changed_arg": map[string]any{"tuning": map[string]any{"source": "llama_cpp_auto", "changed_args": []string{"--api-key"}}},
		"port_changed_arg":   map[string]any{"tuning": map[string]any{"source": "llama_cpp_auto", "changed_args": []string{"--port"}}},
		"zero_base_tps":      map[string]any{"tuning": map[string]any{"source": "llama_cpp_auto", "base_tps": 0}},
		"secret_env":         map[string]any{"env": map[string]string{"OPENAI_API_KEY": "abc"}},
		"cred_cmd_flag":      map[string]any{"command": []string{"vllm", "serve", "<model>", "--hf_token", "tok"}},
		"template_arg_flag":  map[string]any{"startup_args": []string{"--chat-template", "templates/local.jinja"}},
		"jinja_path_arg":     map[string]any{"startup_args": []string{"templates/local.jinja"}},
	} {
		raw, _ := json.Marshal(map[string]any{
			"catalog": catDoc,
			"evidence": map[string]any{artID: []any{map[string]any{
				"engine": "llama-cpp", "backends": []string{"metal"}, "suite": "zh-core",
				"bundle_version": "3.1.0", "scorer_version": "phase2.v3", "passed": 100, "total": 120,
				"pass_rate": 0.8333, "speed_tps": 80.0, "speed_metric": "decode_tps",
				"peak_mem_bytes": 1024, "hardware_label": "Apple M4", "launch_config": badLC,
			}}},
		})
		if _, _, err := ParseBundle(raw); err == nil {
			t.Errorf("ParseBundle(%s) succeeded, want validation error", name)
		}
	}

	san := sanitizeRawEvidenceLaunchConfig(map[string]any{
		"command":      []string{"vllm", "serve", "<model>", "--hf_token", "SECRET_VAL", "--chat-template", "templates/local.jinja", "--serve-record", "/tmp/serve.json", "-md", "/tmp/draft.gguf", "--ple", "/tmp/ple.gguf", "--enable-chunked-prefill"},
		"startup_args": []string{"--hf_token", "SECRET_VAL", "--chat-template", "templates/local.jinja", "--serve-record", "/tmp/serve.json", "-md", "/tmp/draft.gguf", "--ple", "/tmp/ple.gguf", "--enable-chunked-prefill"},
	})
	if san == nil ||
		!slices.Equal(san.Command, []string{"vllm", "serve", "<model>", "--enable-chunked-prefill"}) ||
		!slices.Equal(san.StartupArgs, []string{"--enable-chunked-prefill"}) {
		t.Fatalf("credential/template sanitization leaked tokens: %+v", san)
	}

	credValues := []string{
		"sk-live-secret123",
		"hf_abc123def456",
		"ghp_1234567890abcdef",
		"gho_1234567890abcdef",
		"ghu_1234567890abcdef",
		"ghs_1234567890abcdef",
		"ghr_1234567890abcdef",
		"github_pat_11ABCDEF123",
		"ms-abcdef123456",
		"sb_publishable_abc123",
		"sb_secret_xyz987",
		"tskey-auth-k123456789",
		"AKIAIOSFODNN7EXAMPLE",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig",
	}
	for _, tok := range credValues {
		if !evIsCredToken(tok) || !evIsCredToken("--custom="+tok) {
			t.Errorf("evIsCredToken failed to detect %q", tok)
		}
		sanCred := sanitizeRawEvidenceLaunchConfig(map[string]any{
			"command":        []string{"llama-server", "--extra", tok, "--opt=" + tok, "-fa", "on"},
			"startup_args":   []string{tok, "--opt=" + tok, "-fa", "on"},
			"env":            map[string]any{"GGML_METAL_FUSION": tok, "STRATA_CUDA_GRAPHS": "1"},
			"request_params": map[string]any{"draft_len": tok, "fast_path": true},
		})
		if sanCred == nil ||
			!slices.Equal(sanCred.Command, []string{"llama-server", "--extra", "-fa", "on"}) ||
			!slices.Equal(sanCred.StartupArgs, []string{"-fa", "on"}) ||
			len(sanCred.Env) != 1 || sanCred.Env["STRATA_CUDA_GRAPHS"] != "1" ||
			len(sanCred.RequestParams) != 1 || sanCred.RequestParams["fast_path"] != true {
			t.Fatalf("sanitizeRawEvidenceLaunchConfig leaked %q: %+v", tok, sanCred)
		}
		rawBad, _ := json.Marshal(map[string]any{
			"catalog": catDoc,
			"evidence": map[string]any{artID: []any{map[string]any{
				"engine": "llama-cpp", "backends": []string{"metal"}, "suite": "zh-core",
				"bundle_version": "3.1.0", "scorer_version": "phase2.v3", "passed": 100, "total": 120,
				"pass_rate": 0.8333, "speed_tps": 80.0, "speed_metric": "decode_tps",
				"peak_mem_bytes": 1024, "hardware_label": "Apple M4",
				"launch_config": map[string]any{"startup_args": []string{"--opt=" + tok}},
			}}},
		})
		if _, _, err := ParseBundle(rawBad); err == nil {
			t.Errorf("ParseBundle accepted credential value %q", tok)
		}
	}
}

func TestEvidenceLaunchConfigAlignmentPathsFlagsNInferAndTokenizer(t *testing.T) {
	for _, p := range []string{"./local.gguf", "../parent.bin", "weights.ninfer", "./rel-arg", "../other"} {
		if !evLooksLikeLocalPath(p) {
			t.Errorf("evLooksLikeLocalPath(%q) = false, want true", p)
		}
	}
	san := sanitizeRawEvidenceLaunchConfig(map[string]any{
		"command":      []string{"llama-server", "-h", "127.0.0.1", "-h=0.0.0.0", "./rel.bin", "../parent", "model.ninfer", "-fa", "on"},
		"startup_args": []string{"-h", "127.0.0.1", "-h=0.0.0.0", "./rel.bin", "../parent", "model.ninfer", "-fa", "on"},
		"env": map[string]any{
			"TOKENIZERS_PARALLELISM": "false",
			"TOKENIZER_MODE":         "auto",
			"TOKENIZER_API_KEY":      "not-allowed",
			"HF_TOKEN":               "blocked",
		},
		"request_params": map[string]any{
			"tokenizer_mode":   "auto",
			"tokenizer_secret": "nope",
		},
		"tuning": map[string]any{
			"source":                 "llama_cpp_auto",
			"changed_args":           []string{"-h", "-fa", "--tokenizer-mode"},
			"changed_env":            []string{"TOKENIZERS_PARALLELISM", "TOKENIZER_API_KEY"},
			"changed_request_params": []string{"tokenizer_mode", "tokenizer_secret"},
		},
	})
	if san == nil {
		t.Fatal("expected sanitized config")
	}
	if !slices.Equal(san.StartupArgs, []string{"-fa", "on"}) {
		t.Fatalf("unexpected StartupArgs: %v", san.StartupArgs)
	}
	if len(san.Env) != 2 || san.Env["TOKENIZERS_PARALLELISM"] != "false" || san.Env["TOKENIZER_MODE"] != "auto" {
		t.Fatalf("TOKENIZER env exemption mismatch: %+v", san.Env)
	}
	if len(san.RequestParams) != 1 || san.RequestParams["tokenizer_mode"] != "auto" {
		t.Fatalf("TOKENIZER request_params exemption mismatch: %+v", san.RequestParams)
	}
	if san.Tuning == nil || !slices.Equal(san.Tuning.ChangedArgs, []string{"-fa", "--tokenizer-mode"}) ||
		!slices.Equal(san.Tuning.ChangedEnv, []string{"TOKENIZERS_PARALLELISM"}) ||
		!slices.Equal(san.Tuning.ChangedRequestParams, []string{"tokenizer_mode"}) {
		t.Fatalf("unexpected tuning sanitization: %+v", san.Tuning)
	}

	var errs errList
	validateEvidenceLaunchConfigSemantics("lc", map[string]any{
		"startup_args": []string{"-h", "127.0.0.1", "./rel", "model.ninfer"},
		"env":          map[string]any{"TOKENIZERS_PARALLELISM": "false", "TOKENIZER_API_KEY": "x"},
		"tuning":       map[string]any{"changed_args": []string{"-h"}, "changed_env": []string{"TOKENIZERS_PARALLELISM"}},
	}, &errs)
	if len(errs) < 5 {
		t.Fatalf("expected validation errors for -h, ./rel, model.ninfer, TOKENIZER_API_KEY, tuning -h, got %v", errs)
	}
	for _, e := range errs {
		if slices.Contains([]string{"lc.env.TOKENIZERS_PARALLELISM", "lc.tuning.changed_env[0]"}, e) {
			t.Fatalf("TOKENIZERS_PARALLELISM falsely flagged: %v", errs)
		}
	}
}
