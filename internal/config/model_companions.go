package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var companionShardFilenameRE = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)

// ModelCompanionRecord mirrors one entry inside a model directory's source.json "companions" array.
type ModelCompanionRecord struct {
	Role       string `json:"role"`
	Path       string `json:"path"`
	Platform   string `json:"platform,omitempty"`
	Repository string `json:"repository,omitempty"`
	Revision   string `json:"revision,omitempty"`
	RemotePath string `json:"remote_path,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

// ResolvedModelCompanions summarizes declared companion assets for a local GGUF model.
type ResolvedModelCompanions struct {
	Declared     []ModelCompanionRecord
	PresentPaths []string // resolved absolute paths of all readable declared companions
	RawPaths     []string // sibling paths inside model dir (preserving symlinks) of readable declared companions
	PLEPaths     []string // resolved absolute paths to pass to llama-server --ple
	MissingRoles []string
	MissingPaths []string
}

type sourceJSONCompanionsDoc struct {
	Path       string                 `json:"path"`
	Companions []ModelCompanionRecord `json:"companions"`
}

// IsSafeCompanionFilename reports whether name is a single safe, non-hidden basename
// suitable for a sibling companion asset inside a model directory.
func IsSafeCompanionFilename(name string) bool {
	if name == "" || name != strings.TrimSpace(name) || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	return !strings.ContainsAny(name, `/\:`+"\x00")
}

func sameShardGroupAsPrimary(primaryBase, companionBase string) bool {
	pm := companionShardFilenameRE.FindStringSubmatch(primaryBase)
	cm := companionShardFilenameRE.FindStringSubmatch(companionBase)
	if pm == nil || cm == nil {
		return false
	}
	return strings.EqualFold(pm[1], cm[1]) && pm[3] == cm[3]
}

func readSourceJSONCompanions(dir string) (sourceJSONCompanionsDoc, bool) {
	sourcePath := filepath.Join(dir, "source.json")
	info, err := os.Lstat(sourcePath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > ggufMaxSourceBytes {
		return sourceJSONCompanionsDoc{}, false
	}
	raw, err := os.ReadFile(sourcePath)
	if err != nil {
		return sourceJSONCompanionsDoc{}, false
	}
	var doc sourceJSONCompanionsDoc
	if json.Unmarshal(raw, &doc) != nil || len(doc.Companions) == 0 {
		return sourceJSONCompanionsDoc{}, false
	}
	return doc, true
}

func sourceDocAppliesToModel(doc sourceJSONCompanionsDoc, modelBase string) bool {
	p := strings.TrimSpace(strings.ReplaceAll(doc.Path, `\`, "/"))
	if p == "" {
		return true
	}
	idx := strings.LastIndexByte(p, '/')
	recordedBase := p
	if idx >= 0 {
		recordedBase = p[idx+1:]
	}
	return strings.EqualFold(recordedBase, modelBase)
}

func resolveCompanionFilePath(rawPath string) (string, bool) {
	info, err := os.Stat(rawPath)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(rawPath); err == nil && resolved != "" {
		if abs, err := filepath.Abs(resolved); err == nil {
			return abs, true
		}
		return resolved, true
	}
	if abs, err := filepath.Abs(rawPath); err == nil {
		return abs, true
	}
	return rawPath, true
}

// ResolveModelCompanions inspects the sibling source.json for modelPath and resolves any
// declared companion files (such as external --ple GGUF tables).
func ResolveModelCompanions(modelPath string) ResolvedModelCompanions {
	cleaned := strings.TrimSpace(modelPath)
	if cleaned == "" {
		return ResolvedModelCompanions{}
	}
	dir := filepath.Dir(cleaned)
	modelBase := filepath.Base(cleaned)
	doc, ok := readSourceJSONCompanions(dir)
	if !ok || !sourceDocAppliesToModel(doc, modelBase) {
		return ResolvedModelCompanions{}
	}
	out := ResolvedModelCompanions{
		Declared: append([]ModelCompanionRecord(nil), doc.Companions...),
	}
	seenMissingRole := map[string]bool{}
	for _, comp := range doc.Companions {
		role := strings.ToLower(strings.TrimSpace(comp.Role))
		rel := strings.TrimSpace(comp.Path)
		if !IsSafeCompanionFilename(rel) {
			if role != "" && !seenMissingRole[role] {
				seenMissingRole[role] = true
				out.MissingRoles = append(out.MissingRoles, role)
			}
			out.MissingPaths = append(out.MissingPaths, rel)
			continue
		}
		cand := filepath.Join(dir, rel)
		resolved, ok := resolveCompanionFilePath(cand)
		if !ok {
			if role != "" && !seenMissingRole[role] {
				seenMissingRole[role] = true
				out.MissingRoles = append(out.MissingRoles, role)
			}
			out.MissingPaths = append(out.MissingPaths, rel)
			continue
		}
		out.RawPaths = append(out.RawPaths, cand)
		out.PresentPaths = append(out.PresentPaths, resolved)
		if role == "ple" && !sameShardGroupAsPrimary(modelBase, rel) {
			out.PLEPaths = append(out.PLEPaths, resolved)
		}
	}
	return out
}

// HasMissingPLECompanion reports whether modelPath's source.json declares a PLE companion that is missing on disk.
func (r ResolvedModelCompanions) HasMissingPLE() bool {
	for _, role := range r.MissingRoles {
		if role == "ple" {
			return true
		}
	}
	return false
}
