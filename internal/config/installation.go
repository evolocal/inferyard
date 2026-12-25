package config

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/fileio"
)

var (
	runtimeExpectedKeys = []string{"schema_version", "definition", "installation", "python", "roots", "unresolved_libraries"}
	pythonPathKeys      = []string{"stdlib", "platstdlib", "purelib", "platlib", "include", "platinclude", "scripts", "data"}
	platformSystems     = map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}
	platformArches      = map[string]string{"amd64": "x64", "arm64": "arm64"}
	isEnvNameMap        = func(v any) bool {
		m, ok := asStringMap(v)
		return ok && !slices.ContainsFunc(slices.Collect(maps.Keys(m)), func(k string) bool { return !envNameRe.MatchString(k) })
	}
	isPythonPaths = func(v any) bool {
		m, ok := asStringMap(v)
		return ok && len(m) == len(pythonPathKeys) && !slices.ContainsFunc(pythonPathKeys, func(k string) bool { return m[k] == "" })
	}
	isPythonVersion = func(v any) bool {
		rv := reflect.ValueOf(v)
		if !rv.IsValid() || rv.Kind() != reflect.Slice || rv.Len() != 2 {
			return false
		}
		a, okA := asInt64(rv.Index(0).Interface())
		b, okB := asInt64(rv.Index(1).Interface())
		return okA && okB && a >= 1 && b >= 1
	}
	isRegisteredFamily = func(v any) bool {
		s, ok := v.(string)
		return ok && engine.Has(s)
	}
	installationRules = fMap{
		"schema_version": reqF(intIn(SchemaVersion)), "definition": reqF(strIn(LocalInstallationDefinition)),
		"family": reqF(isRegisteredFamily), "executable": reqStr, "working_directory": reqStr,
		"runtime_roots": optF(sliceOf(isNonEmpty, false)), "environment": reqF(isEnvNameMap),
		"data_dir": optF(isNonEmpty), "worker_environment": optF(isEnvNameMap), "version": optF(isNonEmpty),
	}
	runtimeRules = fMap{
		"schema_version": reqF(intIn(SchemaVersion)), "definition": reqF(strIn(LocalRuntimeDefinition)),
		"installation": reqF(objOf(installationRules)),
		"python": reqN(objOf(fMap{
			"path": reqF(sliceOf(isNonEmpty, false)), "prefix": reqStr, "base_prefix": reqStr, "paths": reqF(isPythonPaths),
			"version": reqF(isPythonVersion), "site_packages": reqStr, "import_roots": reqF(sliceOf(isNonEmpty, false)),
			"entrypoint_sources": reqF(sliceOf(isNonEmpty, true)),
		})),
		"unresolved_libraries": reqF(sliceOf(objOf(fMap{"path": reqStr, "dependency": reqStr, "reason": reqF(strIn("unresolved", "ambiguous_or_outside_inventory"))}), false)),
		"roots":                reqF(sliceOf(objOf(fMap{"path": reqStr, "entries": reqF(sliceOf(objOf(fMap{"path": reqStr, "sha256": reqHex, "size": reqNonNegInt, "symlink": reqN(isNonEmpty)}), false))}), false)),
	}
)

func currentPlatformSystem() string { return cmp.Or(platformSystems[runtime.GOOS], runtime.GOOS) }
func CheckFamilyPlatform(family string) (string, string, error) {
	osVer, cpuBrand := hostDarwinHardwareInfo()
	return checkFamilyPlatformWithHost(family, currentPlatformSystem(), cmp.Or(platformArches[runtime.GOARCH], runtime.GOARCH), osVer, cpuBrand)
}

func checkFamilyPlatformFor(family, sys, arch string) (string, string, error) {
	return checkFamilyPlatformWithHost(family, sys, arch, "", "")
}

func checkFamilyPlatformWithHost(family, sys, arch, osVer, cpuBrand string) (string, string, error) {
	darwinArm := sys == "Darwin" && arch == "arm64"
	if hw, ok := engine.HardwareOf(family); ok && hw.AppleSiliconOnly {
		if !darwinArm {
			return "", "", pfErr("local_engine_requires_darwin_arm64")
		}
		if reason, _ := hw.DarwinHardwareIncompatReason(osVer, cpuBrand, false); reason != "" {
			return "", "", pfErr("local_engine_" + reason)
		}
		return sys, arch, nil
	}
	goos := strings.ToLower(sys)
	if engine.SupportsPlatform(family, goos, "") {
		if (goos == "darwin" && arch == "arm64") || ((goos == "linux" || goos == "windows") && arch == "x64") {
			return sys, arch, nil
		}
	}
	return "", "", pfErr("local_engine_platform_unsupported")
}

func ValidateInstallationDeclaration(value map[string]any) (map[string]any, error) {
	if !checkObj(value, installationRules) {
		return nil, planContractErr("installation", "invalid installation declaration")
	}
	result := deepCopyMap(value)
	for _, key := range []string{"executable", "working_directory", "data_dir"} {
		raw, exists := result[key]
		if !exists {
			continue
		}
		p := stringVal(raw)
		if !filepath.IsAbs(p) {
			return nil, pfErr("local_engine_absolute_path_required")
		}
		if _, err := os.Stat(p); err != nil {
			return nil, pfErr("local_engine_locator_missing")
		}
		if key == "executable" {
			result[key] = filepath.Clean(p)
		} else if res, ok := safeResolveStrict(p); !ok {
			return nil, pfErr("local_engine_locator_missing")
		} else {
			result[key] = res
		}
	}
	rawRoots, _ := stringSlice(result["runtime_roots"])
	if len(rawRoots) == 0 {
		rawRoots = []string{strAt(result, "working_directory")}
	}
	var resolvedRoots []string
	for _, r := range rawRoots {
		res, ok := safeResolveStrict(r)
		if !filepath.IsAbs(r) || !fileio.IsDir(r) || !ok {
			return nil, pfErr("local_engine_runtime_root_invalid")
		}
		if !slices.Contains(resolvedRoots, res) {
			resolvedRoots = append(resolvedRoots, res)
		}
	}
	slices.Sort(resolvedRoots)
	result["runtime_roots"] = stringSliceToAny(resolvedRoots)
	switch {
	case !fileio.IsDir(strAt(result, "working_directory")):
		return nil, pfErr("local_engine_cwd_invalid")
	case !fileio.IsRegularFile(strAt(result, "executable")):
		return nil, pfErr("local_engine_executable_invalid")
	}
	if dd, exists := result["data_dir"]; exists {
		if caps, ok := engine.CapabilitiesOf(strAt(result, "family")); !ok || !caps.SupportsDataDir {
			return nil, pfErr("local_engine_data_dir_polystrata_only")
		}
		if !fileio.IsDir(stringVal(dd)) {
			return nil, pfErr("local_engine_data_dir_invalid")
		}
	}
	result = WithStrataComponentsEnvironment(result)
	if err := validateEnvMap(result["environment"]); err != nil {
		return nil, err
	}
	if wRaw, exists := result["worker_environment"]; exists {
		if err := validateEnvMap(wRaw); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func FreezeInstallation(ctx context.Context, value map[string]any) (map[string]any, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if _, _, err := CheckFamilyPlatform(strAt(value, "family")); err != nil {
		return nil, nil, err
	}
	decl, err := ValidateInstallationDeclaration(value)
	if err != nil {
		return nil, nil, err
	}
	return FreezeValidatedInstallation(ctx, decl)
}

func FreezeValidatedInstallation(ctx context.Context, decl map[string]any) (map[string]any, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	fam := strAt(decl, "family")
	if _, _, err := CheckFamilyPlatform(fam); err != nil {
		return nil, nil, err
	}
	if isStrataFamily(fam) {
		if _, err := validateStrataFamilyLayout(strAt(decl, "working_directory"), strAt(decl, "executable"), "", fam+".py", fam == "polystrata"); err != nil {
			return nil, nil, err
		}
	}
	exeResolved, ok := safeResolveStrict(strAt(decl, "executable"))
	if !ok {
		return nil, nil, pfErr("local_engine_runtime_unreadable")
	}
	id, err := HashFileCached(ctx, exeResolved, "")
	if err != nil {
		return nil, nil, err
	}
	return map[string]any{
		"schema_version": int64(SchemaVersion), "definition": LocalRuntimeDefinition,
		"installation": decl, "python": nil,
		"roots":                []any{map[string]any{"path": exeResolved, "entries": []any{map[string]any{"path": filepath.Base(exeResolved), "sha256": id.SHA256, "size": id.Size, "symlink": nil}}}},
		"unresolved_libraries": []any{},
	}, []FileIdentity{id}, nil
}

func VerifyFrozenInstallationSchema(ctx context.Context, snapshot map[string]any) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if _, _, err := CheckFamilyPlatform(strAt(mapAt(snapshot, "installation"), "family")); err != nil {
		return err
	}
	missing := snapshot == nil || len(snapshot) != len(runtimeExpectedKeys) || slices.ContainsFunc(runtimeExpectedKeys, func(k string) bool { _, ok := snapshot[k]; return !ok })
	if sv, ok := asInt64(snapshot["schema_version"]); missing || !ok || sv != SchemaVersion || snapshot["definition"] != LocalRuntimeDefinition {
		return pfErr("local_engine_runtime_invalid")
	}
	if !checkObj(snapshot, runtimeRules) {
		return planContractErr("local_engine_runtime", "invalid runtime snapshot")
	}
	return nil
}

func VerifyInstallation(ctx context.Context, snapshot map[string]any) ([]FileIdentity, error) {
	if err := VerifyFrozenInstallationSchema(ctx, snapshot); err != nil {
		return nil, err
	}
	_, files, err := FreezeInstallation(ctx, mapAt(snapshot, "installation"))
	return files, err
}
