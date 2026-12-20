package core

import (
	"cmp"
	"context"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type preparedCandidateInputs struct {
	u               UserSettings
	workspace       string
	results         string
	normalizedMode  string
	selected        *registryEntry
	model           string
	instKey         string
	expectedDeclSHA string
	family          string
	port            int
	targets         []preparedBundleTarget
}

func (s *Service) PrepareLocalCandidates(ctx context.Context, req LocalCandidateRequest) ([]CandidateRun, *ApiError) {
	in, failure := s.prepareLocalCandidateInputs(ctx, req)
	if failure != nil {
		return nil, failure
	}
	opts, failure := buildLocalCandidateCreateOptions(in, req.ServicePID)
	if failure != nil {
		return nil, failure
	}
	cliKey, generation := s.captureCheckGeneration()
	details, err := s.runPreparation(ctx, func(callCtx context.Context) (map[string]any, error) {
		return createLocalCandidates(callCtx, opts)
	})
	if failure := validateLocalCandidateCreateResult(ctx, err, in.selected.installation, in.instKey); failure != nil {
		return nil, failure
	}
	inline := parseInlineCandidateDescriptionsMap(details, in.targets)
	return s.collectPreparedCandidates(ctx, in, inline, cliKey, generation)
}

func (s *Service) prepareLocalCandidateInputs(ctx context.Context, req LocalCandidateRequest) (preparedCandidateInputs, *ApiError) {
	if ctx != nil && ctx.Err() != nil {
		return preparedCandidateInputs{}, Err("cancelled")
	}
	u := s.userSettings()
	workspace, results := workspaceRoot(u), s.resultsRoot(u)
	if workspace == nil || results == nil || len(req.Bundles) < 1 {
		return preparedCandidateInputs{}, Err("invalid_request")
	}
	normalizedMode, ok := resolveOptionalReasoningMode(req.ReasoningMode, u.ReasoningMode)
	if !ok {
		return preparedCandidateInputs{}, Err("invalid_request")
	}
	selectedEntry, found := findRegistryEntry(s.registry().engines, req.EngineName)
	if !found {
		return preparedCandidateInputs{}, Err("not_found")
	}
	model, failure := s.resourcePath(req.ModelName, false)
	if failure != nil {
		return preparedCandidateInputs{}, failure
	}
	instKey, expectedDeclSHA, failure := s.checkCachedInstallationEligibility(&selectedEntry)
	if failure != nil {
		return preparedCandidateInputs{}, failure
	}
	port, failure := resolveCandidatePort(req.ServicePID, req.Endpoint)
	if failure != nil {
		return preparedCandidateInputs{}, failure
	}
	targets, failure := resolvePreparedBundleTargets(ctx, *workspace, req.Bundles)
	if failure != nil {
		return preparedCandidateInputs{}, failure
	}
	return preparedCandidateInputs{
		u: u, workspace: *workspace, results: *results, normalizedMode: normalizedMode,
		selected: &selectedEntry, model: model, instKey: instKey,
		expectedDeclSHA: expectedDeclSHA, family: s.resolveEngineFamilyFast(&selectedEntry),
		port: port, targets: targets,
	}, nil
}

func resolveOptionalReasoningMode(reqMode, userMode string) (string, bool) {
	rawMode := cmp.Or(strings.TrimSpace(reqMode), strings.TrimSpace(userMode))
	if rawMode == "" {
		return "", true
	}
	return ParseReasoningMode(rawMode)
}

func (s *Service) checkCachedInstallationEligibility(selected *registryEntry) (string, string, *ApiError) {
	if selected.installation == "" {
		return "", "", nil
	}
	instKey := installationKey(selected.installation)
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if cached, ok := s.checks[selected.path]; ok && cached.verified && cached.key == instKey {
		if cached.result.State == EngineCheckIneligible {
			return "", "", &ApiError{Code: "local_engine_installation_rejected", Limitations: []string{cached.result.Reason}}
		}
		return instKey, str(cached.result.DeclarationSHA256), nil
	}
	return instKey, "", nil
}

func resolveCandidatePort(servicePID int64, endpoint string) (int, *ApiError) {
	switch {
	case servicePID > 0:
		raw, apiErr := localEndpointPort(endpoint)
		if apiErr != nil {
			return 0, apiErr
		}
		port, err := strconv.Atoi(raw)
		if err != nil || port <= 0 {
			return 0, Err("invalid_request")
		}
		return port, nil
	case servicePID < 0:
		return 0, Err("invalid_request")
	default:
		allocated, err := ChooseFreeLoopbackPort(DefaultBenchmarkPort)
		if err != nil || allocated <= 0 {
			return 0, Err("internal_error")
		}
		return allocated, nil
	}
}

func resolvePreparedBundleTargets(ctx context.Context, workspace string, bundles []string) ([]preparedBundleTarget, *ApiError) {
	syncWorkspaceBundles(workspace)
	seen := map[string]bool{}
	targets := make([]preparedBundleTarget, 0, len(bundles))
	for _, bundle := range bundles {
		if ctx.Err() != nil {
			return nil, Err("cancelled")
		}
		if bundle == "" || strings.ContainsAny(bundle, `/\`) || bundle == "." || bundle == ".." || seen[bundle] {
			return nil, Err("invalid_request")
		}
		seen[bundle] = true
		bundlePath, err := Resolve(workspace, filepath.Join("bundles", bundle+".json"))
		if err != nil {
			return nil, Err("invalid_request")
		}
		if info, statErr := os.Stat(bundlePath); statErr != nil || info.IsDir() {
			return nil, Err("invalid_request")
		}
		output, failure := NextOutput(workspace, "candidates", bundle)
		if failure != nil {
			return nil, failure
		}
		targets = append(targets, preparedBundleTarget{bundle: bundle, bundlePath: bundlePath, outputDir: output})
	}
	return targets, nil
}

func buildLocalCandidateCreateOptions(in preparedCandidateInputs, servicePID int64) (preparation.CreateCandidateOptions, *ApiError) {
	port := in.port
	opts := preparation.CreateCandidateOptions{
		Model:         in.model,
		Results:       in.results,
		Port:          &port,
		Bundles:       make([]string, len(in.targets)),
		Outs:          make([]string, len(in.targets)),
		ReasoningMode: in.normalizedMode,
	}
	switch {
	case in.selected.installation != "":
		opts.Installation = in.selected.installation
	case runtime.GOOS == "windows":
		if in.selected.receipt == "" {
			return preparation.CreateCandidateOptions{}, Err("runtime_receipt_missing")
		}
		opts.RuntimeReceipt = in.selected.receipt
	default:
		opts.Engine = in.selected.path
	}
	for i, target := range in.targets {
		opts.Bundles[i] = target.bundlePath
		opts.Outs[i] = target.outputDir
	}
	if servicePID > 0 {
		pid := int(servicePID)
		opts.ServicePID = &pid
	}
	return opts, nil
}

func validateLocalCandidateCreateResult(ctx context.Context, err error, installation, instKey string) *ApiError {
	if isPreparationCancelled(ctx, err) {
		return Err("cancelled")
	}
	if err != nil {
		return localCandidatePrepError(ctx, err, installation)
	}
	if installation != "" && instKey != installationKey(installation) {
		return Err("local_engine_installation_changed")
	}
	return nil
}

func extractBatchCandidateItems(raw any) ([]map[string]any, bool) {
	switch items := raw.(type) {
	case []map[string]any:
		return items, true
	case []any:
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	default:
		return nil, false
	}
}

func parseInlineCandidateDescriptionsMap(details map[string]any, targets []preparedBundleTarget) map[string]inferyard.CandidateDescription {
	inline := map[string]inferyard.CandidateDescription{}
	if len(details) == 0 {
		return inline
	}
	items, ok := extractBatchCandidateItems(details["candidates"])
	if !ok || len(items) != len(targets) {
		return inline
	}
	for i, item := range items {
		rawDesc, ok := item["description"].(map[string]any)
		if !ok {
			clear(inline)
			return inline
		}
		desc, descErr := iyconfig.CandidateDescriptionFromMap(rawDesc)
		if descErr != nil {
			clear(inline)
			return inline
		}
		inline[filepath.Join(targets[i].outputDir, "candidate.toml")] = desc
	}
	return inline
}

func (s *Service) collectPreparedCandidates(
	ctx context.Context, in preparedCandidateInputs, inline map[string]inferyard.CandidateDescription, cliKey string, generation uint64,
) ([]CandidateRun, *ApiError) {
	family, expectedDeclSHA := in.family, in.expectedDeclSHA
	candidates := make([]CandidateRun, 0, len(in.targets))
	for _, target := range in.targets {
		candidate := filepath.Join(target.outputDir, "candidate.toml")
		desc, failure := s.resolvePreparedDescription(ctx, candidate, in.u, inline)
		if failure != nil {
			return nil, failure
		}
		family = cmp.Or(family, desc.Family)
		if !preparedCandidateMatches(desc, family, in.model, expectedDeclSHA) {
			return nil, Err("candidate_mismatch")
		}
		declSHA := desc.Assets.Installation.DeclarationSHA256
		expectedDeclSHA = declSHA
		if in.selected.installation != "" {
			s.cacheInstallationCheck(cliKey, generation, in.selected.path, in.instKey, inferyard.EngineCheck{
				Eligible: true, Family: &desc.Family, DeclarationSHA256: &declSHA, VerificationScope: "installation_runtime_closure_only",
			})
		}
		descCopy := desc
		candidates = append(candidates, CandidateRun{CandidatePath: candidate, Bundle: target.bundle, Family: desc.Family, Description: &descCopy})
	}
	return candidates, nil
}

func (s *Service) resolvePreparedDescription(
	ctx context.Context, candidate string, u UserSettings, inline map[string]inferyard.CandidateDescription,
) (inferyard.CandidateDescription, *ApiError) {
	if desc, ok := inline[candidate]; ok {
		s.cacheCandidateDescription(candidate, InferyardProbe{}, u, desc)
		return desc, nil
	}
	return s.DescribeCandidate(ctx, candidate)
}

func preparedCandidateMatches(desc inferyard.CandidateDescription, family, model, expectedDeclSHA string) bool {
	modelMatches := desc.Assets.Model.Path == model ||
		(inferyard.SupportsRuntimeConfig(desc.Family) && strings.HasSuffix(strings.ToLower(model), ".json") && filepath.IsAbs(desc.Assets.Model.Path)) ||
		(desc.Family == inferyard.StrataFamily && strings.HasSuffix(strings.ToLower(model), ".gguf") && preparation.MatchesStrataQwen4PrepTrunk(model, desc.Assets.Model.Path))
	if desc.Family != family || !modelMatches || desc.Assets.Installation == nil {
		return false
	}
	return expectedDeclSHA == "" || desc.Assets.Installation.DeclarationSHA256 == expectedDeclSHA
}
