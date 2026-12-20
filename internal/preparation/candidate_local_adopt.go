package preparation

import (
	"context"
	"os"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

type candAdoptTarget struct {
	pid               int
	system            string
	family            string
	installation      map[string]any
	runtime           map[string]any
	expectedModel     string
	context           int
	served            string
	fallbackTokenizer string
}

type candAdoptedService struct {
	args              []string
	cwd               string
	context           int
	served            string
	fallbackTokenizer string
	polystrataCfgPath string
	polystrataCfgSHA  string
}

func candObserveManagedProcess(pid int, opts CreateCandidateOptions) (platforms.LiveProcessSnapshot, error) {
	probe := opts.ProcessProbe
	if probe == nil {
		probe = platforms.InspectLiveProcess
	}
	snap, err := probe(pid)
	if err != nil || !snap.SameUser || len(snap.Argv) == 0 || snap.Executable == "" || snap.CWD == "" {
		return platforms.LiveProcessSnapshot{}, provisioning.NewPrepError("local_engine_service_unavailable", 2, nil)
	}
	return snap, nil
}

func candAdoptStrataService(args []string, cwd string, target candAdoptTarget) (*candAdoptedService, error) {
	var tail []string
	if len(args) > 1 {
		tail = args[1:]
	}
	rawCfg, found, err := engines.OptionalStartupArgValue(tail, []string{"--config"})
	if err != nil {
		return nil, wrapPrepError(err)
	}
	if !found || rawCfg == "" {
		return nil, provisioning.NewPrepError("polystrata_config_required", 2, nil)
	}
	psCfgPath, err := evidence.ResolvePathStrict(rawCfg)
	if err != nil {
		return nil, provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
	}
	rawBytes, err := os.ReadFile(psCfgPath)
	if err != nil {
		return nil, provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
	}
	parsed, err := readStrictJSON(psCfgPath, "polystrata_config_invalid")
	if err != nil {
		return nil, err
	}
	payload, ok := parsed.(map[string]any)
	if !ok || payload == nil {
		return nil, provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
	}
	var (
		runningAsset string
		existingCtx  *int64
		runningTok   string
	)
	if strVal(target.installation["family"]) == "strata" {
		runningAsset, existingCtx, _, runningTok, err = config.InspectStrataPayload(
			payload, polystrataBases(target.installation, psCfgPath), true,
		)
	} else {
		runningAsset, existingCtx, _, runningTok, err = config.InspectPolystrataPayload(
			payload, polystrataBases(target.installation, psCfgPath), true,
		)
	}
	if err != nil {
		return nil, wrapPrepError(err)
	}
	if runningAsset == "" {
		runningAsset = fallbackConfigDirAsset(psCfgPath)
	}
	if runningAsset == "" || runningAsset != target.expectedModel {
		return nil, provisioning.NewPrepError("local_engine_model_argument_mismatch", 2, nil)
	}
	adoptedServed := target.served
	if rawServed, ok := payload["model_name"].(string); ok && strings.TrimSpace(rawServed) != "" {
		adoptedServed = strings.TrimSpace(rawServed)
	}
	adoptedCtx := UpstreamDefaultContext
	if existingCtx != nil {
		adoptedCtx = int(*existingCtx)
	}
	adoptedTok := target.fallbackTokenizer
	if adoptedTok == "" {
		adoptedTok = runningTok
	}
	return &candAdoptedService{
		args:              args,
		cwd:               cwd,
		context:           adoptedCtx,
		served:            adoptedServed,
		fallbackTokenizer: adoptedTok,
		polystrataCfgPath: psCfgPath,
		polystrataCfgSHA:  evidence.SHA256Bytes(rawBytes),
	}, nil
}

func candAdoptStandardService(args []string, cwd string, target candAdoptTarget) (*candAdoptedService, error) {
	var ctxFlags []string
	switch target.family {
	case "llama-cpp":
		ctxFlags = []string{"-c", "--ctx-size"}
	case "mlx-lm", "vllm":
		ctxFlags = []string{"--max-model-len"}
	case "omlx":
		ctxFlags = nil
	default:
		return nil, provisioning.NewPrepError("local_engine_family_unsupported", 2, nil)
	}
	var (
		obsCtx      string
		obsCtxFound bool
		err         error
	)
	if len(ctxFlags) > 0 {
		obsCtx, obsCtxFound, err = engines.OptionalStartupArgValue(args, ctxFlags)
		if err != nil {
			return nil, wrapPrepError(err)
		}
	}
	obsServed, obsServedFound, err := engines.OptionalStartupArgValue(args, []string{"-a", "--alias", "--served-model-name"})
	if err != nil {
		return nil, wrapPrepError(err)
	}
	adoptedCtx := target.context
	if obsCtxFound {
		parsed, pErr := strconv.Atoi(strings.TrimSpace(obsCtx))
		if pErr != nil || parsed <= 0 {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		adoptedCtx = parsed
	}
	adoptedServed := target.served
	if obsServedFound && strings.TrimSpace(obsServed) != "" {
		adoptedServed = strings.TrimSpace(obsServed)
	}
	return &candAdoptedService{
		args:              args,
		cwd:               cwd,
		context:           adoptedCtx,
		served:            adoptedServed,
		fallbackTokenizer: target.fallbackTokenizer,
	}, nil
}

func candAdoptRunningManagedService(target candAdoptTarget, opts CreateCandidateOptions) (*candAdoptedService, error) {
	snap, err := candObserveManagedProcess(target.pid, opts)
	if err != nil {
		return nil, err
	}
	if !engines.ExecutableMatches(target.family, snap.Executable, strVal(target.installation["executable"])) {
		return nil, provisioning.NewPrepError("local_engine_executable_mismatch", 2, nil)
	}
	if target.family == "omlx" && engines.IsOMLXRewrittenArgv(snap.Argv) {
		return nil, provisioning.NewPrepError("local_engine_startup_mismatch", 2, nil)
	}
	args := append([]string(nil), snap.Argv[1:]...)
	cwd := snap.CWD
	if !isStrataFamily(target.family) {
		if rtInst, ok := target.runtime["installation"].(map[string]any); ok && cwd != strVal(rtInst["working_directory"]) {
			rtInst["working_directory"] = cwd
			target.installation["working_directory"] = cwd
		}
	}
	if isStrataFamily(target.family) {
		return candAdoptStrataService(args, cwd, target)
	}
	return candAdoptStandardService(args, cwd, target)
}

func candExtractLlamaGPULayers(args []string) (string, bool) {
	var val string
	found := false
	for idx, arg := range args {
		name, inline, hasEq := strings.Cut(arg, "=")
		if name != "-ngl" && name != "--gpu-layers" && name != "--n-gpu-layers" {
			continue
		}
		if hasEq && inline != "" {
			val = inline
			found = true
		} else if !hasEq && idx+1 < len(args) {
			val = args[idx+1]
			found = true
		}
	}
	return val, found
}

func candDefaultLlamaCppBackend(ctx context.Context, exePath, system string, opts CreateCandidateOptions) string {
	return defaultLlamaCppBackend(ctx, exePath, system, ServePrepareOptions{
		System:        opts.System,
		DarwinNoMetal: opts.DarwinNoMetal,
		NVIDIAProbe:   opts.NVIDIAProbe,
		AMDProbe:      opts.AMDProbe,
	})
}

func candInferLlamaCppBackend(ctx context.Context, args []string, system, exePath string, opts CreateCandidateOptions) string {
	ngl, hasNGL := candExtractLlamaGPULayers(args)
	if hasNGL {
		low := strings.ToLower(strings.TrimSpace(ngl))
		if low == "0" || low == "none" {
			return "cpu"
		}
	}
	if system != "Darwin" && !hasNGL {
		return "cpu"
	}
	backend := candDefaultLlamaCppBackend(ctx, exePath, system, opts)
	if backend == "cpu" && system != "Darwin" && hasNGL {
		bundled := llamaCppBundledBackends(exePath, system)
		if len(bundled) == 1 {
			for k := range bundled {
				return k
			}
		}
	}
	return backend
}
