package preparation

import (
	"path/filepath"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

var strataGlimmerRoles = map[string]bool{
	"component:strata-glimmer":                true,
	"component:strata-glimmer/strata-glimmer": true,
	"component:strata-muse":                   true,
}

func isStrataComponentRef(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return strings.HasPrefix(trimmed, "component:strata-q4-lite") || strataGlimmerRoles[trimmed]
}

func canonicalStrataComponentRef(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strataGlimmerRoles[trimmed] {
		return "component:strata-glimmer"
	}
	return trimmed
}

func resolveQ4LiteReference(root, reference, system, backend string) string {
	role, ok := q4LiteRoles[reference]
	if !ok {
		return ""
	}
	backend = firstNonEmpty(backend, map[bool]string{true: "metal", false: "cuda"}[system == "Darwin"])
	binName := map[bool]string{true: "strata-q4-lite", false: "strata"}[role == "strata_q4"] + map[bool]string{true: ".exe"}[system == "Windows"]
	for _, p := range config.Q4LiteEngineDirs(root, system) {
		if name := filepath.Base(p); strings.HasSuffix(name, "-"+backend) || strings.Contains(name, "-"+backend+"-") {
			if cand := filepath.Join(p, binName); !fileio.IsLinkedPath(cand) && isUsableBinary(cand, system) {
				return resolveStrictOrEmpty(cand)
			}
			return ""
		}
	}
	return ""
}

func resolveGlimmerReference(root, reference, system, backend string) string {
	if !strataGlimmerRoles[strings.TrimSpace(reference)] {
		return ""
	}
	backend = firstNonEmpty(backend, map[bool]string{true: "metal", false: "cuda"}[system == "Darwin"])
	binName := "strata-glimmer" + map[bool]string{true: ".exe"}[system == "Windows"]
	for _, p := range config.GlimmerEngineDirs(root, system) {
		if name := filepath.Base(p); strings.HasSuffix(name, "-"+backend) || strings.Contains(name, "-"+backend+"-") {
			if cand := filepath.Join(p, binName); !fileio.IsLinkedPath(cand) && isUsableBinary(cand, system) {
				return resolveStrictOrEmpty(cand)
			}
			return ""
		}
	}
	return ""
}

func resolveStrataComponentReference(root, reference, system, backend string) string {
	if strings.HasPrefix(strings.TrimSpace(reference), "component:strata-q4-lite") {
		return resolveQ4LiteReference(root, reference, system, backend)
	}
	return resolveGlimmerReference(root, reference, system, backend)
}

func discoverSiblingTokenizerDir(modelParent string) string {
	for _, sub := range []string{"tokenizer", "strata-tokenizer"} {
		if res := validTokenizerDir(evidence.JoinRaw(modelParent, sub)); res != "" {
			return res
		}
	}
	return ""
}

func resolveDirectStrataGlimmerGGUF(opts PolystrataResolveOptions, md map[string]any, system string, port int) (PolystrataResolvedModel, error) {
	root := strVal(opts.Installation["working_directory"])
	glimmerBin := firstNonEmpty(
		resolveGlimmerReference(root, "component:strata-glimmer", system, ""),
		config.FindStrataEngineBinaries(root, system, "")["strata_glimmer"],
	)
	if glimmerBin == "" {
		return strataErr("local_engine_polystrata_engine_missing")
	}
	derived := map[string]any{
		"arch": "muse-glimmer",
		"exe":  "component:strata-glimmer",
		"args": []string{"--model", opts.ModelInput},
		"cwd":  root,
		"port": port,
	}
	tokDir := discoverPolystrataTokenizerDir(opts.Installation, opts.ModelInput)
	return finalizeDirectStrataDerived(opts, md, opts.ModelInput, glimmerBin, tokDir, system, derived, false), nil
}
