package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
)

const installationSchemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "urn:inferyard:schema:local_engine_installation",
  "type": "object",
  "properties": {
    "schema_version": { "type": "integer", "const": 3 },
    "definition": { "type": "string", "enum": ["local-engine-installation.v1"] },
    "family": { "type": "string", "enum": ["llama-cpp", "mlx-lm", "vllm", "omlx", "polystrata", "strata", "ninfer"] },
    "executable": { "type": "string", "minLength": 1 },
    "working_directory": { "type": "string", "minLength": 1 },
    "runtime_roots": { "type": "array", "items": { "type": "string", "minLength": 1 }, "minItems": 0 },
    "environment": {
      "type": "object",
      "propertyNames": { "type": "string", "pattern": "^[A-Za-z_][A-Za-z0-9_]*$" },
      "additionalProperties": { "type": "string" }
    },
    "data_dir": { "type": "string", "minLength": 1 },
    "worker_environment": {
      "type": "object",
      "propertyNames": { "type": "string", "pattern": "^[A-Za-z_][A-Za-z0-9_]*$" },
      "additionalProperties": { "type": "string" }
    },
    "version": { "type": "string", "minLength": 1 }
  },
  "required": ["schema_version", "definition", "family", "executable", "working_directory", "environment"],
  "additionalProperties": false
}`

const runtimeSchemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "urn:inferyard:schema:local_engine_runtime",
  "$defs": {
    "env": {
      "type": "object",
      "propertyNames": { "type": "string", "pattern": "^[A-Za-z_][A-Za-z0-9_]*$" },
      "additionalProperties": { "type": "string" }
    },
    "installation": {
      "type": "object",
      "properties": {
        "schema_version": { "type": "integer", "const": 3 },
        "definition": { "type": "string", "enum": ["local-engine-installation.v1"] },
        "family": { "type": "string", "enum": ["llama-cpp", "mlx-lm", "vllm", "omlx", "polystrata", "strata", "ninfer"] },
        "executable": { "type": "string", "minLength": 1 },
        "working_directory": { "type": "string", "minLength": 1 },
        "runtime_roots": { "type": "array", "items": { "type": "string", "minLength": 1 }, "minItems": 0 },
        "environment": { "$ref": "#/$defs/env" },
        "data_dir": { "type": "string", "minLength": 1 },
        "worker_environment": { "$ref": "#/$defs/env" },
        "version": { "type": "string", "minLength": 1 }
      },
      "required": ["schema_version", "definition", "family", "executable", "working_directory", "environment"],
      "additionalProperties": false
    },
    "python_info": {
      "type": "object",
      "properties": {
        "path": { "type": "array", "items": { "type": "string", "minLength": 1 }, "minItems": 0 },
        "prefix": { "type": "string", "minLength": 1 },
        "base_prefix": { "type": "string", "minLength": 1 },
        "paths": {
          "type": "object",
          "properties": {
            "stdlib": { "type": "string", "minLength": 1 },
            "platstdlib": { "type": "string", "minLength": 1 },
            "purelib": { "type": "string", "minLength": 1 },
            "platlib": { "type": "string", "minLength": 1 },
            "include": { "type": "string", "minLength": 1 },
            "platinclude": { "type": "string", "minLength": 1 },
            "scripts": { "type": "string", "minLength": 1 },
            "data": { "type": "string", "minLength": 1 }
          },
          "required": ["stdlib", "platstdlib", "purelib", "platlib", "include", "platinclude", "scripts", "data"],
          "additionalProperties": false
        },
        "version": { "type": "array", "items": { "type": "integer", "minimum": 1 }, "minItems": 2, "maxItems": 2 },
        "site_packages": { "type": "string", "minLength": 1 },
        "import_roots": { "type": "array", "items": { "type": "string", "minLength": 1 }, "minItems": 0 },
        "entrypoint_sources": { "type": "array", "items": { "type": "string", "minLength": 1 }, "minItems": 1 }
      },
      "required": ["path", "prefix", "base_prefix", "paths", "version", "site_packages", "import_roots", "entrypoint_sources"],
      "additionalProperties": false
    },
    "entry": {
      "type": "object",
      "properties": {
        "path": { "type": "string", "minLength": 1 },
        "sha256": { "type": "string", "pattern": "^[a-f0-9]{64}$" },
        "size": { "type": "integer", "minimum": 0 },
        "symlink": { "anyOf": [{ "type": "string", "minLength": 1 }, { "type": "null" }] }
      },
      "required": ["path", "sha256", "size", "symlink"],
      "additionalProperties": false
    }
  },
  "type": "object",
  "properties": {
    "schema_version": { "type": "integer", "const": 3 },
    "definition": { "type": "string", "enum": ["local-engine-runtime.v1"] },
    "installation": { "$ref": "#/$defs/installation" },
    "python": { "anyOf": [{ "$ref": "#/$defs/python_info" }, { "type": "null" }] },
    "unresolved_libraries": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "path": { "type": "string", "minLength": 1 },
          "dependency": { "type": "string", "minLength": 1 },
          "reason": { "type": "string", "enum": ["unresolved", "ambiguous_or_outside_inventory"] }
        },
        "required": ["path", "dependency", "reason"],
        "additionalProperties": false
      },
      "minItems": 0
    },
    "roots": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "path": { "type": "string", "minLength": 1 },
          "entries": { "type": "array", "items": { "$ref": "#/$defs/entry" }, "minItems": 0 }
        },
        "required": ["path", "entries"],
        "additionalProperties": false
      },
      "minItems": 0
    }
  },
  "required": ["schema_version", "definition", "installation", "python", "unresolved_libraries", "roots"],
  "additionalProperties": false
}`

var (
	instSchemaOnce sync.Once
	instCompiled   compiledBranch
	rtCompiled     compiledBranch
	instSchemaErr  error

	runtimeExpectedKeys = []string{"schema_version", "definition", "installation", "python", "roots", "unresolved_libraries"}
)

func loadLocalEngineSchemas() error {
	instSchemaOnce.Do(func() {
		instCompiled, instSchemaErr = compileInlineSchema("urn:inferyard:schema:local_engine_installation", installationSchemaJSON)
		if instSchemaErr != nil {
			return
		}
		rtCompiled, instSchemaErr = compileInlineSchema("urn:inferyard:schema:local_engine_runtime", runtimeSchemaJSON)
	})
	return instSchemaErr
}

func compileInlineSchema(urn, raw string) (compiledBranch, error) {
	var root map[string]any
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		return compiledBranch{}, err
	}
	defs, _ := root["$defs"].(map[string]any)
	sch, err := schemas.CompileBytes(urn, []byte(raw))
	if err != nil {
		return compiledBranch{}, err
	}
	return compiledBranch{schema: sch, root: root, defs: defs}, nil
}

func validateWithCompiled(b compiledBranch, val any, root string) error {
	if err := checkStrictTypes(val, b.root, b.defs, root); err != nil {
		return err
	}
	return validateAgainstCompiled(b.schema, val, root)
}

func currentPlatformSystem() string {
	switch runtime.GOOS {
	case "darwin":
		return "Darwin"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	default:
		return runtime.GOOS
	}
}

func currentPlatformArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	default:
		return runtime.GOARCH
	}
}

// CheckFamilyPlatform mirrors platforms/local_engines/installation.py:check_family_platform.
func CheckFamilyPlatform(family string) (string, string, error) {
	return checkFamilyPlatformFor(family, currentPlatformSystem(), currentPlatformArch())
}

func checkFamilyPlatformFor(family, sys, arch string) (string, string, error) {
	switch {
	case isStrataFamily(family) || family == "llama-cpp" || family == "ninfer":
		ok := (sys == "Darwin" && arch == "arm64") ||
			(sys == "Linux" && arch == "x64") ||
			(sys == "Windows" && arch == "x64")
		if !ok {
			return "", "", &evidence.PreflightError{Code: "local_engine_platform_unsupported"}
		}
		return sys, arch, nil
	case family == "vllm":
		ok := (sys == "Darwin" && arch == "arm64") ||
			(sys == "Linux" && arch == "x64")
		if !ok {
			return "", "", &evidence.PreflightError{Code: "local_engine_platform_unsupported"}
		}
		return sys, arch, nil
	default:
		if sys != "Darwin" || arch != "arm64" {
			return "", "", &evidence.PreflightError{Code: "local_engine_requires_darwin_arm64"}
		}
		return sys, arch, nil
	}
}

// ValidateInstallationDeclaration mirrors platforms/local_engines/installation.py:description.
func ValidateInstallationDeclaration(value map[string]any) (map[string]any, error) {
	if err := loadLocalEngineSchemas(); err != nil {
		return nil, err
	}
	if err := validateWithCompiled(instCompiled, value, "installation"); err != nil {
		return nil, err
	}
	result := deepCopyMap(value)
	for _, key := range []string{"executable", "working_directory", "data_dir"} {
		raw, exists := result[key]
		if !exists {
			continue
		}
		p := stringVal(raw)
		if !filepath.IsAbs(p) {
			return nil, &evidence.PreflightError{Code: "local_engine_absolute_path_required"}
		}
		if _, err := os.Stat(p); err != nil {
			return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
		}
		if key == "executable" {
			result[key] = filepath.Clean(p)
		} else {
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
			}
			result[key] = filepath.Clean(resolved)
		}
	}
	var rawRoots []string
	if rr, ok := stringSlice(result["runtime_roots"]); ok && len(rr) > 0 {
		rawRoots = rr
	} else {
		rawRoots = []string{stringVal(result["working_directory"])}
	}
	seenRoots := map[string]bool{}
	resolvedRoots := make([]string, 0, len(rawRoots))
	for _, r := range rawRoots {
		info, err := os.Stat(r)
		if !filepath.IsAbs(r) || err != nil || !info.IsDir() {
			return nil, &evidence.PreflightError{Code: "local_engine_runtime_root_invalid"}
		}
		res, err := filepath.EvalSymlinks(r)
		if err != nil {
			return nil, &evidence.PreflightError{Code: "local_engine_runtime_root_invalid"}
		}
		clean := filepath.Clean(res)
		if !seenRoots[clean] {
			seenRoots[clean] = true
			resolvedRoots = append(resolvedRoots, clean)
		}
	}
	sort.Strings(resolvedRoots)
	result["runtime_roots"] = stringSliceToAny(resolvedRoots)

	if info, err := os.Stat(stringVal(result["working_directory"])); err != nil || !info.IsDir() {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	if info, err := os.Stat(stringVal(result["executable"])); err != nil || !info.Mode().IsRegular() {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}
	if dd, exists := result["data_dir"]; exists {
		if !isStrataFamily(stringVal(result["family"])) {
			return nil, &evidence.PreflightError{Code: "local_engine_data_dir_polystrata_only"}
		}
		if info, err := os.Stat(stringVal(dd)); err != nil || !info.IsDir() {
			return nil, &evidence.PreflightError{Code: "local_engine_data_dir_invalid"}
		}
	}
	result = WithStrataComponentsEnvironment(result)
	if _, err := validateInstallationEnvironment(result); err != nil {
		return nil, err
	}
	return result, nil
}

// FreezeInstallation mirrors platforms/local_engines/installation.py:_freeze.
func FreezeInstallation(ctx context.Context, value map[string]any) (map[string]any, []FileIdentity, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
	}
	family := ""
	if value != nil {
		family = stringVal(value["family"])
	}
	if _, _, err := CheckFamilyPlatform(family); err != nil {
		return nil, nil, err
	}
	decl, err := ValidateInstallationDeclaration(value)
	if err != nil {
		return nil, nil, err
	}
	return freezeValidatedInstallationDecl(ctx, decl)
}

// FreezeValidatedInstallation freezes an installation declaration already validated
// by ValidateInstallationDeclaration without running JSON Schema validation a second time.
func FreezeValidatedInstallation(ctx context.Context, decl map[string]any) (map[string]any, []FileIdentity, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
	}
	family := ""
	if decl != nil {
		family = stringVal(decl["family"])
	}
	if _, _, err := CheckFamilyPlatform(family); err != nil {
		return nil, nil, err
	}
	return freezeValidatedInstallationDecl(ctx, decl)
}

func freezeValidatedInstallationDecl(ctx context.Context, decl map[string]any) (map[string]any, []FileIdentity, error) {
	switch stringVal(decl["family"]) {
	case "strata":
		if _, err := ValidateStrataLayout(stringVal(decl["working_directory"]), stringVal(decl["executable"]), ""); err != nil {
			return nil, nil, err
		}
	case "polystrata":
		if _, err := ValidatePolystrataOnlyLayout(stringVal(decl["working_directory"]), stringVal(decl["executable"]), ""); err != nil {
			return nil, nil, err
		}
	}
	exeResolved, err := filepath.EvalSymlinks(stringVal(decl["executable"]))
	if err != nil {
		return nil, nil, &evidence.PreflightError{Code: "local_engine_runtime_unreadable"}
	}
	exeResolved = filepath.Clean(exeResolved)
	id, err := HashFileCached(ctx, exeResolved, "")
	if err != nil {
		return nil, nil, err
	}
	entry := map[string]any{
		"path":    filepath.Base(exeResolved),
		"sha256":  id.SHA256,
		"size":    id.Size,
		"symlink": nil,
	}
	snapshot := map[string]any{
		"schema_version":       int64(SchemaVersion),
		"definition":           LocalRuntimeDefinition,
		"installation":         decl,
		"python":               nil,
		"roots":                []any{map[string]any{"path": exeResolved, "entries": []any{entry}}},
		"unresolved_libraries": []any{},
	}
	return snapshot, []FileIdentity{id}, nil
}

// VerifyFrozenInstallationSchema validates a freshly frozen runtime snapshot's
// family platform, keys, schema version, and compiled JSON schema without
// re-running FreezeInstallation.
func VerifyFrozenInstallationSchema(ctx context.Context, snapshot map[string]any) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	family := ""
	if snapshot != nil {
		if inst, ok := asMap(snapshot["installation"]); ok {
			family = stringVal(inst["family"])
		}
	}
	if _, _, err := CheckFamilyPlatform(family); err != nil {
		return err
	}
	sv, svOk := asInt64(snapshot["schema_version"])
	if snapshot == nil || !hasExactKeys(snapshot, runtimeExpectedKeys) ||
		!svOk || !isStrictInt(snapshot["schema_version"]) || sv != SchemaVersion ||
		snapshot["definition"] != LocalRuntimeDefinition {
		return &evidence.PreflightError{Code: "local_engine_runtime_invalid"}
	}
	if err := loadLocalEngineSchemas(); err != nil {
		return err
	}
	return validateWithCompiled(rtCompiled, snapshot, "local_engine_runtime")
}

// VerifyInstallation mirrors platforms/local_engines/installation.py:verify_installation.
func VerifyInstallation(ctx context.Context, snapshot map[string]any) ([]FileIdentity, error) {
	if err := VerifyFrozenInstallationSchema(ctx, snapshot); err != nil {
		return nil, err
	}
	inst, _ := asMap(snapshot["installation"])
	_, files, err := FreezeInstallation(ctx, inst)
	return files, err
}
