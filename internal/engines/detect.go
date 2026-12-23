package engines

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/fileio"
)

// DetectOptions configures read-only local engine detection.
type DetectOptions struct {
	ExtraPaths []string
}

// DetectExecution holds the structured command result for engine detect.
type DetectExecution struct {
	ExitCode     int
	Status       string
	Completeness string
	Limitations  []string
	Details      map[string]any
	Result       *EngineDetectResult
}

type detectEnv struct {
	home      string
	cwd       string
	system    string
	getenv    func(string) string
	lookPath  func(string) string
	stdLlama  []string
	stdOMLX   []string
	stdSplash []string
}

type venvTarget struct {
	dir       string
	preferred string
}

type deferredOMLX struct {
	omlxPath string
	venvRoot string
}

type dedupeKey struct {
	family string
	target string
}

var (
	defaultStandardLlamaPaths = []string{
		"/opt/homebrew/bin/llama-server",
		"/usr/local/bin/llama-server",
	}
	defaultStandardOMLXPaths   = standardPathsForDriver("omlx", "darwin")
	defaultStandardSplashPaths = standardPathsForDriver("splash", "darwin")
	pythonPackageFamilies    = engine.IDsByStrategy(engine.UpdateStrategyManagedVenv)
	toolVenvRoots            = [][]string{
		{".local", "share", "uv", "tools"},
		{".local", "pipx", "venvs"},
		{"Library", "Application Support", "pipx", "venvs"},
		{".venvs"},
		{"venvs"},
		{"miniconda3", "envs"},
		{"anaconda3", "envs"},
		{"miniforge3", "envs"},
		{"mambaforge", "envs"},
	}
)

// Detect probes common local engine binaries, Python venvs, and PolyStrata/Strata layouts read-only.
func Detect(ctx context.Context, opts DetectOptions) (*DetectExecution, error) {
	if ctxCancelled(ctx) {
		return detectIncomplete(130, "interrupted", "cancelled"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return detectIncomplete(4, "error", "io_error"), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return detectIncomplete(4, "error", "io_error"), nil
	}
	sys, _ := currentPlatform()
	env := detectEnv{
		home: home, cwd: cwd, system: sys,
		getenv: os.Getenv, lookPath: defaultLookPath,
		stdLlama: defaultStandardLlamaPaths, stdOMLX: defaultStandardOMLXPaths,
		stdSplash: defaultStandardSplashPaths,
	}
	res, err := detectLocalEngines(ctx, opts.ExtraPaths, env)
	if err != nil || ctxCancelled(ctx) {
		return detectIncomplete(130, "interrupted", "cancelled"), nil
	}
	return &DetectExecution{
		ExitCode:     0,
		Status:       "detected",
		Completeness: "complete",
		Limitations:  []string{},
		Details:      res.toDetails(),
		Result:       &res,
	}, nil
}

func detectIncomplete(code int, status, limitation string) *DetectExecution {
	return &DetectExecution{
		ExitCode: code, Status: status, Completeness: "incomplete", Limitations: []string{limitation},
	}
}

func defaultLookPath(name string) string {
	p, err := exec.LookPath(name)
	if err != nil && !errors.Is(err, exec.ErrDot) {
		return ""
	}
	return p
}

func detectLocalEngines(ctx context.Context, extraPaths []string, env detectEnv) (EngineDetectResult, error) {
	if ctxCancelled(ctx) {
		return EngineDetectResult{}, ctx.Err()
	}
	standaloneByFamily, extraVenvs := collectExtraTargets(ctx, extraPaths)
	extraLlama := standaloneByFamily["llama-cpp"]
	extraOMLX := standaloneByFamily["omlx"]
	candidates := make([]DetectedEngine, 0)
	seenBinaries := map[dedupeKey]bool{}

	llamaList := append(append([]string(nil), env.stdLlama...), extraLlama...)
	llamaWhich := ""
	if proto, ok := engine.ProtocolOf("llama-cpp"); ok {
		llamaWhich = proto.ServeBinaryHint
	}
	scanStandaloneFamily(ctx, "llama-cpp", llamaList, llamaWhich, env, seenBinaries, &candidates)

	for _, drv := range engine.All() {
		fam := drv.ID()
		upd, _ := engine.UpdateSpecOf(fam)
		if upd.Strategy != engine.UpdateStrategyDirectBinary || fam == "llama-cpp" {
			continue
		}
		paths := append([]string(nil), standaloneByFamily[fam]...)
		whichName := ""
		if engine.SupportsPlatform(fam, strings.ToLower(env.system), "") {
			if hw, ok := engine.HardwareOf(fam); ok && hw.AppleSiliconOnly {
				paths = append(append([]string(nil), env.stdSplash...), paths...)
			}
			whichName = drv.Protocol().ServeBinaryHint
		}
		scanStandaloneFamily(ctx, fam, paths, whichName, env, seenBinaries, &candidates)
	}

	venvTargets := append(make([]venvTarget, 0, len(extraVenvs)+16), extraVenvs...)
	for _, k := range []string{"VIRTUAL_ENV", "CONDA_PREFIX"} {
		if v := env.getenv(k); v != "" {
			venvTargets = append(venvTargets, venvTarget{dir: v})
		}
	}
	venvTargets = append(venvTargets,
		venvTarget{dir: filepath.Join(env.cwd, ".venv")},
		venvTarget{dir: filepath.Join(env.cwd, "venv")},
	)
	for _, parts := range toolVenvRoots {
		parent := filepath.Join(append([]string{env.home}, parts...)...)
		for _, child := range childDirs(ctx, parent, "", true) {
			venvTargets = append(venvTargets, venvTarget{dir: child})
		}
	}
	venvTargets = append(venvTargets, collectWhichVenvTargets(ctx, env)...)

	standaloneOMLX, deferred := partitionOMLXCandidates(ctx, env, extraOMLX, &venvTargets)
	seenVenvs := map[dedupeKey]bool{}
	for _, vt := range venvTargets {
		if ctxCancelled(ctx) {
			return EngineDetectResult{}, ctx.Err()
		}
		probePythonVenv(vt.dir, vt.preferred, env.system, seenVenvs, &candidates)
	}
	for _, item := range deferred {
		if res, ok := safeResolve(item.venvRoot); !ok || !seenVenvs[dedupeKey{family: "omlx", target: res}] {
			standaloneOMLX = append(standaloneOMLX, item.omlxPath)
		}
	}
	scanStandaloneFamily(ctx, "omlx", standaloneOMLX, "", env, seenBinaries, &candidates)

	for _, fl := range []strataFlavor{strataFlavorOfficial, strataFlavorPoly} {
		seen := map[dedupeKey]bool{}
		for _, target := range fl.collectTargets(ctx, extraPaths, env.home, env.cwd, env.getenv(fl.envVar), env.system) {
			if ctxCancelled(ctx) {
				return EngineDetectResult{}, ctx.Err()
			}
			fl.probeRoot(target.root, target.preferred, env.system, env.getenv, seen, &candidates)
		}
	}
	if ctxCancelled(ctx) {
		return EngineDetectResult{}, ctx.Err()
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Family != candidates[j].Family {
			return candidates[i].Family < candidates[j].Family
		}
		return candidates[i].Executable < candidates[j].Executable
	})
	return EngineDetectResult{
		Definition:        detectDefinition,
		Candidates:        candidates,
		ModelRequestsSent: 0,
	}, nil
}

func isStandaloneExecutable(p string) (string, bool) {
	resolved, ok := safeResolve(p)
	return resolved, ok && fileio.IsRegularFile(resolved)
}

func scanStandaloneFamily(
	ctx context.Context,
	family string,
	paths []string,
	whichName string,
	env detectEnv,
	seen map[dedupeKey]bool,
	out *[]DetectedEngine,
) {
	if ctxCancelled(ctx) {
		return
	}
	all := paths
	if whichName != "" {
		if wp := env.lookPath(whichName); wp != "" {
			all = append(append([]string(nil), paths...), wp)
		}
	}
	for _, p := range all {
		if ctxCancelled(ctx) {
			return
		}
		resolved, ok := isStandaloneExecutable(p)
		if !ok {
			continue
		}
		key := dedupeKey{family: family, target: resolved}
		if seen[key] {
			continue
		}
		seen[key] = true
		*out = append(*out, DetectedEngine{
			Family:           family,
			Executable:       resolved,
			WorkingDirectory: filepath.Dir(resolved),
			RuntimeRoots:     binaryRuntimeRoots(p, resolved),
			Label:            fmt.Sprintf("%s · %s", family, resolved),
		})
	}
}

func partitionOMLXCandidates(
	ctx context.Context,
	env detectEnv,
	extraOMLX []string,
	venvTargets *[]venvTarget,
) ([]string, []deferredOMLX) {
	if ctxCancelled(ctx) {
		return nil, nil
	}
	rawPaths := make([]string, 0, 1+len(env.stdOMLX)+len(extraOMLX)+2)
	rawPaths = append(rawPaths, filepath.Join(env.home, ".omlx", "bin", "omlx"))
	rawPaths = append(rawPaths, env.stdOMLX...)
	rawPaths = append(rawPaths, extraOMLX...)
	if det, ok := engine.DetectionOf("omlx"); ok {
		for _, cmdName := range det.ServeBinaryNames {
			if wp := env.lookPath(cmdName); wp != "" {
				rawPaths = append(rawPaths, wp)
			}
		}
	}
	var standalone []string
	var deferred []deferredOMLX
	for _, omlxPath := range rawPaths {
		if ctxCancelled(ctx) {
			return nil, nil
		}
		resolved, ok := isStandaloneExecutable(omlxPath)
		if !ok {
			continue
		}
		if vt, ok := omlxScriptVenv(omlxPath, resolved); ok {
			*venvTargets = append(*venvTargets, vt)
			deferred = append(deferred, deferredOMLX{omlxPath: omlxPath, venvRoot: vt.dir})
		} else {
			standalone = append(standalone, omlxPath)
		}
	}
	return standalone, deferred
}
