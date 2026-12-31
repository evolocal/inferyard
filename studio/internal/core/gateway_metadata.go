package core

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/engines"
	"inferyard/internal/supervisor"
)

type observedEngineMetadata = supervisor.ObservedMetadata

type engineProbeOutcome struct {
	health        supervisor.HealthProbeResult
	servedModel   string
	contextWindow int64
}

func gatewayModelEntry(id string, contextWindow int64, agentReady *bool, agentReason string) map[string]any {
	entry := map[string]any{
		"id":       id,
		"object":   "model",
		"owned_by": "inferyard",
	}
	if contextWindow > 0 {
		entry["context_length"] = contextWindow
		entry["max_model_len"] = contextWindow
	}
	if agentReady != nil {
		entry["agent_ready"] = *agentReady
		if r := strings.TrimSpace(agentReason); r != "" {
			entry["agent_reason"] = r
		}
	}
	return entry
}

func buildGatewayModelsPayload(routes []GatewayRoute) []map[string]any {
	var currentCtx int64
	var currentReady *bool
	var currentReason string
	for _, rt := range routes {
		if rt.IsCurrent {
			currentCtx = rt.ContextWindow
			currentReady = rt.AgentReady
			currentReason = rt.AgentReason
			break
		}
	}
	data := make([]map[string]any, 1, len(routes)+1)
	data[0] = gatewayModelEntry(LocalGatewayCurrentModel, currentCtx, currentReady, currentReason)
	for _, rt := range routes {
		data = append(data, gatewayModelEntry(rt.ModelID, rt.ContextWindow, rt.AgentReady, rt.AgentReason))
	}
	return data
}

func (g *LocalGateway) InvalidateUpstream(upstreamBaseURL string) {
	if g != nil && g.responsesBridge != nil {
		g.responsesBridge.InvalidateOrigin(upstreamBaseURL)
	}
}

func (s *Service) invalidateGatewayBridgeForEngineLocked(e *engineEntry) {
	if s == nil || s.localGateway == nil || e == nil {
		return
	}
	rawURL := strings.TrimSpace(e.state.Endpoint)
	if rawURL == "" && e.state.Port >= 1 && e.state.Port <= 65535 {
		rawURL = fmt.Sprintf("http://127.0.0.1:%d", e.state.Port)
	}
	if rawURL == "" {
		return
	}
	if normalized, ok := normalizeGatewayURL(rawURL, true, true); ok {
		s.localGateway.InvalidateUpstream(normalized)
	}
	s.localGateway.InvalidateUpstream(rawURL)
}

func applyObservedEngineState(st *EngineState, servedModel string, contextWindow int64) {
	if st == nil {
		return
	}
	if m := strings.TrimSpace(servedModel); m != "" {
		st.ServedModel = m
	}
	if contextWindow > 0 {
		st.ContextSize = contextWindow
	}
}

func probeEngineHealthWithMetadata(ctx context.Context, client *http.Client, opts supervisor.HealthProbeOptions) engineProbeOutcome {
	res := supervisor.ProbeHealthWithMetadata(ctx, client, opts)
	return engineProbeOutcome{
		health:        res.Health,
		servedModel:   res.ServedModel,
		contextWindow: res.ContextWindow,
	}
}

func parseObservedModelsPayload(body []byte, preferredModel string) observedEngineMetadata {
	return supervisor.ParseObservedModelsPayload(body, preferredModel)
}

func defaultServedModelForFamily(family, modelPath string, args []string) string {
	if served := extractServedModelFromArgs(args); served != "" {
		return served
	}
	switch strings.TrimSpace(family) {
	case "mlx-lm":
		return pickStr(engines.MLXArgsUseVLMServer(args), strings.TrimSpace(modelPath), "default_model")
	case "omlx":
		dir := ""
		scanArgFlags(args, func(k, v string, ok bool) {
			if ok && k == "--model-dir" {
				dir = cmp.Or(strings.TrimSpace(v), dir)
			}
		})
		baseOf := func(raw string) string {
			b := filepath.Base(strings.TrimRight(strings.TrimSpace(raw), "/\\"))
			return pickStr(slices.Contains([]string{"", ".", "..", "/", `\`, string(filepath.Separator)}, b), "", b)
		}
		return cmp.Or(baseOf(dir), baseOf(modelPath))
	case "splash":
		modelID := ""
		scanArgFlags(args, func(k, v string, ok bool) {
			if ok && k == "--model" {
				modelID = cmp.Or(strings.TrimSpace(v), modelID)
			}
		})
		return modelID
	}
	return ""
}
