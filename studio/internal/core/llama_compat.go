package core

import (
	"slices"
	"strconv"
	"strings"

	"inferyard/studio/internal/core/version"
)

const (
	qwen4MinLlamaBuild    = 12969
	inkling2MinLlamaBuild = 12774
)

func SupportsQwen4LlamaVersion(candidates ...string) bool {
	for _, cand := range candidates {
		s := strings.TrimSpace(cand)
		if n, ok := version.ParseBuildVersion(s); s != "" && ok {
			return n >= qwen4MinLlamaBuild
		}
		if m := llamaReportedBuildPattern.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= qwen4MinLlamaBuild
			}
		}
		sv, ok := version.ParseSemverVersion(s)
		if m := embeddedSemverTokenPattern.FindStringSubmatch(s); !ok && len(m) == 2 {
			sv, ok = version.ParseSemverVersion(m[1])
		}
		if ok {
			return sv.Major > 1 || (sv.Major == 1 && sv.Minor >= 2)
		}
	}
	return false
}

func SupportsQwen4LlamaEngine(eng EngineAsset) bool {
	return (eng.Family == "" || eng.Family == "llama-cpp") && SupportsQwen4LlamaVersion(eng.Version, eng.Name, eng.Path)
}

func IsInkling2LlamaGGUF(m ModelAsset) bool {
	if slices.Contains([]string{"directory", "strata_pack", "ninfer"}, m.Format) {
		return false
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(m.TokenizerPre)), "inkling2") {
		return true
	}
	arch := strings.ToLower(strings.TrimSpace(m.Architecture))
	if strings.HasPrefix(arch, "inkling2") || strings.HasPrefix(arch, "inkling-2") || strings.HasPrefix(arch, "muse-glimmer") || strings.HasPrefix(arch, "museglimmer") {
		return true
	}
	return containsAnySub(strings.ToLower(m.Name+" "+m.Path), "muse-glimmer", "inkling-2", "inkling2")
}

func SupportsInkling2LlamaVersion(candidates ...string) bool {
	for _, cand := range candidates {
		if strings.Contains(strings.ToLower(cand), "prism") {
			return false
		}
	}
	for _, cand := range candidates {
		s := strings.TrimSpace(cand)
		if n, ok := version.ParseBuildVersion(s); s != "" && ok {
			return n >= inkling2MinLlamaBuild
		}
		if m := llamaReportedBuildPattern.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= inkling2MinLlamaBuild
			}
		}
		sv, ok := version.ParseSemverVersion(s)
		if m := embeddedSemverTokenPattern.FindStringSubmatch(s); !ok && len(m) == 2 {
			sv, ok = version.ParseSemverVersion(m[1])
		}
		if ok {
			return sv.Major > 1 || (sv.Major == 1 && sv.Minor >= 1)
		}
	}
	return false
}

func SupportsInkling2LlamaEngine(eng EngineAsset) bool {
	return (eng.Family == "" || eng.Family == "llama-cpp") && !IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution) && SupportsInkling2LlamaVersion(eng.Version, eng.Name, eng.Path)
}
