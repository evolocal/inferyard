package platforms

import (
	"bytes"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/evidence"
)

const (
	maxCustomTokenizerFileBytes = 2 << 20
	maxCustomTokenizerModules   = 16
)

var (
	pyIdentRE          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	applyChatTplDefRE  = regexp.MustCompile(`(?m)^\s*def\s+apply_chat_template\s*\(`)
	relFromModuleRE    = regexp.MustCompile(`(?m)^\s*from\s+\.([A-Za-z_][A-Za-z0-9_]*)\s+import\b`)
	relFromDotImportRE = regexp.MustCompile(`(?m)^\s*from\s+\.\s+import\s+([A-Za-z0-9_,\s]+)`)
)

// ReadCustomTokenizerChatTemplate resolves and deterministically freezes local custom Python
// tokenizer code declared in tokenizer_config.json's auto_map.AutoTokenizer when it implements
// apply_chat_template. Cross-repo specs ("repo--module.Class") and escaping symlinks are rejected.
func ReadCustomTokenizerChatTemplate(dir string, tokenizerCfg map[string]any, allowedRoots ...string) ([]byte, bool) {
	specs := autoTokenizerSpecs(tokenizerCfg)
	if len(specs) == 0 {
		return nil, false
	}
	roots := customTokenizerAllowedRoots(dir, allowedRoots)
	if len(roots) == 0 {
		return nil, false
	}
	for _, spec := range specs {
		modName, className, ok := parseLocalAutoMapSpec(spec)
		if !ok {
			continue
		}
		files, ok := collectCustomTokenizerFiles(dir, modName, roots)
		if !ok {
			continue
		}
		return freezeCustomTokenizerTemplate(modName+"."+className, files), true
	}
	return nil, false
}

func customTokenizerAllowedRoots(dir string, explicit []string) []string {
	if len(explicit) > 0 {
		return explicit
	}
	resolved, err := evidence.ResolvePathStrict(dir)
	if err != nil {
		return nil
	}
	return allowedRootsForDir(resolved, resolved, hfHubCacheRoots())
}

func autoTokenizerSpecs(tokenizerCfg map[string]any) []string {
	if tokenizerCfg == nil {
		return nil
	}
	autoMap := asMap(tokenizerCfg["auto_map"])
	if autoMap == nil {
		return nil
	}
	raw, exists := autoMap["AutoTokenizer"]
	if !exists || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case string:
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return []string{trimmed}
		}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	}
	return nil
}

func parseLocalAutoMapSpec(spec string) (string, string, bool) {
	if strings.Contains(spec, "--") {
		return "", "", false
	}
	modName, className, ok := strings.Cut(spec, ".")
	if !ok || strings.Contains(className, ".") {
		return "", "", false
	}
	if !pyIdentRE.MatchString(modName) || !pyIdentRE.MatchString(className) {
		return "", "", false
	}
	return modName, className, true
}

func readControlledUTF8File(entryPath string, allowedRoots []string) ([]byte, bool) {
	resolved, ok := resolveControlledFile(entryPath, allowedRoots)
	if !ok {
		return nil, false
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxCustomTokenizerFileBytes {
		return nil, false
	}
	raw, err := os.ReadFile(resolved)
	if err != nil || !utf8.Valid(raw) {
		return nil, false
	}
	return raw, true
}

func localRelativeImports(src []byte) []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if pyIdentRE.MatchString(name) && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, m := range relFromModuleRE.FindAllSubmatch(src, -1) {
		add(string(m[1]))
	}
	for _, m := range relFromDotImportRE.FindAllSubmatch(src, -1) {
		for _, part := range strings.Split(string(m[1]), ",") {
			fields := strings.Fields(part)
			if len(fields) > 0 {
				add(fields[0])
			}
		}
	}
	return out
}

func collectCustomTokenizerFiles(dir, entryMod string, roots []string) (map[string][]byte, bool) {
	entryPath := evidence.JoinRaw(dir, entryMod+".py")
	entrySrc, ok := readControlledUTF8File(entryPath, roots)
	if !ok || !applyChatTplDefRE.Match(entrySrc) {
		return nil, false
	}
	files := map[string][]byte{entryMod + ".py": entrySrc}
	queue := localRelativeImports(entrySrc)
	for len(queue) > 0 {
		mod := queue[0]
		queue = queue[1:]
		relName := mod + ".py"
		if _, seen := files[relName]; seen {
			continue
		}
		if len(files) >= maxCustomTokenizerModules {
			return nil, false
		}
		candPath := evidence.JoinRaw(dir, relName)
		if _, err := os.Lstat(candPath); os.IsNotExist(err) {
			continue
		}
		depSrc, ok := readControlledUTF8File(candPath, roots)
		if !ok {
			return nil, false
		}
		files[relName] = depSrc
		queue = append(queue, localRelativeImports(depSrc)...)
	}
	return files, true
}

func freezeCustomTokenizerTemplate(spec string, files map[string][]byte) []byte {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	buf.WriteString("# inferyard:custom-tokenizer-chat-template\n")
	buf.WriteString("# auto_map.AutoTokenizer: ")
	buf.WriteString(spec)
	buf.WriteByte('\n')
	for _, name := range names {
		buf.WriteString("# file: ")
		buf.WriteString(name)
		buf.WriteByte('\n')
		buf.Write(files[name])
		if !bytes.HasSuffix(files[name], []byte("\n")) {
			buf.WriteByte('\n')
		}
	}
	return buf.Bytes()
}
