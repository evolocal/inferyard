package provisioning

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/supervisor/proctree"
)

const communityInitKind = "community_init.v1"

var (
	validBundleNameRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	managedWorkspaceSubdirs = map[string]bool{"models": true, "engines": true, "results": true, "reports": true}
	initConfigSystems       = []string{"linux", "macos", "windows"}
	initEmptyDirs           = []string{"assets", "results", "preflight", "candidates", "bound", "reports"}
	requirePlatformFn       = RequirePlatform
	requireReviewFn         = func(doc map[string]any) error { return bundles.ValidateBundleSemantics(doc) }
)

type InitWorkspaceOptions struct {
	OutDir  string
	Bundles []string
}

type loadedBundle struct {
	name, source string
	raw          []byte
}

func InitWorkspace(ctx context.Context, opts InitWorkspaceOptions) (map[string]any, error) {
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	if _, err := requirePlatformFn(PlatformPair{"Linux", "x64"}, PlatformPair{"Windows", "x64"}, PlatformPair{"Darwin", "arm64"}); err != nil {
		return nil, err
	}
	specs, explicit := opts.Bundles, len(opts.Bundles) > 0
	if !explicit {
		ws, err := bundles.WorkspaceBundles()
		if err != nil || len(ws) == 0 {
			return nil, NewPrepError("package_resource_invalid", 4, nil)
		}
		specs = ws
	}
	loaded, err := loadInitBundles(ctx, specs)
	if err != nil {
		return nil, err
	}
	templates := make(map[string][]byte, len(initConfigSystems))
	for _, sys := range initConfigSystems {
		if templates[sys], err = communityResourceBytes("configs/" + sys + ".example.toml"); err != nil {
			return nil, err
		}
	}
	readmeRaw, err := communityResourceBytes("README.md")
	if err != nil || !utf8.Valid(readmeRaw) {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	outDir, root, err := prepareWorkspaceOutput(opts.OutDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	readmePath, err := rootWriteStream(root, outDir, "README.md", strings.NewReader(strings.ReplaceAll(string(readmeRaw), "{{WORKSPACE}}", outDir)))
	if err != nil {
		return nil, err
	}
	bundleMaps, names := make([]map[string]any, 0, len(loaded)), make([]string, 0, len(loaded))
	for _, item := range loaded {
		if err := proctree.ContextErr(ctx); err != nil {
			return nil, err
		}
		bPath, err := rootWriteStream(root, outDir, "bundles/"+item.name+".json", bytes.NewReader(item.raw))
		if err != nil {
			return nil, err
		}
		bundleMaps = append(bundleMaps, map[string]any{"bundle": item.name, "bundle_path": bPath, "bundle_sha256": evidence.SHA256Bytes(item.raw), "bundle_source": item.source})
		names = append(names, item.name)
	}
	cfgPaths := make(map[string]any, len(initConfigSystems))
	for _, sys := range initConfigSystems {
		p, err := rootWriteStream(root, outDir, "configs/"+sys+".example.toml", bytes.NewReader(templates[sys]))
		if err != nil {
			return nil, err
		}
		cfgPaths[sys] = p
	}
	for _, dir := range initEmptyDirs {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return nil, mapOutputTreeErr(err)
		}
	}
	required := append([]string(nil), names...)
	if !explicit {
		defaults, err := bundles.DefaultBundles()
		if err != nil {
			return nil, NewPrepError("package_resource_invalid", 4, nil)
		}
		if filtered := slices.DeleteFunc(append([]string(nil), names...), func(n string) bool { return !slices.Contains(defaults, n) }); len(filtered) > 0 {
			required = filtered
		}
	}
	first := bundleMaps[0]
	doc := map[string]any{
		"kind": communityInitKind, "schema_version": evidence.SchemaVersion, "out": outDir,
		"model_requests_sent": 0, "ready_to_run": false, "bundles": bundleMaps, "default_bundles": required,
		"bundle": first["bundle"], "bundle_path": first["bundle_path"], "bundle_sha256": first["bundle_sha256"],
		"readme": readmePath, "configs": cfgPaths, "preparation": filepath.Join(outDir, "preparation.json"),
	}
	if _, err := rootWriteJSON(root, outDir, "preparation.json", doc); err != nil {
		return nil, err
	}
	delete(doc, "kind")
	delete(doc, "schema_version")
	return doc, nil
}

func loadInitBundles(ctx context.Context, specs []string) ([]loadedBundle, error) {
	known, err := bundles.BundleNames()
	if err != nil {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	loaded, seen := make([]loadedBundle, 0, len(specs)), make(map[string]bool, len(specs))
	for _, spec := range specs {
		if err := proctree.ContextErr(ctx); err != nil {
			return nil, err
		}
		if strings.TrimSpace(spec) == "" {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		var name, source string
		var raw []byte
		var doc map[string]any
		if slices.Contains(known, spec) {
			if raw, err = bundles.BundleBytes(spec); err == nil {
				doc, err = bundles.ValidateBundleBytes(raw)
			}
			if err != nil {
				return nil, NewPrepError("package_resource_invalid", 4, nil)
			}
			name, source = spec, "builtin"
		} else {
			exp, e1 := expandUserPath(spec)
			res, e2 := evidence.ResolvePathStrict(exp)
			info, e3 := os.Stat(res)
			raw, err = os.ReadFile(res)
			if e1 != nil || e2 != nil || e3 != nil || !info.Mode().IsRegular() || err != nil {
				return nil, NewPrepError("invalid_input", 2, nil)
			}
			if doc, err = bundles.ValidateBundleBytes(raw); err != nil {
				return nil, NewPrepError("invalid_input", 2, nil)
			}
			base := filepath.Base(res)
			stem := base
			if i := strings.LastIndexByte(base, '.'); i > 0 && i < len(base)-1 && strings.Trim(base[:i], ".") != "" {
				stem = base[:i]
			}
			if validBundleNameRe.MatchString(stem) {
				name = stem
			} else if bid, ok := doc["bundle_id"].(string); ok && validBundleNameRe.MatchString(bid) {
				name = bid
			} else {
				return nil, NewPrepError("invalid_input", 2, nil)
			}
			source = "local"
		}
		if seen[name] {
			return nil, &PreparationError{Reason: "invalid_input", Code: 2, Err: &evidence.ContractError{Field: "bundle", Reason: "duplicate bundle"}}
		}
		if err := requireReviewFn(doc); err != nil {
			if ce, ok := errors.AsType[*evidence.ContractError](err); ok && ce.Field == "bundle.review_records" && ce.Reason == "human_corpus_review_required" {
				return nil, NewPrepError("human_corpus_review_required", 4, nil)
			}
			return nil, NewPrepError("package_resource_invalid", 4, nil)
		}
		seen[name], loaded = true, append(loaded, loadedBundle{name, source, raw})
	}
	if len(loaded) == 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	return loaded, nil
}

func communityResourceBytes(rel string) ([]byte, error) {
	if rel == "" || strings.ContainsAny(rel, "\\\x00:") || strings.HasPrefix(rel, "/") || path.Clean(rel) != rel || strings.Contains("/"+rel+"/", "/../") {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	raw, err := fs.ReadFile(embeddeddata.FS(), "community/"+rel)
	if err != nil {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	return raw, nil
}

func prepareWorkspaceOutput(rawOut string) (string, *os.Root, error) {
	norm, resolved, err := resolveTargetDir(rawOut, false)
	if err != nil {
		return "", nil, err
	}
	info, lErr := os.Lstat(norm)
	if errors.Is(lErr, os.ErrNotExist) {
		r, err := openRootDir(resolved, true)
		return resolved, r, err
	}
	if lErr != nil || !isNonSymlinkDir(info) {
		return "", nil, firstNonNilErr(lErr, NewPrepError("output_exists", 2, nil))
	}
	entries, err := os.ReadDir(norm)
	if err != nil {
		return "", nil, err
	}
	for _, e := range entries {
		if !managedWorkspaceSubdirs[e.Name()] || !isRegularDir(filepath.Join(norm, e.Name())) {
			return "", nil, NewPrepError("output_exists", 2, nil)
		}
	}
	r, err := openRootDir(resolved, false)
	return resolved, r, err
}

func SyncWorkspaceBundles(workspace string) bool { return syncWorkspaceBundles(workspace, nil) }

func SyncWorkspaceBundlePath(bundlePath string) bool {
	abs, err := evidence.AbsolutePreserveLinks(strings.TrimSpace(bundlePath))
	cand := filepath.Clean(abs)
	parent := filepath.Dir(cand)
	if strings.TrimSpace(bundlePath) == "" || err != nil || filepath.Ext(cand) != ".json" || filepath.Base(parent) != "bundles" || !fileio.IsRegularNonSymlink(cand) || !isRegularDir(parent) {
		return false
	}
	ws, err := evidence.ResolvePathStrict(filepath.Dir(parent))
	if err != nil || !fileio.IsRegularNonSymlink(filepath.Join(ws, "preparation.json")) {
		return false
	}
	return syncWorkspaceBundles(ws, []string{strings.TrimSuffix(filepath.Base(cand), ".json")})
}

func recordedBundleSHA(prep, item map[string]any, name string) (string, bool) {
	if s, ok := item["bundle_sha256"].(string); ok {
		return s, true
	}
	if prep["bundle"] == name {
		s, ok := prep["bundle_sha256"].(string)
		return s, ok
	}
	return "", false
}

func syncWorkspaceBundles(workspace string, names []string) bool {
	ws, err := evidence.ResolvePathStrict(strings.TrimSpace(workspace))
	if strings.TrimSpace(workspace) == "" || err != nil {
		return false
	}
	prepPath, bundlesDir := filepath.Join(ws, "preparation.json"), filepath.Join(ws, "bundles")
	prep := readStrictJSONMap(prepPath)
	rawEntries, okEntries := prep["bundles"].([]any)
	known, kErr := bundles.BundleNames()
	if prep == nil || !isRegularDir(bundlesDir) || prep["kind"] != communityInitKind || !okEntries || kErr != nil {
		return false
	}
	updated, dirty := false, false
	setSHA := func(item map[string]any, name, sha string) {
		if cur, ok := item["bundle_sha256"].(string); !ok || cur != sha {
			item["bundle_sha256"], dirty = sha, true
		}
		if prep["bundle"] == name {
			if top, ok := prep["bundle_sha256"].(string); !ok || top != sha {
				prep["bundle_sha256"], dirty = sha, true
			}
		}
	}
	for _, rawItem := range rawEntries {
		item, _ := rawItem.(map[string]any)
		name, _ := item["bundle"].(string)
		target := filepath.Join(bundlesDir, name+".json")
		if name == "" || !slices.Contains(known, name) || (names != nil && !slices.Contains(names, name)) || !fileio.IsRegularNonSymlink(target) {
			continue
		}
		expectedRaw, e1 := bundles.BundleBytes(name)
		currentRaw, e2 := os.ReadFile(target)
		if e1 != nil || e2 != nil {
			return false
		}
		expSHA, curSHA := evidence.SHA256Bytes(expectedRaw), evidence.SHA256Bytes(currentRaw)
		if curSHA == expSHA {
			setSHA(item, name, expSHA)
			continue
		}
		if rec, ok := recordedBundleSHA(prep, item, name); !ok || curSHA != rec || item["bundle_source"] != "builtin" {
			continue
		}
		if atomicWriteFile(target, expectedRaw) != nil {
			return false
		}
		item["bundle_source"], updated = "builtin", true
		setSHA(item, name, expSHA)
	}
	if names == nil {
		staged, sDirty, err := stageMissingWorkspaceBundles(prep, bundlesDir)
		if err != nil {
			return false
		}
		updated, dirty = updated || staged, dirty || sDirty
	}
	if dirty {
		if rawPrep, err := marshalIndentedJSON(prep); err != nil || atomicWriteFile(prepPath, rawPrep) != nil {
			return false
		}
	}
	return updated || dirty
}

func stageMissingWorkspaceBundles(prep map[string]any, bundlesDir string) (bool, bool, error) {
	wsBundles, err := bundles.WorkspaceBundles()
	defBundles, dErr := bundles.DefaultBundles()
	rawEntries, _ := prep["bundles"].([]any)
	if err != nil || dErr != nil || len(wsBundles) == 0 || len(rawEntries) == 0 {
		return false, false, err
	}
	if rawDef, exists := prep["default_bundles"]; exists {
		items, ok := rawDef.([]any)
		if !ok || len(items) != len(defBundles) || slices.ContainsFunc(items, func(it any) bool { s, ok := it.(string); return !ok || !slices.Contains(defBundles, s) }) {
			return false, false, nil
		}
	}
	present, names := make(map[string]bool, len(rawEntries)), make([]string, 0, len(rawEntries))
	for _, rawItem := range rawEntries {
		item, _ := rawItem.(map[string]any)
		name, ok := item["bundle"].(string)
		isBuiltin := item["bundle_source"] == "builtin"
		if !isBuiltin && item["bundle_source"] == nil {
			rec, okRec := recordedBundleSHA(prep, item, name)
			raw, bErr := bundles.BundleBytes(name)
			isBuiltin = okRec && bErr == nil && rec == evidence.SHA256Bytes(raw)
		}
		if !ok || !isBuiltin {
			return false, false, nil
		}
		present[name], names = true, append(names, name)
	}
	if !bundles.IsStandardWorkspaceBundleSet(names) {
		return false, false, nil
	}
	stagedAny, dirty := false, false
	for _, name := range wsBundles {
		if present[name] {
			continue
		}
		expectedRaw, err := bundles.BundleBytes(name)
		if err != nil {
			return false, false, err
		}
		expSHA, target, wrote := evidence.SHA256Bytes(expectedRaw), filepath.Join(bundlesDir, name+".json"), false
		if info, statErr := os.Lstat(target); statErr == nil {
			if existingRaw, err := os.ReadFile(target); isSymlinkOrNonRegular(info) || (err == nil && evidence.SHA256Bytes(existingRaw) != expSHA) {
				continue
			} else if err != nil {
				return false, false, err
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return false, false, statErr
		} else if err := atomicWriteFile(target, expectedRaw); err != nil {
			return false, false, err
		} else {
			wrote = true
		}
		rawEntries = append(rawEntries, map[string]any{"bundle": name, "bundle_path": target, "bundle_sha256": expSHA, "bundle_source": "builtin"})
		present[name], stagedAny, dirty = true, stagedAny || wrote, true
	}
	if dirty {
		prep["bundles"] = rawEntries
	}
	return stagedAny, dirty, nil
}

type ConfigAssetsOptions struct{ ModelPath, EnginePath, OutDir string }
type fileRecordDoc struct {
	Path   string
	Bytes  int64
	SHA256 string
}

func statFileRecord(target string) (fileRecordDoc, error) {
	info, err := os.Stat(target)
	if err != nil {
		return fileRecordDoc{}, err
	}
	if !info.Mode().IsRegular() {
		return fileRecordDoc{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	resolved, err := evidence.ResolvePathStrict(target)
	return fileRecordDoc{Path: resolved, Bytes: info.Size()}, err
}

func hashFileRecord(ctx context.Context, target string) (fileRecordDoc, error) {
	if _, err := statFileRecord(target); err != nil {
		return fileRecordDoc{}, err
	}
	id, err := config.HashFile(ctx, target, "")
	return fileRecordDoc{id.Path, id.Size, id.SHA256}, err
}

func ExportConfigAssets(ctx context.Context, opts ConfigAssetsOptions) (map[string]any, error) {
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	if _, err := requirePlatformFn(PlatformPair{"Linux", "x64"}); err != nil {
		return nil, err
	}
	finalOut, err := validateNewPath(opts.OutDir, []string{opts.ModelPath, opts.EnginePath})
	if err != nil {
		return nil, err
	}
	modelRec, err := statFileRecord(opts.ModelPath)
	if err != nil {
		return nil, err
	}
	engineRec, err := hashFileRecord(ctx, opts.EnginePath)
	if err != nil {
		return nil, err
	}
	metadata, err := config.ReadGGUFMetadata(modelRec.Path)
	if err != nil {
		if _, ok := errors.AsType[*os.PathError](err); ok || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return nil, err
		}
		if _, ok := errors.AsType[*os.SyscallError](err); ok {
			return nil, err
		}
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	rawTpl := metadata["tokenizer.chat_template"]
	if rawTpl == nil || rawTpl == "" || rawTpl == false || rawTpl == int64(0) || rawTpl == uint64(0) || rawTpl == float64(0) {
		rawTpl = metadata["tokenizer.chat_template.default"]
	}
	tpl, ok := rawTpl.(string)
	if !ok || strings.TrimSpace(tpl) == "" || !utf8.ValidString(tpl) {
		return nil, NewPrepError("model_chat_template_required", 2, nil)
	}
	libs, err := collectSharedLibrariesWithEngine(ctx, engineRec)
	if err != nil {
		return nil, err
	}
	root, err := openRootDir(finalOut, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	tplBytes := []byte(tpl)
	tplPath, err := rootWriteStream(root, finalOut, "chat-template.jinja", bytes.NewReader(tplBytes))
	if err != nil {
		return nil, err
	}
	tplRec, err := hashFileRecord(ctx, tplPath)
	if err != nil || tplRec.SHA256 != evidence.SHA256Bytes(tplBytes) {
		return nil, firstNonNilErr(err, NewPrepError("serialization_mismatch", 4, nil))
	}
	manifestPath, err := rootWriteJSON(root, finalOut, "engine-sha256.json", libs)
	if err != nil {
		return nil, err
	}
	libsAny := make(map[string]any, len(libs))
	for k, v := range libs {
		libsAny[k] = v
	}
	return map[string]any{
		"out": finalOut, "model_requests_sent": 0, "ready_to_run": false,
		"model": map[string]any{"path": modelRec.Path, "bytes": modelRec.Bytes},
		"engine": map[string]any{"path": engineRec.Path, "bytes": engineRec.Bytes, "sha256": engineRec.SHA256},
		"template": map[string]any{"path": tplRec.Path, "bytes": tplRec.Bytes, "sha256": tplRec.SHA256},
		"runtime_library_manifest": manifestPath, "libraries": libsAny,
	}, nil
}

func collectSharedLibrariesWithEngine(ctx context.Context, engineRec fileRecordDoc) (map[string]string, error) {
	engineResolved, err := evidence.ResolvePathStrict(engineRec.Path)
	if err != nil {
		return nil, err
	}
	engineDir, engineName := filepath.Dir(engineResolved), filepath.Base(engineResolved)
	seenFold, result := map[string]bool{foldCase(engineName): true}, map[string]string{engineName: engineRec.SHA256}
	entries, err := os.ReadDir(engineDir)
	if err != nil {
		return nil, err
	}
	var matched []string
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".so") || strings.Contains(n, ".so.") {
			matched = append(matched, n)
		}
	}
	sort.Strings(matched)
	for _, name := range matched {
		if err := proctree.ContextErr(ctx); err != nil {
			return nil, err
		}
		cand := filepath.Join(engineDir, name)
		resolved, rErr := evidence.ResolvePathStrict(cand)
		var info os.FileInfo
		if rErr == nil {
			info, rErr = os.Stat(resolved)
		}
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) || errors.Is(rErr, syscall.ELOOP) || strings.Contains(rErr.Error(), "too many levels of symbolic links") {
				return nil, NewPrepError("invalid_library_manifest", 2, nil)
			}
			return nil, rErr
		}
		folded := foldCase(name)
		if !fileio.IsWithinRoot(resolved, engineDir) || !info.Mode().IsRegular() || seenFold[folded] {
			return nil, NewPrepError("invalid_library_manifest", 2, nil)
		}
		rec, err := hashFileRecord(ctx, cand)
		if err != nil {
			return nil, err
		}
		seenFold[folded], result[name] = true, rec.SHA256
	}
	return result, nil
}
