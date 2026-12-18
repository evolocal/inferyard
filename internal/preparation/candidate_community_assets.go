package preparation

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/cases"

	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

var (
	candVersionPatternRe  = regexp.MustCompile(`\b10743\b.*\badfffbe(?:41)?\b`)
	candPrismReleaseRe    = regexp.MustCompile(`\b(prism-b\d+-[0-9a-f]{7,40})\b`)
	candUpstreamVersionRe = regexp.MustCompile(`\bversion:\s*(\d+)\s*\(([0-9a-f]{7,40})\)`)
	candBuildCommitRe     = regexp.MustCompile(`\(\s*build\s+(\d+)\s*,\s*commit\s+([0-9a-f]{7,40})\s*\)`)
	candBuildTagRe        = regexp.MustCompile(`\b(b\d+-[0-9a-f]{7,40})\b`)
	candLlamaServerVerRe  = regexp.MustCompile(
		`(?:\b10743\b.*\badfffbe(?:41)?\b|\bprism-b\d+-[0-9a-f]{7,40}\b` +
			`|\bversion:\s*\d+\s*\([0-9a-f]{7,40}\)` +
			`|\(\s*build\s+\d+\s*,\s*commit\s+[0-9a-f]{7,40}\s*\)|\bb\d+-[0-9a-f]{7,40}\b)`,
	)
)

func candStatIdentity(rawPath string) (config.FileIdentity, error) {
	info, err := os.Stat(rawPath)
	if err != nil {
		return config.FileIdentity{}, err
	}
	if !info.Mode().IsRegular() {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	resolved, err := evidence.ResolvePathStrict(rawPath)
	if err != nil {
		return config.FileIdentity{}, err
	}
	dev, ino, _ := platforms.FileDeviceInode(resolved)
	return config.FileIdentity{
		Path:    resolved,
		Size:    info.Size(),
		Device:  dev,
		Inode:   ino,
		MtimeNS: info.ModTime().UnixNano(),
	}, nil
}

func candSelectedPreflight(path, system string, targetContext int64) (map[string]any, error) {
	parsed, err := readStrictJSON(path, "invalid_input")
	if err != nil {
		return nil, err
	}
	report, ok := parsed.(map[string]any)
	if !ok || report == nil {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if details, exists := report["details"]; exists {
		report, ok = details.(map[string]any)
		if !ok || report == nil {
			return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
		}
	}
	hw, ok := report["hardware"].(map[string]any)
	if !ok || hw == nil || strVal(hw["platform"]) != system {
		return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
	}
	rec, ok := report["recommendation"].(map[string]any)
	if targetContext > 0 {
		if rawModels, hasModels := report["models"].([]any); hasModels && len(rawModels) > 0 {
			preferredPath := ""
			if rec != nil {
				if sel, okSel := rec["selected"].(map[string]any); okSel && sel != nil {
					preferredPath = strVal(sel["model_path"])
				}
			}
			models := make([]map[string]any, 0, len(rawModels))
			var preferredModel map[string]any
			for _, item := range rawModels {
				if m, okM := item.(map[string]any); okM && m != nil {
					models = append(models, m)
					if preferredPath != "" && strVal(m["path"]) == preferredPath {
						preferredModel = m
					}
				}
			}
			if len(models) > 0 {
				if err := candCheckModelsContextCapacity(models, preferredPath, targetContext); err != nil {
					return nil, err
				}
				evalModels := models
				if preferredModel != nil {
					evalModels = []map[string]any{preferredModel}
				}
				rec, ok = platforms.RecommendWithContext(hw, evalModels, false, targetContext), true
			}
		}
	}
	if !ok || rec == nil || strVal(rec["status"]) != "recommended" {
		return nil, candRecommendationBlockedError(rec)
	}
	sel, ok := rec["selected"].(map[string]any)
	if !ok || sel == nil || strVal(sel["model_path"]) == "" {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	for _, k := range []string{"threads", "context_size", "min_available_memory_bytes", "min_disk_bytes"} {
		if v, okV := strictInt(sel[k]); !okV || v <= 0 {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	mode := strVal(sel["mode"])
	if system == "Darwin" {
		if mode != "cpu" && mode != "metal" {
			return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
		}
	} else {
		if mode != "cpu" && mode != "cuda" {
			return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
		}
	}
	if mode == "cuda" {
		if idx, okIdx := strictInt(sel["gpu_index"]); !okIdx || idx < 0 {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	return deepCopyMap(sel), nil
}

func candLatestPreflight(workspace string) (string, error) {
	root := filepath.Join(workspace, "preflight")
	info, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.IsDir() {
		return "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
	}
	var cands []string
	direct := filepath.Join(root, "device-preflight.json")
	if _, err := os.Stat(direct); err == nil {
		cands = append(cands, direct)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
	}
	var subNames []string
	for _, ent := range entries {
		subNames = append(subNames, ent.Name())
	}
	sort.Strings(subNames)
	for _, name := range subNames {
		p := filepath.Join(root, name, "device-preflight.json")
		if _, err := os.Stat(p); err == nil {
			cands = append(cands, p)
		}
	}
	if len(cands) == 0 {
		return "", nil
	}
	bestPath := ""
	bestMtime := int64(-1)
	for _, p := range cands {
		st, err := os.Stat(p)
		if err != nil {
			return "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
		}
		mt := st.ModTime().UnixNano()
		if bestPath == "" || mt > bestMtime || (mt == bestMtime && p > bestPath) {
			bestPath = p
			bestMtime = mt
		}
	}
	return bestPath, nil
}

func candWorkspaceBundlePath(workspace, bundle string) string {
	if bundle == "" || filepath.IsAbs(bundle) {
		return bundle
	}
	parent, base := splitRawParentBase(bundle)
	if parent == "." && lowerSuffix(base) == "" {
		return filepath.Join(workspace, "bundles", base+".json")
	}
	return bundle
}

func candResolveCommunityInputs(opts CreateCandidateOptions) (preflight, bundle, results string, err error) {
	bundle = opts.Bundle
	if bundle == "" && len(opts.Bundles) == 1 {
		bundle = opts.Bundles[0]
	}
	if opts.Workspace == "" {
		if opts.Preflight == "" || opts.Results == "" || bundle == "" {
			return "", "", "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		return opts.Preflight, bundle, opts.Results, nil
	}
	ws, rErr := evidence.ResolvePathStrict(opts.Workspace)
	if rErr != nil {
		return "", "", "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
	}
	if !isDir(ws) {
		return "", "", "", provisioning.NewPrepError("invalid_workspace", 2, nil)
	}
	provisioning.SyncWorkspaceBundles(ws)
	bundle = candWorkspaceBundlePath(ws, bundle)
	preflight = opts.Preflight
	if preflight == "" {
		preflight, err = candLatestPreflight(ws)
		if err != nil {
			return "", "", "", err
		}
		if preflight == "" {
			return "", "", "", provisioning.NewPrepError("device_preflight_missing", 2, nil)
		}
	}
	for _, p := range []string{preflight, bundle} {
		if _, stErr := os.Stat(p); stErr != nil {
			return "", "", "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
		}
		if _, jErr := readStrictJSON(p, "invalid_input"); jErr != nil {
			return "", "", "", jErr
		}
	}
	results = opts.Results
	if results == "" {
		results = filepath.Join(ws, "results")
	}
	return preflight, bundle, results, nil
}

func candRecommendModel(ctx context.Context, modelPath, results string, opts CreateCandidateOptions) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	diskPath := platforms.ExistingAncestor(results)
	var (
		hw  map[string]any
		err error
	)
	if opts.HardwareProbe != nil {
		hw, err = opts.HardwareProbe(ctx, diskPath)
	} else {
		hw, err = platforms.HardwareSnapshot(ctx, diskPath)
	}
	if err != nil {
		return nil, err
	}
	models, err := platforms.DiscoverModels(ctx, []string{}, modelPath)
	if err != nil {
		return nil, err
	}
	targetCtx, err := candTargetContextSize(opts)
	if err != nil {
		return nil, err
	}
	if err := candCheckModelsContextCapacity(models, "", targetCtx); err != nil {
		return nil, err
	}
	return platforms.RecommendWithContext(hw, models, false, targetCtx), nil
}

func candFreshMacOS(ctx context.Context, selected map[string]any, results string, opts CreateCandidateOptions) (map[string]any, error) {
	fresh, err := candRecommendModel(ctx, strVal(selected["model_path"]), results, opts)
	if err != nil {
		return nil, err
	}
	if strVal(fresh["status"]) != "recommended" {
		return nil, candRecommendationBlockedError(fresh)
	}
	current, ok := fresh["selected"].(map[string]any)
	if !ok || current == nil {
		return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
	}
	if strVal(current["mode"]) != strVal(selected["mode"]) {
		return nil, provisioning.NewPrepError("device_selection_changed_repeat_device_check", 2, nil)
	}
	return deepCopyMap(current), nil
}

func candDirectModelSelection(ctx context.Context, modelPath, results, system string, opts CreateCandidateOptions) (map[string]any, error) {
	rec, err := candRecommendModel(ctx, modelPath, results, opts)
	if err != nil {
		return nil, err
	}
	if strVal(rec["status"]) != "recommended" {
		return nil, candRecommendationBlockedError(rec)
	}
	sel, ok := rec["selected"].(map[string]any)
	if !ok || sel == nil {
		return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
	}
	mode := strVal(sel["mode"])
	if (system == "Darwin" && mode != "cpu" && mode != "metal") ||
		(system != "Darwin" && mode != "cpu" && mode != "cuda") {
		return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
	}
	return deepCopyMap(sel), nil
}

func candCollectDarwinLibraries(ctx context.Context, enginePath string) (map[string]string, config.FileIdentity, error) {
	resolvedEng, err := evidence.ResolvePathStrict(enginePath)
	if err != nil {
		return nil, config.FileIdentity{}, err
	}
	engID, err := config.HashFile(ctx, resolvedEng, "")
	if err != nil {
		return nil, config.FileIdentity{}, wrapPrepError(err)
	}
	engDir, engName := filepath.Dir(resolvedEng), filepath.Base(resolvedEng)
	folder := cases.Fold()
	seen := map[string]bool{folder.String(engName): true}
	result := map[string]string{engName: engID.SHA256}

	entries, err := os.ReadDir(engDir)
	if err != nil {
		return nil, config.FileIdentity{}, err
	}
	var matched []string
	for _, ent := range entries {
		if ok, _ := filepath.Match("*.dylib", ent.Name()); ok {
			matched = append(matched, ent.Name())
		}
	}
	sort.Strings(matched)
	for _, name := range matched {
		if err := candCheckCtx(ctx); err != nil {
			return nil, config.FileIdentity{}, err
		}
		full := filepath.Join(engDir, name)
		resolved, rErr := evidence.ResolvePathStrict(full)
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) || errors.Is(rErr, syscall.ELOOP) ||
				strings.Contains(rErr.Error(), "too many levels of symbolic links") {
				return nil, config.FileIdentity{}, provisioning.NewPrepError("invalid_library_manifest", 2, nil)
			}
			return nil, config.FileIdentity{}, rErr
		}
		info, sErr := os.Stat(resolved)
		if sErr != nil {
			if errors.Is(sErr, os.ErrNotExist) || errors.Is(sErr, syscall.ELOOP) {
				return nil, config.FileIdentity{}, provisioning.NewPrepError("invalid_library_manifest", 2, nil)
			}
			return nil, config.FileIdentity{}, sErr
		}
		folded := folder.String(name)
		if !isRelativeTo(resolved, engDir) || !info.Mode().IsRegular() || seen[folded] {
			return nil, config.FileIdentity{}, provisioning.NewPrepError("invalid_library_manifest", 2, nil)
		}
		id, hErr := config.HashFile(ctx, full, "")
		if hErr != nil {
			return nil, config.FileIdentity{}, wrapPrepError(hErr)
		}
		seen[folded] = true
		result[name] = id.SHA256
	}
	return result, engID, nil
}

func candQueryLlamaVersion(
	ctx context.Context, enginePath string, pattern *regexp.Regexp, opts CreateCandidateOptions,
) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	const timeout = 30 * time.Second
	var (
		stdout, stderr string
		err            error
	)
	if opts.VersionProbe != nil {
		stdout, stderr, err = opts.VersionProbe(ctx, enginePath, timeout)
		if err != nil {
			return "", "", err
		}
	} else {
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(runCtx, enginePath, "--version")
		cmd.Dir = filepath.Dir(enginePath)
		cmd.WaitDelay = 200 * time.Millisecond
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		runErr := cmd.Run()
		stdout = strings.ToValidUTF8(outBuf.String(), "\ufffd")
		stderr = strings.ToValidUTF8(errBuf.String(), "\ufffd")
		if runErr != nil {
			if ctx.Err() != nil {
				return "", "", ctx.Err()
			}
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				return "", "", provisioning.NewPrepError("engine_version_query_failed", 4, map[string]any{
					"exit_code": nil, "timed_out": true,
				})
			}
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				return "", "", provisioning.NewPrepError("engine_version_query_failed", 4, map[string]any{
					"exit_code": exitErr.ExitCode(),
				})
			}
			return "", "", runErr
		}
	}
	if !pattern.MatchString(stdout + stderr) {
		return "", "", provisioning.NewPrepError("unsupported_engine_build_requires_adapter_validation", 2, nil)
	}
	return stdout, stderr, nil
}

func candResolveLlamaServerRelease(stdout, stderr string) (string, error) {
	if candVersionPatternRe.MatchString(stdout + stderr) {
		return engines.Release, nil
	}
	text := stdout + "\n" + stderr
	if m := candPrismReleaseRe.FindStringSubmatch(text); m != nil {
		return m[1], nil
	}
	if m := candUpstreamVersionRe.FindStringSubmatch(text); m != nil {
		return "b" + m[1] + "-" + m[2], nil
	}
	if m := candBuildCommitRe.FindStringSubmatch(text); m != nil {
		return "b" + m[1] + "-" + m[2], nil
	}
	if m := candBuildTagRe.FindStringSubmatch(text); m != nil {
		return m[1], nil
	}
	return "", provisioning.NewPrepError("unsupported_engine_build_requires_adapter_validation", 2, nil)
}
