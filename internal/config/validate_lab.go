package config

import (
	"strings"

	"inferyard/internal/evidence"
)

var labEngineKinds = map[string]string{
	"kvmem":  "gguf",
	"ninfer": "ninfer",
}

// validateLabConfig mirrors contracts/lab.py:validate_config.
func validateLabConfig(cfg map[string]any) error {
	eng, _ := asMap(cfg["engine"])
	model, _ := asMap(cfg["model"])
	gen, _ := asMap(cfg["generation"])
	cond, _ := asMap(cfg["conditions"])

	ident, _ := eng["adapter"].(string)
	if env, ok := asMap(eng["environment"]); ok {
		for key := range env {
			if key != "CUDA_VISIBLE_DEVICES" && key != "CUDA_CACHE_DISABLE" {
				return &evidence.ContractError{
					Field:  "config.engine.environment",
					Reason: "only CUDA device/cache overrides may be frozen here",
				}
			}
		}
	}
	expectedKind, isLab := labEngineKinds[ident]
	if !isLab {
		if _, hasSHA := model["sha256"]; hasSHA {
			return &evidence.ContractError{
				Field:  "config.model.sha256",
				Reason: "model weight sha256 is only supported for mock lab adapters",
			}
		}
		if kind, hasKind := model["kind"]; hasKind && kind != "gguf" {
			return &evidence.ContractError{
				Field:  "config.model.kind",
				Reason: "legacy adapter requires GGUF",
			}
		}
		return nil
	}

	for _, key := range []string{"kind", "bytes", "sha256"} {
		if _, ok := model[key]; !ok {
			return &evidence.ContractError{Field: "config.model." + key, Reason: "required for a lab adapter"}
		}
	}
	suffix := ".ninfer"
	if ident == "kvmem" {
		suffix = ".gguf"
	}
	localPath := stringVal(model["local_path"])
	if model["kind"] != expectedKind {
		return &evidence.ContractError{Field: "config.model.kind", Reason: "engine/asset kind mismatch"}
	}
	if pathSuffixLower(localPath, true) != suffix {
		return &evidence.ContractError{Field: "config.model.local_path", Reason: "engine/asset extension mismatch"}
	}
	backend := stringVal(eng["backend"])
	if backend != "cpu" && backend != "cuda" {
		return &evidence.ContractError{Field: "config.engine.backend", Reason: "Windows CPU/CUDA only"}
	}
	for _, key := range []string{"working_directory", "asset_manifest"} {
		if _, ok := eng[key]; !ok {
			return &evidence.ContractError{Field: "config.engine." + key, Reason: "required for a lab adapter"}
		}
	}
	if !isWindowsAbsPath(stringVal(eng["working_directory"])) {
		return &evidence.ContractError{Field: "config.engine.working_directory", Reason: "requires an absolute Windows path"}
	}
	if ident == "ninfer" {
		for _, key := range []string{"component_ledger_path", "component_ledger_sha256"} {
			if _, ok := model[key]; !ok {
				return &evidence.ContractError{Field: "config.model." + key, Reason: "required for a native container"}
			}
		}
	}
	if gen["seed_support"] != "supported" {
		return &evidence.ContractError{Field: "config.generation.seed_support", Reason: "seed support must be frozen"}
	}
	if gen["reasoning_mode"] != "off" {
		return &evidence.ContractError{Field: "config.generation.reasoning_mode", Reason: "serial text baseline requires reasoning off"}
	}
	if cond["cache_policy"] != "disabled" {
		return &evidence.ContractError{Field: "config.conditions.cache_policy", Reason: "serial text baseline requires disabled cache"}
	}
	if sd, ok := eng["slots_debug"].(bool); ok && sd {
		return &evidence.ContractError{Field: "config.engine.slots_debug", Reason: "legacy slots diagnostics do not apply"}
	}
	return validateLabAssetManifest(ident, eng, model)
}

func validateLabAssetManifest(ident string, eng, model map[string]any) error {
	const field = "config.engine.asset_manifest"
	entries, _ := asSlice(eng["asset_manifest"])
	const maxManifestBytes int64 = 64 * 1024 * 1024 * 1024

	var totalBytes int64
	seenNames := make(map[string]bool, len(entries))
	parsed := make([]map[string]any, 0, len(entries))
	for _, reItem := range entries {
		em, ok := asMap(reItem)
		if !ok {
			continue
		}
		parsed = append(parsed, em)
		b, ok := asInt64(em["bytes"])
		if !ok || b < 0 || b > maxManifestBytes-totalBytes {
			return &evidence.ContractError{Field: field, Reason: "manifest exceeds resource bounds"}
		}
		totalBytes += b
		rawPath := stringVal(em["path"])
		if !isWindowsAbsPath(rawPath) {
			return &evidence.ContractError{Field: field, Reason: "requires absolute Windows asset paths"}
		}
		folded := strings.ToLower(normalizeWindowsPath(rawPath))
		if seenNames[folded] {
			return &evidence.ContractError{Field: field, Reason: "duplicate asset path"}
		}
		seenNames[folded] = true
	}
	if len(parsed) > 256 || totalBytes > maxManifestBytes {
		return &evidence.ContractError{Field: field, Reason: "manifest exceeds resource bounds"}
	}

	type binding struct {
		path   string
		role   string
		digest string
		size   *int64
	}
	modelBytes, _ := asInt64(model["bytes"])
	bindings := []binding{
		{path: stringVal(model["local_path"]), role: "model", digest: stringVal(model["sha256"]), size: &modelBytes},
		{path: stringVal(eng["binary_path"]), role: "engine", digest: stringVal(eng["binary_sha256"])},
		{path: stringVal(model["template_path"]), role: "template", digest: stringVal(model["template_sha256"])},
	}
	if ident == "ninfer" {
		bindings = append(bindings, binding{
			path:   stringVal(model["component_ledger_path"]),
			role:   "component_ledger",
			digest: stringVal(model["component_ledger_sha256"]),
		})
	}
	for _, b := range bindings {
		wantFolded := strings.ToLower(normalizeWindowsPath(b.path))
		var matches []map[string]any
		for _, em := range parsed {
			if strings.ToLower(normalizeWindowsPath(stringVal(em["path"]))) == wantFolded {
				matches = append(matches, em)
			}
		}
		if len(matches) != 1 || matches[0]["role"] != b.role || matches[0]["sha256"] != b.digest {
			return &evidence.ContractError{Field: field, Reason: "asset binding missing or inconsistent"}
		}
		if b.size != nil {
			eb, _ := asInt64(matches[0]["bytes"])
			if eb != *b.size {
				return &evidence.ContractError{Field: field, Reason: "asset binding missing or inconsistent"}
			}
		}
	}
	for _, role := range []string{"model", "engine", "template", "component_ledger"} {
		count := 0
		for _, em := range parsed {
			if em["role"] == role {
				count++
			}
		}
		want := 1
		if role == "component_ledger" && ident != "ninfer" {
			want = 0
		}
		if count != want {
			return &evidence.ContractError{Field: field, Reason: "ambiguous asset role"}
		}
	}
	return nil
}
