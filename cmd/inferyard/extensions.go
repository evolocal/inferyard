package main

import (
	"context"
	"strings"
	"sync"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/clientconnect"
	"inferyard/internal/engine"
	"inferyard/internal/extensions"
)

var (
	extLoadOnce sync.Once

	// commandsUsingExtensions lists commands that consume engine, bundle, or tuner registries.
	// Metadata/help/version/schema/_internal commands intentionally never touch disk for extensions.
	commandsUsingExtensions = map[string]bool{
		"agent-bench":     true,
		"bundles":         true,
		"community":       true,
		"compare":         true,
		"compare-engines": true,
		"compare-plan":    true,
		"config":          true,
		"doctor":          true,
		"engine":          true,
		"launch":          true,
		"matrix":          true,
		"mcp":             true,
		"plan":            true,
		"probe":           true,
		"progress":        true,
		"report":          true,
		"resume":          true,
		"run":             true,
		"serve":           true,
		"service":         true,
		"tune":            true,
		"verify":          true,
	}
)

func init() {
	registerCmds(map[string]func([]string) int{
		"ext": sub("ext", "list, check", map[string]func([]string) int{
			"list":  optCmd("ext list", "ext-dir#", handleExtList),
			"check": optCmd("ext check", "ext-dir# timeout-seconds:f=15", handleExtCheck),
		}),
	})
}

func ensureExtensionsLoaded(cmd string) {
	if !commandsUsingExtensions[cmd] {
		return
	}
	extLoadOnce.Do(func() {
		_, _ = extensions.Reload("")
	})
}

func resetExtensionsLoadOnceForTest() {
	extLoadOnce = sync.Once{}
}

type extEngineSummary struct {
	ID          string   `json:"id"`
	Aliases     []string `json:"aliases,omitempty"`
	DisplayName string   `json:"display_name"`
	Adapter     string   `json:"adapter"`
	Registered  bool     `json:"registered"`
}

type extEvalSummary struct {
	ID            string   `json:"id"`
	Version       string   `json:"version"`
	DisplayName   string   `json:"display_name"`
	ScorerVersion string   `json:"scorer_version"`
	NeedsJudge    bool     `json:"needs_judge"`
	Tags          []string `json:"tags,omitempty"`
}

type extTunerSummary struct {
	ID          string   `json:"id"`
	SourceID    string   `json:"source_id"`
	Version     string   `json:"version"`
	DisplayName string   `json:"display_name"`
	Engines     []string `json:"engines"`
	Adaptive    bool     `json:"adaptive"`
}

type extAgentSummary struct {
	ID                string `json:"id"`
	Version           string `json:"version"`
	DisplayName       string `json:"display_name"`
	ProtocolMode      string `json:"protocol_mode"`
	BaseOverheadBytes int    `json:"base_overhead_bytes,omitempty"`
	Registered        bool   `json:"registered"`
}

type extClientSummary struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	WireAPI     string `json:"wire_api"`
	Kind        string `json:"kind"`
	Registered  bool   `json:"registered"`
}

func summarizeExtensionsRegistry(reg *extensions.Registry, diags []extensions.Diagnostic) map[string]any {
	enginesOut := make([]extEngineSummary, 0, len(reg.Engines))
	for _, d := range reg.Engines {
		meta := d.Meta()
		enginesOut = append(enginesOut, extEngineSummary{
			ID:          d.ID(),
			Aliases:     d.Aliases(),
			DisplayName: meta.DisplayName,
			Adapter:     d.Protocol().DefaultAdapterID,
			Registered:  !engine.IsBuiltin(d.ID()) && engine.Has(d.ID()),
		})
	}
	evalsOut := make([]extEvalSummary, 0, len(reg.Evals))
	for _, e := range reg.Evals {
		m := e.Manifest()
		evalsOut = append(evalsOut, extEvalSummary{
			ID:            m.ID,
			Version:       m.Version,
			DisplayName:   m.DisplayName,
			ScorerVersion: e.ScorerVersion(),
			NeedsJudge:    m.NeedsJudge,
			Tags:          m.Tags,
		})
	}
	tunersOut := make([]extTunerSummary, 0, len(reg.Tuners))
	for _, t := range reg.Tuners {
		m := t.Manifest()
		tunersOut = append(tunersOut, extTunerSummary{
			ID:          m.ID,
			SourceID:    m.SourceID,
			Version:     m.Version,
			DisplayName: m.DisplayName,
			Engines:     m.Engines,
			Adaptive:    m.Adaptive,
		})
	}
	agentsOut := make([]extAgentSummary, 0, len(reg.Agents))
	for _, a := range reg.Agents {
		m := a.Manifest()
		_, err := agentbench.LookupDriver(m.ID)
		agentsOut = append(agentsOut, extAgentSummary{
			ID:                m.ID,
			Version:           m.Version,
			DisplayName:       m.DisplayName,
			ProtocolMode:      m.ProtocolMode,
			BaseOverheadBytes: m.BaseOverheadBytes,
			Registered:        !agentbench.IsBuiltin(m.ID) && err == nil,
		})
	}
	clientsOut := make([]extClientSummary, 0, len(reg.Clients))
	for _, c := range reg.Clients {
		m := c.Meta()
		kind := "declarative"
		if _, isRPC := c.(*extensions.ClientExtension); isRPC {
			kind = "rpc"
		}
		_, found := clientconnect.Lookup(m.ID)
		clientsOut = append(clientsOut, extClientSummary{
			ID:          m.ID,
			DisplayName: m.DisplayName,
			WireAPI:     m.WireAPI,
			Kind:        kind,
			Registered:  !clientconnect.IsBuiltin(m.ID) && found,
		})
	}
	if diags == nil {
		diags = []extensions.Diagnostic{}
	}
	return map[string]any{
		"dir":         reg.Dir,
		"engines":     enginesOut,
		"evals":       evalsOut,
		"tuners":      tunersOut,
		"agents":      agentsOut,
		"clients":     clientsOut,
		"diagnostics": diags,
	}
}

func handleExtList(a *parsedOpts) int {
	reg, err := extensions.Reload(strings.TrimSpace(a.s("ext-dir")))
	if err != nil {
		return emitIOError("ext list", err)
	}
	return emitOK("ext list", "ok", summarizeExtensionsRegistry(reg, reg.Diagnostics))
}

func handleExtCheck(a *parsedOpts) int {
	timeoutSec := a.f("timeout-seconds")
	if timeoutSec <= 0 {
		timeoutSec = 15
	}
	reg, err := extensions.Reload(strings.TrimSpace(a.s("ext-dir")))
	if err != nil {
		return emitIOError("ext check", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec*float64(time.Second)))
	defer cancel()

	diags := extensions.CheckAll(ctx, reg)
	payload := summarizeExtensionsRegistry(reg, diags)
	if len(diags) > 0 {
		return emitJSONOut("ext check", map[string]any{
			"status":       "invalid",
			"completeness": "complete",
			"limitations":  []string{"extension_invalid"},
			"details":      payload,
		}, exitBlocked)
	}
	return emitOK("ext check", "checked", payload)
}
