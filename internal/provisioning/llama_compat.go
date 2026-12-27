package provisioning

import (
	"strconv"
	"strings"
)

const (
	qwen4MinLlamaBuild    = 12969
	inkling2MinLlamaBuild = 12774
)

func requiresInkling2LlamaGGUF(format, arch, hay string, requiresPrism bool) bool {
	if format != "gguf" || requiresPrism {
		return false
	}
	archLower := normLower(arch)
	return strings.HasPrefix(archLower, "inkling2") ||
		strings.HasPrefix(archLower, "inkling-2") ||
		strings.HasPrefix(archLower, "muse-glimmer") ||
		strings.HasPrefix(archLower, "museglimmer") ||
		strings.Contains(hay, "muse-glimmer") ||
		strings.Contains(hay, "inkling-2") ||
		strings.Contains(hay, "inkling2")
}

func LlamaVersionSupportsQwen4(candidates ...string) bool {
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if m := llamaBuildNumRE.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= qwen4MinLlamaBuild
			}
		}
		if s != "" && !strings.Contains(strings.ToLower(s), "prism") {
			if m := llamaVerSemverRE.FindStringSubmatch(s); len(m) >= 3 {
				maj, e1 := strconv.Atoi(m[1])
				minV, e2 := strconv.Atoi(m[2])
				if e1 == nil && e2 == nil {
					return maj > 1 || (maj == 1 && minV >= 2)
				}
			}
		}
	}
	return false
}

func LlamaVersionSupportsInkling2(candidates ...string) bool {
	for _, raw := range candidates {
		if strings.Contains(strings.ToLower(raw), "prism") {
			return false
		}
	}
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if m := llamaBuildNumRE.FindStringSubmatch(s); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n >= inkling2MinLlamaBuild
			}
		}
		if s != "" {
			if m := llamaVerSemverRE.FindStringSubmatch(s); len(m) >= 3 {
				maj, e1 := strconv.Atoi(m[1])
				minV, e2 := strconv.Atoi(m[2])
				if e1 == nil && e2 == nil {
					return maj > 1 || (maj == 1 && minV >= 1)
				}
			}
		}
	}
	return false
}
