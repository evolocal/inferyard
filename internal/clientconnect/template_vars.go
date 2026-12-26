package clientconnect

import (
	"strconv"
	"strings"
)

const (
	defaultContextWindow int64 = 32768
	minMaxOutputTokens   int64 = 1024
	maxMaxOutputTokens   int64 = 16384
	minAutoCompactLimit  int64 = 1024
)

func resolveContextWindow(gw GatewayInfo) int64 {
	model := strings.TrimSpace(gw.CurrentModel)
	if model != "" && model != defaultCurrentModel {
		for _, r := range gw.Routes {
			if r.ContextWindow > 0 && (strings.TrimSpace(r.ModelID) == model || strings.TrimSpace(r.UpstreamModel) == model) {
				return r.ContextWindow
			}
		}
	}
	if gw.ContextWindow > 0 {
		return gw.ContextWindow
	}
	for _, r := range gw.Routes {
		if r.IsCurrent && r.ContextWindow > 0 {
			return r.ContextWindow
		}
	}
	for _, r := range gw.Routes {
		if r.ContextWindow > 0 {
			return r.ContextWindow
		}
	}
	return defaultContextWindow
}

func computeMaxOutputTokens(ctxWindow int64) int64 {
	return min(maxMaxOutputTokens, max(minMaxOutputTokens, ctxWindow/4))
}

func computeAutoCompactLimit(ctxWindow int64) int64 {
	return max(minAutoCompactLimit, ctxWindow*9/10)
}

func buildTemplateVars(gw GatewayInfo, cfgPath string) templateVars {
	baseURL := strings.TrimRight(strings.TrimSpace(gw.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultGatewayBaseURL
	}
	model := strings.TrimSpace(gw.CurrentModel)
	if model == "" {
		model = defaultCurrentModel
	}
	ctxWindow := resolveContextWindow(gw)
	return templateVars{
		GatewayBaseURL:   baseURL,
		CurrentModel:     model,
		APIKey:           defaultPlaceholderKey,
		ConfigPath:       cfgPath,
		ContextWindow:    strconv.FormatInt(ctxWindow, 10),
		MaxOutputTokens:  strconv.FormatInt(computeMaxOutputTokens(ctxWindow), 10),
		AutoCompactLimit: strconv.FormatInt(computeAutoCompactLimit(ctxWindow), 10),
	}
}
