package config

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
)

var (
	strataVersionRe = regexp.MustCompile(`^(\d+(?:\.\d+)*)`)

	platformMarkers = map[string][]string{
		"Darwin":  {"-macos-arm64-"},
		"Linux":   {"-linux-x86_64-", "-linux-x64-"},
		"Windows": {"-windows-x86_64-", "-windows-x64-"},
	}

	polyRelDirs = [][]string{
		{"terminal", "engine-poly"},
		{"engine", "build-metal"},
		{"engine-poly"},
		{"build-metal"},
	}

	strataRelPaths = [][]string{
		{"terminal", "engine", "strata"},
		{"terminal", "engine-cuda12", "strata"},
		{"engine", "build-metal", "strata"},
		{"engine", "build-metal", "strata-metal"},
		{"engine", "build-metal", "strata-q36"},
		{"engine", "strata"},
		{"build-metal", "strata"},
		{"build-metal", "strata-metal"},
		{"build-metal", "strata-q36"},
	}
)

func safeResolveStrict(p string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	return filepath.Clean(resolved), true
}

func isSymlinkPath(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func isRegularFileNoSymlink(p string) bool {
	if isSymlinkPath(p) {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func isUsableBinary(p, system string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if system == "Windows" || runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

type versionSortKey struct {
	nums []int
	name string
}

func parseVersionSortKey(name string) versionSortKey {
	m := strataVersionRe.FindStringSubmatch(name)
	if m == nil {
		return versionSortKey{name: name}
	}
	parts := strings.Split(m[1], ".")
	nums := make([]int, 0, len(parts))
	for _, s := range parts {
		n, err := strconv.Atoi(s)
		if err != nil {
			return versionSortKey{name: name}
		}
		nums = append(nums, n)
	}
	return versionSortKey{nums: nums, name: name}
}

func compareVersionSortKey(a, b versionSortKey) int {
	for i := 0; i < len(a.nums) && i < len(b.nums); i++ {
		if a.nums[i] != b.nums[i] {
			if a.nums[i] < b.nums[i] {
				return -1
			}
			return 1
		}
	}
	if len(a.nums) != len(b.nums) {
		if len(a.nums) < len(b.nums) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.name, b.name)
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
		path string
		key  versionSortKey
	}
	var items []item
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		items = append(items, item{
			path: filepath.Join(parent, e.Name()),
			key:  parseVersionSortKey(e.Name()),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return compareVersionSortKey(items[i].key, items[j].key) > 0
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.path
	}
	return out
}

func isValidTerminalDir(p string) bool {
	serveInfo, err1 := os.Stat(filepath.Join(p, "serve"))
	setupInfo, err2 := os.Stat(filepath.Join(p, "setup.py"))
	return err1 == nil && serveInfo.IsDir() && err2 == nil && setupInfo.Mode().IsRegular()
}

// VersionedTerminal mirrors platforms/local_engines/strata_layout.py:versioned_terminal.
func VersionedTerminal(root string) string {
	base := filepath.Join(root, "terminal")
	current := filepath.Join(base, "current")
	if isSymlinkPath(current) {
		if resolved, ok := safeResolveStrict(current); ok {
			if baseRes, ok2 := safeResolveStrict(base); ok2 && filepath.Dir(resolved) == baseRes && isValidTerminalDir(resolved) {
				return resolved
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

// Q4LiteEngineDirs mirrors strata_layout.py:q4_lite_engine_dirs.
func Q4LiteEngineDirs(root, system string) []string {
	cands := versionedChildDirs(filepath.Join(root, "components", "shapes", "q4_lite", "engine"))
	if system == "" {
		return cands
	}
	markers := platformMarkers[system]
	var out []string
	for _, p := range cands {
		base := filepath.Base(p)
		for _, m := range markers {
			if strings.Contains(base, m) {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

func q4LiteEngineDir(root, system, backend string) string {
	cands := Q4LiteEngineDirs(root, system)
	if backend != "" {
		var filtered []string
		for _, p := range cands {
			name := filepath.Base(p)
			if strings.HasSuffix(name, "-"+backend) || strings.Contains(name, "-"+backend+"-") {
				filtered = append(filtered, p)
			}
		}
		cands = filtered
	}
	if len(cands) == 0 {
		return ""
	}
	return cands[0]
}

// WithStrataComponentsEnvironment injects STRATA_COMPONENTS_DIR exclusively for
// official Strata installations that contain q4_lite shape-engine components.
func WithStrataComponentsEnvironment(installation map[string]any) map[string]any {
	if stringVal(installation["family"]) != "strata" {
		return installation
	}
	root := stringVal(installation["working_directory"])
	env, _ := asMap(installation["environment"])
	if env != nil {
		if _, exists := env["STRATA_COMPONENTS_DIR"]; exists {
			return installation
		}
	}
	if len(Q4LiteEngineDirs(root, "")) == 0 {
		return installation
	}
	out := deepCopyMap(installation)
	outEnv, ok := asMap(out["environment"])
	if !ok {
		outEnv = map[string]any{}
		out["environment"] = outEnv
	}
	outEnv["STRATA_COMPONENTS_DIR"] = filepath.Join(root, "components")
	return out
}

func findQ4LiteBinaries(root, system, backend string) map[string]string {
	dir := q4LiteEngineDir(root, system, backend)
	if dir == "" {
		return nil
	}
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	found := map[string]string{}
	for _, pair := range [][2]string{{"strata", "strata"}, {"strata_q4", "strata-q4-lite"}} {
		cand := filepath.Join(dir, pair[1]+suffix)
		if !isSymlinkPath(cand) && isUsableBinary(cand, system) {
			if res, ok := safeResolveStrict(cand); ok {
				found[pair[0]] = res
			}
		}
	}
	return found
}

func resolvePolystrataScript(root string, parts ...string) string {
	var cands []string
	if term := VersionedTerminal(root); term != "" {
		cands = append(cands, filepath.Join(append([]string{term}, parts...)...))
	}
	cands = append(cands,
		filepath.Join(append([]string{root, "terminal"}, parts...)...),
		filepath.Join(append([]string{root}, parts...)...),
	)
	for _, c := range cands {
		if isRegularFileNoSymlink(c) && !isSymlinkPath(filepath.Dir(c)) {
			return c
		}
	}
	return ""
}

// ResolvePolystrataServerScript mirrors detect_polystrata.py:resolve_polystrata_server_script.
func ResolvePolystrataServerScript(root string) string {
	return resolvePolystrataScript(root, "serve", "server.py")
}

// ResolvePolystrataSetupScript mirrors detect_polystrata.py:resolve_polystrata_setup_script.
func ResolvePolystrataSetupScript(root string) string {
	return resolvePolystrataScript(root, "setup.py")
}

// FindPolystrataEngineBinaries mirrors detect_polystrata.py:find_polystrata_engine_binaries.
func FindPolystrataEngineBinaries(root, system, backend string) map[string]string {
	if system == "" {
		system = currentPlatformSystem()
	}
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	var polyCands, strataCands []string
	for _, parts := range polyRelDirs {
		segs := append([]string{root}, parts...)
		segs = append(segs, "strata-poly"+suffix)
		polyCands = append(polyCands, filepath.Join(segs...))
	}
	for _, parts := range strataRelPaths {
		last := parts[len(parts)-1]
		if system == "Windows" && last != "strata" {
			continue
		}
		segs := append([]string{root}, parts[:len(parts)-1]...)
		segs = append(segs, last+suffix)
		strataCands = append(strataCands, filepath.Join(segs...))
	}
	found := map[string]string{}
	for _, group := range []struct {
		role  string
		cands []string
	}{{"poly", polyCands}, {"strata", strataCands}} {
		for _, cand := range group.cands {
			parent := filepath.Dir(cand)
			if !isSymlinkPath(parent) && !isSymlinkPath(filepath.Dir(parent)) && isUsableBinary(cand, system) {
				if res, ok := safeResolveStrict(cand); ok {
					found[group.role] = res
					break
				}
			}
		}
	}
	for role, cand := range findQ4LiteBinaries(root, system, backend) {
		if _, exists := found[role]; !exists {
			found[role] = cand
		}
	}
	return found
}

// ValidatePolystrataLayout mirrors detect_polystrata.py:validate_polystrata_layout.
func ValidatePolystrataLayout(root, executable, system string) (map[string]string, error) {
	if system == "" {
		system = currentPlatformSystem()
	}
	if ResolvePolystrataServerScript(root) == "" {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_server_missing"}
	}
	polyPy := filepath.Join(root, "polystrata.py")
	polyInfo, polyErr := os.Stat(polyPy)
	if ResolvePolystrataSetupScript(root) == "" && (polyErr != nil || !polyInfo.Mode().IsRegular()) {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_layout_invalid"}
	}
	if !isUsableBinary(executable, system) {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}
	bins := FindPolystrataEngineBinaries(root, system, "")
	if len(bins) == 0 {
		return nil, &evidence.PreflightError{Code: "local_engine_polystrata_engine_missing"}
	}
	return bins, nil
}
