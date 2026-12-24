package engines

import (
	"context"
	"encoding/json"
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
	home                  string
	cwd                   string
	system                string
	getenv                func(string) string
	lookPath              func(string) string
	stdLlama              []string
	stdOMLX               []string
	stdSplash             []string
	workspaceEngineLayers [][]string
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
	pythonPackageFamilies      = engine.IDsByStrategy(engine.UpdateStrategyManagedVenv)
	toolVenvRoots              = [][]string{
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
	configDir, _ := os.UserConfigDir()
	env := detectEnv{
		home: home, cwd: cwd, system: sys,
		getenv: os.Getenv, lookPath: defaultLookPath,
		stdLlama: defaultStandardLlamaPaths, stdOMLX: defaultStandardOMLXPaths,
		stdSplash:             defaultStandardSplashPaths,
		workspaceEngineLayers: defaultWorkspaceEngineLayers(home, configDir),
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

// defaultWorkspaceEngineLayers resolves Studio-managed engine directories in priority
// order: Studio settings workspace_root first, then the standard ~/.inferyard roots.
func defaultWorkspaceEngineLayers(home, configDir string) [][]string {
	var layers [][]string
	seen := map[string]bool{}
	expandWorkspace := func(ws string) string {
		ws = strings.TrimSpace(ws)
		if ws == "" {
			return ""
		}
		if ws == "~" || strings.HasPrefix(ws, "~/") || strings.HasPrefix(ws, `~\`) {
			if home == "" {
				return ""
			}
			ws = filepath.Join(home, ws[1:])
		}
		return filepath.Clean(filepath.Join(ws, "engines"))
	}
	addLayer := func(roots ...string) {
		var layer []string
		for _, root := range roots {
			if root == "" || seen[root] {
				continue
			}
			seen[root] = true
			layer = append(layer, root)
		}
		if len(layer) > 0 {
			layers = append(layers, layer)
		}
	}
	if cfg := strings.TrimSpace(configDir); cfg != "" {
		var settings struct {
			WorkspaceRoot string `json:"workspace_root"`
		}
		if raw, err := os.ReadFile(filepath.Join(cfg, "InferYard Studio", "settings.json")); err == nil && json.Unmarshal(raw, &settings) == nil {
			addLayer(expandWorkspace(settings.WorkspaceRoot))
		}
	}
	if home != "" {
		addLayer(expandWorkspace(filepath.Join(home, ".inferyard")), expandWorkspace(filepath.Join(home, ".inferyard", "workspace")))
	}
	return layers
}

func workspaceEngineExtraPaths(ctx context.Context, roots []string) []string {
	if len(roots) == 0 {
		return nil
	}
	var extra []string
	add := func(p string) {
		for _, existing := range extra {
			if existing == p {
				return
			}
		}
		extra = append(extra, p)
	}
	for _, root := range roots {
		if ctxCancelled(ctx) {
			return extra
		}
		if !fileio.IsDir(root) {
			continue
		}
		add(root)
		for _, child := range childDirs(ctx, root, "", true) {
			add(child)
		}
	}
	return extra
}

type detectEngineLayer struct {
	extraPaths []string
	base       bool
}

type detectSeen struct {
	binaries map[dedupeKey]bool
	venvs    map[dedupeKey]bool
	strata   map[string]map[dedupeKey]bool
}

func detectLocalEngines(ctx context.Context, extraPaths []string, env detectEnv) (EngineDetectResult, error) {
	if ctxCancelled(ctx) {
		return EngineDetectResult{}, ctx.Err()
	}
	layers := []detectEngineLayer{{extraPaths: append([]string(nil), extraPaths...), base: true}}
	for _, roots := range env.workspaceEngineLayers {
		if extra := workspaceEngineExtraPaths(ctx, roots); len(extra) > 0 {
			layers = append(layers, detectEngineLayer{extraPaths: extra})
		}
	}
	seen := &detectSeen{
		binaries: map[dedupeKey]bool{},
		venvs:    map[dedupeKey]bool{},
		strata:   map[string]map[dedupeKey]bool{},
	}
	candidates := make([]DetectedEngine, 0)
	for _, layer := range layers {
		layerCandidates, err := detectEngineLayerEngines(ctx, layer, env, seen)
		if err != nil {
			return EngineDetectResult{}, err
		}
		sort.Slice(layerCandidates, func(i, j int) bool {
			if layerCandidates[i].Family != layerCandidates[j].Family {
				return layerCandidates[i].Family < layerCandidates[j].Family
			}
			return layerCandidates[i].Executable < layerCandidates[j].Executable
		})
		candidates = append(candidates, layerCandidates...)
	}
	if ctxCancelled(ctx) {
		return EngineDetectResult{}, ctx.Err()
	}
	return EngineDetectResult{
		Definition:        detectDefinition,
		Candidates:        candidates,
		ModelRequestsSent: 0,
	}, nil
}

func detectEngineLayerEngines(ctx context.Context, layer detectEngineLayer, env detectEnv, seen *detectSeen) ([]DetectedEngine, error) {
	standaloneByFamily, extraVenvs := collectExtraTargets(ctx, layer.extraPaths)
	extraLlama := standaloneByFamily["llama-cpp"]
	extraOMLX := standaloneByFamily["omlx"]
	candidates := make([]DetectedEngine, 0)

	llamaList := append([]string(nil), extraLlama...)
	llamaWhich := ""
	if layer.base {
		llamaList = append(append([]string(nil), env.stdLlama...), extraLlama...)
		if proto, ok := engine.ProtocolOf("llama-cpp"); ok {
			llamaWhich = proto.ServeBinaryHint
		}
	}
	scanStandaloneFamily(ctx, "llama-cpp", llamaList, llamaWhich, env, seen.binaries, &candidates)

	for _, drv := range engine.All() {
		fam := drv.ID()
		upd, _ := engine.UpdateSpecOf(fam)
		if upd.Strategy != engine.UpdateStrategyDirectBinary || fam == "llama-cpp" {
			continue
		}
		paths := append([]string(nil), standaloneByFamily[fam]...)
		whichName := ""
		if layer.base && engine.SupportsPlatform(fam, strings.ToLower(env.system), "") {
			if hw, ok := engine.HardwareOf(fam); ok && hw.AppleSiliconOnly {
				paths = append(append([]string(nil), env.stdSplash...), paths...)
			}
			whichName = drv.Protocol().ServeBinaryHint
		}
		scanStandaloneFamily(ctx, fam, paths, whichName, env, seen.binaries, &candidates)
	}

	venvTargets := append(make([]venvTarget, 0, len(extraVenvs)+16), extraVenvs...)
	var standaloneOMLX []string
	var deferred []deferredOMLX
	if layer.base {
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
		standaloneOMLX, deferred = partitionOMLXCandidates(ctx, env, extraOMLX, &venvTargets)
	} else {
		standaloneOMLX, deferred = partitionOMLXPaths(ctx, extraOMLX, &venvTargets)
	}
	for _, vt := range venvTargets {
		if ctxCancelled(ctx) {
			return nil, ctx.Err()
		}
		probePythonVenv(vt.dir, vt.preferred, env.system, seen.venvs, &candidates)
	}
	for _, item := range deferred {
		if res, ok := safeResolve(item.venvRoot); !ok || !seen.venvs[dedupeKey{family: "omlx", target: res}] {
			standaloneOMLX = append(standaloneOMLX, item.omlxPath)
		}
	}
	scanStandaloneFamily(ctx, "omlx", standaloneOMLX, "", env, seen.binaries, &candidates)

	for _, fl := range []strataFlavor{strataFlavorOfficial, strataFlavorPoly} {
		seenFlavor := seen.strata[fl.family]
		if seenFlavor == nil {
			seenFlavor = map[dedupeKey]bool{}
			seen.strata[fl.family] = seenFlavor
		}
		var targets []strataTarget
		if layer.base {
			targets = fl.collectTargets(ctx, layer.extraPaths, env.home, env.cwd, env.getenv(fl.envVar), env.system)
		} else {
			targets = fl.collectMatchedTargets(ctx, layer.extraPaths, env.system)
		}
		for _, target := range targets {
			if ctxCancelled(ctx) {
				return nil, ctx.Err()
			}
			fl.probeRoot(target.root, target.preferred, env.system, env.getenv, seenFlavor, &candidates)
		}
	}
	if ctxCancelled(ctx) {
		return nil, ctx.Err()
	}
	return candidates, nil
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
	return partitionOMLXPaths(ctx, rawPaths, venvTargets)
}

func partitionOMLXPaths(ctx context.Context, rawPaths []string, venvTargets *[]venvTarget) ([]string, []deferredOMLX) {
	if ctxCancelled(ctx) {
		return nil, nil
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
