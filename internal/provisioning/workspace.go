package provisioning

import (
	"bytes"
	"cmp"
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

type (
	InitWorkspaceOptions struct {
		OutDir  string
		Bundles []string
	}
	loadedBundle struct {
		name, source string
		raw          []byte
	}
	ConfigAssetsOptions struct{ ModelPath, EnginePath, OutDir string }
	fileRecordDoc       struct {
		Path   string
		Bytes  int64
		SHA256 string
	}
)

var (
	validBundleNameRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	managedWorkspaceSubdirs = stringSet("models", "engines", "results", "reports")
	initConfigSystems       = []string{"linux", "macos", "windows"}
	initEmptyDirs           = []string{"assets", "results", "preflight", "candidates", "bound", "reports"}
	requirePlatformFn       = RequirePlatform
	requireReviewFn         = func(doc map[string]any) error { return bundles.ValidateBundleSemantics(doc) }
)

func bundleEntryMap(name, bPath, sha, src string) map[string]any {
	return map[string]any{"bundle": name, "bundle_path": bPath, "bundle_sha256": sha, "bundle_source": src}
}
func requirePlatformOnly(allowed ...PlatformPair) error {
	_, err := requirePlatformFn(allowed...)
	return err
}
func InitWorkspace(ctx context.Context, opts InitWorkspaceOptions) (map[string]any, error) {
	err := proctree.ContextErr(ctx)
	tryDo(&err, func() error {
		return requirePlatformOnly(PlatformPair{"Linux", "x64"}, PlatformPair{"Windows", "x64"}, PlatformPair{"Darwin", "arm64"})
	})
	specs, explicit := opts.Bundles, len(opts.Bundles) > 0
	if !explicit && err == nil {
		var wErr error
		specs, wErr = bundles.WorkspaceBundles()
		err = err4If(wErr != nil || len(specs) == 0, "package_resource_invalid")
	}
	loaded := tryGet(&err, func() ([]loadedBundle, error) { return loadInitBundles(ctx, specs) })
	templates := make(map[string][]byte, len(initConfigSystems))
	for _, sys := range initConfigSystems {
		templates[sys] = tryGet(&err, func() ([]byte, error) { return communityResourceBytes("configs/" + sys + ".example.toml") })
	}
	readmeRaw := tryGet(&err, func() ([]byte, error) { return communityResourceBytes("README.md") })
	if err == nil && !utf8.Valid(readmeRaw) {
		err = prepErr4("package_resource_invalid")
	}
	outDir, root := tryGet2(&err, func() (string, *os.Root, error) { return prepareWorkspaceOutput(opts.OutDir) })
	if err != nil {
		return nil, err
	}
	defer root.Close()
	readmePath := tryGet(&err, func() (string, error) {
		return rootWriteStream(root, outDir, "README.md", strings.NewReader(strings.ReplaceAll(string(readmeRaw), "{{WORKSPACE}}", outDir)))
	})
	bundleMaps, names := make([]map[string]any, 0, len(loaded)), make([]string, 0, len(loaded))
	for _, item := range loaded {
		tryDo(&err, func() error { return proctree.ContextErr(ctx) })
		if bPath := tryGet(&err, func() (string, error) {
			return rootWriteStream(root, outDir, "bundles/"+item.name+".json", bytes.NewReader(item.raw))
		}); err == nil {
			bundleMaps, names = append(bundleMaps, bundleEntryMap(item.name, bPath, evidence.SHA256Bytes(item.raw), item.source)), append(names, item.name)
		}
	}
	cfgPaths := make(map[string]any, len(initConfigSystems))
	for _, sys := range initConfigSystems {
		cfgPaths[sys] = tryGet(&err, func() (string, error) {
			return rootWriteStream(root, outDir, "configs/"+sys+".example.toml", bytes.NewReader(templates[sys]))
		})
	}
	for _, dir := range initEmptyDirs {
		tryDo(&err, func() error { return mapOutputTreeErr(root.MkdirAll(dir, 0o755)) })
	}
	required := slices.Clone(names)
	if !explicit && err == nil {
		defaults, dErr := bundles.DefaultBundles()
		if err = err4If(dErr != nil, "package_resource_invalid"); err == nil {
			if filtered := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !slices.Contains(defaults, n) }); len(filtered) > 0 {
				required = filtered
			}
		}
	}
	if err != nil {
		return nil, err
	}
	first := bundleMaps[0]
	doc := map[string]any{"kind": communityInitKind, "schema_version": evidence.SchemaVersion, "out": outDir, "model_requests_sent": 0, "ready_to_run": false, "bundles": bundleMaps, "default_bundles": required, "bundle": first["bundle"], "bundle_path": first["bundle_path"], "bundle_sha256": first["bundle_sha256"], "readme": readmePath, "configs": cfgPaths, "preparation": filepath.Join(outDir, "preparation.json")}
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
		return nil, prepErr4("package_resource_invalid")
	}
	loaded, seen := make([]loadedBundle, 0, len(specs)), make(map[string]bool, len(specs))
	for _, spec := range specs {
		if err := proctree.ContextErr(ctx); err != nil {
			return nil, err
		}
		if strings.TrimSpace(spec) == "" {
			return nil, prepErr("invalid_input")
		}
		name, source, raw, doc := spec, "builtin", []byte(nil), map[string]any(nil)
		if slices.Contains(known, spec) {
			if raw, err = bundles.BundleBytes(spec); err == nil {
				doc, err = bundles.ValidateBundleBytes(raw)
			}
			if err != nil {
				return nil, prepErr4("package_resource_invalid")
			}
		} else {
			exp, e1 := expandUserPath(spec)
			res, e2 := evidence.ResolvePathStrict(exp)
			info, e3 := os.Stat(res)
			raw, err = os.ReadFile(res)
			if e1 != nil || e2 != nil || e3 != nil || !info.Mode().IsRegular() || err != nil {
				return nil, prepErr("invalid_input")
			}
			if doc, err = bundles.ValidateStandaloneBundleBytes(raw); err != nil {
				return nil, prepErr("invalid_input")
			}
			base, stem := filepath.Base(res), filepath.Base(res)
			if i := strings.LastIndexByte(base, '.'); i > 0 && i < len(base)-1 && strings.Trim(base[:i], ".") != "" {
				stem = base[:i]
			}
			name, source = pick(validBundleNameRe.MatchString(stem), stem, strVal(doc, "bundle_id")), "local"
			if !validBundleNameRe.MatchString(name) {
				return nil, prepErr("invalid_input")
			}
		}
		if seen[name] {
			return nil, &PreparationError{Reason: "invalid_input", Code: 2, Err: &evidence.ContractError{Field: "bundle", Reason: "duplicate bundle"}}
		}
		if err := requireReviewFn(doc); err != nil {
			ce, ok := errors.AsType[*evidence.ContractError](err)
			return nil, prepErr4(pick(ok && ce.Field == "bundle.review_records" && ce.Reason == "human_corpus_review_required", "human_corpus_review_required", "package_resource_invalid"))
		}
		seen[name], loaded = true, append(loaded, loadedBundle{name, source, raw})
	}
	return loaded, errIf(len(loaded) == 0, "invalid_input")
}
func communityResourceBytes(rel string) ([]byte, error) {
	if rel == "" || strings.ContainsAny(rel, "\\\x00:") || strings.HasPrefix(rel, "/") || path.Clean(rel) != rel || strings.Contains("/"+rel+"/", "/../") {
		return nil, prepErr4("package_resource_invalid")
	}
	raw, err := fs.ReadFile(embeddeddata.FS(), "community/"+rel)
	return raw, err4If(err != nil, "package_resource_invalid")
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
		return "", nil, cmp.Or(lErr, error(prepErr("output_exists")))
	}
	entries, err := os.ReadDir(norm)
	if err != nil || slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return !managedWorkspaceSubdirs[e.Name()] || !isRegularDir(filepath.Join(norm, e.Name()))
	}) {
		return "", nil, cmp.Or(err, error(prepErr("output_exists")))
	}
	r, err := openRootDir(resolved, false)
	return resolved, r, err
}
func SyncWorkspaceBundles(workspace string) bool { return syncWorkspaceBundles(workspace, nil) }
func SyncWorkspaceBundlePath(bundlePath string) bool {
	abs, err := evidence.AbsolutePreserveLinks(strings.TrimSpace(bundlePath))
	cand, parent := filepath.Clean(abs), filepath.Dir(filepath.Clean(abs))
	if strings.TrimSpace(bundlePath) == "" || err != nil || filepath.Ext(cand) != ".json" || filepath.Base(parent) != "bundles" || !fileio.IsRegularNonSymlink(cand) || !isRegularDir(parent) {
		return false
	}
	ws, err := evidence.ResolvePathStrict(filepath.Dir(parent))
	return err == nil && fileio.IsRegularNonSymlink(filepath.Join(ws, "preparation.json")) && syncWorkspaceBundles(ws, []string{strings.TrimSuffix(filepath.Base(cand), ".json")})
}
func recordedBundleSHA(prep, item map[string]any, name string) (string, bool) {
	if s, ok := item["bundle_sha256"].(string); ok {
		return s, true
	}
	s, ok := prep["bundle_sha256"].(string)
	return pick(prep["bundle"] == name, s, ""), prep["bundle"] == name && ok
}
func syncWorkspaceBundles(workspace string, names []string) bool {
	ws, err := evidence.ResolvePathStrict(strings.TrimSpace(workspace))
	prepPath, bundlesDir := filepath.Join(ws, "preparation.json"), filepath.Join(ws, "bundles")
	prep := readStrictJSONMap(prepPath)
	rawEntries, okEntries := prep["bundles"].([]any)
	known, kErr := bundles.BundleNames()
	if strings.TrimSpace(workspace) == "" || err != nil || prep == nil || !isRegularDir(bundlesDir) || prep["kind"] != communityInitKind || !okEntries || kErr != nil {
		return false
	}
	updated, dirty := false, false
	setSHA := func(item map[string]any, name, sha string) {
		for _, m := range pick(prep["bundle"] == name, []map[string]any{item, prep}, []map[string]any{item}) {
			if cur, ok := m["bundle_sha256"].(string); !ok || cur != sha {
				m["bundle_sha256"], dirty = sha, true
			}
		}
	}
	for _, rawItem := range rawEntries {
		item, _ := rawItem.(map[string]any)
		name := strVal(item, "bundle")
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
	return (!dirty || writeJSONAtomic(prepPath, prep) == nil) && (updated || dirty)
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
		rawEntries, present[name], stagedAny, dirty = append(rawEntries, bundleEntryMap(name, target, expSHA, "builtin")), true, stagedAny || wrote, true
	}
	setIf(prep, dirty, "bundles", rawEntries)
	return stagedAny, dirty, nil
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
	err := proctree.ContextErr(ctx)
	tryDo(&err, func() error { return requirePlatformOnly(PlatformPair{"Linux", "x64"}) })
	finalOut := tryGet(&err, func() (string, error) { return validateNewPath(opts.OutDir, []string{opts.ModelPath, opts.EnginePath}) })
	modelRec := tryGet(&err, func() (fileRecordDoc, error) { return statFileRecord(opts.ModelPath) })
	engineRec := tryGet(&err, func() (fileRecordDoc, error) { return hashFileRecord(ctx, opts.EnginePath) })
	metadata := tryGet(&err, func() (map[string]any, error) {
		m, e := config.ReadGGUFMetadata(modelRec.Path)
		_, isPath := errors.AsType[*os.PathError](e)
		_, isSys := errors.AsType[*os.SyscallError](e)
		if e != nil && !(isPath || isSys || errors.Is(e, os.ErrNotExist) || errors.Is(e, os.ErrPermission)) {
			return nil, prepErr("invalid_input")
		}
		return m, e
	})
	if err != nil {
		return nil, err
	}
	rawTpl := metadata["tokenizer.chat_template"]
	switch rawTpl {
	case nil, "", false, int64(0), uint64(0), float64(0):
		rawTpl = metadata["tokenizer.chat_template.default"]
	}
	tpl, ok := rawTpl.(string)
	if !ok || strings.TrimSpace(tpl) == "" || !utf8.ValidString(tpl) {
		return nil, prepErr("model_chat_template_required")
	}
	libs := tryGet(&err, func() (map[string]string, error) { return collectSharedLibrariesWithEngine(ctx, engineRec) })
	root := tryGet(&err, func() (*os.Root, error) { return openRootDir(finalOut, true) })
	if err != nil {
		return nil, err
	}
	defer root.Close()
	tplBytes := []byte(tpl)
	tplPath := tryGet(&err, func() (string, error) {
		return rootWriteStream(root, finalOut, "chat-template.jinja", bytes.NewReader(tplBytes))
	})
	tplRec := tryGet(&err, func() (fileRecordDoc, error) { return hashFileRecord(ctx, tplPath) })
	if err == nil && tplRec.SHA256 != evidence.SHA256Bytes(tplBytes) {
		err = prepErr4("serialization_mismatch")
	}
	manifestPath := tryGet(&err, func() (string, error) { return rootWriteJSON(root, finalOut, "engine-sha256.json", libs) })
	if err != nil {
		return nil, err
	}
	libsAny := make(map[string]any, len(libs))
	for k, v := range libs {
		libsAny[k] = v
	}
	return map[string]any{
		"out": finalOut, "model_requests_sent": 0, "ready_to_run": false,
		"model": map[string]any{"path": modelRec.Path, "bytes": modelRec.Bytes}, "engine": map[string]any{"path": engineRec.Path, "bytes": engineRec.Bytes, "sha256": engineRec.SHA256},
		"template": map[string]any{"path": tplRec.Path, "bytes": tplRec.Bytes, "sha256": tplRec.SHA256}, "runtime_library_manifest": manifestPath, "libraries": libsAny,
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
		n := e.Name()
		matched = appendIf(matched, strings.HasSuffix(n, ".so") || strings.Contains(n, ".so."), n)
	}
	sort.Strings(matched)
	for _, name := range matched {
		if err := proctree.ContextErr(ctx); err != nil {
			return nil, err
		}
		cand := filepath.Join(engineDir, name)
		resolved, rErr := evidence.ResolvePathStrict(cand)
		info := tryGet(&rErr, func() (os.FileInfo, error) { return os.Stat(resolved) })
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) || errors.Is(rErr, syscall.ELOOP) || strings.Contains(rErr.Error(), "too many levels of symbolic links") {
				return nil, prepErr("invalid_library_manifest")
			}
			return nil, rErr
		}
		if folded := foldCase(name); !fileio.IsWithinRoot(resolved, engineDir) || !info.Mode().IsRegular() || seenFold[folded] {
			return nil, prepErr("invalid_library_manifest")
		} else if rec, err := hashFileRecord(ctx, cand); err != nil {
			return nil, err
		} else {
			seenFold[folded], result[name] = true, rec.SHA256
		}
	}
	return result, nil
}
