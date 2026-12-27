package core

import (
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/internal/preparation"
)

const (
	MinAgentContextWindow        = catalog.DefaultStandaloneContext
	MinAgentMaxOutputTokens      = int64(1024)
	AgentReasonFormalMode        = "formal_mode"
	AgentReasonEngineUnsupported = "engine_unsupported"
	AgentReasonToolCallingOff    = "tool_calling_disabled"
	AgentReasonContextTooSmall   = "context_too_small"
	AgentReasonLowMaxTokens      = "low_max_tokens"
	AgentReasonModelUnsupported  = "model_unsupported"
	AgentReasonSecurityBlocked   = "security_blocked"
)

type AgentReadiness struct {
	Ready            bool   `json:"ready"`
	Reason           string `json:"reason,omitempty"`
	ContextWindow    int64  `json:"context_window,omitempty"`
	MinContextWindow int64  `json:"min_context_window"`
}

func hasExactFlag(args []string, flags ...string) bool {
	for _, raw := range args {
		tok := strings.ToLower(strings.TrimSpace(raw))
		if slices.Contains(flags, tok) {
			return true
		}
	}
	return false
}

func parseExtraIntFlag(args []string, flags ...string) (int64, bool) {
	var found bool
	var out int64
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		low := strings.ToLower(tok)
		for _, f := range flags {
			if low == f && i+1 < len(args) {
				if v, err := strconv.ParseInt(strings.TrimSpace(args[i+1]), 10, 64); err == nil {
					out, found = v, true
				}
				i++
				break
			}
			if rhs, ok := strings.CutPrefix(low, f+"="); ok {
				if v, err := strconv.ParseInt(strings.TrimSpace(rhs), 10, 64); err == nil {
					out, found = v, true
				}
				break
			}
		}
	}
	return out, found
}

func AssessAgentReadiness(family string, contextSize, modelMaxCtx int64, formal bool, extraArgs []string) AgentReadiness {
	fam := strings.ToLower(strings.TrimSpace(family))
	effCtx := contextSize
	if effCtx <= 0 && modelMaxCtx > 0 {
		effCtx = modelMaxCtx
	}
	res := AgentReadiness{
		ContextWindow:    effCtx,
		MinContextWindow: MinAgentContextWindow,
	}
	if formal {
		res.Reason = AgentReasonFormalMode
		return res
	}
	if fam != "" {
		if caps, ok := engine.CapabilitiesOf(fam); ok && !caps.SupportsAgentBench {
			res.Reason = AgentReasonEngineUnsupported
			return res
		}
	}
	switch fam {
	case "", "llama-cpp":
		if hasExactFlag(extraArgs, "--no-jinja") {
			res.Reason = AgentReasonToolCallingOff
			return res
		}
	case "vllm":
		if hasExactFlag(extraArgs, "--disable-auto-tool-choice") {
			res.Reason = AgentReasonToolCallingOff
			return res
		}
	case "mlx-lm":
		if v, ok := parseExtraIntFlag(extraArgs, "--max-tokens", "--max_tokens"); ok && v > 0 && v < MinAgentMaxOutputTokens {
			res.Reason = AgentReasonLowMaxTokens
			return res
		}
	}
	if effCtx > 0 && effCtx < MinAgentContextWindow {
		res.Reason = AgentReasonContextTooSmall
		return res
	}
	if modelMaxCtx > 0 && modelMaxCtx < MinAgentContextWindow {
		res.ContextWindow = modelMaxCtx
		res.Reason = AgentReasonContextTooSmall
		return res
	}
	res.Ready = true
	return res
}

func AssessServiceAgentReadiness(st EngineState) AgentReadiness {
	formal := preparation.IsFormalMLXArgv(st.Command)
	args := st.ExtraArgs
	if len(st.Command) > 1 {
		merged := make([]string, 0, len(st.Command)-1+len(st.ExtraArgs))
		merged = append(merged, st.Command[1:]...)
		merged = append(merged, st.ExtraArgs...)
		args = merged
	}
	return AssessAgentReadiness(st.Family, st.ContextSize, 0, formal, args)
}

func AssessPresetAgentReadiness(p ServicePreset, family string, modelMaxCtx int64) AgentReadiness {
	return AssessAgentReadiness(family, p.ContextSize, modelMaxCtx, p.Formal, p.ExtraArgs)
}

func AssessStartRequestAgentReadiness(req StandaloneStartRequest, family string, modelMaxCtx int64) AgentReadiness {
	return AssessAgentReadiness(family, req.ContextSize, modelMaxCtx, req.Formal, req.ExtraArgs)
}

func AssessModelAssetAgentReadiness(m ModelAsset, engineFamily string, recommendedCtx int64, catalogEntry *CatalogEntry) AgentReadiness {
	if !m.Available {
		return AgentReadiness{MinContextWindow: MinAgentContextWindow}
	}
	if m.Security != nil && m.Security.Blocked() {
		return AgentReadiness{MinContextWindow: MinAgentContextWindow, Reason: AgentReasonSecurityBlocked}
	}
	if catalogEntry != nil && len(catalogEntry.Capabilities) > 0 && !catalogEntry.HasCapability(catalog.CapabilityToolUse) {
		return AgentReadiness{MinContextWindow: MinAgentContextWindow, Reason: AgentReasonModelUnsupported}
	}
	modelMaxCtx := int64Val(m.ContextLength)
	if modelMaxCtx == 0 && catalogEntry != nil {
		modelMaxCtx = catalogEntry.MaxContext
	}
	return AssessAgentReadiness(engineFamily, recommendedCtx, modelMaxCtx, false, nil)
}

func isRemoteGatewayRoute(route GatewayRoute) bool {
	if strings.EqualFold(strings.TrimSpace(route.Scope), "remote") {
		return true
	}
	if nid := strings.TrimSpace(route.NodeID); nid != "" && CanonicalNodeID(nid) != LocalNodeID {
		return true
	}
	return false
}

func AssessGatewayRouteAgentReadiness(route GatewayRoute, services []EngineState) AgentReadiness {
	if route.AgentReady != nil {
		return AgentReadiness{
			Ready:            *route.AgentReady,
			Reason:           strings.TrimSpace(route.AgentReason),
			ContextWindow:    route.ContextWindow,
			MinContextWindow: MinAgentContextWindow,
		}
	}
	if !isRemoteGatewayRoute(route) {
		if sid := strings.TrimSpace(route.ServiceID); sid != "" {
			for _, st := range services {
				if strings.TrimSpace(st.ServiceID) == sid {
					ar := AssessServiceAgentReadiness(st)
					if ar.ContextWindow <= 0 && route.ContextWindow > 0 {
						ar.ContextWindow = route.ContextWindow
					}
					return ar
				}
			}
		}
	}
	return AssessAgentReadiness("", route.ContextWindow, 0, false, nil)
}
