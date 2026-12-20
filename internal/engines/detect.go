package engines

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	home     string
	cwd      string
	system   string
	getenv   func(string) string
	lookPath func(string) string
	stdLlama []string
	stdOMLX  []string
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
	defaultStandardOMLXPaths = []string{
		"/Applications/oMLX.app/Contents/MacOS/omlx-cli",
		"/opt/homebrew/bin/omlx",
		"/usr/local/bin/omlx",
	}
	pythonPackageFamilies = []string{"mlx-lm", "vllm", "omlx"}
	toolVenvRoots         = [][]string{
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
		return detectCancelled(), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return detectIOError(), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return detectIOError(), nil
	}
	sys, _ := currentPlatform()
	env := detectEnv{
		home:     home,
		cwd:      cwd,
		system:   sys,
		getenv:   os.Getenv,
		lookPath: defaultLookPath,
		stdLlama: defaultStandardLlamaPaths,
		stdOMLX:  defaultStandardOMLXPaths,
	}
	details, err := detectLocalEngines(ctx, opts.ExtraPaths, env)
	if err != nil || ctxCancelled(ctx) {
		return detectCancelled(), nil
	}
	execRes := &DetectExecution{
		ExitCode:     0,
		Status:       "detected",
		Completeness: "complete",
		Limitations:  []string{},
		Details:      details,
	}
	if typed, tErr := detectResultFromMap(details); tErr == nil {
		execRes.Result = &typed
	}
	return execRes, nil
}

func detectCancelled() *DetectExecution {
	return &DetectExecution{
		ExitCode:     130,
		Status:       "interrupted",
		Completeness: "incomplete",
		Limitations:  []string{"cancelled"},
	}
}

func detectIOError() *DetectExecution {
	return &DetectExecution{
		ExitCode:     4,
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{"io_error"},
	}
}

func defaultLookPath(name string) string {
	p, err := exec.LookPath(name)
	if err != nil && !errors.Is(err, exec.ErrDot) {
		return ""
	}
	return p
}

func detectLocalEngines(ctx context.Context, extraPaths []string, env detectEnv) (map[string]any, error) {
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}
	extraLlama, extraOMLX, extraVenvs := collectExtraTargets(ctx, extraPaths)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}
	candidates := make([]map[string]any, 0)
	seenBinaries := map[dedupeKey]bool{}

	llamaList := make([]string, 0, len(env.stdLlama)+len(extraLlama))
	llamaList = append(llamaList, env.stdLlama...)
	llamaList = append(llamaList, extraLlama...)
	scanStandaloneFamily(ctx, "llama-cpp", llamaList, "llama-server", env, seenBinaries, &candidates)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}

	venvTargets := make([]venvTarget, 0, len(extraVenvs)+16)
	venvTargets = append(venvTargets, extraVenvs...)
	for _, k := range []string{"VIRTUAL_ENV", "CONDA_PREFIX"} {
		if ctxCancelled(ctx) {
			return nil, ctx.Err()
		}
		if v := env.getenv(k); v != "" {
			venvTargets = append(venvTargets, venvTarget{dir: v})
		}
	}
	venvTargets = append(venvTargets,
		venvTarget{dir: filepath.Join(env.cwd, ".venv")},
		venvTarget{dir: filepath.Join(env.cwd, "venv")},
	)
	for _, parts := range toolVenvRoots {
		if ctxCancelled(ctx) {
			return nil, ctx.Err()
		}
		parent := filepath.Join(append([]string{env.home}, parts...)...)
		for _, child := range childDirs(ctx, parent, "", true) {
			if ctxCancelled(ctx) {
				return nil, ctx.Err()
			}
			venvTargets = append(venvTargets, venvTarget{dir: child})
		}
	}
	venvTargets = append(venvTargets, collectWhichVenvTargets(ctx, env)...)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}

	standaloneOMLX, deferred := partitionOMLXCandidates(ctx, env, extraOMLX, &venvTargets)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}
	seenVenvs := map[dedupeKey]bool{}
	for _, vt := range venvTargets {
		if ctxCancelled(ctx) {
			return nil, ctx.Err()
		}
		probePythonVenv(vt.dir, vt.preferred, env.system, seenVenvs, &candidates)
	}
	standaloneOMLX = append(standaloneOMLX, unresolvedDeferredOMLX(ctx, deferred, seenVenvs)...)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}
	scanStandaloneFamily(ctx, "omlx", standaloneOMLX, "", env, seenBinaries, &candidates)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}

	seenStrata := map[dedupeKey]bool{}
	strataTargets := collectStrataTargets(ctx, extraPaths, env.home, env.cwd, env.getenv("STRATA_ROOT"), env.system)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}
	for _, st := range strataTargets {
		if ctxCancelled(ctx) {
			return nil, ctx.Err()
		}
		probeStrataRoot(st.root, st.preferred, env.system, env.getenv, seenStrata, &candidates)
	}
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}

	seenPolystrata := map[dedupeKey]bool{}
	polyTargets := collectPolystrataTargets(ctx, extraPaths, env.home, env.cwd, env.getenv("POLYSTRATA_ROOT"), env.system)
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}
	for _, pt := range polyTargets {
		if ctxCancelled(ctx) {
			return nil, ctx.Err()
		}
		probePolystrataRoot(pt.root, pt.preferred, env.system, env.getenv, seenPolystrata, &candidates)
	}
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}

	sort.Slice(candidates, func(i, j int) bool {
		fi, _ := candidates[i]["family"].(string)
		fj, _ := candidates[j]["family"].(string)
		if fi != fj {
			return fi < fj
		}
		ei, _ := candidates[i]["executable"].(string)
		ej, _ := candidates[j]["executable"].(string)
		return ei < ej
	})
	return map[string]any{
		"definition":          detectDefinition,
		"candidates":          candidates,
		"model_requests_sent": 0,
	}, nil
}

func isStandaloneExecutable(p string) (string, bool) {
	resolved, ok := safeResolve(p)
	if !ok || !isRegularFile(resolved) {
		return "", false
	}
	return resolved, true
}

func scanStandaloneFamily(
	ctx context.Context,
	family string,
	paths []string,
	whichName string,
	env detectEnv,
	seen map[dedupeKey]bool,
	out *[]map[string]any,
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
		*out = append(*out, map[string]any{
			"family":            family,
			"executable":        resolved,
			"working_directory": filepath.Dir(resolved),
			"runtime_roots":     binaryRuntimeRoots(p, resolved),
			"label":             fmt.Sprintf("%s · %s", family, resolved),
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
	for _, cmdName := range []string{"omlx", "omlx-cli"} {
		if ctxCancelled(ctx) {
			return nil, nil
		}
		if wp := env.lookPath(cmdName); wp != "" {
			rawPaths = append(rawPaths, wp)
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

func unresolvedDeferredOMLX(ctx context.Context, deferred []deferredOMLX, seenVenvs map[dedupeKey]bool) []string {
	var fallback []string
	for _, item := range deferred {
		if ctxCancelled(ctx) {
			return nil
		}
		resolvedVenv, ok := safeResolve(item.venvRoot)
		if !ok || !seenVenvs[dedupeKey{family: "omlx", target: resolvedVenv}] {
			fallback = append(fallback, item.omlxPath)
		}
	}
	return fallback
}
