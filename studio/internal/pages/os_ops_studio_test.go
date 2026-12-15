package pages

import (
	"context"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestOSOpsBundleCanonicalNameAndContextFloor(t *testing.T) {
	if got := inferyard.CanonicalBundleName("zh-os-ops-v1"); got != inferyard.DefaultBundleOSOps {
		t.Fatalf("CanonicalBundleName(zh-os-ops-v1) = %q, want %q", got, inferyard.DefaultBundleOSOps)
	}
	if got := inferyard.CanonicalBundleName("zh-svg-pelican-v1"); got != inferyard.DefaultBundlePelican {
		t.Fatalf("CanonicalBundleName(zh-svg-pelican-v1) = %q, want %q", got, inferyard.DefaultBundlePelican)
	}

	s := testState()
	s.progress = &inferyard.WorkspaceProgress{
		Bundles: []inferyard.BundleProgress{
			{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"},
			{Bundle: inferyard.DefaultBundlePelican, Phase: "candidate_missing"},
			{Bundle: inferyard.DefaultBundleOSOps, Phase: "candidate_missing"},
		},
	}
	s.selectedBundles = map[string]bool{
		inferyard.DefaultBundleCore:    false,
		inferyard.DefaultBundlePelican: false,
		inferyard.DefaultBundleOSOps:   true,
	}
	s.settings = core.SettingsResponse{Effective: core.EffectiveSettings{ReasoningMode: core.ReasoningModeOn}}
	if got := s.minReusableStandaloneContext("polystrata", core.ModelAsset{}, false); got != defaultBenchmarkContextSize {
		t.Fatalf("polystrata min context with zh-os-ops + reasoning on = %d, want %d", got, defaultBenchmarkContextSize)
	}
	s.settings.Effective.ReasoningMode = core.ReasoningModeOff
	if got := s.minReusableStandaloneContext("polystrata", core.ModelAsset{}, false); got != polystrataMinReusableContextSize {
		t.Fatalf("polystrata min context with zh-os-ops + reasoning off = %d, want %d", got, polystrataMinReusableContextSize)
	}
}

func TestRemoteBenchmarkUIIncludesOSOpsFromCatalog(t *testing.T) {
	s := seedHeadlessNodesState("benchmarks", true)
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }
	s.openRemoteNewBenchmark()

	var captured []string
	s.nodes.startCandidateBenchmarkFn = func(_ context.Context, _ string, req core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError) {
		captured = slices.Clone(req.Bundles)
		return core.RunTask{TaskId: "rem-os-ops-1", Kind: "run", State: "running", Bundle: ptr(req.Bundles[0])}, nil
	}

	tt := renderThemed(s.view, 1280, 1200)
	requireTexts(t, tt, inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps)
	if !slices.Equal(s.remoteSelectedBundleIDs(), []string{inferyard.DefaultBundleCore}) {
		t.Fatalf("default remote bundles = %v, want [%s]", s.remoteSelectedBundleIDs(), inferyard.DefaultBundleCore)
	}

	click(t, tt, inferyard.DefaultBundleOSOps)
	tt.Frame()
	if !slices.Equal(s.remoteSelectedBundleIDs(), []string{inferyard.DefaultBundleCore, inferyard.DefaultBundleOSOps}) {
		t.Fatalf("remote bundles after selecting zh-os-ops = %v", s.remoteSelectedBundleIDs())
	}

	click(t, tt, l10n.TR("dashboard.candidate.start"))
	drainNodeUpdates(t, updates, "remote zh-os-ops benchmark started", func() bool { return !s.busy && len(captured) > 0 })
	if !slices.Equal(captured, []string{inferyard.DefaultBundleCore, inferyard.DefaultBundleOSOps}) {
		t.Fatalf("captured remote benchmark bundles = %v, want [zh-core zh-os-ops]", captured)
	}
}
