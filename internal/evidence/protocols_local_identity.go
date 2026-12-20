package evidence

import (
	"bytes"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

// ValidateFrozenLocalIdentity validates sealed local_engine runtime, binding, argv, cwd, and file inventory.
func ValidateFrozenLocalIdentity(config, localIdentity map[string]any, files []any) (map[string]any, error) {
	if localIdentity == nil {
		return nil, &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	for k := range localIdentity {
		if k != "runtime" && k != "binding" && k != "model_assets" {
			return nil, &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
	}
	runtime, rOk := asMap(localIdentity["runtime"])
	binding, bOk := asMap(localIdentity["binding"])
	if !rOk || !bOk {
		return nil, &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	if !hasExactKeys(runtime, []string{"schema_version", "definition", "installation", "python", "roots", "unresolved_libraries"}) ||
		runtime["definition"] != "local-engine-runtime.v1" {
		return nil, &ContractError{Field: "identity.local_engine.runtime", Reason: "frozen local identity mismatch"}
	}
	if sv, ok := asInt64(runtime["schema_version"]); !ok || sv != SchemaVersion {
		return nil, &ContractError{Field: "identity.local_engine.runtime", Reason: "frozen local identity mismatch"}
	}
	svc, err := ValidateLocalBinding(binding, config)
	if err != nil {
		return nil, &ContractError{Field: "identity.local_engine.binding", Reason: "frozen binding mismatch"}
	}
	decl, dOk := asMap(runtime["installation"])
	eng, _ := asMap(config["engine"])
	modelCfg, _ := asMap(config["model"])
	if !dOk || decl["family"] != eng["family"] {
		return nil, &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	declEnv, _ := asMap(decl["environment"])
	if err := validateLocalEnvMap(declEnv); err != nil {
		return nil, err
	}
	if workerEnvRaw, hasW := decl["worker_environment"]; hasW {
		wEnv, _ := asMap(workerEnvRaw)
		if err := validateLocalEnvMap(wEnv); err != nil {
			return nil, err
		}
	}
	if !ValuesEqual(declEnv, eng["environment"]) {
		return nil, &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	family, _ := eng["family"].(string)
	if !isEvidenceRuntimeConfigFamily(family) && decl["working_directory"] != eng["working_directory"] {
		return nil, &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	if err := ValidateLocalStartupArguments(config); err != nil {
		return nil, &ContractError{Field: "identity.local_engine", Reason: "invalid frozen startup"}
	}
	exe, _ := decl["executable"].(string)
	startupArgs, _ := stringSliceField(eng, "startup_args")
	var argvBuf bytes.Buffer
	argvBuf.WriteString(exe)
	argvBuf.WriteByte(0)
	for _, a := range startupArgs {
		argvBuf.WriteString(a)
		argvBuf.WriteByte(0)
	}
	cwd, _ := eng["working_directory"].(string)
	if svc["argv_sha256"] != SHA256Bytes(argvBuf.Bytes()) || svc["cwd_sha256"] != SHA256Bytes([]byte(cwd)) {
		return nil, &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	if err := validateRuntimeRoots(runtime); err != nil {
		return nil, err
	}
	if err := validateFrozenLocalInventory(config, runtime, binding, files, family, modelCfg); err != nil {
		return nil, err
	}
	return svc, nil
}

func validateRuntimeRoots(runtime map[string]any) error {
	roots, rootsOk := asSlice(runtime["roots"])
	if !rootsOk {
		return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	seenRoots := map[string]bool{}
	for _, rr := range roots {
		rm, ok := asMap(rr)
		rp, _ := rm["path"].(string)
		if _, _, absOk := parseAbsPathNormalized(rp); !ok || !absOk || seenRoots[rp] {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
		seenRoots[rp] = true
		entries, eOk := asSlice(rm["entries"])
		if !eOk {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
		var names []string
		for _, reItem := range entries {
			em, ok := asMap(reItem)
			ep, _ := em["path"].(string)
			if !ok || strings.HasPrefix(ep, "/") || ep == "" {
				return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
			}
			for _, seg := range strings.Split(ep, "/") {
				if seg == "" || seg == "." || seg == ".." {
					return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
				}
			}
			names = append(names, ep)
		}
		sortedNames := append([]string(nil), names...)
		sort.Strings(sortedNames)
		if !slices.Equal(names, sortedNames) {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
		for i := 1; i < len(sortedNames); i++ {
			if sortedNames[i] == sortedNames[i-1] {
				return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
			}
		}
	}
	return nil
}

func validateFrozenLocalInventory(config, runtime, binding map[string]any, files []any, family string, modelCfg map[string]any) error {
	inv := map[string]struct {
		sha  string
		size int64
	}{}
	for _, rf := range files {
		fm, ok := asMap(rf)
		fp, pOk := fm["path"].(string)
		fsha, sOk := fm["sha256"].(string)
		fsz, zOk := asNonNegInt(fm["size"])
		if !ok || !pOk || !sOk || !zOk {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
		if prev, exists := inv[fp]; exists && (prev.sha != fsha || prev.size != fsz) {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
		inv[fp] = struct {
			sha  string
			size int64
		}{sha: fsha, size: fsz}
	}
	eng, _ := asMap(config["engine"])
	epCfg, _ := asMap(config["endpoint"])
	for _, docCheck := range []struct {
		doc      map[string]any
		path     string
		expected string
	}{
		{runtime, eng["installation_path"].(string), eng["installation_sha256"].(string)},
		{binding, epCfg["binding_path"].(string), epCfg["binding_sha256"].(string)},
	} {
		raw, err := canonicaljson.MarshalCompact(docCheck.doc)
		if err != nil || SHA256Bytes(raw) != docCheck.expected {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
		entry, ok := inv[docCheck.path]
		if !ok || entry.sha != docCheck.expected || entry.size != int64(len(raw)) {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
	}
	tp, _ := modelCfg["template_path"].(string)
	if entry, ok := inv[tp]; !ok || entry.sha != modelCfg["template_sha256"] {
		return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
	}
	if isEvidenceRuntimeConfigFamily(family) {
		pp, _ := eng["polystrata_config_path"].(string)
		if entry, ok := inv[pp]; !ok || entry.sha != eng["polystrata_config_sha256"] {
			return &ContractError{Field: "identity.local_engine", Reason: "frozen local identity mismatch"}
		}
	}
	return nil
}
