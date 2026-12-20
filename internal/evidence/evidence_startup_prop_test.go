package evidence

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/enginekit/flagparse"
	"pgregory.net/rapid"
)

// TestPropLlamaStartupLogIsolatesTargetFromDraftModel covers INF-CORE-3411e069-01.
func TestPropLlamaStartupLogIsolatesTargetFromDraftModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tCtx := rapid.IntRange(2048, 131072).Draw(rt, "t_ctx")
		tBatch := rapid.IntRange(128, 4096).Draw(rt, "t_batch")
		tUbatch := rapid.IntRange(64, 1024).Draw(rt, "t_ubatch")
		tFlash := rapid.SampledFrom([]string{"on", "off", "1", "0", "true", "false"}).Draw(rt, "t_flash")
		tTypeK := rapid.SampledFrom([]string{"f16", "q8_0", "q4_0", "bf16"}).Draw(rt, "t_type_k")
		tTypeV := rapid.SampledFrom([]string{"f16", "q8_0", "q4_0", "bf16"}).Draw(rt, "t_type_v")
		tTotal := rapid.IntRange(20, 80).Draw(rt, "t_total_layers")
		tOff := rapid.IntRange(0, tTotal).Draw(rt, "t_off_layers")

		dCtx := tCtx + rapid.IntRange(1, 5000).Draw(rt, "d_ctx_delta")
		dBatch := tBatch + rapid.IntRange(1, 500).Draw(rt, "d_batch_delta")
		dUbatch := tUbatch + rapid.IntRange(1, 200).Draw(rt, "d_ubatch_delta")
		dFlash := "off"
		if flagparse.NormalizeBoolToggle(tFlash) == "off" {
			dFlash = "on"
		}
		dTypeK := "q4_1"
		dTypeV := "q5_0"
		dOff := rapid.IntRange(0, 12).Draw(rt, "d_off")
		dTotal := 12
		slots := rapid.IntRange(1, 8).Draw(rt, "n_slots")
		draftBase := "draft-" + rapid.StringMatching(`[a-z0-9_-]{3,10}`).Draw(rt, "draft_name") + ".gguf"

		targetLines := strings.Join([]string{
			fmt.Sprintf("llama_context: n_ctx = %d, n_batch = %d, n_ubatch = %d, flash_attn = %s", tCtx, tBatch, tUbatch, tFlash),
			fmt.Sprintf("llama_kv_cache: type_k = %s, type_v = %s", tTypeK, tTypeV),
			fmt.Sprintf("llm_load_tensors: offloaded %d/%d layers to GPU", tOff, tTotal),
		}, "\n")

		// Boundary type: 0=loading draft model, 1=creating mtp draft context, 2=truncated sep with hasDraft=true
		bKind := rapid.IntRange(0, 2).Draw(rt, "boundary_kind")
		var boundary string
		var hasDraft bool
		switch bKind {
		case 0:
			boundary = fmt.Sprintf("\ncommon_speculative: loading draft model '/models/%s'\n", draftBase)
			hasDraft = rapid.Bool().Draw(rt, "has_draft_flag")
		case 1:
			boundary = "\ncommon_speculative: creating mtp draft context\n"
			hasDraft = rapid.Bool().Draw(rt, "has_draft_flag")
		default:
			boundary = startupLogTruncatedSep
			hasDraft = true
		}

		draftLines := strings.Join([]string{
			fmt.Sprintf("llama_context: n_ctx = %d, n_batch = %d, n_ubatch = %d, flash_attn = %s", dCtx, dBatch, dUbatch, dFlash),
			fmt.Sprintf("llama_kv_cache: type_k = %s, type_v = %s", dTypeK, dTypeV),
			fmt.Sprintf("llm_load_tensors: offloaded %d/%d layers to GPU", dOff, dTotal),
			fmt.Sprintf("srv: init: n_slots = %d", slots),
		}, "\n")

		rawLog := targetLines + boundary + draftLines
		out := map[string]observedStartupParam{}
		extractLogObservedParams("llama-cpp", rawLog, hasDraft, out)

		checks := map[string]string{
			"context_size":    strconv.Itoa(tCtx),
			"batch_size":      strconv.Itoa(tBatch),
			"ubatch_size":     strconv.Itoa(tUbatch),
			"flash_attention": flagparse.NormalizeBoolToggle(tFlash),
			"kv_cache_type_k": tTypeK,
			"kv_cache_type_v": tTypeV,
			"gpu_layers":      fmt.Sprintf("%d/%d", tOff, tTotal),
			"parallel":        strconv.Itoa(slots),
		}
		for k, want := range checks {
			if got := out[k].value; got != want {
				rt.Fatalf("bKind=%d param %s = %q, want %q (rawLog=%q)", bKind, k, got, want, rawLog)
			}
		}
		if out["gpu_layers"].full != (tOff == tTotal) {
			rt.Fatalf("gpu_layers.full = %v, want %v", out["gpu_layers"].full, tOff == tTotal)
		}
		if bKind == 0 && out["draft_model"].value != draftBase {
			rt.Fatalf("draft_model = %q, want %q", out["draft_model"].value, draftBase)
		}

		// End-to-end VerifyStartupParameters derives hasDraft from draft_model/spec_type and isolates truncated draft tails.
		reqDM := rapid.SampledFrom([]string{"", "/models/" + draftBase}).Draw(rt, "req_dm")
		reqSpec := rapid.SampledFrom([]string{"", "ngram", "draft", "DRAFT-MTP"}).Draw(rt, "req_spec")
		wantHas := reqDM != "" || strings.Contains(strings.ToLower(reqSpec), "draft")
		if wantHas {
			startupArgs := []string{"-c", strconv.Itoa(tCtx), "-b", strconv.Itoa(tBatch)}
			if reqDM != "" {
				startupArgs = append(startupArgs, "-md", reqDM)
			}
			if reqSpec != "" {
				startupArgs = append(startupArgs, "--spec-type", reqSpec)
			}
			cfg := map[string]any{
				"engine":     map[string]any{"family": "llama-cpp", "startup_args": startupArgs},
				"conditions": map[string]any{"context_size": tCtx},
			}
			res := VerifyStartupParameters(cfg, nil, targetLines+startupLogTruncatedSep+draftLines)
			params, _ := res["parameters"].(map[string]any)
			ctxEntry, _ := params["context_size"].(map[string]any)
			if got, _ := ctxEntry["observed"].(string); got != strconv.Itoa(tCtx) {
				rt.Fatalf("VerifyStartupParameters(dm=%q, spec=%q) context_size observed = %q, want %d", reqDM, reqSpec, got, tCtx)
			}
		}
	})
}

// TestPropFormalMLXExtraArgsWhitelistAndCompatibility covers INF-CORE-58489fc8-03.
func TestPropFormalMLXExtraArgsWhitelistAndCompatibility(t *testing.T) {
	allKnown := []string{"--kv-bits", "--kv-group-size", "--quantized-kv-start", "--prefill-step-size", "--max-kv-size"}

	rapid.Check(t, func(rt *rapid.T) {
		nFlags := rapid.IntRange(0, 6).Draw(rt, "n_flags")
		var args []string
		seen := map[string]bool{}
		validExtra := true
		validStartup := true

		for i := 0; i < nFlags; i++ {
			useUnknown := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("unk_%d", i)) == 0
			var flag string
			if useUnknown {
				flag = rapid.SampledFrom([]string{"--temperature", "--prompt-cache", "--trust-remote-code", "--model", "--unknown-flag"}).Draw(rt, fmt.Sprintf("uflag_%d", i))
				validExtra = false
			} else {
				flag = rapid.SampledFrom(allKnown).Draw(rt, fmt.Sprintf("kflag_%d", i))
			}
			useEq := rapid.Bool().Draw(rt, fmt.Sprintf("eq_%d", i))
			omitVal := !useEq && i == nFlags-1 && rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("omit_%d", i)) == 0

			var valStr string
			var valOK bool
			switch flag {
			case "--kv-bits":
				v := rapid.SampledFrom([]string{"4", "8", "2", "16", "0", "-4", "abc"}).Draw(rt, fmt.Sprintf("v_%d", i))
				valStr = v
				valOK = v == "4" || v == "8"
			case "--quantized-kv-start":
				v := rapid.SampledFrom([]string{"0", "1", "256", "-1", "xyz"}).Draw(rt, fmt.Sprintf("v_%d", i))
				valStr = v
				n, err := strconv.Atoi(v)
				valOK = err == nil && n >= 0
			case "--kv-group-size", "--prefill-step-size", "--max-kv-size":
				v := rapid.SampledFrom([]string{"1", "64", "2048", "0", "-1", "nan"}).Draw(rt, fmt.Sprintf("v_%d", i))
				valStr = v
				n, err := strconv.Atoi(v)
				valOK = err == nil && n >= 1
			default:
				valStr = "123"
			}

			if !useUnknown {
				if seen[flag] || omitVal || !valOK {
					validExtra = false
					validStartup = false
				}
				seen[flag] = true
			}

			if useEq {
				args = append(args, flag+"="+valStr)
			} else if omitVal {
				args = append(args, flag)
			} else {
				args = append(args, flag, valStr)
			}
		}

		if !seen["--kv-bits"] && (seen["--kv-group-size"] || seen["--quantized-kv-start"]) {
			validExtra = false
			validStartup = false
		}
		if seen["--kv-bits"] && seen["--max-kv-size"] {
			validExtra = false
			validStartup = false
		}

		extraErr := ValidateFormalMLXExtraArgs(args)
		if validExtra {
			if extraErr != nil {
				rt.Fatalf("ValidateFormalMLXExtraArgs(%q) failed unexpectedly: %v", args, extraErr)
			}
		} else {
			var pe *PreflightError
			if !errors.As(extraErr, &pe) || pe.Code != "mlx_lm_extra_args_unsupported" {
				rt.Fatalf("ValidateFormalMLXExtraArgs(%q) = %v, want PreflightError(mlx_lm_extra_args_unsupported)", args, extraErr)
			}
		}

		startupArgs := append([]string{"--model", "mlx-community/test", "--port", "8080"}, args...)
		startupErr := ValidateFormalMLXStartupFlags(startupArgs)
		if validStartup {
			if startupErr != nil {
				rt.Fatalf("ValidateFormalMLXStartupFlags(%q) failed unexpectedly: %v", startupArgs, startupErr)
			}
		} else {
			var pe *PreflightError
			if !errors.As(startupErr, &pe) || pe.Code != "mlx_lm_extra_args_unsupported" {
				rt.Fatalf("ValidateFormalMLXStartupFlags(%q) = %v, want PreflightError(mlx_lm_extra_args_unsupported)", startupArgs, startupErr)
			}
		}
	})
}
