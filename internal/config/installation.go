package config

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"

	"inferyard/internal/evidence"
)

type strictInstallationDoc struct {
	SchemaVersion     *int64             `json:"schema_version"`
	Definition        *string            `json:"definition"`
	Family            *string            `json:"family"`
	Executable        *string            `json:"executable"`
	WorkingDirectory  *string            `json:"working_directory"`
	RuntimeRoots      *[]string          `json:"runtime_roots"`
	Environment       *map[string]string `json:"environment"`
	DataDir           *string            `json:"data_dir"`
	WorkerEnvironment *map[string]string `json:"worker_environment"`
	Version           *string            `json:"version"`
}

type strictRuntimeDoc struct {
	SchemaVersion *int64                 `json:"schema_version"`
	Definition    *string                `json:"definition"`
	Installation  *strictInstallationDoc `json:"installation"`
	Python        *struct {
		Path              *[]string          `json:"path"`
		Prefix            *string            `json:"prefix"`
		BasePrefix        *string            `json:"base_prefix"`
		Paths             *map[string]string `json:"paths"`
		Version           *[]int64           `json:"version"`
		SitePackages      *string            `json:"site_packages"`
		ImportRoots       *[]string          `json:"import_roots"`
		EntrypointSources *[]string          `json:"entrypoint_sources"`
	} `json:"python"`
	UnresolvedLibraries *[]struct {
		Path       *string `json:"path"`
		Dependency *string `json:"dependency"`
		Reason     *string `json:"reason"`
	} `json:"unresolved_libraries"`
	Roots *[]struct {
		Path    *string `json:"path"`
		Entries *[]struct {
			Path    *string `json:"path"`
			SHA256  *string `json:"sha256"`
			Size    *int64  `json:"size"`
			Symlink *string `json:"symlink"`
		} `json:"entries"`
	} `json:"roots"`
}

var (
	runtimeExpectedKeys = []string{"schema_version", "definition", "installation", "python", "roots", "unresolved_libraries"}
	pythonPathKeys      = []string{"stdlib", "platstdlib", "purelib", "platlib", "include", "platinclude", "scripts", "data"}
)

func checkStrictInstallation(d *strictInstallationDoc, root string) error {
	if d == nil || d.SchemaVersion == nil || *d.SchemaVersion != SchemaVersion ||
		d.Definition == nil || *d.Definition != LocalInstallationDefinition ||
		d.Family == nil || !slices.Contains(localDescFamilies, *d.Family) ||
		!okStr(d.Executable) || !okStr(d.WorkingDirectory) || d.Environment == nil ||
		(d.DataDir != nil && *d.DataDir == "") || (d.Version != nil && *d.Version == "") {
		return planContractErr(root, "invalid installation declaration")
	}
	for _, envPtr := range []*map[string]string{d.Environment, d.WorkerEnvironment} {
		if envPtr != nil {
			for k := range *envPtr {
				if !envNameRe.MatchString(k) {
					return planContractErr(root+".environment", "invalid environment variable name")
				}
			}
		}
	}
	if d.RuntimeRoots != nil && slices.Contains(*d.RuntimeRoots, "") {
		return planContractErr(root+".runtime_roots", "empty runtime root")
	}
	return nil
}

func validateRuntimeSchema(val map[string]any) error {
	var doc strictRuntimeDoc
	if err := decodeStrictDoc(val, &doc, "local_engine_runtime"); err != nil {
		return err
	}
	if doc.SchemaVersion == nil || *doc.SchemaVersion != SchemaVersion || doc.Definition == nil ||
		*doc.Definition != LocalRuntimeDefinition || doc.UnresolvedLibraries == nil || doc.Roots == nil {
		return planContractErr("local_engine_runtime", "invalid runtime snapshot")
	}
	if err := checkStrictInstallation(doc.Installation, "local_engine_runtime.installation"); err != nil {
		return err
	}
	if py := doc.Python; py != nil {
		if py.Path == nil || !okStr(py.Prefix) || !okStr(py.BasePrefix) || py.Paths == nil ||
			len(*py.Paths) != len(pythonPathKeys) || py.Version == nil || len(*py.Version) != 2 ||
			(*py.Version)[0] < 1 || (*py.Version)[1] < 1 || !okStr(py.SitePackages) ||
			py.ImportRoots == nil || py.EntrypointSources == nil || len(*py.EntrypointSources) == 0 ||
			slices.Contains(*py.Path, "") || slices.Contains(*py.ImportRoots, "") || slices.Contains(*py.EntrypointSources, "") {
			return planContractErr("local_engine_runtime.python", "invalid python metadata")
		}
		for _, k := range pythonPathKeys {
			if (*py.Paths)[k] == "" {
				return planContractErr("local_engine_runtime.python.paths", "missing python path")
			}
		}
	}
	for _, u := range *doc.UnresolvedLibraries {
		if !okStr(u.Path) || !okStr(u.Dependency) || u.Reason == nil || (*u.Reason != "unresolved" && *u.Reason != "ambiguous_or_outside_inventory") {
			return planContractErr("local_engine_runtime.unresolved_libraries", "invalid unresolved library")
		}
	}
	rawRoots, _ := asSlice(val["roots"])
	for i, r := range *doc.Roots {
		if !okStr(r.Path) || r.Entries == nil {
			return planContractErr("local_engine_runtime.roots", "invalid root entry")
		}
		rawEntries, _ := asSlice(asMapOrEmpty(rawRoots[i])["entries"])
		for j, e := range *r.Entries {
			_, hasSym := asMapOrEmpty(rawEntries[j])["symlink"]
			if !hasSym || !okStr(e.Path) || !okHex(e.SHA256) || e.Size == nil || *e.Size < 0 || (e.Symlink != nil && *e.Symlink == "") {
				return planContractErr("local_engine_runtime.roots", "invalid file entry")
			}
		}
	}
	return nil
}

func currentPlatformSystem() string {
	switch runtime.GOOS {
	case "darwin":
		return "Darwin"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	}
	return runtime.GOOS
}

func currentPlatformArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "arm64":
		return "arm64"
	}
	return runtime.GOARCH
}

// CheckFamilyPlatform validates that family is supported on the current host OS/arch.
func CheckFamilyPlatform(family string) (string, string, error) {
	return checkFamilyPlatformFor(family, currentPlatformSystem(), currentPlatformArch())
}

func checkFamilyPlatformFor(family, sys, arch string) (string, string, error) {
	switch {
	case isStrataFamily(family) || family == "llama-cpp" || family == "ninfer":
		if (sys == "Darwin" && arch == "arm64") || ((sys == "Linux" || sys == "Windows") && arch == "x64") {
			return sys, arch, nil
		}
		return "", "", &evidence.PreflightError{Code: "local_engine_platform_unsupported"}
	case family == "vllm":
		if (sys == "Darwin" && arch == "arm64") || (sys == "Linux" && arch == "x64") {
			return sys, arch, nil
		}
		return "", "", &evidence.PreflightError{Code: "local_engine_platform_unsupported"}
	default:
		if sys != "Darwin" || arch != "arm64" {
			return "", "", &evidence.PreflightError{Code: "local_engine_requires_darwin_arm64"}
		}
		return sys, arch, nil
	}
}

// ValidateInstallationDeclaration validates and normalizes a local-engine-installation.v1 declaration.
func ValidateInstallationDeclaration(value map[string]any) (map[string]any, error) {
	var doc strictInstallationDoc
	if err := decodeStrictDoc(value, &doc, "installation"); err != nil {
		return nil, err
	}
	if err := checkStrictInstallation(&doc, "installation"); err != nil {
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
		} else if res, err := filepath.EvalSymlinks(p); err != nil {
			return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
		} else {
			result[key] = filepath.Clean(res)
		}
	}
	rawRoots, _ := stringSlice(result["runtime_roots"])
	if len(rawRoots) == 0 {
		rawRoots = []string{stringVal(result["working_directory"])}
	}
	seenRoots, resolvedRoots := map[string]bool{}, make([]string, 0, len(rawRoots))
	for _, r := range rawRoots {
		info, err := os.Stat(r)
		res, rErr := filepath.EvalSymlinks(r)
		if !filepath.IsAbs(r) || err != nil || !info.IsDir() || rErr != nil {
			return nil, &evidence.PreflightError{Code: "local_engine_runtime_root_invalid"}
		}
		if clean := filepath.Clean(res); !seenRoots[clean] {
			seenRoots[clean] = true
			resolvedRoots = append(resolvedRoots, clean)
		}
	}
	sort.Strings(resolvedRoots)
	result["runtime_roots"] = stringSliceToAny(resolvedRoots)
	if info, err := os.Stat(stringVal(result["working_directory"])); err != nil || !info.IsDir() {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	if !isRegularFile(stringVal(result["executable"])) {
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

// FreezeInstallation validates and freezes a local engine installation snapshot.
func FreezeInstallation(ctx context.Context, value map[string]any) (map[string]any, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if _, _, err := CheckFamilyPlatform(stringVal(asMapOrEmpty(value)["family"])); err != nil {
		return nil, nil, err
	}
	decl, err := ValidateInstallationDeclaration(value)
	if err != nil {
		return nil, nil, err
	}
	return FreezeValidatedInstallation(ctx, decl)
}

// FreezeValidatedInstallation freezes an already validated installation declaration.
func FreezeValidatedInstallation(ctx context.Context, decl map[string]any) (map[string]any, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	fam := stringVal(asMapOrEmpty(decl)["family"])
	if _, _, err := CheckFamilyPlatform(fam); err != nil {
		return nil, nil, err
	}
	switch fam {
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
	snapshot := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": LocalRuntimeDefinition,
		"installation": decl, "python": nil,
		"roots":                []any{map[string]any{"path": exeResolved, "entries": []any{map[string]any{"path": filepath.Base(exeResolved), "sha256": id.SHA256, "size": id.Size, "symlink": nil}}}},
		"unresolved_libraries": []any{},
	}
	return snapshot, []FileIdentity{id}, nil
}

// VerifyFrozenInstallationSchema validates a frozen runtime snapshot's platform and schema.
func VerifyFrozenInstallationSchema(ctx context.Context, snapshot map[string]any) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if _, _, err := CheckFamilyPlatform(stringVal(asMapOrEmpty(asMapOrEmpty(snapshot)["installation"])["family"])); err != nil {
		return err
	}
	sv, svOk := asInt64(asMapOrEmpty(snapshot)["schema_version"])
	if snapshot == nil || !hasExactKeys(snapshot, runtimeExpectedKeys) || !svOk || !isStrictInt(snapshot["schema_version"]) || sv != SchemaVersion || snapshot["definition"] != LocalRuntimeDefinition {
		return &evidence.PreflightError{Code: "local_engine_runtime_invalid"}
	}
	return validateRuntimeSchema(snapshot)
}

// VerifyInstallation validates a runtime snapshot and re-freezes its installation.
func VerifyInstallation(ctx context.Context, snapshot map[string]any) ([]FileIdentity, error) {
	if err := VerifyFrozenInstallationSchema(ctx, snapshot); err != nil {
		return nil, err
	}
	_, files, err := FreezeInstallation(ctx, asMapOrEmpty(snapshot["installation"]))
	return files, err
}
