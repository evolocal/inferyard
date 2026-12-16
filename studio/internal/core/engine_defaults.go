package core

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/studio/internal/core/version"
)

var (
	engineBuildKeyPattern  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{3,})(?:[^0-9]|$)`)
	engineSemverKeyPattern = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-([0-9a-zA-Z.-]+))?(?:\.post(\d+))?$`)
	enginePEP440KeyPattern = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:(a|b|rc)(\d+))$`)
)

// EngineVersionKey represents a deterministic sortable key for engine version labels.
type EngineVersionKey struct {
	Class int
	Post  int
	Nums  [3]int
	Pre   []string
	Raw   string
}

// EngineFamilyKey normalizes an engine family identifier for grouping and defaults.
func EngineFamilyKey(family, name string) string {
	if norm := version.NormalizeCatalogFamilyID(family, name); norm != "" {
		return norm
	}
	return cmp.Or(strings.ToLower(strings.TrimSpace(family)), strings.ToLower(strings.TrimSpace(name)))
}

// EngineDefaultTrackKey returns the stable track key used for per-variant defaults
// (e.g. "llama-cpp" vs "llama-cpp:prism", "strata", "mlx-lm").
func EngineDefaultTrackKey(eng EngineAsset) string {
	key := EngineFamilyKey(eng.Family, eng.Name)
	if IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution) {
		key += ":prism"
	}
	return key
}

// EngineVariantLabel returns the user-facing variant tag for non-default engine forks.
func EngineVariantLabel(eng EngineAsset) string {
	if IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution) {
		return "PrismML"
	}
	return ""
}

// EngineDisplayVersion returns a clean version label for UI presentation while preserving
// the raw package/build version in EngineAsset.Version.
func EngineDisplayVersion(eng EngineAsset) string {
	ver := strings.TrimSpace(eng.Version)
	if ver == "" {
		return ""
	}
	family := EngineFamilyKey(eng.Family, eng.Name)
	if family == "vllm" && NormalizeComputeBackend(eng.Backend) == "metal" {
		if base, meta, ok := strings.Cut(ver, "+"); ok && strings.EqualFold(strings.TrimSpace(meta), "cpu") {
			if clean := strings.TrimSpace(base); clean != "" {
				return clean
			}
		}
	}
	if IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution) && strings.HasPrefix(strings.ToLower(ver), "prism-") {
		if n, ok := version.ParseBuildVersion(ver); ok {
			return fmt.Sprintf("b%d", n)
		}
	}
	return ver
}

// EngineDisambiguatorLabel derives a short directory or file stem for disambiguating
// colliding engine installations without exposing raw hashes. Handles both POSIX and
// Windows path separators so remote Windows nodes work identically on macOS/Linux hosts.
func EngineDisambiguatorLabel(eng EngineAsset) string {
	raw := strings.TrimSpace(eng.Path)
	if raw == "" {
		return ""
	}
	clean := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
	base := path.Base(clean)
	var candidate string
	switch {
	case strings.EqualFold(base, "installation.json"):
		candidate = path.Base(path.Dir(clean))
	case strings.HasSuffix(strings.ToLower(base), ".json"):
		candidate = strings.TrimSuffix(base, path.Ext(base))
	default:
		dir := path.Base(path.Dir(clean))
		if strings.EqualFold(dir, "bin") {
			candidate = path.Base(path.Dir(path.Dir(clean)))
		} else {
			candidate = dir
		}
	}
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || candidate == "." || candidate == "/" || strings.HasSuffix(candidate, ":") ||
		slices.Contains([]string{"engines", "engine", "bin", "venv"}, strings.ToLower(candidate)) {
		return ""
	}
	return candidate
}

func parseSemverTripletNums(m []string) ([3]int, bool) {
	var nums [3]int
	for i := 1; i <= 3; i++ {
		if m[i] == "" {
			continue
		}
		n, err := strconv.Atoi(m[i])
		if err != nil {
			return [3]int{}, false
		}
		nums[i-1] = n
	}
	return nums, true
}

func parsePEP440EngineKey(trimmed string) (EngineVersionKey, bool) {
	m := enginePEP440KeyPattern.FindStringSubmatch(trimmed)
	if m == nil {
		return EngineVersionKey{}, false
	}
	nums, ok := parseSemverTripletNums(m)
	n, err := strconv.Atoi(m[5])
	if !ok || err != nil {
		return EngineVersionKey{Raw: trimmed, Class: 2}, true
	}
	return EngineVersionKey{Class: 0, Nums: nums, Pre: []string{strings.ToLower(m[4]), strconv.Itoa(n)}, Raw: trimmed}, true
}

func parseSemverEngineKey(trimmed string) (EngineVersionKey, bool) {
	m := engineSemverKeyPattern.FindStringSubmatch(trimmed)
	if m == nil {
		return EngineVersionKey{}, false
	}
	nums, ok := parseSemverTripletNums(m)
	if !ok {
		return EngineVersionKey{Raw: trimmed, Class: 2}, true
	}
	post := 0
	if m[5] != "" {
		n, err := strconv.Atoi(m[5])
		if err != nil {
			return EngineVersionKey{Raw: trimmed, Class: 2}, true
		}
		post = n
	}
	var pre []string
	if m[4] != "" {
		pre = strings.Split(strings.ToLower(m[4]), ".")
	}
	return EngineVersionKey{Class: 0, Post: post, Nums: nums, Pre: pre, Raw: trimmed}, true
}

// ParseEngineVersionKey parses semver, PEP 440 prereleases, or llama.cpp build tags into a sortable key.
func ParseEngineVersionKey(ver string) EngineVersionKey {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" {
		return EngineVersionKey{Class: 2}
	}
	if before, _, ok := strings.Cut(trimmed, "+"); ok {
		trimmed = strings.TrimSpace(before)
	}
	if key, ok := parsePEP440EngineKey(trimmed); ok {
		return key
	}
	if key, ok := parseSemverEngineKey(trimmed); ok {
		return key
	}
	key := EngineVersionKey{Raw: trimmed, Class: 2}
	if m := engineBuildKeyPattern.FindStringSubmatch(trimmed); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			key.Class, key.Nums[0] = 1, n
		}
	}
	return key
}

// CompareEngineVersionKeys returns >0 if a is newer than b, <0 if older, 0 if equal.
func CompareEngineVersionKeys(a, b EngineVersionKey) int {
	if d := cmp.Compare(b.Class, a.Class); d != 0 {
		return d
	}
	for i := range a.Nums {
		if d := cmp.Compare(a.Nums[i], b.Nums[i]); d != 0 {
			return d
		}
	}
	if (len(a.Pre) == 0) != (len(b.Pre) == 0) {
		if len(a.Pre) == 0 {
			return 1
		}
		return -1
	}
	for i := 0; i < len(a.Pre) && i < len(b.Pre); i++ {
		if d := compareEnginePreSeg(a.Pre[i], b.Pre[i]); d != 0 {
			return d
		}
	}
	return cmp.Or(cmp.Compare(len(a.Pre), len(b.Pre)), cmp.Compare(a.Post, b.Post), cmp.Compare(b.Raw, a.Raw))
}

func compareEnginePreSeg(a, b string) int {
	numA, errA := strconv.Atoi(a)
	numB, errB := strconv.Atoi(b)
	switch {
	case errA == nil && errB == nil:
		return cmp.Compare(numA, numB)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	default:
		return cmp.Compare(a, b)
	}
}

// CompareEngineVersionLabels compares two raw engine version strings (>0 means a is newer).
func CompareEngineVersionLabels(a, b string) int {
	return CompareEngineVersionKeys(ParseEngineVersionKey(a), ParseEngineVersionKey(b))
}

func engineEligibilityRank(state string) int {
	switch state {
	case EngineCheckEligible:
		return 2
	case EngineCheckIneligible:
		return 0
	default:
		return 1
	}
}

func engineDirMatchesVersion(eng EngineAsset) bool {
	slug := strings.ToLower(EngineDisambiguatorLabel(eng))
	ver := strings.ToLower(strings.TrimSpace(cmp.Or(EngineDisplayVersion(eng), eng.Version)))
	if slug == "" || ver == "" {
		return false
	}
	return strings.Contains(slug, ver) || strings.Contains(slug, strings.TrimPrefix(ver, "v"))
}

// CompareEngineTiebreak breaks ties between engines with equal default/eligibility/version
// (<0 means a is preferred over b). Prefers managed installs, directories whose name matches
// the current version, newer directory version labels, then deterministic name order.
func CompareEngineTiebreak(a, b EngineAsset) int {
	if a.Managed != b.Managed {
		if a.Managed {
			return -1
		}
		return 1
	}
	matchA, matchB := engineDirMatchesVersion(a), engineDirMatchesVersion(b)
	if matchA != matchB {
		if matchA {
			return -1
		}
		return 1
	}
	if d := CompareEngineVersionLabels(EngineDisambiguatorLabel(b), EngineDisambiguatorLabel(a)); d != 0 {
		return d
	}
	return cmp.Compare(a.Name, b.Name)
}

// CompareEnginePreference returns <0 if a should be preferred over b within the same track.
func CompareEnginePreference(a, b EngineAsset, stateA, stateB string) int {
	if a.IsDefault != b.IsDefault {
		if a.IsDefault {
			return -1
		}
		return 1
	}
	if d := cmp.Compare(engineEligibilityRank(stateB), engineEligibilityRank(stateA)); d != 0 {
		return d
	}
	if d := CompareEngineVersionLabels(b.Version, a.Version); d != 0 {
		return d
	}
	return CompareEngineTiebreak(a, b)
}

// ApplyDefaultEngineFlags populates TrackKey and IsDefault on every engine in place.
// Within each track, an explicit pinned path wins; otherwise the highest-preference
// installed engine becomes the effective default.
func ApplyDefaultEngineFlags(engines []EngineAsset, pinned map[string]string, stateByPath map[string]string) {
	byTrack := map[string][]int{}
	for i := range engines {
		engines[i].TrackKey = cmp.Or(strings.TrimSpace(engines[i].TrackKey), EngineDefaultTrackKey(engines[i]))
		engines[i].IsDefault = false
		byTrack[engines[i].TrackKey] = append(byTrack[engines[i].TrackKey], i)
	}
	for track, idxs := range byTrack {
		if len(idxs) == 0 {
			continue
		}
		if pinnedPath := strings.TrimSpace(pinned[track]); pinnedPath != "" {
			matched := -1
			for _, idx := range idxs {
				if sameFileOrPath(engines[idx].Path, pinnedPath) {
					matched = idx
					break
				}
			}
			if matched >= 0 {
				engines[matched].IsDefault = true
				continue
			}
		}
		best := idxs[0]
		bestState := ""
		if len(stateByPath) > 0 {
			bestState = lookupEngineStateByPath(stateByPath, engines[best].Path)
		}
		for _, idx := range idxs[1:] {
			candState := ""
			if len(stateByPath) > 0 {
				candState = lookupEngineStateByPath(stateByPath, engines[idx].Path)
			}
			if CompareEnginePreference(engines[idx], engines[best], candState, bestState) < 0 {
				best, bestState = idx, candState
			}
		}
		engines[best].IsDefault = true
	}
}

func lookupEngineStateByPath(stateByPath map[string]string, rawPath string) string {
	if st, ok := stateByPath[rawPath]; ok {
		return st
	}
	return stateByPath[cleanOrCanonical(rawPath)]
}

// SetDefaultEngine persists the chosen engine as the default version for its track.
func (s *Service) SetDefaultEngine(engineName string) (SettingsResponse, *ApiError) {
	trimmed := strings.TrimSpace(engineName)
	if trimmed == "" {
		return SettingsResponse{}, Err("invalid_request")
	}
	reg := s.Registry()
	var target *EngineAsset
	for i := range reg.Engines {
		if reg.Engines[i].Name == trimmed {
			target = &reg.Engines[i]
			break
		}
	}
	if target == nil || strings.TrimSpace(target.Path) == "" {
		return SettingsResponse{}, Err("not_found")
	}
	trackKey := cmp.Or(strings.TrimSpace(target.TrackKey), EngineDefaultTrackKey(*target))
	canonPath := cleanOrCanonical(target.Path)
	if trackKey == "" || canonPath == "" {
		return SettingsResponse{}, Err("invalid_request")
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	next := map[string]string{}
	maps.Copy(next, u.DefaultEngines)
	next[trackKey] = canonPath
	u.DefaultEngines = next
	return s.saveSettings(u)
}

func pruneDefaultEngines(u *UserSettings, deletedPath string) bool {
	if u == nil || len(u.DefaultEngines) == 0 || strings.TrimSpace(deletedPath) == "" {
		return false
	}
	canonDel := cleanOrCanonical(deletedPath)
	changed := false
	next := map[string]string{}
	for k, v := range u.DefaultEngines {
		canonV := cleanOrCanonical(v)
		if sameFileOrPath(canonV, canonDel) || pathWithinDirSameFS(canonDel, canonV) {
			changed = true
			continue
		}
		next[k] = v
	}
	if !changed {
		return false
	}
	if len(next) == 0 {
		u.DefaultEngines = nil
	} else {
		u.DefaultEngines = next
	}
	return true
}

func (s *Service) pruneDefaultEnginePath(deletedPath string) {
	if strings.TrimSpace(deletedPath) == "" {
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	if pruneDefaultEngines(&u, deletedPath) {
		_, _ = s.saveSettings(u)
	}
}

func (s *Service) engineCheckStatesByPath() map[string]string {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	out := make(map[string]string, len(s.checks)+len(s.checkInflight))
	for p, entry := range s.checks {
		out[cleanOrCanonical(p)] = entry.result.State
	}
	for p, active := range s.checkInflight {
		if active {
			out[cleanOrCanonical(p)] = EngineCheckChecking
		}
	}
	return out
}
