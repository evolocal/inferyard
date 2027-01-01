package config

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/fileio"
	"inferyard/internal/redaction"
)

var (
	strataVersionRe              = regexp.MustCompile(`^(\d+(?:\.\d+)*)`)
	platformMarkers              = map[string][]string{"Darwin": {"-macos-arm64-"}, "Linux": {"-linux-x86_64-", "-linux-x64-"}, "Windows": {"-windows-x86_64-", "-windows-x64-"}}
	polyRelDirs                  = []string{"terminal/engine-poly", "engine/build-metal", "engine-poly", "build-metal"}
	strataRelPaths               = []string{"terminal/engine/strata", "terminal/engine-cuda12/strata", "engine/build-metal/strata", "engine/build-metal/strata-metal", "engine/build-metal/strata-q36", "engine/strata", "build-metal/strata", "build-metal/strata-metal", "build-metal/strata-q36"}
	legacyModelPathKeys          = []string{"gguf", "gguf_path", "model_path", "weights_path", "model_dir", "pack_dir", "weights_dir"}
	tokenizerPathKeys            = []string{"tokenizer", "tokenizer_path", "tokenizer_dir"}
	polystrataSecretFlags        = wordSet("--api-key --api-key-file --token --hf-token")
	qwen4TierTitles              = map[string]string{"compact": "Compact", "balanced": "Balanced", "ultra": "Ultra"}
	PolystrataSupportedGGUFArchs = wordSet("qwen4exp qwen35moe gemma4 lfm2moe flint glm5-next glm5next deepseek4 kolibri1 clover_moe")
)

func safeResolveStrict(p string) (string, bool) {
	if res, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(res), true
	}
	return "", false
}

func isUsableBinary(p, system string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && (system == "Windows" || runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0)
}

func versionedChildDirs(parent string) []string {
	if info, err := os.Lstat(parent); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	entries, _ := os.ReadDir(parent)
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
				if n, err := strconv.Atoi(s); err != nil {
					nums = nil
					break
				} else {
					nums = append(nums, n)
				}
			}
		}
		items = append(items, item{filepath.Join(parent, e.Name()), e.Name(), nums})
	}
	slices.SortFunc(items, func(a, b item) int { return cmp.Or(slices.Compare(b.nums, a.nums), cmp.Compare(b.name, a.name)) })
	return mapSlice(items, func(it item) string { return it.path })
}

func isValidTerminalDir(p string) bool {
	return fileio.IsDir(filepath.Join(p, "serve")) && fileio.IsRegularFile(filepath.Join(p, "setup.py"))
}

func VersionedTerminal(root string) string {
	base := filepath.Join(root, "terminal")
	if cur := filepath.Join(base, "current"); fileio.IsLinkedPath(cur) {
		res, ok1 := safeResolveStrict(cur)
		baseRes, ok2 := safeResolveStrict(base)
		if ok1 && ok2 && filepath.Dir(res) == baseRes && isValidTerminalDir(res) {
			return res
		}
	}
	for _, cand := range versionedChildDirs(base) {
		if isValidTerminalDir(cand) {
			return cand
		}
	}
	return ""
}

func StrataShapeEngineDirs(root, shape, system string) []string {
	cands := versionedChildDirs(filepath.Join(root, "components", "shapes", shape, "engine"))
	if system == "" {
		return cands
	}
	return slices.DeleteFunc(cands, func(p string) bool {
		return !slices.ContainsFunc(platformMarkers[system], func(m string) bool { return strings.Contains(filepath.Base(p), m) })
	})
}

func Q4LiteEngineDirs(root, system string) []string  { return StrataShapeEngineDirs(root, "q4_lite", system) }
func GlimmerEngineDirs(root, system string) []string { return StrataShapeEngineDirs(root, "glimmer", system) }
func StrataEngineDirs(root, system string) []string  { return append(Q4LiteEngineDirs(root, system), GlimmerEngineDirs(root, system)...) }

func WithStrataComponentsEnvironment(installation map[string]any) map[string]any {
	root := strAt(installation, "working_directory")
	if strAt(installation, "family") != "strata" || len(StrataEngineDirs(root, "")) == 0 {
		return installation
	}
	if _, exists := mapAt(installation, "environment")["STRATA_COMPONENTS_DIR"]; exists {
		return installation
	}
	out := deepCopyMap(installation)
	outEnv, ok := asMap(out["environment"])
	if !ok {
		outEnv = map[string]any{}
		out["environment"] = outEnv
	}
	outEnv["STRATA_COMPONENTS_DIR"] = filepath.Join(strAt(installation, "working_directory"), "components")
	return out
}

func resolveTerminalScript(root string, parts ...string) string {
	cands := []string{filepath.Join(append([]string{root, "terminal"}, parts...)...), filepath.Join(append([]string{root}, parts...)...)}
	if term := VersionedTerminal(root); term != "" {
		cands = append([]string{filepath.Join(append([]string{term}, parts...)...)}, cands...)
	}
	for _, c := range cands {
		if !fileio.IsLinkedPath(c) && !fileio.IsLinkedPath(filepath.Dir(c)) && fileio.IsRegularFile(c) {
			return c
		}
	}
	return ""
}

func ResolvePolystrataServerScript(root string) string {
	return resolveTerminalScript(root, "serve", "server.py")
}
func ResolvePolystrataSetupScript(root string) string { return resolveTerminalScript(root, "setup.py") }
func ResolveStrataServerScript(root string) string {
	return resolveTerminalScript(root, "serve", "server.py")
}
func ResolveStrataSetupScript(root string) string { return resolveTerminalScript(root, "setup.py") }

func findFirstUsableBinary(cands []string, system string) string {
	for _, cand := range cands {
		if p := filepath.Dir(cand); !fileio.IsLinkedPath(p) && !fileio.IsLinkedPath(filepath.Dir(p)) && isUsableBinary(cand, system) {
			if res, ok := safeResolveStrict(cand); ok {
				return res
			}
		}
	}
	return ""
}

func findStrataFamilyBinaries(root, system, backend string, poly bool) map[string]string {
	system = cmp.Or(system, currentPlatformSystem())
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	found := map[string]string{}
	if poly {
		if res := findFirstUsableBinary(mapSlice(polyRelDirs, func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel), "strata-poly"+suffix) }), system); res != "" {
			found["poly"] = res
		}
	}
	var strataCands []string
	for _, rel := range strataRelPaths {
		if system != "Windows" || strings.HasSuffix(rel, "/strata") {
			strataCands = append(strataCands, filepath.Join(root, filepath.FromSlash(rel))+suffix)
		}
	}
	if res := findFirstUsableBinary(strataCands, system); res != "" {
		found["strata"] = res
	}
	if poly {
		return found
	}
	filterBackend := func(dirs []string) []string {
		if backend == "" {
			return dirs
		}
		return slices.DeleteFunc(dirs, func(p string) bool {
			name := filepath.Base(p)
			return !strings.HasSuffix(name, "-"+backend) && !strings.Contains(name, "-"+backend+"-")
		})
	}
	if cands := filterBackend(Q4LiteEngineDirs(root, system)); len(cands) > 0 {
		for _, pair := range [][2]string{{"strata", "strata"}, {"strata_q4", "strata-q4-lite"}} {
			if cand := filepath.Join(cands[0], pair[1]+suffix); found[pair[0]] == "" && !fileio.IsLinkedPath(cand) && isUsableBinary(cand, system) {
				if res, ok := safeResolveStrict(cand); ok {
					found[pair[0]] = res
				}
			}
		}
	}
	if gcands := filterBackend(GlimmerEngineDirs(root, system)); len(gcands) > 0 {
		if cand := filepath.Join(gcands[0], "strata-glimmer"+suffix); found["strata_glimmer"] == "" && !fileio.IsLinkedPath(cand) && isUsableBinary(cand, system) {
			if res, ok := safeResolveStrict(cand); ok {
				found["strata_glimmer"] = res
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
	system = cmp.Or(system, currentPlatformSystem())
	switch {
	case resolveTerminalScript(root, "serve", "server.py") == "":
		return nil, pfErr("local_engine_polystrata_server_missing")
	case resolveTerminalScript(root, "setup.py") == "" && (poly || VersionedTerminal(root) == "") && !fileio.IsRegularFile(filepath.Join(root, markerFile)):
		return nil, pfErr("local_engine_polystrata_layout_invalid")
	case !isUsableBinary(executable, system):
		return nil, pfErr("local_engine_executable_invalid")
	}
	if bins := findStrataFamilyBinaries(root, system, "", poly); len(bins) > 0 {
		return bins, nil
	}
	return nil, pfErr("local_engine_polystrata_engine_missing")
}

func ValidateStrataLayout(root, executable, system string) (map[string]string, error) {
	return validateStrataFamilyLayout(root, executable, system, "strata.py", false)
}
func ValidatePolystrataOnlyLayout(root, executable, system string) (map[string]string, error) {
	return validateStrataFamilyLayout(root, executable, system, "polystrata.py", true)
}

func hasSecretMapping(m map[string]any) bool {
	for k, v := range m {
		up, s := strings.ToUpper(k), "None"
		if sv, ok := v.(string); ok {
			s = sv
		} else if v != nil {
			s = fmt.Sprint(v)
		}
		if ((secretKeyRe.MatchString(up) || strings.Contains(up, "AUTHORIZATION")) && strings.TrimSpace(s) != "") || hasEmbeddedURLCredentials(s) || redaction.HasCredentialValue(s) {
			return true
		}
	}
	return false
}

func CheckNoPlaintextCredentials(payload map[string]any) error {
	reject := newPreparationError("polystrata_plaintext_credential_rejected")
	if apiKey := payload["api_key"]; apiKey != nil {
		if s, ok := apiKey.(string); !ok || strings.TrimSpace(s) != "" {
			return reject
		}
	}
	args, _ := asSlice(payload["args"])
	if slices.ContainsFunc(args, func(it any) bool {
		s, ok := it.(string)
		if !ok {
			return false
		}
		opt, _, _ := strings.Cut(s, "=")
		return polystrataSecretFlags[strings.ToLower(opt)] || hasEmbeddedURLCredentials(s) || redaction.HasCredentialValue(s)
	}) || hasSecretMapping(mapAt(payload, "env")) {
		return reject
	}
	for _, mcpKey := range []string{"mcp_servers", "mcpServers"} {
		for _, rawEntry := range mapAt(payload, mcpKey) {
			if em := asMapOrEmpty(rawEntry); hasSecretMapping(mapAt(em, "headers")) || hasSecretMapping(mapAt(em, "env")) {
				return reject
			}
		}
	}
	return nil
}

func OrderedBases(payload map[string]any, bases []string, rejectSymlink bool) []string {
	var ordered []string
	if cwd := strTrim(payload, "cwd"); cwd != "" && fileio.IsDir(cwd) && (!rejectSymlink || !fileio.IsLinkedPath(cwd)) {
		ordered = append(ordered, cwd)
	}
	for _, b := range bases {
		if !slices.Contains(ordered, b) {
			ordered = append(ordered, b)
		}
	}
	return ordered
}

func ResolveRef(raw string, bases []string) string {
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		res, _ := safeResolveStrict(raw)
		return res
	}
	for _, b := range bases {
		if res, ok := safeResolveStrict(filepath.Join(b, raw)); ok {
			return res
		}
	}
	return ""
}

func ArgValues(args []any, flag string) []string {
	var out []string
	for idx, item := range args {
		if s, ok := item.(string); !ok {
		} else if s == flag && idx+1 < len(args) {
			if next, ok := args[idx+1].(string); ok {
				out = append(out, next)
			}
		} else if v, ok := strings.CutPrefix(s, flag+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

func ExtractArgValue(args []any, flag string) (string, bool) {
	if vals := ArgValues(args, flag); len(vals) > 0 {
		return vals[0], true
	}
	return "", false
}

func inspectRuntimePayload(payload map[string]any, bases []string, checkCreds, validateQwen4 bool) (string, *int64, string, string, error) {
	if checkCreds {
		if err := CheckNoPlaintextCredentials(payload); err != nil {
			return "", nil, "", "", err
		}
	}
	baseList := OrderedBases(payload, bases, false)
	args, _ := asSlice(payload["args"])
	firstRef := func(keys []string, fromArgs bool) (string, string) {
		for _, k := range keys {
			rawVal := strTrim(payload, k)
			if fromArgs {
				v, ok := ExtractArgValue(args, k)
				if !ok {
					continue
				}
				rawVal = strings.TrimSpace(v)
			}
			if res := ResolveRef(rawVal, baseList); res != "" {
				return res, k
			}
		}
		return "", ""
	}
	modelAsset, modelFlag := firstRef([]string{"--model", "--native", "--pack"}, true)
	if modelAsset == "" {
		if res, k := firstRef(legacyModelPathKeys, false); res != "" {
			modelAsset, modelFlag = res, "key:"+k
		}
	}
	var existingCtx *int64
	for _, flag := range []string{"--max-context", "--max-ctx"} {
		if rawCtx, ok := ExtractArgValue(args, flag); ok {
			if parsed, err := strconv.ParseInt(strings.TrimSpace(rawCtx), 10, 64); err == nil && parsed > 0 {
				existingCtx = &parsed
			}
			break
		}
	}
	if existingCtx == nil {
		if cfgCtx, ok := asInt64(payload["context"]); ok && cfgCtx > 0 {
			existingCtx = &cfgCtx
		}
	}
	fallbackTok, _ := firstRef(tokenizerPathKeys, false)
	if validateQwen4 && checkCreds && modelAsset != "" {
		if err := ValidateQwen4Assets(payload, modelAsset, baseList); err != nil {
			return "", nil, "", "", err
		}
	}
	return modelAsset, existingCtx, modelFlag, fallbackTok, nil
}

func InspectStrataPayload(payload map[string]any, bases []string, checkCredentials bool) (string, *int64, string, string, error) {
	return inspectRuntimePayload(payload, bases, checkCredentials, true)
}
func InspectPolystrataPayload(payload map[string]any, bases []string, checkCredentials bool) (string, *int64, string, string, error) {
	return inspectRuntimePayload(payload, bases, checkCredentials, false)
}
func IsQwen4Payload(payload map[string]any) bool {
	return payload["arch"] == "qwen4exp_q4_lite" || strings.HasPrefix(strings.ToLower(strAt(payload, "model_name")), "qwen4-35b-a3b-")
}

func qwen4Tier(payload map[string]any) string {
	if tier, ok := strings.CutPrefix(strings.ToLower(strAt(payload, "model_name")), "qwen4-35b-a3b-"); ok && qwen4TierTitles[tier] != "" {
		return tier
	}
	return ""
}

func requireQwen4Path(raw string, bases []string, wantDir int) (string, os.FileInfo, error) {
	resolved := ResolveRef(strings.TrimSpace(raw), bases)
	info, err := os.Stat(resolved)
	if resolved == "" || err != nil || (wantDir > 0 && !info.IsDir()) || (wantDir == 0 && !info.Mode().IsRegular()) {
		return "", nil, newPreparationError("polystrata_config_model_missing")
	}
	return resolved, info, nil
}

func validateQwen4Experts(payload map[string]any, modelAsset string, metadata map[string]any) error {
	tier, experts := qwen4Tier(payload), modelAsset
	if rawExp := strTrim(metadata, "qwen4exp.strata_experts"); rawExp != "" {
		if experts = rawExp; !filepath.IsAbs(experts) {
			experts = filepath.Join(filepath.Dir(modelAsset), experts)
		}
	}
	if qwen4TierTitles[tier] == "" || filepath.Base(experts) != "Qwen4-35B-A3B-"+qwen4TierTitles[tier]+".strata" || !fileio.IsRegularFile(experts) ||
		(metadata["qwen4exp.strata_tier"] != nil && strings.ToLower(strings.TrimSpace(fmt.Sprint(metadata["qwen4exp.strata_tier"]))) != tier) {
		return newPreparationError("polystrata_model_unsupported")
	}
	return nil
}

func ValidateQwen4Assets(payload map[string]any, modelAsset string, bases []string) error {
	missingErr, unsupErr := newPreparationError("polystrata_config_model_missing"), newPreparationError("polystrata_model_unsupported")
	args, _ := asSlice(payload["args"])
	suffix := pathSuffixLower(modelAsset, false)
	if !IsQwen4Payload(payload) {
		if suffix == ".strata" {
			return unsupErr
		}
		return nil
	}
	hasPath := func(raw string, wantDir int) bool {
		_, _, err := requireQwen4Path(raw, bases, wantDir)
		return err == nil
	}
	switch {
	case suffix == ".strata":
		if err := validateQwen4Experts(payload, modelAsset, nil); err != nil {
			return err
		}
	case (suffix == ".gguf" || HasGGUFMagic(modelAsset)) && fileio.IsRegularFile(modelAsset):
		md, err := ReadGGUFMetadata(modelAsset, "qwen4exp.strata_experts", "qwen4exp.strata_tier")
		if err != nil {
			return newPreparationError("invalid_input")
		}
		if md["general.architecture"] != "qwen4exp" {
			return newPreparationError("polystrata_gguf_architecture_unsupported")
		}
		if rawExp := md["qwen4exp.strata_experts"]; rawExp != nil && rawExp != "" && rawExp != false && rawExp != int64(0) {
			if err := validateQwen4Experts(payload, modelAsset, md); err != nil {
				return err
			}
		}
		dense, packs := ArgValues(args, "--native-dense-gguf"), ArgValues(args, "--pack")
		if len(dense) == 0 || len(packs) != 1 || slices.ContainsFunc(dense, func(p string) bool { return !hasPath(p, 0) }) || !hasPath(packs[0], 1) {
			return missingErr
		}
	default:
		return unsupErr
	}
	if ple := ArgValues(args, "--ple-gguf"); len(ple) != 1 || !hasPath(ple[0], 0) {
		return missingErr
	}
	if raw := payload["qwen4_loop"]; raw != nil {
		if s, ok := raw.(string); !ok || !hasPath(s, -1) {
			return missingErr
		}
	}
	if raw := payload["qwen4_mtp"]; raw != nil {
		s, ok := raw.(string)
		resolved, mInfo, err := requireQwen4Path(s, bases, -1)
		if !ok || err != nil || (!mInfo.IsDir() && !mInfo.Mode().IsRegular()) {
			return missingErr
		}
		target := resolved
		if mInfo.IsDir() {
			if target = filepath.Join(resolved, "dense.bin"); qwen4Tier(payload) != "" {
				target = filepath.Join(filepath.Dir(resolved), "mtp-q2_0.gguf")
			}
		}
		if tInfo, err := os.Stat(target); err != nil || !tInfo.Mode().IsRegular() || tInfo.Size() <= 0 {
			return missingErr
		}
	}
	return nil
}
