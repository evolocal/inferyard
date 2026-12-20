package provisioning

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

// PolystrataModelAcquireOptions configures AcquirePolystrataModel (`model acquire-polystrata`).
type PolystrataModelAcquireOptions struct {
	InstallationPath string
	Family           string
	ModelSize        string
	DataDir          string
	ContextSize      *int
	Backend          string
	ModelSource      string
	GGUFPath         string
	ProxyOrigin      string
	Timeout          time.Duration
	Emitter          *ProgressEmitter
	PlatformInfo     *[2]string
	XcodeCLTCheck    func() bool
	DiskFreeFn       func(string) (int64, error)
	Env              map[string]string
}

var psSlugRE = regexp.MustCompile(`[^a-z0-9._-]+`)

func psSafeSlug(family, model string) string {
	s := strings.Trim(psSlugRE.ReplaceAllString(strings.ToLower(family+"-"+model), "-"), "-.")
	if len(s) > 48 {
		s = s[:48]
	}
	return firstNonEmpty(s, "model")
}

func psAcquireErr(reason, stage string, extra map[string]any) *PreparationError {
	d := FailureDetails(stage, reason)
	for k, v := range extra {
		d[k] = v
	}
	return NewPrepError(reason, 2, d)
}

func psLoadPolystrataInstallation(instPath, system string) (string, string, map[string]any, error) {
	if !psExistsLstat(instPath) || !psIsRegularNonSymlink(instPath) {
		return "", "", nil, psAcquireErr("local_engine_installation_unreadable", "preflight", nil)
	}
	raw, err := os.ReadFile(instPath)
	if err != nil {
		return "", "", nil, psAcquireErr("local_engine_installation_unreadable", "preflight", nil)
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return "", "", nil, psAcquireErr("local_engine_installation_unreadable", "preflight", nil)
	}
	doc, ok := val.(map[string]any)
	if !ok || doc["family"] != "polystrata" {
		return "", "", nil, psAcquireErr("local_engine_installation_rejected", "preflight", nil)
	}
	wdRaw, _ := doc["working_directory"].(string)
	if strings.TrimSpace(wdRaw) == "" {
		return "", "", nil, NewPrepError("local_engine_cwd_invalid", 2, nil)
	}
	instRoot := psDefaultDataPath(wdRaw, wdRaw)
	if !psIsDirPath(instRoot) || psIsLinkedPath(instRoot) {
		return "", "", nil, NewPrepError("local_engine_cwd_invalid", 2, nil)
	}
	instRoot, err = evidence.ResolvePathStrict(instRoot)
	if err != nil {
		return "", "", nil, NewPrepError("local_engine_cwd_invalid", 2, nil)
	}
	if config.ResolvePolystrataSetupScript(instRoot) == "" {
		return "", "", nil, NewPrepError("local_engine_polystrata_layout_invalid", 2, nil)
	}
	pref, _ := doc["executable"].(string)
	venvPy := psPickVenvPython(filepath.Join(instRoot, ".venv"), strings.TrimSpace(pref), system)
	if venvPy == "" && strings.TrimSpace(pref) != "" && psIsRegularNonSymlink(strings.TrimSpace(pref)) {
		if res, rErr := evidence.ResolvePathStrict(strings.TrimSpace(pref)); rErr == nil {
			venvPy = res
		}
	}
	if venvPy == "" {
		return "", "", nil, NewPrepError("polystrata_venv_missing", 2, nil)
	}
	return instRoot, venvPy, doc, nil
}

func psMergePreservedConfig(src, dst string) ([]byte, error) {
	rawNew, err := os.ReadFile(src)
	if err != nil {
		return nil, err
	}
	if !psExistsLstat(dst) || !psIsRegularNonSymlink(dst) {
		return rawNew, nil
	}
	rawOld, err := os.ReadFile(dst)
	if err != nil {
		return rawNew, nil
	}
	oldVal, err1 := canonicaljson.ParseStrict([]byte(strings.TrimPrefix(string(rawOld), "\xef\xbb\xbf")))
	newVal, err2 := canonicaljson.ParseStrict([]byte(strings.TrimPrefix(string(rawNew), "\xef\xbb\xbf")))
	oldObj, ok1 := oldVal.(map[string]any)
	newObj, ok2 := newVal.(map[string]any)
	if err1 != nil || err2 != nil || !ok1 || !ok2 {
		return rawNew, nil
	}
	merged := make(map[string]any, len(oldObj)+len(newObj))
	for k, v := range oldObj {
		merged[k] = v
	}
	for k, v := range newObj {
		merged[k] = v
	}
	if oldEnv, ok := oldObj["env"].(map[string]any); ok {
		combEnv := make(map[string]any, len(oldEnv))
		for k, v := range oldEnv {
			combEnv[k] = v
		}
		if newEnv, ok := merged["env"].(map[string]any); ok {
			for k, v := range newEnv {
				combEnv[k] = v
			}
		}
		merged["env"] = combEnv
	}
	out, err := psMarshalIndentedJSON(merged)
	if err != nil || bytes.Equal(out, rawNew) {
		return rawNew, nil
	}
	return out, nil
}

func psCanonicalizeModelConfigs(instRoot, dataPath string, before map[string]psFileFingerprint, system, reported string) ([]string, string, error) {
	configs := psValidModelConfigs(instRoot, dataPath, system)
	if len(configs) == 0 {
		return nil, "", nil
	}
	instRes, _ := evidence.ResolvePathStrict(instRoot)
	dataRes, _ := evidence.ResolvePathStrict(dataPath)
	reportedRes := ""
	if reported != "" {
		cand := psDefaultDataPath(reported, reported)
		if !filepath.IsAbs(cand) {
			cand = filepath.Join(instRes, cand)
		}
		if psIsRegularNonSymlink(cand) {
			if r, err := evidence.ResolvePathStrict(cand); err == nil {
				reportedRes = r
			}
		}
	}
	type movedPair struct{ src, dst string }
	var moved []movedPair
	movedBySrc := map[string]string{}
	var updatedData []string
	for _, raw := range configs {
		fp, ok := psStatFingerprint(raw)
		if !ok {
			continue
		}
		if prev, had := before[raw]; had && prev == fp && raw != reportedRes {
			continue
		}
		if filepath.Dir(raw) == dataRes || !psIsWithinRoot(raw, instRes) {
			updatedData = append(updatedData, raw)
			continue
		}
		dest := filepath.Join(dataRes, filepath.Base(raw))
		if psExistsLstat(dest) && psIsLinkedPath(dest) {
			continue
		}
		payload, err := psMergePreservedConfig(raw, dest)
		if err != nil {
			continue
		}
		if err := evidence.AtomicBytes(dest, payload); err != nil {
			return nil, "", diskErr(err)
		}
		dstRes, _ := evidence.ResolvePathStrict(dest)
		if dstRes == "" {
			dstRes = dest
		}
		moved = append(moved, movedPair{src: raw, dst: dstRes})
		movedBySrc[raw] = dstRes
	}
	if len(moved) > 0 {
		verified := map[string]bool{}
		for _, c := range psValidModelConfigs(instRoot, dataPath, system) {
			verified[c] = true
		}
		for _, mp := range moved {
			if verified[mp.dst] {
				_ = os.Remove(mp.src)
			}
		}
		configs = psValidModelConfigs(instRoot, dataPath, system)
	}
	cfgSet := map[string]bool{}
	for _, c := range configs {
		cfgSet[c] = true
	}
	if reportedRes != "" {
		mapped := firstNonEmpty(movedBySrc[reportedRes], reportedRes)
		if cfgSet[mapped] {
			return configs, mapped, nil
		}
	}
	for _, mp := range moved {
		if cfgSet[mp.dst] {
			return configs, mp.dst, nil
		}
	}
	for _, u := range updatedData {
		if cfgSet[u] {
			return configs, u, nil
		}
	}
	return configs, "", nil
}

// AcquirePolystrataModel implements `model acquire-polystrata` with 1:1 parity against polystrata_model_acquire.py.
func AcquirePolystrataModel(ctx context.Context, opts PolystrataModelAcquireOptions) (map[string]any, error) {
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 3600 * time.Second
	}
	if timeout < 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	fam, mod := strings.TrimSpace(opts.Family), strings.TrimSpace(opts.ModelSize)
	if fam == "" || mod == "" || strings.ContainsAny(fam+mod, "\x00\r\n") ||
		(opts.ContextSize != nil && (*opts.ContextSize < 1 || *opts.ContextSize > 524288)) ||
		(opts.Backend != "" && !psValidBackends[opts.Backend]) ||
		(opts.ModelSource != "" && !psValidModelSources[opts.ModelSource]) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	sys := NativePlatform().System
	if opts.PlatformInfo != nil {
		sys = opts.PlatformInfo[0]
	}
	instPath := psDefaultDataPath(opts.InstallationPath, opts.InstallationPath)
	instRoot, venvPy, doc, err := psLoadPolystrataInstallation(instPath, sys)
	if err != nil {
		return nil, err
	}
	rawData := opts.DataDir
	if rawData == "" {
		if s, ok := doc["data_dir"].(string); ok {
			rawData = strings.TrimSpace(s)
		}
	}
	dataPath := psDefaultDataPath(rawData, filepath.Join(filepath.Dir(instRoot), "PolyStrata-data"))
	if psExistsLstat(dataPath) && (psIsLinkedPath(dataPath) || !psIsDirPath(dataPath)) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	s1, s3, st := 1, 3, 3
	opts.Emitter.Emit("preflight", 0, nil, &s1, &st, nil, "checking prerequisites", true)
	var blockers []map[string]any
	blockers = append(blockers, psCheckCredentialedEnvURLs(psEnvMap(opts.Env))...)
	blockers = append(blockers, psDetectSiblingMigrationRisk(instRoot, dataPath)...)
	if sys == "Darwin" {
		isPack := strings.EqualFold(fam, "qwen") || strings.EqualFold(fam, "coder")
		if ms := psMatchingCatalogModels(fam, mod, sys, opts.Backend); len(ms) > 0 {
			isPack = false
			for _, e := range ms {
				if e["model_format"] == "strata_pack" {
					isPack = true
					break
				}
			}
		}
		if isPack {
			if _, hasStrata := config.FindPolystrataOnlyEngineBinaries(instRoot, sys, "")["strata"]; !hasStrata {
				chk := opts.XcodeCLTCheck
				if chk == nil {
					chk = func() bool { return psDefaultXcodeCLTCheck(ctx) }
				}
				if !chk() {
					blockers = append(blockers, psMakeBlocker("polystrata_xcode_clt_missing",
						"Xcode Command Line Tools are required to build PolyStrata PolyStrata Pack engine on macOS.",
						"xcode-select --install", nil))
				}
			}
		}
	}
	ggufResolved := ""
	if opts.GGUFPath != "" {
		ggufResolved = psDefaultDataPath(opts.GGUFPath, opts.GGUFPath)
	}
	modelNeeded, _ := psEstimateModelDiskBytes(sys, opts.Backend, fam, mod, ggufResolved, true, dataPath, nil)
	if free, ok := psDiskFreeBytes(dataPath, opts.DiskFreeFn); ok && free < modelNeeded {
		blockers = append(blockers, psDiskBlocker(free, modelNeeded,
			fmt.Sprintf("Insufficient disk space at --data-dir: %.1f GiB free, %.1f GiB required.", float64(free)/float64(platforms.GIB), float64(modelNeeded)/float64(platforms.GIB))))
	}
	if err := psRaisePreflightBlockers(blockers); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		return nil, diskErr(err)
	}
	beforeStats := map[string]psFileFingerprint{}
	for _, cfg := range psValidModelConfigs(instRoot, dataPath, sys) {
		if fp, ok := psStatFingerprint(cfg); ok {
			beforeStats[cfg] = fp
		}
	}
	logPath := filepath.Join(dataPath, fmt.Sprintf(".inferyard-model-%s.log", psSafeSlug(fam, mod)))
	reportedCfg, err := psRunSetupProcess(ctx, psSetupRequest{
		root: instRoot, venvPy: venvPy, dataDir: dataPath, logPath: logPath, mode: "jsonl", system: sys,
		family: fam, model: mod, contextSize: opts.ContextSize, backend: opts.Backend,
		modelSource: opts.ModelSource, gguf: ggufResolved, proxyOrigin: opts.ProxyOrigin, env: opts.Env, timeout: timeout, emitter: opts.Emitter,
	})
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, &s3, &st, nil, "verifying PolyStrata model", true)
	cfgs, primaryCfg, err := psCanonicalizeModelConfigs(instRoot, dataPath, beforeStats, sys, reportedCfg)
	if err != nil {
		return nil, err
	}
	if len(cfgs) == 0 || primaryCfg == "" {
		return nil, psAcquireErr("polystrata_config_missing", "verifying", map[string]any{"log_path": logPath})
	}
	refreshed, err := psBuildInstallation("polystrata", venvPy, instRoot, dataPath, sys)
	if err != nil {
		return nil, psAcquireErr(err.Error(), "verifying", map[string]any{"log_path": logPath})
	}
	mergedRoots := []any{}
	seenRoot := map[string]bool{}
	addRoot := func(v any) {
		if s, ok := v.(string); ok && s != "" && !seenRoot[s] {
			seenRoot[s] = true
			mergedRoots = append(mergedRoots, s)
		}
	}
	if rr, ok := refreshed["runtime_roots"].([]any); ok {
		for _, r := range rr {
			addRoot(r)
		}
	}
	if oldRR, ok := doc["runtime_roots"].([]any); ok {
		for _, r := range oldRR {
			if s, ok := r.(string); ok && psIsDirPath(s) {
				addRoot(s)
			}
		}
	}
	mergedDoc := make(map[string]any, len(doc)+4)
	for k, v := range doc {
		mergedDoc[k] = v
	}
	mergedDoc["executable"], mergedDoc["working_directory"] = refreshed["executable"], refreshed["working_directory"]
	mergedDoc["data_dir"], mergedDoc["runtime_roots"] = refreshed["data_dir"], mergedRoots
	refreshedPath, err := psWriteInstallationFile(instPath, mergedDoc, true)
	if err != nil {
		return nil, psAcquireErr(err.Error(), "verifying", map[string]any{"log_path": logPath})
	}
	pct := 100.0
	opts.Emitter.Emit("verifying", 0, nil, &s3, &st, &pct, "PolyStrata model verified", true)
	return map[string]any{
		"installation_path": refreshedPath, "data_dir": dataPath,
		"model_config_path": primaryCfg, "model_configs": cfgs, "log_path": logPath,
		"family": fam, "model": mod, "ready_to_run": true, "model_requests_sent": 0,
	}, nil
}
