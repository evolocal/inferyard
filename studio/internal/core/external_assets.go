package core

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
)

const (
	ModelSourceManaged     = "managed"
	ModelSourceOllama      = "ollama"
	ModelSourceHuggingFace = "huggingface"
	ModelSourceLMStudio    = "lmstudio"
	ModelSourceModelScope  = "modelscope"
	ModelSourceOMLX        = "omlx"
	ModelSourceExternal    = "external"
)

// ExternalAppStatus summarizes a locally installed or running external inference app (read-only).
type ExternalAppStatus struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Installed       bool     `json:"installed"`
	Executable      string   `json:"executable,omitempty"`
	Running         bool     `json:"running"`
	Endpoint        string   `json:"endpoint,omitempty"`
	RunningModels   []string `json:"running_models,omitempty"`
	ModelDir        string   `json:"model_dir,omitempty"`
	ModelDirMounted bool     `json:"model_dir_mounted"`
	ModelDirCount   int      `json:"model_dir_count"`
}

type localDirCandidate struct {
	kind  string
	label string
	path  string
}

func knownExternalModelDirCandidates(home string) []localDirCandidate {
	var cands []localDirCandidate
	add := func(kind, label, raw string) {
		if t := strings.TrimSpace(raw); t != "" {
			cands = append(cands, localDirCandidate{kind: kind, label: label, path: t})
		}
	}
	if v := strings.TrimSpace(os.Getenv("OLLAMA_MODELS")); v != "" {
		add(ModelSourceOllama, "Ollama", v)
	}
	if home != "" {
		add(ModelSourceOllama, "Ollama", filepath.Join(home, ".ollama", "models"))
		add(ModelSourceLMStudio, "LM Studio", filepath.Join(home, ".lmstudio", "models"))
		add(ModelSourceLMStudio, "LM Studio", filepath.Join(home, ".cache", "lm-studio", "models"))
	}
	if v := strings.TrimSpace(os.Getenv("HF_HUB_CACHE")); v != "" {
		add(ModelSourceHuggingFace, "Hugging Face", v)
	}
	if v := strings.TrimSpace(os.Getenv("HF_HOME")); v != "" {
		add(ModelSourceHuggingFace, "Hugging Face", filepath.Join(v, "hub"))
	}
	if home != "" {
		add(ModelSourceHuggingFace, "Hugging Face", filepath.Join(home, ".cache", "huggingface", "hub"))
	}
	if v := strings.TrimSpace(os.Getenv("MODELSCOPE_CACHE")); v != "" {
		add(ModelSourceModelScope, "ModelScope", filepath.Join(v, "hub"))
		add(ModelSourceModelScope, "ModelScope", v)
	}
	if home != "" {
		add(ModelSourceModelScope, "ModelScope", filepath.Join(home, ".cache", "modelscope", "hub"))
		add(ModelSourceOMLX, "oMLX", filepath.Join(home, ".omlx", "models"))
		add(ModelSourceExternal, "~/models", filepath.Join(home, "models"))
	}
	return cands
}

// SuggestLocalModelDirs returns common local model directories that exist on disk and are not yet mounted.
func SuggestLocalModelDirs(existing []string) []SuggestedModelDir {
	home, _ := os.UserHomeDir()
	seen := map[string]bool{}
	for _, raw := range existing {
		if t := strings.TrimSpace(raw); t != "" {
			seen[filepath.Clean(t)], seen[cleanOrCanonical(t)] = true, true
		}
	}
	out := []SuggestedModelDir{}
	for _, c := range knownExternalModelDirCandidates(strings.TrimSpace(home)) {
		if canon, ok := canonicalNonSymlinkDir(c.path); ok && !seen[canon] {
			seen[canon] = true
			out = append(out, SuggestedModelDir{Label: c.label, Path: canon, Kind: c.kind})
		}
	}
	return out
}

// SuggestLocalModelDirsWithCounts enriches suggested directories with fast, read-only model counts.
func SuggestLocalModelDirsWithCounts(ctx context.Context, existing []string) []SuggestedModelDir {
	dirs := SuggestLocalModelDirs(existing)
	for i := range dirs {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		dirs[i].ModelCount = platforms.CountModelsInDir(ctx, dirs[i].Path)
		dirs[i].CountKnown = true
	}
	return dirs
}

func isPathWithinDir(target, dir string) bool {
	ct, cd := cleanOrCanonical(target), cleanOrCanonical(dir)
	if ct == "" || cd == "" {
		return false
	}
	return sameFileOrPath(ct, cd) || withinCanonicalDir(cd, ct)
}

// ClassifyModelSource returns the canonical source kind and display label for a scanned model path.
func ClassifyModelSource(modelPath string, primaryRoot *string, extraRoots, readOnlyRoots []string) (string, string) {
	canon := cleanOrCanonical(modelPath)
	if canon == "" {
		return ModelSourceManaged, "InferYard"
	}
	inPrimary := primaryRoot != nil && strings.TrimSpace(*primaryRoot) != "" && isPathWithinDir(canon, *primaryRoot)
	inExtra := slices.ContainsFunc(extraRoots, func(r string) bool { return isPathWithinDir(canon, r) })
	inRO := slices.ContainsFunc(readOnlyRoots, func(r string) bool { return isPathWithinDir(canon, r) })
	if inPrimary && !inExtra && !inRO {
		return ModelSourceManaged, "InferYard"
	}
	if platforms.IsOllamaBlobPath(canon) {
		return ModelSourceOllama, "Ollama"
	}
	if _, ok := platforms.HFSnapshotDisplayName(canon); ok {
		return ModelSourceHuggingFace, "Hugging Face"
	}
	home, _ := os.UserHomeDir()
	for _, c := range knownExternalModelDirCandidates(strings.TrimSpace(home)) {
		if c.kind == ModelSourceExternal {
			continue
		}
		if isPathWithinDir(canon, c.path) {
			return c.kind, c.label
		}
	}
	lowerSlash := strings.ToLower(filepath.ToSlash(canon))
	switch {
	case strings.Contains(lowerSlash, "/.ollama/") || strings.Contains(lowerSlash, "/ollama/models/"):
		return ModelSourceOllama, "Ollama"
	case strings.Contains(lowerSlash, "/.lmstudio/") || strings.Contains(lowerSlash, "/lm-studio/"):
		return ModelSourceLMStudio, "LM Studio"
	case strings.Contains(lowerSlash, "/huggingface/") || strings.Contains(lowerSlash, "/models--"):
		return ModelSourceHuggingFace, "Hugging Face"
	case strings.Contains(lowerSlash, "/modelscope/"):
		return ModelSourceModelScope, "ModelScope"
	case strings.Contains(lowerSlash, "/.omlx/"):
		return ModelSourceOMLX, "oMLX"
	}
	for _, r := range append(slices.Clone(extraRoots), readOnlyRoots...) {
		if isPathWithinDir(canon, r) {
			if base := filepath.Base(filepath.Clean(r)); base != "" && base != "." && base != string(filepath.Separator) {
				return ModelSourceExternal, base
			}
		}
	}
	if base := filepath.Base(filepath.Dir(canon)); base != "" && base != "." && base != string(filepath.Separator) {
		return ModelSourceExternal, base
	}
	return ModelSourceExternal, "External"
}

func isHFSnapshotPath(p string) bool {
	_, ok := platforms.HFSnapshotDisplayName(p)
	return ok
}

func localEngineIdentityKey(family, executable string) string {
	fam := strings.ToLower(strings.TrimSpace(family))
	exe := strings.TrimSpace(executable)
	if fam == "" || exe == "" {
		return ""
	}
	target := exe
	base := strings.ToLower(filepath.Base(filepath.Dir(exe)))
	if spec, ok := engine.UpdateSpecOf(fam); ok && spec.Strategy == engine.UpdateStrategyManagedVenv && (base == "bin" || base == "scripts") {
		target = filepath.Dir(filepath.Dir(exe))
	}
	canon := cleanOrCanonical(target)
	if canon == "" {
		return ""
	}
	return fam + "|" + canon
}

// RegisteredEngineExecutables collects canonical (family, environment/executable) identities of registered engines.
func RegisteredEngineExecutables(registered []EngineAsset) map[string]bool {
	out := make(map[string]bool, len(registered)*2)
	add := func(family, raw string) {
		if key := localEngineIdentityKey(family, raw); key != "" {
			out[key] = true
		}
	}
	for _, eng := range registered {
		fam := cmp.Or(strings.TrimSpace(eng.Family), "llama-cpp")
		if eng.Kind == "local_installation" {
			if decl, ok := readInstallationDecl(eng.Path); ok && strings.TrimSpace(decl.Executable) != "" {
				exe := strings.TrimSpace(decl.Executable)
				if !filepath.IsAbs(exe) {
					exe = filepath.Join(filepath.Dir(eng.Path), exe)
				}
				add(cmp.Or(strings.TrimSpace(decl.Family), fam), exe)
				continue
			}
		}
		add(fam, eng.Path)
	}
	return out
}

// FilterUnregisteredLocalEngines returns detected local engine candidates not already present in registered.
func FilterUnregisteredLocalEngines(candidates []inferyard.DetectedEngine, registered []EngineAsset) []inferyard.DetectedEngine {
	if len(candidates) == 0 {
		return nil
	}
	known := RegisteredEngineExecutables(registered)
	out := make([]inferyard.DetectedEngine, 0, len(candidates))
	for _, c := range candidates {
		if key := localEngineIdentityKey(c.Family, c.Executable); key != "" && !known[key] {
			out = append(out, c)
		}
	}
	return out
}

func firstExistingAppPath(paths []string, lookNames ...string) string {
	for _, name := range lookNames {
		if p, err := exec.LookPath(name); err == nil && strings.TrimSpace(p) != "" {
			return cleanOrCanonical(p)
		}
	}
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return filepath.Clean(p)
		}
	}
	return ""
}

func matchDiscoveredExternalApp(discovered *inferyard.ServiceDiscovery, id string) (running bool, endpoint string, models []string) {
	if discovered == nil {
		return false, "", nil
	}
	for _, svc := range discovered.Services {
		proc := strings.ToLower(strings.TrimSpace(svc.ProcessName))
		procBase := strings.TrimSuffix(filepath.Base(proc), ".exe")
		var matched bool
		switch id {
		case "ollama":
			matched = procBase == "ollama" || strings.HasPrefix(procBase, "ollama-") || strings.Contains(proc, "ollama")
		case "lmstudio":
			matched = procBase == "lms" || procBase == "lmstudio" || strings.Contains(proc, "lm studio") || strings.Contains(proc, "lm-studio")
		}
		if !matched {
			continue
		}
		for _, ep := range svc.Endpoints {
			if ep.Models == nil {
				continue
			}
			return true, ep.URL, slices.Clone(ep.Models)
		}
	}
	return false, "", nil
}

func firstExistingModelDir(paths []string) string {
	for _, raw := range paths {
		if canon, ok := canonicalNonSymlinkDir(raw); ok {
			return canon
		}
	}
	return ""
}

func isDirMounted(dir string, mountedRoots []string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	return slices.ContainsFunc(mountedRoots, func(r string) bool {
		return sameFileOrPath(cleanOrCanonical(dir), cleanOrCanonical(r))
	})
}

// DetectExternalApps inspects read-only installation, model directory, and running status of Ollama and LM Studio.
// Only apps that are installed, running, or have an existing model directory are returned.
func DetectExternalApps(ctx context.Context, mountedRoots []string, discovered *inferyard.ServiceDiscovery) []ExternalAppStatus {
	home, _ := os.UserHomeDir()
	home = strings.TrimSpace(home)
	type spec struct {
		id, name   string
		lookNames  []string
		appPaths   []string
		modelPaths []string
	}
	var ollamaAppPaths, lmsAppPaths []string
	if runtime.GOOS == "darwin" {
		ollamaAppPaths = []string{"/Applications/Ollama.app", "/opt/homebrew/bin/ollama", "/usr/local/bin/ollama"}
		lmsAppPaths = []string{"/Applications/LM Studio.app"}
		if home != "" {
			ollamaAppPaths = append(ollamaAppPaths, filepath.Join(home, "Applications", "Ollama.app"))
			lmsAppPaths = append(lmsAppPaths, filepath.Join(home, "Applications", "LM Studio.app"), filepath.Join(home, ".lmstudio", "bin", "lms"))
		}
	} else if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			ollamaAppPaths = []string{filepath.Join(localAppData, "Programs", "Ollama", "ollama.exe")}
			lmsAppPaths = []string{filepath.Join(localAppData, "Programs", "LM Studio", "LM Studio.exe")}
		}
	} else {
		ollamaAppPaths = []string{"/usr/local/bin/ollama", "/usr/bin/ollama"}
	}
	var ollamaDirs, lmsDirs []string
	if v := strings.TrimSpace(os.Getenv("OLLAMA_MODELS")); v != "" {
		ollamaDirs = append(ollamaDirs, v)
	}
	if home != "" {
		ollamaDirs = append(ollamaDirs, filepath.Join(home, ".ollama", "models"))
		lmsDirs = append(lmsDirs, filepath.Join(home, ".lmstudio", "models"), filepath.Join(home, ".cache", "lm-studio", "models"))
	}
	specs := []spec{
		{id: "ollama", name: "Ollama", lookNames: []string{"ollama"}, appPaths: ollamaAppPaths, modelPaths: ollamaDirs},
		{id: "lmstudio", name: "LM Studio", lookNames: []string{"lms"}, appPaths: lmsAppPaths, modelPaths: lmsDirs},
	}

	out := make([]ExternalAppStatus, 0, len(specs))
	for _, sp := range specs {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		exe := firstExistingAppPath(sp.appPaths, sp.lookNames...)
		modelDir := firstExistingModelDir(sp.modelPaths)
		running, ep, models := matchDiscoveredExternalApp(discovered, sp.id)
		installed := exe != "" || modelDir != ""
		if !installed && !running {
			continue
		}
		mounted := isDirMounted(modelDir, mountedRoots)
		dirCount := 0
		if modelDir != "" && !mounted {
			dirCount = platforms.CountModelsInDir(ctx, modelDir)
		}
		out = append(out, ExternalAppStatus{
			ID:              sp.id,
			Name:            sp.name,
			Installed:       installed,
			Executable:      exe,
			Running:         running,
			Endpoint:        ep,
			RunningModels:   models,
			ModelDir:        modelDir,
			ModelDirMounted: mounted,
			ModelDirCount:   dirCount,
		})
	}
	return out
}
