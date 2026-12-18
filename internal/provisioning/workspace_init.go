package provisioning

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"inferyard/internal/bundles"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/evidence"
)

const communityInitKind = "community_init.v1"

var (
	validBundleNameRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	managedWorkspaceSubdirs = map[string]bool{"models": true, "engines": true, "results": true, "reports": true}
	initConfigSystems       = []string{"linux", "macos", "windows"}
	initEmptyDirs           = []string{"assets", "results", "preflight", "candidates", "bound", "reports"}

	// Package-level hooks for deterministic cross-platform unit tests.
	requirePlatformFn = RequirePlatform
	requireReviewFn   = defaultRequireReview
)

// InitWorkspaceOptions configures offline starter workspace initialization.
type InitWorkspaceOptions struct {
	OutDir  string
	Bundles []string // empty = all bundles.WorkspaceBundles(); non-empty = explicit names or local paths
}

type loadedBundle struct {
	name   string
	raw    []byte
	source string
}

type initBundleEntry struct {
	Bundle       string `json:"bundle"`
	BundlePath   string `json:"bundle_path"`
	BundleSHA256 string `json:"bundle_sha256"`
	BundleSource string `json:"bundle_source"`
}

type initConfigsDoc struct {
	Linux   string `json:"linux"`
	MacOS   string `json:"macos"`
	Windows string `json:"windows"`
}

type communityInitDoc struct {
	Kind              string            `json:"kind"`
	SchemaVersion     int               `json:"schema_version"`
	Out               string            `json:"out"`
	ModelRequestsSent int               `json:"model_requests_sent"`
	ReadyToRun        bool              `json:"ready_to_run"`
	Bundles           []initBundleEntry `json:"bundles"`
	DefaultBundles    []string          `json:"default_bundles"`
	Bundle            string            `json:"bundle"`
	BundlePath        string            `json:"bundle_path"`
	BundleSHA256      string            `json:"bundle_sha256"`
	Readme            string            `json:"readme"`
	Configs           initConfigsDoc    `json:"configs"`
	Preparation       string            `json:"preparation"`
}

// InitWorkspace exports a reviewed starter workspace matching Python community_workspace.initialize.
func InitWorkspace(ctx context.Context, opts InitWorkspaceOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if _, err := requirePlatformFn(
		PlatformPair{System: "Linux", Arch: "x64"},
		PlatformPair{System: "Windows", Arch: "x64"},
		PlatformPair{System: "Darwin", Arch: "arm64"},
	); err != nil {
		return nil, err
	}
	specs, explicit, err := selectInitBundles(opts.Bundles)
	if err != nil {
		return nil, err
	}
	loaded, err := loadInitBundles(ctx, specs)
	if err != nil {
		return nil, err
	}
	templates, readmeRaw, err := loadCommunityTemplates()
	if err != nil {
		return nil, err
	}

	out, err := prepareWorkspaceOutput(opts.OutDir)
	if err != nil {
		return nil, err
	}
	defer out.close()

	readmePath, err := out.writeFile("README.md", []byte(strings.ReplaceAll(string(readmeRaw), "{{WORKSPACE}}", out.path)))
	if err != nil {
		return nil, err
	}
	entries, bundleMaps, names, err := writeWorkspaceBundles(ctx, out, loaded)
	if err != nil {
		return nil, err
	}
	cfgPaths := make(map[string]string, len(initConfigSystems))
	for _, sys := range initConfigSystems {
		p, wErr := out.writeFile("configs/"+sys+".example.toml", templates[sys])
		if wErr != nil {
			return nil, wErr
		}
		cfgPaths[sys] = p
	}
	for _, dir := range initEmptyDirs {
		if _, mErr := out.mkdir(dir); mErr != nil {
			return nil, mErr
		}
	}
	required, err := defaultInitScope(names, explicit)
	if err != nil {
		return nil, err
	}

	first, prepPath := entries[0], filepath.Join(out.path, "preparation.json")
	doc := communityInitDoc{
		Kind:              communityInitKind,
		SchemaVersion:     evidence.SchemaVersion,
		Out:               out.path,
		ModelRequestsSent: 0,
		ReadyToRun:        false,
		Bundles:           entries,
		DefaultBundles:    required,
		Bundle:            first.Bundle,
		BundlePath:        first.BundlePath,
		BundleSHA256:      first.BundleSHA256,
		Readme:            readmePath,
		Configs:           initConfigsDoc{Linux: cfgPaths["linux"], MacOS: cfgPaths["macos"], Windows: cfgPaths["windows"]},
		Preparation:       prepPath,
	}
	if _, err := out.writeJSON("preparation.json", doc); err != nil {
		return nil, err
	}
	if err := out.verifyIdentity(); err != nil {
		return nil, err
	}

	return map[string]any{
		"out":                 out.path,
		"model_requests_sent": 0,
		"ready_to_run":        false,
		"bundles":             bundleMaps,
		"default_bundles":     required,
		"bundle":              first.Bundle,
		"bundle_path":         first.BundlePath,
		"bundle_sha256":       first.BundleSHA256,
		"readme":              readmePath,
		"configs":             map[string]any{"linux": cfgPaths["linux"], "macos": cfgPaths["macos"], "windows": cfgPaths["windows"]},
		"preparation":         prepPath,
	}, nil
}

func loadCommunityTemplates() (map[string][]byte, []byte, error) {
	templates := make(map[string][]byte, len(initConfigSystems))
	for _, sys := range initConfigSystems {
		raw, err := communityResourceBytes("configs/" + sys + ".example.toml")
		if err != nil {
			return nil, nil, err
		}
		templates[sys] = raw
	}
	readmeRaw, err := communityResourceBytes("README.md")
	if err != nil || !utf8.Valid(readmeRaw) {
		return nil, nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	return templates, readmeRaw, nil
}

func writeWorkspaceBundles(ctx context.Context, out *outputDir, loaded []loadedBundle) ([]initBundleEntry, []map[string]any, []string, error) {
	entries := make([]initBundleEntry, 0, len(loaded))
	bundleMaps := make([]map[string]any, 0, len(loaded))
	names := make([]string, 0, len(loaded))
	for _, item := range loaded {
		if err := checkCtx(ctx); err != nil {
			return nil, nil, nil, err
		}
		bPath, err := out.writeFile("bundles/"+item.name+".json", item.raw)
		if err != nil {
			return nil, nil, nil, err
		}
		sha := evidence.SHA256Bytes(item.raw)
		entries = append(entries, initBundleEntry{
			Bundle: item.name, BundlePath: bPath, BundleSHA256: sha, BundleSource: item.source,
		})
		bundleMaps = append(bundleMaps, map[string]any{
			"bundle": item.name, "bundle_path": bPath, "bundle_sha256": sha, "bundle_source": item.source,
		})
		names = append(names, item.name)
	}
	return entries, bundleMaps, names, nil
}

func defaultRequireReview(doc map[string]any) error { return bundles.ValidateBundleSemantics(doc) }

func selectInitBundles(explicit []string) ([]string, bool, error) {
	if len(explicit) > 0 {
		return append([]string(nil), explicit...), true, nil
	}
	ws, err := bundles.WorkspaceBundles()
	if err != nil || len(ws) == 0 {
		return nil, false, NewPrepError("package_resource_invalid", 4, nil)
	}
	return ws, false, nil
}

func defaultInitScope(names []string, explicit bool) ([]string, error) {
	if explicit {
		return append([]string(nil), names...), nil
	}
	defaults, err := bundles.DefaultBundles()
	if err != nil {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	defSet := make(map[string]bool, len(defaults))
	for _, d := range defaults {
		defSet[d] = true
	}
	var filtered []string
	for _, name := range names {
		if defSet[name] {
			filtered = append(filtered, name)
		}
	}
	if len(filtered) > 0 {
		return filtered, nil
	}
	return append([]string(nil), names...), nil
}

func loadInitBundles(ctx context.Context, specs []string) ([]loadedBundle, error) {
	knownList, err := bundles.BundleNames()
	if err != nil {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	known := make(map[string]bool, len(knownList))
	for _, k := range knownList {
		known[k] = true
	}
	loaded := make([]loadedBundle, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if err := checkCtx(ctx); err != nil {
			return nil, err
		}
		if strings.TrimSpace(spec) == "" {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		name, raw, doc, source, err := resolveInitSpec(spec, known)
		if err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, &PreparationError{Reason: "invalid_input", Code: 2, Err: &evidence.ContractError{Field: "bundle", Reason: "duplicate bundle"}}
		}
		if err := enforceBundleReview(doc); err != nil {
			return nil, err
		}
		seen[name] = true
		loaded = append(loaded, loadedBundle{name: name, raw: raw, source: source})
	}
	if len(loaded) == 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	return loaded, nil
}

func resolveInitSpec(spec string, known map[string]bool) (string, []byte, map[string]any, string, error) {
	if known[spec] {
		raw, err := bundles.BundleBytes(spec)
		if err != nil {
			return "", nil, nil, "", NewPrepError("package_resource_invalid", 4, nil)
		}
		doc, err := bundles.ValidateBundleBytes(raw)
		if err != nil {
			return "", nil, nil, "", NewPrepError("package_resource_invalid", 4, nil)
		}
		return spec, raw, doc, "builtin", nil
	}
	expanded, err := expandUserPath(spec)
	if err != nil {
		return "", nil, nil, "", NewPrepError("invalid_input", 2, nil)
	}
	resolved, err := evidence.ResolvePathStrict(expanded)
	if err != nil {
		return "", nil, nil, "", NewPrepError("invalid_input", 2, nil)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, nil, "", NewPrepError("invalid_input", 2, nil)
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return "", nil, nil, "", NewPrepError("invalid_input", 2, nil)
	}
	doc, err := bundles.ValidateBundleBytes(raw)
	if err != nil {
		return "", nil, nil, "", NewPrepError("invalid_input", 2, nil)
	}
	name, err := deriveLocalBundleName(resolved, doc)
	if err != nil {
		return "", nil, nil, "", err
	}
	return name, raw, doc, "local", nil
}

func enforceBundleReview(doc map[string]any) error {
	err := requireReviewFn(doc)
	if err == nil {
		return nil
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) && ce.Field == "bundle.review_records" && ce.Reason == "human_corpus_review_required" {
		return NewPrepError("human_corpus_review_required", 4, nil)
	}
	return NewPrepError("package_resource_invalid", 4, nil)
}

func deriveLocalBundleName(resolved string, doc map[string]any) (string, error) {
	base := filepath.Base(resolved)
	stem := base
	if i := strings.LastIndexByte(base, '.'); i > 0 && i < len(base)-1 && strings.Trim(base[:i], ".") != "" {
		stem = base[:i]
	}
	if validBundleNameRe.MatchString(stem) {
		return stem, nil
	}
	if bid, ok := doc["bundle_id"].(string); ok && validBundleNameRe.MatchString(bid) {
		return bid, nil
	}
	return "", NewPrepError("invalid_input", 2, nil)
}

func expandUserPath(p string) (string, error) {
	if p == "~" {
		return os.UserHomeDir()
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}

func communityResourceBytes(rel string) ([]byte, error) {
	if rel == "" || strings.Contains(rel, `\`) || strings.ContainsRune(rel, '\x00') || strings.HasPrefix(rel, "/") || path.Clean(rel) != rel {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsRune(seg, ':') {
			return nil, NewPrepError("package_resource_invalid", 4, nil)
		}
	}
	raw, err := fs.ReadFile(embeddeddata.FS(), "community/"+rel)
	if err != nil {
		return nil, NewPrepError("package_resource_invalid", 4, nil)
	}
	return raw, nil
}

func prepareWorkspaceOutput(rawOut string) (*outputDir, error) {
	norm, parent, name, err := splitParentPreserveLinks(rawOut)
	if err != nil {
		return nil, err
	}
	info, lErr := os.Lstat(norm)
	if lErr != nil {
		if errors.Is(lErr, os.ErrNotExist) {
			return createNewDir(rawOut, nil)
		}
		return nil, lErr
	}
	if isLinkedInfo(info) || !info.IsDir() {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	dirEntries, err := os.ReadDir(norm)
	if err != nil {
		return nil, err
	}
	for _, entry := range dirEntries {
		if !managedWorkspaceSubdirs[entry.Name()] || !isRegularDir(filepath.Join(norm, entry.Name())) {
			return nil, NewPrepError("output_exists", 2, nil)
		}
	}
	resolved, err := resolveOutputUnderParent(parent, name)
	if err != nil {
		return nil, err
	}
	return openAnchoredDir(resolved, false)
}

func checkCtx(ctx context.Context) error {
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}
