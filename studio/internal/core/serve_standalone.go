package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type StandaloneStartRequest struct {
	PresetName  string   `json:"preset_name,omitempty"`
	Model       string   `json:"model"`
	Engine      string   `json:"engine"`
	ContextSize int64    `json:"context_size"`
	Port        int      `json:"port,omitempty"`
	LANAccess   bool     `json:"lan_access,omitempty"`
	GPULayers   *int     `json:"gpu_layers,omitempty"`
	Threads     *int     `json:"threads,omitempty"`
	ExtraArgs   []string `json:"extra_args,omitempty"`
	Formal      bool     `json:"formal,omitempty"`
}

func sanitizeSlugPart(raw string, limit int) string {
	var b strings.Builder
	prevDash := false
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= limit {
			break
		}
	}
	return cmp.Or(strings.Trim(b.String(), "-"), "item")
}

func standaloneSlug(model, engine string, contextSize int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", model, engine, contextSize)))
	return fmt.Sprintf("%s-%s-%d-%s", sanitizeSlugPart(model, 32), sanitizeSlugPart(engine, 24), contextSize, hex.EncodeToString(sum[:4]))
}

func extractModelDirFromArgs(args []string) string {
	var dir string
	for i := 0; i < len(args); i++ {
		key, val, inline := strings.Cut(args[i], "=")
		if key != "--model-dir" {
			continue
		}
		if !inline && i+1 < len(args) {
			i++
			val = args[i]
		}
		if trimmed := strings.TrimSpace(val); trimmed != "" {
			dir = trimmed
		}
	}
	return dir
}

func omlxServedModelFromPath(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/\\")
	if trimmed == "" {
		return ""
	}
	base := filepath.Base(trimmed)
	if slices.Contains([]string{"", ".", "..", "/", `\`, string(filepath.Separator)}, base) {
		return ""
	}
	return base
}

func defaultServedModelForFamily(family, modelPath string, args []string) string {
	if served := extractServedModelFromArgs(args); served != "" {
		return served
	}
	switch strings.TrimSpace(family) {
	case "mlx-lm":
		if engines.MLXArgsUseVLMServer(args) {
			return strings.TrimSpace(modelPath)
		}
		return "default_model"
	case "omlx":
		if dir := extractModelDirFromArgs(args); dir != "" {
			if base := omlxServedModelFromPath(dir); base != "" {
				return base
			}
		}
		return omlxServedModelFromPath(modelPath)
	}
	return ""
}

func servePlanToStartup(plan inferyard.ServePlan) Startup {
	var args []string
	if len(plan.Argv) > 1 {
		args = append(args, plan.Argv[1:]...)
	}
	servedModel := defaultServedModelForFamily(plan.Family, plan.ModelPath, args)
	result := Startup{
		Kind: "direct_process", Path: plan.Argv[0], Args: args, Family: plan.Family, Adapter: plan.Adapter,
		Local: plan.Local, WorkingDirectory: plan.WorkingDirectory, Environment: plan.Environment,
		Endpoint: plan.Endpoint, ModelPath: plan.ModelPath, ModelKind: plan.ModelKind,
		ServedModel: servedModel, ContextSize: plan.ContextSize,
	}
	for _, arg := range result.Args {
		if arg == "--no-webui" || strings.HasPrefix(arg, "--no-webui=") {
			result.WebUIDisabled = true
			break
		}
	}
	return result
}

func safeServeDir(workspace, slug string) (string, *ApiError) {
	serveRoot := filepath.Join(workspace, "serve")
	for _, p := range []string{serveRoot, filepath.Join(serveRoot, slug)} {
		if info, err := os.Lstat(p); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", Err("invalid_input")
			}
		} else if !os.IsNotExist(err) {
			return "", Err("invalid_input")
		}
	}
	resolved, err := Resolve(workspace, filepath.Join("serve", slug))
	if err != nil {
		return "", Err("invalid_input")
	}
	return resolved, nil
}

func (s *Service) StartStandalone(ctx context.Context, req StandaloneStartRequest) (EngineState, *ApiError) {
	state, _, apiErr := s.startStandalone(ctx, req, "")
	return state, apiErr
}

func (s *Service) startStandalone(ctx context.Context, req StandaloneStartRequest, sweepID string) (EngineState, Startup, *ApiError) {
	req.Model, req.Engine = strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	state, startup, apiErr := s.launchStandalone(ctx, req, sweepID)
	if apiErr != nil || sweepID != "" || startup.Path == "" {
		return state, startup, apiErr
	}
	_ = s.SaveServicePreset(ServicePreset{
		PresetName: strings.TrimSpace(req.PresetName), Model: req.Model, Engine: req.Engine,
		Port: req.Port, LANAccess: req.LANAccess, ContextSize: req.ContextSize,
		GPULayers: cloneValPtr(req.GPULayers), Threads: cloneValPtr(req.Threads),
		ExtraArgs: append([]string(nil), startup.ExtraArgs...), Formal: req.Formal && strings.TrimSpace(startup.Family) == "mlx-lm", LastStartedAt: now(),
	})
	return state, startup, nil
}

type standaloneLaunchTarget struct {
	workspace  string
	modelEntry registryEntry
	engEntry   registryEntry
	budget     ServiceMemoryBudget
	occupied   map[int]bool
}

func findStandaloneRegistryEntries(reg registryData, model, engine string) (registryEntry, registryEntry, *ApiError) {
	var modelEntry, engEntry registryEntry
	var mFound, eFound bool
	for i := range reg.models {
		if reg.models[i].model.Name == model {
			modelEntry, mFound = reg.models[i], true
			break
		}
	}
	if !mFound {
		return registryEntry{}, registryEntry{}, Err("not_found")
	}
	if !modelEntry.model.Available {
		return registryEntry{}, registryEntry{}, Err("model_unavailable")
	}
	for i := range reg.engines {
		if reg.engines[i].engine.Name == engine {
			engEntry, eFound = reg.engines[i], true
			break
		}
	}
	if !eFound {
		return registryEntry{}, registryEntry{}, Err("not_found")
	}
	return modelEntry, engEntry, nil
}

func existingStandaloneMatches(state EngineState, slug string, req StandaloneStartRequest) bool {
	runningPort := cmp.Or(state.Port, portFromEndpoint(state.Endpoint))
	if state.Family == "mlx-lm" && len(state.Command) > 1 && isFormalMLXArgs(state.Command[1:]) != req.Formal {
		return false
	}
	return state.Candidate == slug && state.LANAccess == req.LANAccess && (req.Port == 0 || req.Port == runningPort)
}

func (s *Service) checkStandaloneAdmissionLocked(serviceID, slug, sweepID string, req StandaloneStartRequest) (EngineState, *ApiError, bool) {
	switch {
	case s.closing:
		return EngineState{}, Err("service_closing"), true
	case s.deletingAssets > 0:
		return EngineState{}, workspaceBusyError(), true
	case s.localSweepBlocksLocked(sweepID):
		return EngineState{}, Conflict("sweep_active"), true
	case s.runsActiveLocked():
		return EngineState{}, Err("run_active"), true
	case s.orphan != nil:
		return clone(s.orphan.state), Err("engine_orphaned"), true
	case s.orphanedServices[serviceID] != nil:
		return clone(s.orphanedServices[serviceID].state), Err("engine_orphaned"), true
	}
	if existing := s.services[serviceID]; existing != nil && isActiveServiceState(existing.state.State) {
		state := clone(existing.state)
		if existingStandaloneMatches(state, slug, req) {
			return state, nil, true
		}
		return state, Err("engine_candidate_mismatch"), true
	}
	if _, busy := s.preparingServices[serviceID]; busy {
		return EngineState{}, Err("engine_candidate_mismatch"), true
	}
	return EngineState{}, nil, false
}

func (s *Service) admitStandaloneLaunch(ctx context.Context, req StandaloneStartRequest, slug, serviceID, sweepID string) (standaloneLaunchTarget, EngineState, *ApiError, bool) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if ctx.Err() != nil {
		return standaloneLaunchTarget{}, EngineState{}, Err("cancelled"), true
	}
	w := workspaceRoot(s.userSettings())
	if w == nil {
		return standaloneLaunchTarget{}, EngineState{}, Conflict("settings_incomplete"), true
	}
	reg := s.registry()
	modelEntry, engEntry, regErr := findStandaloneRegistryEntries(reg, req.Model, req.Engine)
	if regErr != nil {
		return standaloneLaunchTarget{}, EngineState{}, regErr, true
	}
	s.RefreshHostMemorySnapshot()
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, err, stop := s.checkStandaloneAdmissionLocked(serviceID, slug, sweepID, req); stop {
		return standaloneLaunchTarget{}, st, err, true
	}
	if s.preparingServices == nil {
		s.preparingServices = map[string]preparingService{}
	}
	budget := s.checkServiceMemoryBudgetWithArgsLocked(req.Model, req.Engine, req.ContextSize, req.GPULayers, req.ExtraArgs, reg)
	if budget.Known && !budget.Enough {
		return standaloneLaunchTarget{}, EngineState{}, &ApiError{
			Code: "insufficient_memory",
			Message: l10n.TRf("core.engine.err.insufficient_memory",
				"required", fmt.Sprintf("%.1f", budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", budget.RemainingGB)),
			Details: map[string]any{"required_gb": budget.EstimatedGB, "remaining_gb": budget.RemainingGB, "available_gb": budget.AvailableGB, "used_gb": budget.UsedGB},
		}, true
	}
	s.preparingServices[serviceID] = preparingService{estimatedMemoryGB: budget.EstimatedGB, gpuLayers: cloneValPtr(req.GPULayers)}
	return standaloneLaunchTarget{
		workspace: *w, modelEntry: modelEntry, engEntry: engEntry, budget: budget, occupied: s.occupiedPortsLocked(),
	}, EngineState{}, nil, false
}

func (s *Service) prepareStandalonePlanGo(ctx context.Context, target standaloneLaunchTarget, req StandaloneStartRequest, serveDir string, port int) (Startup, *ApiError) {
	opts := preparation.ServePrepareOptions{
		ModelPath: target.modelEntry.path, ContextSize: int(req.ContextSize), Port: &port, OutDir: serveDir, Formal: req.Formal, SkipWritePlan: true,
	}
	switch {
	case target.engEntry.installation != "":
		opts.InstallationPath = target.engEntry.installation
	case runtime.GOOS == "windows":
		if target.engEntry.receipt == "" {
			return Startup{}, Err("runtime_receipt_missing")
		}
		opts.RuntimeReceiptPath = target.engEntry.receipt
	default:
		opts.EnginePath = target.engEntry.path
	}
	planDoc, prepErr := s.runPreparation(ctx, func(callCtx context.Context) (map[string]any, error) {
		return prepareServePlan(callCtx, opts)
	})
	if isPreparationCancelled(ctx, prepErr) {
		return Startup{}, Err("cancelled")
	}
	if prepErr != nil {
		return Startup{}, servePrepareErrorToAPI(ctx, prepErr)
	}
	planPath := filepath.Join(serveDir, standalonePlanFilename(req.Formal))
	if plan, ok, parseErr := parsePreparedServePlanDoc(planDoc); ok {
		if parseErr != nil {
			return Startup{}, Err("cli_error")
		}
		s.storeInMemoryServePlan(planPath, plan)
		return servePlanToStartup(plan), nil
	}
	if !isRegularNonSymlink(planPath) {
		return Startup{}, Err("cli_error")
	}
	raw, readErr := os.ReadFile(planPath)
	if readErr != nil {
		return Startup{}, Err("cli_error")
	}
	plan, parseErr := inferyard.ParseServePlan(raw)
	if parseErr != nil {
		return Startup{}, Err("cli_error")
	}
	s.storeInMemoryServePlan(planPath, plan)
	return servePlanToStartup(plan), nil
}

func (s *Service) resolveStandaloneStartup(ctx context.Context, target standaloneLaunchTarget, req StandaloneStartRequest, serveDir, bindHost string) (Startup, int, *ApiError) {
	planPath, reservedPort := filepath.Join(serveDir, standalonePlanFilename(req.Formal)), 0
	cached, _, cachedPort, ok := s.loadInMemoryStandalonePlanMode(planPath, target.modelEntry.path, target.engEntry, req.ContextSize, req.Formal)
	if !ok {
		cached, _, cachedPort, ok = loadCachedStandalonePlanMode(planPath, target.modelEntry.path, target.engEntry, req.ContextSize, req.Formal)
	}
	if ok {
		if (req.Port == 0 || req.Port == cachedPort) && s.tryReservePort(bindHost, cachedPort) {
			return cached, cachedPort, nil
		}
		targetPort, portErr := s.reserveStandalonePort(bindHost, req.Port)
		if portErr != nil {
			return Startup{}, 0, portErr
		}
		reservedPort = targetPort
		if rewritten, ok := rewriteStartupPort(cached, targetPort); ok {
			return rewritten, reservedPort, nil
		}
	}
	if ctx.Err() != nil {
		s.releaseReservedPort(reservedPort)
		return Startup{}, 0, Err("cancelled")
	}
	if reservedPort == 0 {
		var portErr *ApiError
		if reservedPort, portErr = s.reserveStandalonePort(bindHost, req.Port); portErr != nil {
			return Startup{}, 0, portErr
		}
	}
	startup, apiErr := s.prepareStandalonePlanGo(ctx, target, req, serveDir, reservedPort)
	if apiErr != nil {
		s.releaseReservedPort(reservedPort)
		return Startup{}, 0, apiErr
	}
	return startup, reservedPort, nil
}

func prepareStandaloneHostAndDir(target standaloneLaunchTarget, req StandaloneStartRequest, slug string) (string, string, *ApiError) {
	bindHost := "127.0.0.1"
	if req.LANAccess {
		bindHost = "0.0.0.0"
	}
	if req.Port > 0 && (target.occupied[req.Port] || checkBindPortAvailable(bindHost, req.Port) != nil) {
		return "", "", portInUseError(req.Port)
	}
	serveDir, dirErr := safeServeDir(target.workspace, slug)
	if dirErr != nil {
		return "", "", dirErr
	}
	return bindHost, serveDir, nil
}

func (s *Service) launchStandalone(ctx context.Context, req StandaloneStartRequest, sweepID string) (EngineState, Startup, *ApiError) {
	req.Model, req.Engine = strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	if apiErr := validateStandaloneStartRequest(req); apiErr != nil {
		return EngineState{}, Startup{}, apiErr
	}
	if ctx.Err() != nil {
		return EngineState{}, Startup{}, Err("cancelled")
	}
	slug, serviceID := standaloneSlug(req.Model, req.Engine, req.ContextSize), ServiceIDFor(req.Model, req.Engine)
	target, earlyState, earlyErr, shouldReturn := s.admitStandaloneLaunch(ctx, req, slug, serviceID, sweepID)
	if shouldReturn {
		return earlyState, Startup{}, earlyErr
	}
	defer func() {
		s.mu.Lock()
		delete(s.preparingServices, serviceID)
		s.mu.Unlock()
	}()
	bindHost, serveDir, prepErr := prepareStandaloneHostAndDir(target, req, slug)
	if prepErr != nil {
		return EngineState{}, Startup{}, prepErr
	}
	startup, reservedPort, apiErr := s.resolveStandaloneStartup(ctx, target, req, serveDir, bindHost)
	if apiErr != nil {
		return EngineState{}, Startup{}, apiErr
	}
	defer func() {
		if reservedPort > 0 {
			s.releaseReservedPort(reservedPort)
		}
	}()
	if ctx.Err() != nil {
		return EngineState{}, Startup{}, Err("cancelled")
	}
	reqForApply := req
	if req.Formal && strings.TrimSpace(startup.Family) == "mlx-lm" {
		cleanedExtra, _ := sanitizeExtraArgs(req.ExtraArgs)
		formalExtra, formalErr := prepareStandaloneFormalMLXArgs(startup.Family, true, cleanedExtra)
		if formalErr != nil {
			return EngineState{}, Startup{}, formalErr
		}
		reqForApply.ExtraArgs = formalExtra
	}
	startup, lanErr := applyLANAccess(applyStandaloneArgs(startup, reqForApply), serveDir, req.LANAccess)
	if lanErr != nil {
		return EngineState{}, Startup{}, lanErr
	}
	startup.ServiceID, startup.SweepID, startup.EstimatedMemoryGB = serviceID, strings.TrimSpace(sweepID), target.budget.EstimatedGB
	s.releaseDBMemoryForModel(ctx)
	state, startErr := s.startManagedServiceLocked(startup, slug, serviceID, reservedPort, target.workspace)
	if startErr != nil {
		return state, Startup{}, startErr
	}
	s.finalizeStandaloneLaunch(serviceID, req, state, &reservedPort)
	return state, startup, nil
}

func (s *Service) finalizeStandaloneLaunch(serviceID string, req StandaloneStartRequest, state EngineState, reservedPort *int) {
	if *reservedPort > 0 {
		s.mu.Lock()
		delete(s.reservedPorts, *reservedPort)
		s.mu.Unlock()
		if state.Port != *reservedPort {
			releaseProcessPort(*reservedPort)
		}
		*reservedPort = 0
	}
	s.mu.Lock()
	s.clearExitNoticesForServiceLocked(serviceID, req.Model, req.Engine)
	s.mu.Unlock()
}

func extractLlamaPLEArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		key, val, hasEq := strings.Cut(tok, "=")
		if key != "--ple" && key != "--shard" {
			continue
		}
		if !hasEq {
			if i+1 >= len(args) {
				continue
			}
			i++
			val = args[i]
		}
		if trimmed := strings.TrimSpace(val); trimmed != "" {
			out = append(out, normalizedPath(trimmed))
		}
	}
	return out
}

func cachedLlamaPLEValid(plan inferyard.ServePlan) bool {
	comp := iyconfig.ResolveModelCompanions(plan.ModelPath)
	if comp.HasMissingPLE() {
		return false
	}
	want := make([]string, 0, len(comp.PLEPaths))
	for _, p := range comp.PLEPaths {
		want = append(want, normalizedPath(p))
	}
	got := extractLlamaPLEArgs(plan.Argv[1:])
	if !slices.Equal(got, want) {
		return false
	}
	for _, p := range comp.PLEPaths {
		if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}
