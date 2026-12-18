package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"inferyard/internal/config"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/remote"
)

var safeBundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type candidateRunSpec struct {
	ModelPath          string
	ModelName          string
	EnginePath         string
	EngineName         string
	EngineFamily       string
	Installation       string
	RuntimeReceipt     string
	Bundles            []string
	ContextSize        *int
	ReasoningMode      string
	Backend            string
	ReuseServiceID     string
	InitialExclusivity string
}

type candidateBundleTarget struct {
	bundleID      string
	candidateTOML string
}

func buildInitialJobRecord(jobID, kind string, queued bool, extra map[string]any) map[string]any {
	rec := map[string]any{
		"job_id":            jobID,
		"task_id":           jobID,
		"kind":              kind,
		"status":            "starting",
		"state":             "starting",
		"queued":            queued,
		"preparation_stage": "preparing",
		"code":              nil,
		"created_at":        time.Now().UTC().Format(time.RFC3339),
		"started_at":        nil,
		"finished_at":       nil,
		"evidence_dir":      nil,
		"run_path":          nil,
	}
	for k, v := range extra {
		rec[k] = v
	}
	return rec
}

func buildInitialCandidateRecord(jobID string, spec candidateRunSpec, queued bool) map[string]any {
	bundlesCopy := append([]string(nil), spec.Bundles...)
	return buildInitialJobRecord(jobID, "run", queued, map[string]any{
		"bundle":           bundlesCopy[0],
		"bundles":          bundlesCopy,
		"model_name":       spec.ModelName,
		"engine_name":      spec.EngineName,
		"engine_family":    spec.EngineFamily,
		"backend":          spec.Backend,
		"reasoning_mode":   spec.ReasoningMode,
		"exclusivity":      spec.InitialExclusivity,
		"run_id":           nil,
		"remote_report_id": nil,
	})
}

func validateCandidateRunParams(params map[string]any) (candidateRunSpec, *remote.RPCError) {
	modelRaw := strings.TrimSpace(firstNonEmptyString(params["model_path"], params["model"]))
	if modelRaw == "" {
		return candidateRunSpec{}, &remote.RPCError{Code: "invalid_params", Message: "model_path is required"}
	}
	engineRaw := strings.TrimSpace(firstNonEmptyString(params["installation"], params["engine_path"], params["engine"]))
	if engineRaw == "" {
		return candidateRunSpec{}, &remote.RPCError{Code: "invalid_params", Message: "engine_path is required"}
	}
	bundles, rpcErr := validateCandidateBundles(params["bundles"])
	if rpcErr != nil {
		return candidateRunSpec{}, rpcErr
	}
	ctxSize, reasoningMode, reuseID, rpcErr := validateCandidateOptionalParams(params)
	if rpcErr != nil {
		return candidateRunSpec{}, rpcErr
	}
	modelName := strings.TrimSpace(stringField(params, "model_name"))
	if modelName == "" {
		modelName = filePathStem(modelRaw)
	}
	engPath := strings.TrimSpace(firstNonEmptyString(params["engine_path"], params["engine"], engineRaw))
	return candidateRunSpec{
		ModelPath:          modelRaw,
		ModelName:          modelName,
		EnginePath:         engPath,
		EngineName:         stringField(params, "engine_name"),
		EngineFamily:       strings.TrimSpace(firstNonEmptyString(params["engine_family"], params["family"])),
		Installation:       strings.TrimSpace(stringField(params, "installation")),
		RuntimeReceipt:     strings.TrimSpace(stringField(params, "runtime_receipt")),
		Bundles:            bundles,
		ContextSize:        ctxSize,
		ReasoningMode:      reasoningMode,
		Backend:            strings.TrimSpace(stringField(params, "backend")),
		ReuseServiceID:     reuseID,
		InitialExclusivity: stringField(params, "initial_exclusivity"),
	}, nil
}

func validateCandidateBundles(raw any) ([]string, *remote.RPCError) {
	items, ok := coerceAnyList(raw)
	if !ok || len(items) == 0 {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "bundles must contain at least 1 bundle ID"}
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, isStr := item.(string)
		bid := strings.TrimSpace(s)
		if !isStr || !safeBundleIDPattern.MatchString(bid) {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "invalid bundle ID"}
		}
		if bid == "." || bid == ".." {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "duplicate or invalid bundle ID"}
		}
		if _, dup := seen[bid]; dup {
			return nil, &remote.RPCError{Code: "invalid_params", Message: "duplicate or invalid bundle ID"}
		}
		seen[bid] = struct{}{}
		out = append(out, bid)
	}
	return out, nil
}

func validateCandidateOptionalParams(params map[string]any) (*int, string, string, *remote.RPCError) {
	ctxPtr, rpcErr := parseCandidateContextSize(params)
	if rpcErr != nil {
		return nil, "", "", rpcErr
	}
	reasoningMode, rpcErr := parseCandidateReasoningMode(params)
	if rpcErr != nil {
		return nil, "", "", rpcErr
	}
	reuseID, rpcErr := parseCandidateReuseServiceID(params)
	if rpcErr != nil {
		return nil, "", "", rpcErr
	}
	return ctxPtr, reasoningMode, reuseID, nil
}

func parseCandidateContextSize(params map[string]any) (*int, *remote.RPCError) {
	rawCtx, exists := params["context_size"]
	if !exists || rawCtx == nil {
		return nil, nil
	}
	v := extractOptionalInt(rawCtx)
	if v == nil || *v <= 0 {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "invalid context_size"}
	}
	return v, nil
}

func parseCandidateReasoningMode(params map[string]any) (string, *remote.RPCError) {
	rawMode, exists := params["reasoning_mode"]
	if !exists || rawMode == nil {
		return "", nil
	}
	m, ok := rawMode.(string)
	trimmed := strings.TrimSpace(m)
	if !ok || (trimmed != "" && trimmed != "off" && trimmed != "on") {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid reasoning_mode"}
	}
	return trimmed, nil
}

func parseCandidateReuseServiceID(params map[string]any) (string, *remote.RPCError) {
	rawReuse := params["reuse_service_id"]
	if rawReuse == nil {
		rawReuse = params["service_id"]
	}
	if rawReuse == nil {
		return "", nil
	}
	s, ok := rawReuse.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", &remote.RPCError{Code: "invalid_params", Message: "invalid reuse_service_id"}
	}
	return strings.TrimSpace(s), nil
}

func exeFromRuntimeReceipt(receiptPath string) (string, error) {
	doc, err := readExistingJSONMap(receiptPath)
	if err != nil || len(doc) == 0 {
		return "", errors.New("engine_binary_not_found")
	}
	relBin := stringField(doc, "engine_binary")
	if relBin == "" {
		profile := stringField(doc, "profile")
		if profile != "" && !strings.ContainsAny(profile, "/\\") {
			raw, pErr := fs.ReadFile(embeddeddata.FS(), "community/profile/"+profile+".json")
			if pErr == nil {
				var pDoc map[string]any
				if json.Unmarshal(raw, &pDoc) == nil {
					relBin = stringField(pDoc, "engine_binary")
				}
			}
		}
	}
	if relBin == "" {
		return "", errors.New("engine_binary_not_found")
	}
	return evidence.ResolvePathStrict(filepath.Join(filepath.Dir(receiptPath), relBin))
}

func resolveInstallationForCandidate(ctx context.Context, spec candidateRunSpec, opsDir string) (string, string, error) {
	for _, cand := range []string{spec.Installation, spec.EnginePath} {
		if cand == "" {
			continue
		}
		instFile := cand
		if isExistingDir(cand) {
			instFile = filepath.Join(cand, "installation.json")
		}
		if filepath.Base(instFile) == "installation.json" && isPlainRegularFile(instFile) {
			doc, err := readExistingJSONMap(instFile)
			if err != nil {
				return "", "", err
			}
			return instFile, firstNonEmptyString(doc["family"], spec.EngineFamily), nil
		}
	}
	exePath, err := resolveCandidateEngineBinary(spec)
	if err != nil {
		return "", "", err
	}
	family := spec.EngineFamily
	if family == "" {
		family = "llama-cpp"
	}
	instFile := filepath.Join(opsDir, "auto-installation", "installation.json")
	execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{
		Family:     family,
		Executable: exePath,
		OutPath:    instFile,
	})
	if err != nil {
		return "", "", err
	}
	if execRes.ExitCode != 0 {
		if len(execRes.Limitations) > 0 {
			return "", "", errors.New(execRes.Limitations[0])
		}
		return "", "", errors.New("engine_installation_init_failed")
	}
	return instFile, family, nil
}

func resolveCandidateEngineBinary(spec candidateRunSpec) (string, error) {
	if spec.RuntimeReceipt != "" {
		return exeFromRuntimeReceipt(spec.RuntimeReceipt)
	}
	engPath := spec.EnginePath
	if isExistingDir(engPath) {
		if bin := preparation.ResolveEngineDirBinary(engPath); bin != "" {
			return bin, nil
		}
		return "", errors.New("engine_binary_not_found")
	}
	info, err := os.Stat(engPath)
	if err != nil || info.IsDir() {
		return "", errors.New("engine_binary_not_found")
	}
	if filepath.Base(engPath) == "runtime-receipt.json" {
		return exeFromRuntimeReceipt(engPath)
	}
	if foundRec := preparation.FindBinaryRuntimeReceipt(engPath); foundRec != "" {
		return exeFromRuntimeReceipt(foundRec)
	}
	return evidence.ResolvePathStrict(engPath)
}

func prepareCandidatesSync(
	ctx context.Context, spec candidateRunSpec, opsDir, resultsRoot string, reusedEP *jobServiceEndpoint,
) ([]candidateBundleTarget, int, string, error) {
	if err := os.MkdirAll(filepath.Join(opsDir, "candidates"), 0o700); err != nil {
		return nil, 0, "", err
	}
	if err := os.MkdirAll(filepath.Join(opsDir, "bound"), 0o700); err != nil {
		return nil, 0, "", err
	}
	instPath, family, err := resolveInstallationForCandidate(ctx, spec, opsDir)
	if err != nil {
		return nil, 0, "", err
	}
	port, serverPID, servedModel, err := resolveCandidateTargetEndpoint(reusedEP)
	if err != nil {
		return nil, 0, "", err
	}
	outPaths := make([]string, len(spec.Bundles))
	for i, b := range spec.Bundles {
		outPaths[i] = filepath.Join(opsDir, "candidates", b)
	}
	opts := preparation.CreateCandidateOptions{
		Installation:  instPath,
		Model:         spec.ModelPath,
		Bundle:        spec.Bundles[0],
		Bundles:       spec.Bundles,
		Out:           outPaths[0],
		Outs:          outPaths,
		Results:       resultsRoot,
		Port:          &port,
		ContextSize:   spec.ContextSize,
		ReasoningMode: spec.ReasoningMode,
		ServedModel:   servedModel,
		ServicePID:    serverPID,
	}
	if _, err := preparation.CreateCandidate(ctx, opts); err != nil {
		return nil, 0, "", err
	}
	targets := make([]candidateBundleTarget, len(spec.Bundles))
	for i, b := range spec.Bundles {
		targets[i] = candidateBundleTarget{
			bundleID:      b,
			candidateTOML: filepath.Join(outPaths[i], "candidate.toml"),
		}
	}
	return targets, port, family, nil
}

func resolveCandidateTargetEndpoint(reusedEP *jobServiceEndpoint) (int, *int, string, error) {
	if reusedEP == nil {
		port, err := allocateServicePort(map[int]struct{}{}, false)
		return port, nil, "", err
	}
	port := endpointPort(reusedEP.URL)
	if port <= 0 {
		return 0, nil, "", errors.New("invalid_reused_service_endpoint")
	}
	return port, reusedEP.ServerPID, strings.TrimSpace(reusedEP.ServedModel), nil
}

func filePathStem(raw string) string {
	base := filepath.Base(strings.TrimRight(raw, `/\`))
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		return base[:dot]
	}
	return base
}

func bindCandidateAndReadBackend(
	ctx context.Context, candidateTOML string, ep jobServiceEndpoint, boundDir string,
) (string, string, error) {
	if ep.ServerPID == nil {
		return "", "", errors.New("candidate_bind_failed")
	}
	if _, err := preparation.BindService(ctx, preparation.BindServiceOptions{
		CandidatePath: candidateTOML,
		PID:           *ep.ServerPID,
		Endpoint:      ep.URL,
		OutDir:        boundDir,
	}); err != nil {
		return "", "", err
	}
	boundTOML := filepath.Join(boundDir, "config.toml")
	loaded, err := config.LoadConfigWithBundle(boundTOML)
	if err != nil {
		return "", "", err
	}
	engMap, _ := loaded.Config["engine"].(map[string]any)
	return boundTOML, stringField(engMap, "backend"), nil
}

func discoverLatestRunDir(resultsRoot string, known map[string]struct{}) string {
	dirs := iterJobRunDirsWithMarkers(resultsRoot, 0, []string{"inputs.json", "events.jsonl", "events.jsonl.gz"})
	best := ""
	var bestMod time.Time
	for _, dir := range dirs {
		if _, seen := known[dir]; seen {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(bestMod) {
			best = dir
			bestMod = info.ModTime()
		}
	}
	return best
}
