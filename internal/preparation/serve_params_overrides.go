package preparation

import (
	"slices"
	"strings"
)

type replaceableToggleSpec struct {
	names         []string
	canonical     string
	bareValue     string
	optionalValue bool
}

var (
	extraReplaceableValueSpecs = map[string][]replaceableFlagSpec{
		"llama-cpp": {
			{[]string{"--cache-reuse"}, "--cache-reuse"},
		},
		"vllm": {
			{[]string{"--tool-call-parser"}, "--tool-call-parser"},
		},
		"mlx-lm": {
			{[]string{"--temp"}, "--temp"},
		},
		"splash": {
			{[]string{"--strict-thinking"}, "--strict-thinking"},
			{[]string{"--thinking-token-budget"}, "--thinking-token-budget"},
		},
	}
	replaceableToggleSpecs = map[string][]replaceableToggleSpec{
		"llama-cpp": {
			{names: []string{"--jinja", "--no-jinja"}},
			{names: []string{"--flash-attn", "-fa"}, canonical: "-fa", bareValue: "on", optionalValue: true},
		},
		"splash": {
			{names: []string{"--strict-thinking"}, canonical: "--strict-thinking", bareValue: "on", optionalValue: true},
		},
		"vllm": {
			{names: []string{"--enable-auto-tool-choice", "--disable-auto-tool-choice"}},
		},
	}
)

func allReplaceableSpecsFor(fam string) []replaceableFlagSpec {
	base, extra := replaceableSpecs[fam], extraReplaceableValueSpecs[fam]
	if len(extra) == 0 {
		return base
	}
	out := make([]replaceableFlagSpec, 0, len(base)+len(extra))
	out = append(out, base...)
	return append(out, extra...)
}

func rewriteToggleOption(args, names []string, optionalValue bool, replacement ...string) []string {
	out := make([]string, 0, len(args)+len(replacement))
	replaced := false
	for i := 0; i < len(args); {
		key, _, hasEq := strings.Cut(args[i], "=")
		if slices.Contains(names, args[i]) || (optionalValue && hasEq && slices.Contains(names, key)) {
			if !replaced && len(replacement) > 0 {
				out = append(out, replacement...)
				replaced = true
			}
			if hasEq || !optionalValue {
				i++
			} else if i+1 < len(args) && isValueToken(args[i+1]) {
				i += 2
			} else {
				i++
			}
			continue
		}
		out = append(out, args[i])
		i++
	}
	if !replaced && len(replacement) > 0 {
		out = append(out, replacement...)
	}
	return out
}

func replaceOrAppendToggle(argv, names []string, optionalValue bool, replacement ...string) []string {
	if len(argv) == 0 {
		return append([]string(nil), replacement...)
	}
	return append([]string{argv[0]}, rewriteToggleOption(argv[1:], names, optionalValue, replacement...)...)
}

func mergeExtraServiceFlags(family string, argv, extraArgs []string) []string {
	fam := firstNonEmpty(strings.ToLower(strings.TrimSpace(family)), "llama-cpp")
	specs, toggles, updated := allReplaceableSpecsFor(fam), replaceableToggleSpecs[fam], append([]string(nil), argv...)
	var passthrough []string
	for i := 0; i < len(extraArgs); {
		tok, replaced := extraArgs[i], false
		for _, spec := range specs {
			if slices.Contains(spec.names, tok) && i+1 < len(extraArgs) && isValueToken(extraArgs[i+1]) {
				updated, i, replaced = replaceOrAppendToggle(updated, spec.names, true, spec.canonical, extraArgs[i+1]), i+2, true
				break
			}
			if key, val, hasEq := strings.Cut(tok, "="); hasEq && slices.Contains(spec.names, key) {
				updated, i, replaced = replaceOrAppendToggle(updated, spec.names, true, spec.canonical, val), i+1, true
				break
			}
		}
		if !replaced {
			for _, tSpec := range toggles {
				if slices.Contains(tSpec.names, tok) {
					if tSpec.optionalValue && tSpec.canonical != "" && tSpec.bareValue != "" {
						updated = replaceOrAppendToggle(updated, tSpec.names, true, tSpec.canonical, tSpec.bareValue)
					} else {
						updated = replaceOrAppendToggle(updated, tSpec.names, tSpec.optionalValue, tok)
					}
					i, replaced = i+1, true
					break
				}
			}
		}
		if !replaced {
			passthrough, i = append(passthrough, tok), i+1
		}
	}
	return append(updated, passthrough...)
}
