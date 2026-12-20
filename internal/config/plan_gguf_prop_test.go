package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// INF-CORE-bd5413bc-01: gguf_metadata_only_primary_split_header_acceptance
func TestPropGGUFMetadataOnlyPrimarySplitHeaderAcceptance(t *testing.T) {
	tmp := t.TempDir()
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		tensors := rapid.SampledFrom([]uint64{0, 1, 5}).Draw(rt, "tensors")

		var kvs []ggufKV
		metaOracle := map[string]any{}

		// split.count
		scMode := rapid.SampledFrom([]string{"absent", "neg", "zero", "one", "valid", "float", "string", "bool"}).Draw(rt, "scMode")
		switch scMode {
		case "neg":
			kvs = append(kvs, ggufKV{key: "split.count", kind: 5, val: int32(-1)})
			metaOracle["split.count"] = int64(-1)
		case "zero":
			kvs = append(kvs, ggufKV{key: "split.count", kind: 4, val: uint32(0)})
			metaOracle["split.count"] = int64(0)
		case "one":
			kvs = append(kvs, ggufKV{key: "split.count", kind: 4, val: uint32(1)})
			metaOracle["split.count"] = int64(1)
		case "valid":
			v := uint32(rapid.IntRange(2, 16).Draw(rt, "scVal"))
			kvs = append(kvs, ggufKV{key: "split.count", kind: 4, val: v})
			metaOracle["split.count"] = int64(v)
		case "float":
			kvs = append(kvs, ggufKV{key: "split.count", kind: 6, val: float32(2.0)})
			metaOracle["split.count"] = float64(2.0)
		case "string":
			kvs = append(kvs, ggufKV{key: "split.count", kind: 8, val: "2"})
			metaOracle["split.count"] = "2"
		case "bool":
			kvs = append(kvs, ggufKV{key: "split.count", kind: 7, val: true})
			metaOracle["split.count"] = true
		}

		// split.no
		snMode := rapid.SampledFrom([]string{"absent", "neg", "zero", "pos", "string", "float"}).Draw(rt, "snMode")
		switch snMode {
		case "neg":
			kvs = append(kvs, ggufKV{key: "split.no", kind: 5, val: int32(-1)})
			metaOracle["split.no"] = int64(-1)
		case "zero":
			kvs = append(kvs, ggufKV{key: "split.no", kind: 4, val: uint32(0)})
			metaOracle["split.no"] = int64(0)
		case "pos":
			v := uint32(rapid.IntRange(1, 5).Draw(rt, "snVal"))
			kvs = append(kvs, ggufKV{key: "split.no", kind: 4, val: v})
			metaOracle["split.no"] = int64(v)
		case "string":
			kvs = append(kvs, ggufKV{key: "split.no", kind: 8, val: "0"})
			metaOracle["split.no"] = "0"
		case "float":
			kvs = append(kvs, ggufKV{key: "split.no", kind: 6, val: float32(0.0)})
			metaOracle["split.no"] = float64(0.0)
		}

		// split.tensors.count
		stcMode := rapid.SampledFrom([]string{"absent", "neg", "zero", "valid", "string", "float"}).Draw(rt, "stcMode")
		switch stcMode {
		case "neg":
			kvs = append(kvs, ggufKV{key: "split.tensors.count", kind: 5, val: int32(-5)})
			metaOracle["split.tensors.count"] = int64(-5)
		case "zero":
			kvs = append(kvs, ggufKV{key: "split.tensors.count", kind: 4, val: uint32(0)})
			metaOracle["split.tensors.count"] = int64(0)
		case "valid":
			v := uint32(rapid.IntRange(1, 1000).Draw(rt, "stcVal"))
			kvs = append(kvs, ggufKV{key: "split.tensors.count", kind: 4, val: v})
			metaOracle["split.tensors.count"] = int64(v)
		case "string":
			kvs = append(kvs, ggufKV{key: "split.tensors.count", kind: 8, val: "10"})
			metaOracle["split.tensors.count"] = "10"
		case "float":
			kvs = append(kvs, ggufKV{key: "split.tensors.count", kind: 6, val: float32(10.0)})
			metaOracle["split.tensors.count"] = float64(10.0)
		}

		wantPrimarySplit := scMode == "valid" && (snMode == "absent" || snMode == "zero") && stcMode == "valid"
		if got := isMetadataOnlyPrimarySplitGGUF(metaOracle); got != wantPrimarySplit {
			rt.Fatalf("isMetadataOnlyPrimarySplitGGUF(%+v)=%v, want %v", metaOracle, got, wantPrimarySplit)
		}

		raw := buildSyntheticGGUF(t, 3, tensors, kvs)
		fpath := filepath.Join(tmp, fmt.Sprintf("shard-%d.gguf", iter))
		if err := os.WriteFile(fpath, raw, 0o600); err != nil {
			rt.Fatalf("write gguf: %v", err)
		}
		meta, err := ReadGGUFMetadataContext(context.Background(), fpath)
		if tensors > 0 {
			if err != nil {
				rt.Fatalf("tensors=%d should succeed regardless of split metadata, got err=%v", tensors, err)
			}
			return
		}
		if wantPrimarySplit {
			if err != nil || meta == nil {
				rt.Fatalf("valid metadata-only primary split GGUF rejected: err=%v meta=%v", err, meta)
			}
		} else {
			if err == nil || err.Error() != "invalid_gguf_header" {
				rt.Fatalf("invalid tensors=0 GGUF (sc=%s sn=%s stc=%s) got err=%v, want invalid_gguf_header", scMode, snMode, stcMode, err)
			}
		}
	})
}

// INF-CORE-46d323d9-01: context_speed_bounded_device_and_log_verbosity_validation
func TestPropContextSpeedBoundedDeviceAndLogVerbosityValidation(t *testing.T) {
	backends := []string{"cuda", "metal", "cpu", "hip"}
	deviceVals := []string{"CUDA0", "CUDA1", "CUDA12", "CUDA99", "CUDA01", "cuda0", "CUDA", "CUDA-1", "GPU0", "", "--extra", "ROCm0"}
	logVerbVals := []string{"4", "0", "1", "3", "5", "04", "", "--other", "debug"}

	rapid.Check(t, func(rt *rapid.T) {
		backend := rapid.SampledFrom(backends).Draw(rt, "backend")
		devCount := rapid.IntRange(0, 2).Draw(rt, "devCount")
		lvCount := rapid.IntRange(0, 2).Draw(rt, "lvCount")

		args := []any{
			"-m", "/tmp/model.gguf",
			"-c", "4096",
			"-np", "1",
			"--reasoning", "off",
			"--no-cache-prompt",
			"--no-cache-idle-slots",
			"--cache-ram", "0",
		}

		type optInst struct {
			option   string
			val      string
			hasValue bool
		}
		var added []optInst

		appendOpt := func(opt, val string, form string) {
			switch form {
			case "eq":
				args = append(args, opt+"="+val)
				added = append(added, optInst{option: opt, val: val, hasValue: true})
			case "sep":
				args = append(args, opt, val)
				added = append(added, optInst{option: opt, val: val, hasValue: true})
			case "dangling":
				args = append(args, opt)
				added = append(added, optInst{option: opt, hasValue: false})
			}
		}

		for i := 0; i < devCount; i++ {
			v := rapid.SampledFrom(deviceVals).Draw(rt, fmt.Sprintf("devVal_%d", i))
			if v == "CUDA12" && rapid.Bool().Draw(rt, fmt.Sprintf("devRand_%d", i)) {
				v = fmt.Sprintf("CUDA%d", rapid.IntRange(0, 99).Draw(rt, fmt.Sprintf("devNum_%d", i)))
			}
			form := rapid.SampledFrom([]string{"eq", "sep"}).Draw(rt, fmt.Sprintf("devForm_%d", i))
			appendOpt("--device", v, form)
		}
		for i := 0; i < lvCount; i++ {
			v := rapid.SampledFrom(logVerbVals).Draw(rt, fmt.Sprintf("lvVal_%d", i))
			form := rapid.SampledFrom([]string{"eq", "sep"}).Draw(rt, fmt.Sprintf("lvForm_%d", i))
			appendOpt("--log-verbosity", v, form)
		}
		// Occasionally append a dangling option with no following token at the very end.
		if devCount == 0 && lvCount == 0 && rapid.IntRange(0, 5).Draw(rt, "danglingCase") == 0 {
			opt := rapid.SampledFrom([]string{"--device", "--log-verbosity"}).Draw(rt, "danglingOpt")
			appendOpt(opt, "", "dangling")
		}

		cfg := map[string]any{
			"engine": map[string]any{
				"backend":      backend,
				"startup_args": args,
			},
			"conditions": map[string]any{
				"context_size": int64(4096),
			},
		}

		// Compute exact oracle matching validateContextSpeedStartup's ordered checks.
		wantReason := ""
		seen := map[string]bool{}
		for _, inst := range added {
			if !inst.hasValue || strings.HasPrefix(inst.val, "--") {
				wantReason = "startup_value_missing"
				break
			}
			if seen[inst.option] {
				wantReason = "startup_option_ambiguous"
				break
			}
			if inst.val == "" {
				wantReason = "startup_value_missing"
				break
			}
			seen[inst.option] = true
		}
		if wantReason == "" {
			for _, inst := range added {
				if inst.option == "--device" {
					if backend != "cuda" || !cudaDeviceRe.MatchString(inst.val) {
						wantReason = "startup_recipe_mismatch"
						break
					}
				} else if inst.option == "--log-verbosity" {
					if inst.val != "4" {
						wantReason = "startup_recipe_mismatch"
						break
					}
				}
			}
		}

		err := validateContextSpeedStartup(cfg)
		if wantReason == "" {
			if err != nil {
				rt.Fatalf("validateContextSpeedStartup(backend=%q, args=%v) unexpected err=%v", backend, args, err)
			}
			return
		}
		var ce *evidence.ContractError
		if !errors.As(err, &ce) || ce.Reason != wantReason {
			rt.Fatalf("validateContextSpeedStartup(backend=%q, args=%v) err=%v, want ContractError(%q)", backend, args, err, wantReason)
		}
	})
}

// INF-CORE-c741d381-01: frozen_plan_verifies_content_hash_before_schema_version
func TestPropFrozenPlanVerifiesContentHashBeforeSchemaVersion(t *testing.T) {
	tmp := t.TempDir()
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		// Unsupported schema_version (never 3).
		planVer := rapid.OneOf(
			rapid.SampledFrom([]int64{-1, 0, 1, 2}),
			rapid.Int64Range(4, 999),
		).Draw(rt, "planVer")

		extraKey := rapid.StringMatching(`[a-z]{3,10}`).Draw(rt, "extraKey")
		extraVal := rapid.StringMatching(`[a-z0-9_-]{1,16}`).Draw(rt, "extraVal")
		mode := rapid.SampledFrom([]string{"bad_hash", "version_conflict", "unsupported_after_valid_hash"}).Draw(rt, "mode")

		expVer := planVer
		if mode == "version_conflict" {
			delta := rapid.Int64Range(1, 50).Draw(rt, "verDelta")
			expVer = planVer + delta
		}

		plan := map[string]any{
			"schema_version": planVer,
			"experiment": map[string]any{
				"schema_version": expVer,
				"experiment_id":  "exp-" + extraVal,
			},
			"payload_" + extraKey: extraVal,
		}

		realHash, err := PlanHash(plan)
		if err != nil {
			rt.Fatalf("PlanHash: %v", err)
		}

		switch mode {
		case "bad_hash":
			corruptKind := rapid.SampledFrom([]string{"flip_char", "uppercase", "short", "non_string"}).Draw(rt, "corruptKind")
			switch corruptKind {
			case "flip_char":
				flipped := "0"
				if realHash[0] == '0' {
					flipped = "1"
				}
				plan["plan_sha256"] = flipped + realHash[1:]
			case "uppercase":
				// Ensure uppercase actually differs from lowercase hex.
				plan["plan_sha256"] = strings.ToUpper(strings.ReplaceAll(realHash, "0", "a"))
			case "short":
				plan["plan_sha256"] = realHash[:16]
			case "non_string":
				plan["plan_sha256"] = int64(42)
			}
		default:
			plan["plan_sha256"] = realHash
		}

		raw, err := canonicaljson.MarshalCompact(plan)
		if err != nil {
			rt.Fatalf("MarshalCompact: %v", err)
		}
		planPath := filepath.Join(tmp, fmt.Sprintf("plan-%d.json", iter))
		if err := os.WriteFile(planPath, raw, 0o600); err != nil {
			rt.Fatalf("write plan: %v", err)
		}

		_, readErr := ReadFrozenPlan(planPath)
		if readErr == nil {
			rt.Fatalf("mode=%s planVer=%d expVer=%d unexpectedly succeeded", mode, planVer, expVer)
		}
		switch mode {
		case "bad_hash":
			var evErr *evidence.EvidenceError
			var ufe *evidence.UnsupportedFormatError
			if errors.As(readErr, &ufe) {
				rt.Fatalf("bad_hash raised UnsupportedFormatError before plan_content_hash_mismatch: %v", readErr)
			}
			if !errors.As(readErr, &evErr) || evErr.Code != "plan_content_hash_mismatch" {
				rt.Fatalf("bad_hash err=%v, want EvidenceError(plan_content_hash_mismatch)", readErr)
			}
		case "version_conflict":
			var evErr *evidence.EvidenceError
			var ufe *evidence.UnsupportedFormatError
			if errors.As(readErr, &ufe) {
				rt.Fatalf("version_conflict raised UnsupportedFormatError before plan_version_conflict: %v", readErr)
			}
			if !errors.As(readErr, &evErr) || evErr.Code != "plan_version_conflict" {
				rt.Fatalf("version_conflict err=%v, want EvidenceError(plan_version_conflict)", readErr)
			}
		case "unsupported_after_valid_hash":
			var ufe *evidence.UnsupportedFormatError
			if !errors.As(readErr, &ufe) {
				rt.Fatalf("valid hash with unsupported schema_version=%d got err=%v, want UnsupportedFormatError", planVer, readErr)
			}
		}
	})
}
