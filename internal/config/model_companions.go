package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	PresentPaths []string
	RawPaths     []string
	PLEPaths     []string
	MissingRoles []string
	MissingPaths []string
}

type sourceJSONCompanionsDoc struct {
	Path       string                 `json:"path"`
	Companions []ModelCompanionRecord `json:"companions"`
}

// IsSafeCompanionFilename reports whether name is a single safe, non-hidden basename.
func IsSafeCompanionFilename(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && name != "." && name != ".." &&
		!strings.HasPrefix(name, ".") && !strings.ContainsAny(name, `/\:`+"\x00")
}

func sameShardGroupAsPrimary(primaryBase, companionBase string) bool {
	pm := companionShardFilenameRE.FindStringSubmatch(primaryBase)
	cm := companionShardFilenameRE.FindStringSubmatch(companionBase)
	return pm != nil && cm != nil && strings.EqualFold(pm[1], cm[1]) && pm[3] == cm[3]
}

func resolveCompanionFilePath(rawPath string) (string, bool) {
	if !isRegularFile(rawPath) {
		return "", false
	}
	resolved := rawPath
	if r, err := filepath.EvalSymlinks(rawPath); err == nil && r != "" {
		resolved = r
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		return abs, true
	}
	return resolved, true
}

// ResolveModelCompanions inspects the sibling source.json for modelPath and resolves declared companions.
func ResolveModelCompanions(modelPath string) ResolvedModelCompanions {
	cleaned := strings.TrimSpace(modelPath)
	if cleaned == "" {
		return ResolvedModelCompanions{}
	}
	dir, modelBase := filepath.Dir(cleaned), filepath.Base(cleaned)
	sourcePath := filepath.Join(dir, "source.json")
	info, err := os.Lstat(sourcePath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > ggufMaxSourceBytes {
		return ResolvedModelCompanions{}
	}
	raw, err := os.ReadFile(sourcePath)
	var doc sourceJSONCompanionsDoc
	if err != nil || json.Unmarshal(raw, &doc) != nil || len(doc.Companions) == 0 {
		return ResolvedModelCompanions{}
	}
	if p := strings.TrimSpace(strings.ReplaceAll(doc.Path, `\`, "/")); p != "" {
		if idx := strings.LastIndexByte(p, '/'); idx >= 0 {
			p = p[idx+1:]
		}
		if !strings.EqualFold(p, modelBase) {
			return ResolvedModelCompanions{}
		}
	}
	out := ResolvedModelCompanions{Declared: append([]ModelCompanionRecord(nil), doc.Companions...)}
	recordMissing := func(role, rel string) {
		if role != "" && !slices.Contains(out.MissingRoles, role) {
			out.MissingRoles = append(out.MissingRoles, role)
		}
		out.MissingPaths = append(out.MissingPaths, rel)
	}
	for _, comp := range doc.Companions {
		role, rel := strings.ToLower(strings.TrimSpace(comp.Role)), strings.TrimSpace(comp.Path)
		if !IsSafeCompanionFilename(rel) {
			recordMissing(role, rel)
			continue
		}
		cand := filepath.Join(dir, rel)
		resolved, ok := resolveCompanionFilePath(cand)
		if !ok {
			recordMissing(role, rel)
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

// HasMissingPLE reports whether modelPath's source.json declares a PLE companion that is missing on disk.
func (r ResolvedModelCompanions) HasMissingPLE() bool {
	return slices.Contains(r.MissingRoles, "ple")
}
