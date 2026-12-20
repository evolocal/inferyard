package config

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
)

var (
	strataVersionRe = regexp.MustCompile(`^(\d+(?:\.\d+)*)`)
	platformMarkers = map[string][]string{"Darwin": {"-macos-arm64-"}, "Linux": {"-linux-x86_64-", "-linux-x64-"}, "Windows": {"-windows-x86_64-", "-windows-x64-"}}
	polyRelDirs     = [][]string{{"terminal", "engine-poly"}, {"engine", "build-metal"}, {"engine-poly"}, {"build-metal"}}
	strataRelPaths  = [][]string{{"terminal", "engine", "strata"}, {"terminal", "engine-cuda12", "strata"}, {"engine", "build-metal", "strata"}, {"engine", "build-metal", "strata-metal"}, {"engine", "build-metal", "strata-q36"}, {"engine", "strata"}, {"build-metal", "strata"}, {"build-metal", "strata-metal"}, {"build-metal", "strata-q36"}}

	PolystrataSupportedGGUFArchs = map[string]bool{
		"qwen4exp": true, "qwen35moe": true, "gemma4": true, "lfm2moe": true,
		"flint": true, "glm5-next": true, "glm5next": true, "deepseek4": true,
		"kolibri1": true, "clover_moe": true,
	}
)

func safeResolveStrict(p string) (string, bool) {
	if res, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(res), true
	}
	return "", false
}

func isSymlinkPath(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func isUsableBinary(p, system string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && (system == "Windows" || runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0)
}

func versionedChildDirs(parent string) []string {
	info, err := os.Lstat(parent)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	type item struct {
		path, name string
		nums       []int
	}
	var items []item
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		var nums []int
		if m := strataVersionRe.FindStringSubmatch(e.Name()); m != nil {
			for _, s := range strings.Split(m[1], ".") {
				if n, err := strconv.Atoi(s); err == nil {
					nums = append(nums, n)
				} else {
					nums = nil
					break
				}
			}
		}
		items = append(items, item{filepath.Join(parent, e.Name()), e.Name(), nums})
	}
	slices.SortFunc(items, func(a, b item) int {
		if c := slices.Compare(b.nums, a.nums); c != 0 {
			return c
		}
		return cmp.Compare(b.name, a.name)
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.path
	}
	return out
}

func isValidTerminalDir(p string) bool {
	s1, e1 := os.Stat(filepath.Join(p, "serve"))
	return e1 == nil && s1.IsDir() && isRegularFile(filepath.Join(p, "setup.py"))
}

func VersionedTerminal(root string) string {
	base := filepath.Join(root, "terminal")
	if cur := filepath.Join(base, "current"); isSymlinkPath(cur) {
		if res, ok := safeResolveStrict(cur); ok {
			if baseRes, ok2 := safeResolveStrict(base); ok2 && filepath.Dir(res) == baseRes && isValidTerminalDir(res) {
				return res
			}
		}
	}
	for _, cand := range versionedChildDirs(base) {
		if isValidTerminalDir(cand) {
			return cand
		}
	}
	return ""
}

func Q4LiteEngineDirs(root, system string) []string {
	cands := versionedChildDirs(filepath.Join(root, "components", "shapes", "q4_lite", "engine"))
	if system == "" {
		return cands
	}
	var out []string
	for _, p := range cands {
		if slices.ContainsFunc(platformMarkers[system], func(m string) bool { return strings.Contains(filepath.Base(p), m) }) {
			out = append(out, p)
		}
	}
	return out
}

func WithStrataComponentsEnvironment(installation map[string]any) map[string]any {
	if stringVal(installation["family"]) != "strata" || len(Q4LiteEngineDirs(stringVal(installation["working_directory"]), "")) == 0 {
		return installation
	}
	if env, _ := asMap(installation["environment"]); env != nil {
		if _, exists := env["STRATA_COMPONENTS_DIR"]; exists {
			return installation
		}
	}
	out := deepCopyMap(installation)
	outEnv, ok := asMap(out["environment"])
	if !ok {
		outEnv = map[string]any{}
		out["environment"] = outEnv
	}
	outEnv["STRATA_COMPONENTS_DIR"] = filepath.Join(stringVal(installation["working_directory"]), "components")
	return out
}

func resolveTerminalScript(root string, parts ...string) string {
	var cands []string
	if term := VersionedTerminal(root); term != "" {
		cands = append(cands, filepath.Join(append([]string{term}, parts...)...))
	}
	cands = append(cands, filepath.Join(append([]string{root, "terminal"}, parts...)...), filepath.Join(append([]string{root}, parts...)...))
	for _, c := range cands {
		if !isSymlinkPath(c) && !isSymlinkPath(filepath.Dir(c)) && isRegularFile(c) {
			return c
		}
	}
	return ""
}

func ResolvePolystrataServerScript(root string) string { return resolveTerminalScript(root, "serve", "server.py") }
func ResolvePolystrataSetupScript(root string) string  { return resolveTerminalScript(root, "setup.py") }
func ResolveStrataServerScript(root string) string     { return resolveTerminalScript(root, "serve", "server.py") }
func ResolveStrataSetupScript(root string) string      { return resolveTerminalScript(root, "setup.py") }

func findFirstUsableBinary(cands []string, system string) string {
	for _, cand := range cands {
		if parent := filepath.Dir(cand); !isSymlinkPath(parent) && !isSymlinkPath(filepath.Dir(parent)) && isUsableBinary(cand, system) {
			if res, ok := safeResolveStrict(cand); ok {
				return res
			}
		}
	}
	return ""
}

func findStrataFamilyBinaries(root, system, backend string, poly bool) map[string]string {
	if system == "" {
		system = currentPlatformSystem()
	}
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	var strataCands, polyCands []string
	for _, parts := range strataRelPaths {
		if last := parts[len(parts)-1]; system != "Windows" || last == "strata" {
			strataCands = append(strataCands, filepath.Join(append(append([]string{root}, parts[:len(parts)-1]...), last+suffix)...))
		}
	}
	found := map[string]string{}
	if poly {
		for _, parts := range polyRelDirs {
			polyCands = append(polyCands, filepath.Join(append(append([]string{root}, parts...), "strata-poly"+suffix)...))
		}
		if res := findFirstUsableBinary(polyCands, system); res != "" {
			found["poly"] = res
		}
	}
	if res := findFirstUsableBinary(strataCands, system); res != "" {
		found["strata"] = res
	}
	if poly {
		return found
	}
	cands := Q4LiteEngineDirs(root, system)
	if backend != "" {
		cands = slices.DeleteFunc(cands, func(p string) bool {
			name := filepath.Base(p)
			return !strings.HasSuffix(name, "-"+backend) && !strings.Contains(name, "-"+backend+"-")
		})
	}
	if len(cands) > 0 {
		for _, pair := range [][2]string{{"strata", "strata"}, {"strata_q4", "strata-q4-lite"}} {
			if _, exists := found[pair[0]]; !exists {
				if cand := filepath.Join(cands[0], pair[1]+suffix); !isSymlinkPath(cand) && isUsableBinary(cand, system) {
					if res, ok := safeResolveStrict(cand); ok {
						found[pair[0]] = res
					}
				}
			}
		}
	}
	return found
}

func FindStrataEngineBinaries(root, system, backend string) map[string]string {
	return findStrataFamilyBinaries(root, system, backend, false)
}

func FindPolystrataOnlyEngineBinaries(root, system, backend string) map[string]string {
	return findStrataFamilyBinaries(root, system, backend, true)
}

func validateStrataFamilyLayout(root, executable, system, markerFile string, poly bool) (map[string]string, error) {
	if system == "" {
		system = currentPlatformSystem()
	}
	if resolveTerminalScript(root, "serve", "server.py") == "" {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_server_missing"}
	}
	if resolveTerminalScript(root, "setup.py") == "" && (poly || VersionedTerminal(root) == "") && !isRegularFile(filepath.Join(root, markerFile)) {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_layout_invalid"}
	}
	if !isUsableBinary(executable, system) {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}
	bins := findStrataFamilyBinaries(root, system, "", poly)
	if len(bins) == 0 {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_engine_missing"}
	}
	return bins, nil
}

func ValidateStrataLayout(root, executable, system string) (map[string]string, error) {
	return validateStrataFamilyLayout(root, executable, system, "strata.py", false)
}

func ValidatePolystrataOnlyLayout(root, executable, system string) (map[string]string, error) {
	return validateStrataFamilyLayout(root, executable, system, "polystrata.py", true)
}
