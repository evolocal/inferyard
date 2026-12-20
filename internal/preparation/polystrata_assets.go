package preparation

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

var (
	legacyModelPathKeys = []string{
		"gguf", "gguf_path", "model_path", "weights_path", "model_dir", "pack_dir", "weights_dir",
	}
	tokenizerPathKeys = []string{"tokenizer", "tokenizer_path", "tokenizer_dir"}
	safeDerivedKeys   = []string{
		"engine", "exe", "args", "cwd", "tokenizer", "model_name", "display_name", "port", "parallel",
		"backend", "gpu", "gpus_asked", "hip_ordinal", "layer_split", "split_skip_if_fits", "lib_dirs",
		"cuda", "tool_call_recovery", "sampling", "vision", "env", "reasoning_budget_tokens",
		"reasoning_close_retry", "reasoning_loop_recovery", "effort_position", "anthropic_thinking",
		"arch", "effort", "thinking", "reasoning_effort", "drafting", "shape_title", "qwen4_mtp",
		"qwen4_mtp_mode", "qwen4_mtp_spec", "qwen4_loop", "loop_direct_t1",
	}
	slugNonAlnumRe = regexp.MustCompile(`[^a-z0-9]+`)
)

func selectPolystrataConfig(modelInput string) string {
	if isRegularFile(modelInput) {
		if lowerSuffix(modelInput) != ".json" {
			return ""
		}
		res, err := evidence.ResolvePathStrict(modelInput)
		if err != nil {
			return ""
		}
		return res
	}
	if !isDir(modelInput) {
		return ""
	}
	entries, err := os.ReadDir(modelInput)
	if err != nil {
		return ""
	}
	var matches []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "strata") || lowerSuffix(name) != ".json" {
			continue
		}
		cand := evidence.JoinRaw(modelInput, name)
		if isRegularFile(cand) {
			matches = append(matches, cand)
		}
	}
	sort.Strings(matches)
	if len(matches) != 1 {
		return ""
	}
	res, err := evidence.ResolvePathStrict(matches[0])
	if err != nil {
		return ""
	}
	return res
}

func resolveRef(raw string, bases []string) string {
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		if res, err := evidence.ResolvePathStrict(raw); err == nil {
			return res
		}
		return ""
	}
	for _, base := range bases {
		joined := evidence.JoinRaw(base, raw)
		if res, err := evidence.ResolvePathStrict(joined); err == nil {
			return res
		}
	}
	return ""
}

func polystrataBases(installation map[string]any, configFile string) []string {
	parent, _ := splitRawParentBase(configFile)
	bases := []string{strVal(installation["working_directory"]), parent}
	if dd := strVal(installation["data_dir"]); dd != "" {
		bases = append(bases, dd)
	}
	return bases
}

func fallbackConfigDirAsset(configFile string) string {
	parent, _ := splitRawParentBase(configFile)
	for _, name := range []string{"tokenizer_config.json", "chat_template.jinja"} {
		if isRegularFile(evidence.JoinRaw(parent, name)) {
			if res, err := evidence.ResolvePathStrict(parent); err == nil {
				return res
			}
		}
	}
	return ""
}

func setArgValue(args []string, flag, value string) []string {
	updated := append([]string(nil), args...)
	prefix := flag + "="
	for i, item := range updated {
		if item == flag && i+1 < len(updated) {
			updated[i+1] = value
			return updated
		}
		if strings.HasPrefix(item, prefix) {
			updated[i] = prefix + value
			return updated
		}
	}
	return append(updated, flag, value)
}

func slugName(text string) string {
	return strings.Trim(slugNonAlnumRe.ReplaceAllString(strings.ToLower(text), "-"), "-")
}

func packMatchRank(packName, modelStem string) (int, bool) {
	nameLow, stemLow := strings.ToLower(packName), strings.ToLower(modelStem)
	nameSlug, stemSlug := slugName(nameLow), slugName(stemLow)
	if nameLow == stemLow || (stemSlug != "" && nameSlug == stemSlug) {
		return 0, true
	}
	if strings.HasSuffix(nameLow, "-"+stemLow) || (stemSlug != "" && strings.HasSuffix(nameSlug, "-"+stemSlug)) {
		return 1, true
	}
	if len(nameSlug) >= 3 && (strings.Contains(stemLow, nameLow) || strings.Contains(stemSlug, nameSlug)) {
		return 2, true
	}
	return 0, false
}

func polystrataModelConfigs(root, dataDir string) []string {
	searchDirs := []string{root, filepath.Join(root, "install")}
	termDir := config.VersionedTerminal(root)
	if termDir == "" {
		termDir = filepath.Join(root, "terminal")
	}
	if isRealDir(termDir) {
		searchDirs = append(searchDirs, termDir)
	}
	if dataDir != "" && isDir(dataDir) {
		searchDirs = append(searchDirs, dataDir)
		modelsSub := filepath.Join(dataDir, "models")
		if isDir(modelsSub) {
			searchDirs = append(searchDirs, modelsSub)
			if entries, err := os.ReadDir(modelsSub); err == nil {
				for _, ent := range entries {
					child := filepath.Join(modelsSub, ent.Name())
					if isRealDir(child) {
						searchDirs = append(searchDirs, child)
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	var found []string
	for _, dir := range searchDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if !strings.HasPrefix(name, "strata-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			full := filepath.Join(dir, name)
			if !isRegularFile(full) {
				continue
			}
			if res, err := evidence.ResolvePathStrict(full); err == nil && !seen[res] {
				seen[res] = true
				found = append(found, res)
			}
		}
	}
	sort.Strings(found)
	return found
}

func discoverPolystrataTokenizerDir(installation map[string]any, modelInput string) string {
	root := strVal(installation["working_directory"])
	dataDir := strVal(installation["data_dir"])
	modelResolved, err := evidence.ResolvePathStrict(modelInput)
	if err != nil {
		return ""
	}
	for _, cfgFile := range polystrataModelConfigs(root, dataDir) {
		parsed, err := readStrictJSON(cfgFile, "polystrata_config_invalid")
		if err != nil {
			continue
		}
		payload, ok := parsed.(map[string]any)
		if !ok || payload == nil {
			continue
		}
		var asset, tok string
		if strVal(installation["family"]) == "strata" {
			asset, _, _, tok, err = config.InspectStrataPayload(payload, polystrataBases(installation, cfgFile), false)
		} else {
			asset, _, _, tok, err = config.InspectPolystrataPayload(payload, polystrataBases(installation, cfgFile), false)
		}
		if err != nil {
			continue
		}
		if asset == modelResolved && tok != "" && !isSymlinkPath(tok) {
			tokDir := tok
			if isRegularFile(tok) && pathBaseRaw(tok) == "vocab.json" {
				tokDir, _ = splitRawParentBase(tok)
			}
			if isDir(tokDir) && isRegularFile(evidence.JoinRaw(tokDir, "vocab.json")) {
				if res, rErr := evidence.ResolvePathStrict(tokDir); rErr == nil {
					return res
				}
			}
		}
	}

	modelParent, _ := splitRawParentBase(modelInput)
	sibling := evidence.JoinRaw(modelParent, "tokenizer")
	if isRegularFile(evidence.JoinRaw(sibling, "vocab.json")) && !isSymlinkPath(sibling) {
		if res, rErr := evidence.ResolvePathStrict(sibling); rErr == nil {
			return res
		}
	}

	var packsRoots []string
	if dataDir != "" {
		packsRoots = append(packsRoots, filepath.Join(dataDir, "packs"))
	}
	packsRoots = append(packsRoots, filepath.Join(root, "terminal", "data", "packs"), filepath.Join(root, "data", "packs"))
	type tokCand struct {
		rank     int
		negLen   int
		resolved string
	}
	var cands []tokCand
	stem := pathStem(modelInput)
	for _, packsDir := range packsRoots {
		if !isDir(packsDir) {
			continue
		}
		entries, err := os.ReadDir(packsDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			child := filepath.Join(packsDir, ent.Name())
			if !isRealDir(child) {
				continue
			}
			tok := filepath.Join(child, "tokenizer")
			rank, matched := packMatchRank(ent.Name(), stem)
			if matched && !isSymlinkPath(tok) && isRegularFile(filepath.Join(tok, "vocab.json")) {
				if res, rErr := evidence.ResolvePathStrict(tok); rErr == nil {
					cands = append(cands, tokCand{rank: rank, negLen: -len(slugName(ent.Name())), resolved: res})
				}
			}
		}
	}
	if len(cands) == 0 {
		return ""
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].rank != cands[j].rank {
			return cands[i].rank < cands[j].rank
		}
		if cands[i].negLen != cands[j].negLen {
			return cands[i].negLen < cands[j].negLen
		}
		return cands[i].resolved < cands[j].resolved
	})
	return cands[0].resolved
}

func readModelContextLength(modelPath string) int {
	if isRegularFile(modelPath) && lowerSuffix(modelPath) == ".gguf" {
		md, err := config.ReadGGUFMetadata(modelPath)
		if err != nil {
			return 0
		}
		arch, ok := md["general.architecture"].(string)
		if !ok || arch == "" {
			return 0
		}
		if v, ok := strictInt(md[arch+".context_length"]); ok && v > 0 {
			return int(v)
		}
		return 0
	}
	if isDir(modelPath) {
		cfg := evidence.JoinRaw(modelPath, "config.json")
		if isRegularFile(cfg) {
			if decoded, ok := decodeJSONValueFile(cfg); ok {
				if m, ok := decoded.(map[string]any); ok && m != nil {
					if v, ok := strictInt(m["max_position_embeddings"]); ok && v > 0 {
						return int(v)
					}
					if tc, ok := m["text_config"].(map[string]any); ok && tc != nil {
						if v, ok := strictInt(tc["max_position_embeddings"]); ok && v > 0 {
							return int(v)
						}
					}
				}
			}
		}
	}
	return 0
}

func raiseContextForTarget(baseCtx int, targetTokens *int, modelPath string) int {
	if targetTokens == nil || *targetTokens <= baseCtx {
		return baseCtx
	}
	needed := *targetTokens
	if needed > MaxGenerationTokens {
		needed = MaxGenerationTokens
	}
	modelCtx := readModelContextLength(modelPath)
	if modelCtx > 0 {
		clamped := needed
		if modelCtx < clamped {
			clamped = modelCtx
		}
		if baseCtx > clamped {
			return baseCtx
		}
		return clamped
	}
	return needed
}
