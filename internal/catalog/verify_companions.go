package catalog

import (
	"fmt"
	"path"
	"strings"
)

func isSafeCompanionFilename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	return !strings.ContainsAny(name, `/\:`+"\x00")
}

func primaryArtifactFilename(art map[string]any) string {
	sources := asMap(art["sources"])
	for _, key := range []string{"hf", "modelscope"} {
		if src := asMap(sources[key]); src != nil {
			if p := strings.TrimSpace(asString(src["path"])); p != "" {
				return path.Base(p)
			}
		}
	}
	return ""
}

func companionDerivedFilename(comp map[string]any) string {
	if explicit := strings.TrimSpace(asString(comp["filename"])); explicit != "" {
		return explicit
	}
	sources := asMap(comp["sources"])
	for _, key := range []string{"hf", "modelscope"} {
		if src := asMap(sources[key]); src != nil {
			if p := strings.TrimSpace(asString(src["path"])); p != "" {
				return path.Base(p)
			}
		}
	}
	return ""
}

func validateRawCompanionFiles(aid string, art map[string]any) []string {
	comps := mapSlice(art["companion_files"])
	if len(comps) == 0 {
		return nil
	}
	var errs []string
	primaryName := strings.ToLower(primaryArtifactFilename(art))
	seenNames := map[string]bool{}
	for idx, comp := range comps {
		prefix := fmt.Sprintf("%s.companion_files[%d]", aid, idx)
		sources := asMap(comp["sources"])
		hasSource := false
		for _, key := range []string{"hf", "modelscope"} {
			src, ok := sources[key].(map[string]any)
			if !ok {
				continue
			}
			hasSource = true
			rev := asString(src["revision"])
			if !pinnedRevRE.MatchString(rev) {
				errs = append(errs, fmt.Sprintf("%s.%s: revision must be 40-char lowercase hex", prefix, key))
			}
			repo := asString(src["repo"])
			if strings.Contains(repo, "://") && !isTrustedSourceURL(repo) {
				errs = append(errs, fmt.Sprintf("%s.%s: untrusted host in %s", prefix, key, repo))
			}
			if strings.TrimSpace(asString(src["path"])) == "" {
				errs = append(errs, fmt.Sprintf("%s.%s: path is required for companion file", prefix, key))
			}
		}
		if !hasSource {
			errs = append(errs, fmt.Sprintf("%s.sources: at least one of hf or modelscope is required", prefix))
		}
		fname := companionDerivedFilename(comp)
		if !isSafeCompanionFilename(fname) {
			errs = append(errs, fmt.Sprintf("%s.filename: invalid companion filename %q", prefix, fname))
			continue
		}
		lower := strings.ToLower(fname)
		if primaryName != "" && lower == primaryName {
			errs = append(errs, fmt.Sprintf("%s.filename: %q collides with primary artifact filename", prefix, fname))
		}
		if seenNames[lower] {
			errs = append(errs, fmt.Sprintf("%s.filename: duplicate companion filename %q", prefix, fname))
		}
		seenNames[lower] = true
	}
	return errs
}
