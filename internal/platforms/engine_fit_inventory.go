package platforms

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

var (
	efIgnoredDirs = map[string]bool{
		".git": true, ".cache": true, "__pycache__": true, "cache": true, "logs": true,
	}
	efDirectoryConfigFiles = map[string]bool{
		"config.json": true, "generation_config.json": true, "special_tokens_map.json": true,
		"added_tokens.json": true, "preprocessor_config.json": true, "processor_config.json": true,
		"video_preprocessor_config.json": true, "audio_tokenizer_config.json": true,
		"quantize_config.json": true, "quantization_config.json": true,
	}
	efAssetSuffixes = map[string]bool{
		".safetensors": true, ".gguf": true, ".ninfer": true, ".pt": true, ".pth": true,
		".npz": true, ".py": true, ".jinja": true, ".jinja2": true, ".tiktoken": true,
	}
	efAssetPrefixes = []string{"tokenizer", "vocab", "merges", "spiece", "chat_template", "tiktoken"}
	efBinPrefixes   = []string{"model", "pytorch_model", "weights"}
)

func efLegacyInventory(root string) (map[string]efStampPair, error) {
	result := map[string]efStampPair{}
	visited := map[[3]uint64]bool{}
	pending := []string{root}
	for len(pending) > 0 {
		dir := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		dirTarget, err := engineFitPathStamp(dir, false)
		if err != nil {
			return nil, err
		}
		key := [3]uint64{dirTarget.Dev, dirTarget.InoHi, dirTarget.InoLo}
		if visited[key] {
			continue
		}
		visited[key] = true
		dirLink, err := engineFitPathStamp(dir, true)
		if err != nil {
			return nil, err
		}
		relDir, err := efRelPosix(root, dir)
		if err != nil {
			return nil, err
		}
		result[relDir] = efStampPair{link: dirLink, target: dirTarget}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, ent := range entries {
			child := evidence.JoinRaw(dir, ent.Name())
			linkSt, err := engineFitPathStamp(child, true)
			if err != nil {
				return nil, err
			}
			targetSt, err := engineFitPathStamp(child, false)
			if err != nil {
				return nil, err
			}
			switch {
			case targetSt.IsDir:
				pending = append(pending, child)
			case targetSt.IsReg:
				rel, err := efRelPosix(root, child)
				if err != nil {
					return nil, err
				}
				result[rel] = efStampPair{link: linkSt, target: targetSt}
			default:
				return nil, preflightErr("engine_fit_not_regular_file")
			}
		}
	}
	return result, nil
}

func efAssetInventory(root string, frozenPaths []string) (map[string]efStampPair, error) {
	result := map[string]efStampPair{}
	visited := map[[3]uint64]bool{}
	pending := []string{root}
	for len(pending) > 0 {
		dir := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		st, err := engineFitPathStamp(dir, false)
		if err != nil {
			return nil, err
		}
		key := [3]uint64{st.Dev, st.InoHi, st.InoLo}
		if visited[key] {
			continue
		}
		visited[key] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, ent := range entries {
			name := ent.Name()
			if efIgnoredDirs[name] {
				continue
			}
			child := evidence.JoinRaw(dir, name)
			info, statErr := os.Stat(child)
			if statErr == nil && info.IsDir() {
				pending = append(pending, child)
				continue
			}
			if !efIsModelAsset(name) {
				continue
			}
			linkSt, err := engineFitPathStamp(child, true)
			if err != nil {
				return nil, err
			}
			targetSt, err := engineFitPathStamp(child, false)
			if err != nil {
				return nil, err
			}
			if !targetSt.IsReg {
				return nil, preflightErr("engine_fit_not_regular_file")
			}
			rel, err := efRelPosix(root, child)
			if err != nil {
				return nil, err
			}
			result[rel] = efStampPair{link: linkSt, target: targetSt}
		}
	}
	extra := frozenPaths
	if extra == nil {
		var err error
		extra, err = efIndexPaths(root, result)
		if err != nil {
			return nil, err
		}
	}
	for _, rel := range extra {
		full := evidence.JoinRaw(root, filepath.FromSlash(rel))
		linkSt, err := engineFitPathStamp(full, true)
		if err != nil {
			return nil, err
		}
		targetSt, err := engineFitPathStamp(full, false)
		if err != nil {
			return nil, err
		}
		if !targetSt.IsReg {
			return nil, preflightErr("engine_fit_not_regular_file")
		}
		if _, exists := result[rel]; !exists {
			result[rel] = efStampPair{link: linkSt, target: targetSt}
		}
	}
	return result, nil
}

func efIndexPaths(root string, selected map[string]efStampPair) ([]string, error) {
	refs := map[string]bool{}
	for name := range selected {
		if !strings.HasSuffix(strings.ToLower(name), ".index.json") {
			continue
		}
		raw, err := os.ReadFile(evidence.JoinRaw(root, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		parsed, err := canonicaljson.ParseStrict(raw)
		if err != nil {
			return nil, preflightErr("engine_fit_model_index_invalid")
		}
		mapping := asMap(asMap(parsed)["weight_map"])
		if len(mapping) == 0 {
			return nil, preflightErr("engine_fit_model_index_invalid")
		}
		parentDir := path.Dir(name)
		for _, v := range mapping {
			s, ok := v.(string)
			if !ok || s == "" || strings.HasPrefix(s, "/") || strings.Contains(s, `\`) || strings.Contains(s, ":") {
				return nil, preflightErr("engine_fit_model_index_invalid")
			}
			for _, seg := range strings.Split(s, "/") {
				if seg == "" || seg == "." || seg == ".." || efIgnoredDirs[seg] {
					return nil, preflightErr("engine_fit_model_index_invalid")
				}
			}
			joined := s
			if parentDir != "." && parentDir != "" {
				joined = parentDir + "/" + s
			}
			refs[joined] = true
		}
	}
	out := make([]string, 0, len(refs))
	for r := range refs {
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

func efIsModelAsset(name string) bool {
	lower := strings.ToLower(name)
	suffix := strings.ToLower(efPathSuffix(lower))
	if efAssetSuffixes[suffix] || strings.HasSuffix(lower, ".index.json") || efDirectoryConfigFiles[lower] {
		return true
	}
	for _, p := range efAssetPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	if strings.HasSuffix(lower, ".bin") {
		for _, p := range efBinPrefixes {
			if strings.HasPrefix(lower, p) {
				return true
			}
		}
	}
	return false
}

func efPathSuffix(name string) string {
	dot := strings.LastIndexByte(name, '.')
	if dot <= 0 || dot == len(name)-1 {
		return ""
	}
	for i := 0; i < dot; i++ {
		if name[i] != '.' {
			return name[dot:]
		}
	}
	return ""
}

func efRelPosix(root, target string) (string, error) {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func efStampMapEqual(a, b map[string]efStampPair) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func efOptStrictInt(v any) (*int64, bool) {
	if v == nil {
		return nil, false
	}
	n, ok := strictInt(v)
	if !ok {
		return nil, true
	}
	return &n, false
}

func wrapModelManifestErr(err error) error {
	if _, ok := err.(*evidence.PreflightError); ok {
		return err
	}
	if _, ok := err.(*evidence.UnsupportedFormatError); ok {
		return err
	}
	return preflightErr("engine_fit_model_unreadable")
}
