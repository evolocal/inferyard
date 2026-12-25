package pages

import (
	"context"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/proxy"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type stubExternalAgentDriver struct {
	id, name string
}

func (d stubExternalAgentDriver) ID() string                                             { return d.id }
func (d stubExternalAgentDriver) DisplayName() string                                    { return d.name }
func (d stubExternalAgentDriver) BaseOverheadBytes() int                                 { return 0 }
func (d stubExternalAgentDriver) DefaultProtocolMode(map[string]string) proxy.ProtocolMode { return proxy.ProtocolModeNativeChat }
func (d stubExternalAgentDriver) Detect(context.Context, string) agentbench.DriverInfo {
	return agentbench.DriverInfo{ID: d.id, DisplayName: d.name, Available: true, Version: "3.0.0"}
}
func (d stubExternalAgentDriver) Run(context.Context, agentbench.DriverRunRequest) (agentbench.DriverRunOutcome, error) {
	return agentbench.DriverRunOutcome{}, nil
}

func TestAgentBenchDynamicExternalDriversAndShareCardsHeadless(t *testing.T) {
	t.Cleanup(func() { agentbench.SetExternalDrivers(nil) })
	if errs := agentbench.SetExternalDrivers([]agentbench.Driver{
		stubExternalAgentDriver{id: "ext-forge", name: "Forge Agent"},
	}); len(errs) != 0 {
		t.Fatalf("SetExternalDrivers: %v", errs)
	}

	model := t3LlamaModel(262144)

	// 1. Before DetectAgentDrivers returns (empty w.drivers), UI seeds from agentbench.ListDrivers().
	sSeed := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{model})
	sSeed.engine, sSeed.model, sSeed.benchFlowOpen, sSeed.task.stage = t3LlamaEng.Name, model.Name, true, "prepare_candidate"
	sSeed.progress = &inferyard.WorkspaceProgress{
		NextAction: "prepare_candidate",
		Bundles:    []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "bound_missing"}},
	}
	sSeed.agentBench = &agentBenchWorkspace{
		selected: true, typeTab: 1, typeTabSeen: 1, context: inferyard.DefaultAgentInteractionTier,
	}
	ttSeed := t3Render(t, sSeed.dashboardView, 1120, 960)
	requireTexts(t, ttSeed, tr("agent_bench.agent.dima"), tr("agent_bench.agent.codex"), "Forge Agent")
	overlayClickSettle(t, ttSeed, "Forge Agent")
	t3Assert(t, sSeed.agentBench.agentID == "ext-forge", "seeded external select = %q", sSeed.agentBench.agentID)

	// 2. Detected drivers where dima is unavailable while pi, dsh, and a custom external agent are present.
	s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{model})
	s.engine, s.model, s.benchFlowOpen, s.task.stage = t3LlamaEng.Name, model.Name, true, "prepare_candidate"
	s.progress = &inferyard.WorkspaceProgress{
		NextAction: "prepare_candidate",
		Bundles:    []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "bound_missing"}},
	}
	s.agentBench = &agentBenchWorkspace{
		selected:      true,
		typeTab:       1,
		typeTabSeen:   1,
		context:       inferyard.DefaultAgentInteractionTier,
		agentID:       "",
		driversLoaded: true,
		driversNodeID: core.LocalNodeID,
		drivers: []inferyard.AgentDriverInfo{
			{ID: "dima", DisplayName: "Dima", Available: false},
			{ID: "codex", DisplayName: "Codex", Available: false},
			{ID: "pi", DisplayName: "Pi", Available: true, Version: "0.7.0"},
			{ID: "dsh", DisplayName: "DSH", Available: true, Version: "1.1.0"},
			{ID: "acme-agent", DisplayName: "Acme Agent", Available: true, Version: "2.3.4"},
		},
	}

	tt := t3Render(t, s.dashboardView, 1120, 960)
	// Automatically defaults to the first available driver ("pi") instead of hardcoded "dima".
	t3Assert(t, s.agentBench.agentID == "pi", "expected default agentID=pi, got %q", s.agentBench.agentID)
	requireTexts(t, tt,
		tr("agent_bench.agent.dima"),
		tr("agent_bench.agent.codex"),
		tr("agent_bench.agent.pi"),
		tr("agent_bench.agent.dsh"),
		"Acme Agent",
		trf("agent_bench.agent.installed", "version", "0.7.0"),
	)

	// Clicking external drivers switches selection and updates live version badge.
	overlayClickSettle(t, tt, tr("agent_bench.agent.dsh"))
	t3Assert(t, s.agentBench.agentID == "dsh", "agentID = %q, want dsh", s.agentBench.agentID)
	requireTexts(t, tt, trf("agent_bench.agent.installed", "version", "1.1.0"))

	overlayClickSettle(t, tt, "Acme Agent")
	t3Assert(t, s.agentBench.agentID == "acme-agent", "agentID = %q, want acme-agent", s.agentBench.agentID)
	requireTexts(t, tt, trf("agent_bench.agent.installed", "version", "2.3.4"))

	// 3. Share cards for pi, dsh, registered external driver, and unknown external ID render cleanly.
	opts := shareCardOptions{Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, Locale: l10n.LanguageEn}
	curve := []agentbench.DecodeCurvePoint{
		{Bucket: "128k", MinTokens: 131072, MaxTokens: 163840, Turns: 3, DecodeTPSMedian: ptr(49.5), WarmTTFTMedianMS: ptr(220.0)},
		{Bucket: "160k", MinTokens: 163840, MaxTokens: 204800, Turns: 2, DecodeTPSMedian: ptr(47.2), WarmTTFTMedianMS: ptr(265.0)},
	}
	for _, tc := range []struct {
		id       string
		wantName string
	}{
		{"pi", "Pi"},
		{"dsh", "DSH"},
		{"ext-forge", "Forge Agent"},
		{"acme-agent", "acme-agent"},
	} {
		task := sampleAgentBenchTask(tc.id, proxy.ProtocolModeNativeChat, 4, curve)
		spec := buildAgentBenchShareCard(l10n.LanguageEn, task, "Apple M4 Max · 64 GB")
		t3Assert(t, spec.Agent != nil && spec.Agent.AgentName == tc.wantName, "id=%s AgentName=%q want=%q", tc.id, spec.Agent.AgentName, tc.wantName)
		pngBytes, img, err := renderShareCardPNG(spec, opts)
		t3Assert(t, err == nil && len(pngBytes) > 0 && img != nil, "render %s share card failed: %v", tc.id, err)
	}
}
