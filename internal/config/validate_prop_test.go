package config

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
)

// INF-696-config-01: lab_asset_manifest_bytes_bounds_no_overflow
func TestPropLabAssetManifestBytesBoundsNoOverflow(t *testing.T) {
	const maxManifestBytes int64 = 64 * 1024 * 1024 * 1024
	maxBig := big.NewInt(maxManifestBytes)
	digest := strings.Repeat("a", 64)

	rapid.Check(t, func(rt *rapid.T) {
		extraCount := rapid.IntRange(0, 6).Draw(rt, "extraCount")
		totalItems := 3 + extraCount // model, engine, template + extra library items

		drawBytes := func(label string) (any, *big.Int, bool) {
			kind := rapid.SampledFrom([]string{
				"zero", "small_pos", "large_pos", "neg", "max_int64",
				"uint64_high", "float64", "string", "nil", "bool",
			}).Draw(rt, label)
			switch kind {
			case "zero":
				return int64(0), big.NewInt(0), true
			case "small_pos":
				v := rapid.Int64Range(1, 1<<30).Draw(rt, label+"_v")
				return v, big.NewInt(v), true
			case "large_pos":
				v := rapid.Int64Range(1<<30, maxManifestBytes).Draw(rt, label+"_v")
				return v, big.NewInt(v), true
			case "neg":
				v := rapid.Int64Range(math.MinInt64, -1).Draw(rt, label+"_v")
				return v, big.NewInt(v), false
			case "max_int64":
				return int64(math.MaxInt64), big.NewInt(math.MaxInt64), false
			case "uint64_high":
				return uint64(1 << 63), new(big.Int).SetUint64(1 << 63), false
			case "float64":
				return rapid.Float64Range(0, 1e6).Draw(rt, label+"_v"), nil, false
			case "string":
				return "1024", nil, false
			case "nil":
				return nil, nil, false
			default:
				return true, nil, false
			}
		}

		entries := make([]any, 0, totalItems)
		sumBig := big.NewInt(0)
		allValidItems := true

		roles := []string{"model", "engine", "template"}
		paths := []string{`C:\lab\model.gguf`, `C:\lab\engine.exe`, `C:\lab\chat.jinja`}
		var modelBytes int64
		for i := 0; i < totalItems; i++ {
			role := "library"
			p := fmt.Sprintf(`C:\lab\lib_%d.dll`, i)
			if i < 3 {
				role = roles[i]
				p = paths[i]
			}
			rawVal, bi, validNonNegInt := drawBytes(fmt.Sprintf("b_%d", i))
			if !validNonNegInt {
				allValidItems = false
			} else {
				sumBig.Add(sumBig, bi)
				if i == 0 {
					modelBytes = bi.Int64()
				}
			}
			entries = append(entries, map[string]any{
				"path":   p,
				"role":   role,
				"bytes":  rawVal,
				"sha256": digest,
			})
		}

		eng := map[string]any{
			"binary_path":    paths[1],
			"binary_sha256":  digest,
			"asset_manifest": entries,
		}
		model := map[string]any{
			"local_path":      paths[0],
			"sha256":          digest,
			"bytes":           modelBytes,
			"template_path":   paths[2],
			"template_sha256": digest,
		}

		err := validateLabAssetManifest("kvmem", eng, model)
		wantReject := !allValidItems || sumBig.Cmp(maxBig) > 0
		if wantReject {
			var ce *evidence.ContractError
			if !errors.As(err, &ce) || ce.Reason != "manifest exceeds resource bounds" {
				rt.Fatalf("want ContractError(manifest exceeds resource bounds), got err=%v (allValid=%v sum=%s)", err, allValidItems, sumBig.String())
			}
		} else if err != nil {
			rt.Fatalf("valid manifest (sum=%s <= %d) rejected: %v", sumBig.String(), maxManifestBytes, err)
		}
	})
}

func expectedLocalMatrixOK(family, backend, kind, pathSuffix string, hasPSFields, enforceSchemaBackends bool) bool {
	if enforceSchemaBackends && backend == "rocm" {
		return false
	}
	isStrata := family == "polystrata" || family == "strata"
	if hasPSFields != isStrata {
		return false
	}
	switch family {
	case "mlx-lm", "omlx":
		if kind != "directory" || backend != "metal" {
			return false
		}
	case "vllm":
		if kind != "directory" || (backend != "metal" && backend != "cuda" && backend != "cpu") {
			return false
		}
	case "ninfer":
		if kind != "ninfer" || (backend != "metal" && backend != "cuda" && backend != "cpu") {
			return false
		}
	case "llama-cpp":
		if kind != "gguf" {
			return false
		}
	case "polystrata", "strata":
		if kind != "gguf" && kind != "directory" && kind != "strata" {
			return false
		}
	default:
		return false
	}
	if kind == "gguf" && pathSuffix != ".gguf" {
		return false
	}
	if kind == "strata" && pathSuffix != ".strata" {
		return false
	}
	if kind == "ninfer" && pathSuffix != ".ninfer" {
		return false
	}
	return true
}

func buildMatrixLocalCfg(family, backend, kind, pathSuffix string, withPSFields bool) map[string]any {
	cfg := sampleLocalDirectoryConfig(family, backend)
	model := cfg["model"].(map[string]any)
	model["kind"] = kind
	model["local_path"] = "/tmp/model" + pathSuffix
	eng := cfg["engine"].(map[string]any)
	if withPSFields {
		eng["polystrata_config_path"] = "/tmp/polystrata.json"
		eng["polystrata_config_sha256"] = strings.Repeat("c", 64)
	}
	return cfg
}

// INF-696-config-02: validate_local_config_family_backend_kind_matrix
func TestPropValidateLocalConfigFamilyBackendKindMatrix(t *testing.T) {
	families := []string{"mlx-lm", "omlx", "vllm", "llama-cpp", "polystrata", "strata", "ninfer"}
	backends := []string{"metal", "cuda", "cpu", "hip", "rocm"}
	kinds := []string{"gguf", "directory", "strata", "ninfer"}
	suffixes := []string{".gguf", ".strata", ".ninfer", ""}

	rapid.Check(t, func(rt *rapid.T) {
		family := rapid.SampledFrom(families).Draw(rt, "family")
		backend := rapid.SampledFrom(backends).Draw(rt, "backend")
		kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
		suffix := rapid.SampledFrom(suffixes).Draw(rt, "suffix")
		withPS := rapid.Bool().Draw(rt, "withPS")

		cfg := buildMatrixLocalCfg(family, backend, kind, suffix, withPS)
		err := validateLocalConfig(cfg)
		wantOK := expectedLocalMatrixOK(family, backend, kind, suffix, withPS, false)
		if (err == nil) != wantOK {
			rt.Fatalf("validateLocalConfig(family=%q, backend=%q, kind=%q, suffix=%q, ps=%v) err=%v, wantOK=%v",
				family, backend, kind, suffix, withPS, err, wantOK)
		}
	})
}

// INF-696-schemas-01: config_schema_matches_runtime_validation_and_power_mode_invariants
func TestPropConfigSchemaMatchesRuntimeValidationAndPowerMode(t *testing.T) {
	const maxAssetBytes int64 = 68719476736 // 64 GiB
	legacyBase, err := LoadConfig(validFixturePath(t))
	if err != nil {
		t.Fatalf("LoadConfig fixture: %v", err)
	}
	h := strings.Repeat("a", 64)

	families := []string{"mlx-lm", "omlx", "vllm", "llama-cpp", "polystrata", "strata", "ninfer"}
	backends := []string{"metal", "cuda", "cpu", "hip", "rocm"}
	kinds := []string{"gguf", "directory", "strata", "ninfer"}
	suffixes := []string{".gguf", ".strata", ".ninfer", ""}
	powerModes := []any{int64(0), int64(1), int64(2), int64(3), int64(-1), "unsupported", "other"}

	rapid.Check(t, func(rt *rapid.T) {
		// (a) Local branch schema matches runtime matrix for (family, backend, kind).
		family := rapid.SampledFrom(families).Draw(rt, "family")
		backend := rapid.SampledFrom(backends).Draw(rt, "backend")
		kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
		suffix := rapid.SampledFrom(suffixes).Draw(rt, "suffix")
		isStrata := family == "polystrata" || family == "strata"
		localCfg := buildMatrixLocalCfg(family, backend, kind, suffix, isStrata)

		schemaErr := validateConfigSchema("config", localCfg)
		// Schema checks (family, backend, kind), not local_path extension.
		wantSchemaOK := expectedLocalMatrixOK(family, backend, kind, suffixForKind(kind), isStrata, true)
		if (schemaErr == nil) != wantSchemaOK {
			rt.Fatalf("validateConfigSchema(local family=%q backend=%q kind=%q) err=%v, wantOK=%v",
				family, backend, kind, schemaErr, wantSchemaOK)
		}
		// When extension matches kind and backend is schema-legal, schema and runtime validation agree.
		if suffix == suffixForKind(kind) && backend != "rocm" {
			rtErr := validateLocalConfig(localCfg)
			if (schemaErr == nil) != (rtErr == nil) {
				rt.Fatalf("schema/runtime parity mismatch (family=%q backend=%q kind=%q): schemaErr=%v rtErr=%v",
					family, backend, kind, schemaErr, rtErr)
			}
		}

		// (b) Lab branch asset_manifest bytes bounds (1..64GiB).
		labBytesKind := rapid.SampledFrom([]string{"zero", "valid", "max", "over"}).Draw(rt, "labBytesKind")
		var labBytes int64
		switch labBytesKind {
		case "zero":
			labBytes = 0
		case "valid":
			labBytes = rapid.Int64Range(1, maxAssetBytes-1).Draw(rt, "labValidBytes")
		case "max":
			labBytes = maxAssetBytes
		case "over":
			labBytes = maxAssetBytes + rapid.Int64Range(1, 1<<20).Draw(rt, "labOverDelta")
		}
		labCfg := deepCopyMap(legacyBase)
		labCfg["model"].(map[string]any)["kind"] = "ninfer"
		labCfg["model"].(map[string]any)["bytes"] = int64(1024)
		labCfg["model"].(map[string]any)["sha256"] = h
		labCfg["engine"].(map[string]any)["adapter"] = "ninfer"
		labCfg["engine"].(map[string]any)["backend"] = "cuda"
		labCfg["engine"].(map[string]any)["working_directory"] = `C:\lab`
		labCfg["engine"].(map[string]any)["asset_manifest"] = []any{
			map[string]any{"path": `C:\models\a.ninfer`, "role": "model", "bytes": labBytes, "sha256": h},
		}
		labSchemaErr := validateConfigSchema("config", labCfg)
		wantLabOK := labBytes >= 1 && labBytes <= maxAssetBytes
		if (labSchemaErr == nil) != wantLabOK {
			rt.Fatalf("validateConfigSchema(lab bytes=%d) err=%v, wantOK=%v", labBytes, labSchemaErr, wantLabOK)
		}

		// (c) Legacy branch rejects model.kind == "ninfer" (only "gguf" allowed).
		legacyKind := rapid.SampledFrom([]string{"gguf", "ninfer"}).Draw(rt, "legacyKind")
		legCfg := deepCopyMap(legacyBase)
		legCfg["model"].(map[string]any)["kind"] = legacyKind
		legErr := validateConfigSchema("config_input", legCfg)
		if (legErr == nil) != (legacyKind == "gguf") {
			rt.Fatalf("validateConfigSchema(legacy kind=%q) err=%v, wantOK=%v", legacyKind, legErr, legacyKind == "gguf")
		}

		// (d) macos_power_policy coupling between power_mode_supported and power_mode.
		supported := rapid.Bool().Draw(rt, "powerModeSupported")
		pm := rapid.SampledFrom(powerModes).Draw(rt, "powerMode")
		src := rapid.SampledFrom([]string{"macos.iokit.power-policy.v1", "macos.pmset.power-policy.v1"}).Draw(rt, "ppSource")
		pp := map[string]any{
			"source":               src,
			"ac_online":            rapid.Bool().Draw(rt, "acOnline"),
			"low_power_mode":       rapid.SampledFrom([]int64{0, 1}).Draw(rt, "lpm"),
			"power_mode":           pm,
			"power_mode_supported": supported,
		}
		ppCfg := sampleLocalDirectoryConfig("mlx-lm", "metal")
		ppCfg["conditions"].(map[string]any)["macos_power_policy"] = pp

		wantPPOK := false
		if supported {
			if n, ok := pm.(int64); ok && (n == 0 || n == 1 || n == 2) {
				wantPPOK = true
			}
		} else {
			if s, ok := pm.(string); ok && s == "unsupported" {
				wantPPOK = true
			}
		}
		ppSchemaErr := validateConfigSchema("config", ppCfg)
		if (ppSchemaErr == nil) != wantPPOK {
			rt.Fatalf("validateConfigSchema(macos_power_policy supported=%v pm=%#v) err=%v, wantOK=%v", supported, pm, ppSchemaErr, wantPPOK)
		}
		if validPowerPolicy(pp) != wantPPOK {
			rt.Fatalf("validPowerPolicy(supported=%v pm=%#v)=%v, want %v", supported, pm, validPowerPolicy(pp), wantPPOK)
		}
	})
}

func suffixForKind(kind string) string {
	switch kind {
	case "gguf":
		return ".gguf"
	case "strata":
		return ".strata"
	case "ninfer":
		return ".ninfer"
	default:
		return ""
	}
}
