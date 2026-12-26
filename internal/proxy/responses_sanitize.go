package proxy

import "strings"

const codexAppsNamespacePrefix = "mcp__codex_apps__"

var hostedResponsesToolTypes = []string{
	"web_search",
	"web_search_preview",
	"file_search",
	"code_interpreter",
	"image_generation",
	"mcp",
	"tool_search",
	"computer_use_preview",
	"computer",
}

func isHostedResponsesToolType(toolType string) bool {
	t := strings.ToLower(strings.TrimSpace(toolType))
	if t == "" {
		return false
	}
	for _, base := range hostedResponsesToolTypes {
		if t == base {
			return true
		}
		if len(t) >= len(base)+2 && strings.HasPrefix(t, base) {
			sep, next := t[len(base)], t[len(base)+1]
			if (sep == '_' || sep == '-') && next >= '0' && next <= '9' {
				return true
			}
		}
	}
	return false
}

func isCodexAppsNamespaceName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), codexAppsNamespacePrefix)
}

func isStrippedNativeResponsesTool(raw any) bool {
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	typ, _ := m["type"].(string)
	if isHostedResponsesToolType(typ) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(typ), "namespace") {
		name, _ := m["name"].(string)
		return isCodexAppsNamespaceName(name)
	}
	return false
}

func filterNativeResponsesTools(items []any) ([]any, bool) {
	changed := false
	for _, item := range items {
		if isStrippedNativeResponsesTool(item) {
			changed = true
			break
		}
	}
	if !changed {
		return items, false
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		if !isStrippedNativeResponsesTool(item) {
			out = append(out, item)
		}
	}
	return out, true
}

func sanitizeNativeToolChoice(raw any) (next any, keep bool, changed bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw, true, false
	}
	typ, _ := m["type"].(string)
	if isHostedResponsesToolType(typ) {
		return nil, false, true
	}
	if strings.EqualFold(strings.TrimSpace(typ), "namespace") {
		name, _ := m["name"].(string)
		if isCodexAppsNamespaceName(name) {
			return nil, false, true
		}
		return raw, true, false
	}
	if strings.EqualFold(strings.TrimSpace(typ), "allowed_tools") {
		if nested, ok := m["tools"].([]any); ok && len(nested) > 0 {
			if filtered, mod := filterNativeResponsesTools(nested); mod {
				if len(filtered) == 0 {
					return nil, false, true
				}
				cloned := cloneMapShallow(m)
				cloned["tools"] = filtered
				return cloned, true, true
			}
		}
	}
	return raw, true, false
}

func isAdditionalToolsInputItem(raw any) bool {
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	typ, _ := m["type"].(string)
	return strings.EqualFold(strings.TrimSpace(typ), "additional_tools")
}

func filterNativeResponsesInput(items []any) ([]any, bool) {
	changed := false
	for _, item := range items {
		if isAdditionalToolsInputItem(item) {
			changed = true
			break
		}
	}
	if !changed {
		return items, false
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		if !isAdditionalToolsInputItem(item) {
			out = append(out, item)
		}
	}
	return out, true
}

func sanitizeNativeResponsesPayload(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	var out map[string]any
	ensureCloned := func() map[string]any {
		if out == nil {
			out = cloneMapShallow(payload)
		}
		return out
	}

	allToolsStripped := false
	if rawTools, ok := payload["tools"].([]any); ok && len(rawTools) > 0 {
		if filtered, changed := filterNativeResponsesTools(rawTools); changed {
			dst := ensureCloned()
			if len(filtered) == 0 {
				delete(dst, "tools")
				allToolsStripped = true
			} else {
				dst["tools"] = filtered
			}
		}
	}

	if _, hasTC := payload["tool_choice"]; hasTC {
		if allToolsStripped {
			delete(ensureCloned(), "tool_choice")
		} else if nextTC, keep, changed := sanitizeNativeToolChoice(payload["tool_choice"]); changed {
			dst := ensureCloned()
			if !keep {
				delete(dst, "tool_choice")
			} else {
				dst["tool_choice"] = nextTC
			}
		}
	}

	if rawInput, ok := payload["input"].([]any); ok && len(rawInput) > 0 {
		if filtered, changed := filterNativeResponsesInput(rawInput); changed {
			ensureCloned()["input"] = filtered
		}
	}

	if out != nil {
		return out
	}
	return payload
}

func translateResponsesToolChoiceForChat(rawTools any, chatTools []any, rawToolChoice any) (any, bool) {
	if items, ok := rawTools.([]any); ok && len(items) > 0 && len(chatTools) == 0 {
		return nil, false
	}
	if nextTC, keep, changed := sanitizeNativeToolChoice(rawToolChoice); changed {
		if !keep {
			return nil, false
		}
		rawToolChoice = nextTC
	}
	return translateResponsesToolChoice(rawToolChoice)
}
