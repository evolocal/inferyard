package pages

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func sampleCatalogURLsForGuidanceTest(t *testing.T) (hfOnlyURL, hasMirrorURL string) {
	t.Helper()
	for _, entry := range core.Catalog() {
		if entry.Kind != core.CatalogModel || entry.Format == "strata_pack" {
			continue
		}
		if !isHuggingFaceURL(entry.URL) {
			continue
		}
		if strings.TrimSpace(entry.MirrorURL) == "" && hfOnlyURL == "" {
			hfOnlyURL = entry.URL
		}
		if strings.TrimSpace(entry.MirrorURL) != "" && hasMirrorURL == "" {
			hasMirrorURL = entry.URL
		}
		if hfOnlyURL != "" && hasMirrorURL != "" {
			return hfOnlyURL, hasMirrorURL
		}
	}
	t.Fatalf("could not find both hfOnly (%q) and hasMirror (%q) catalog entries", hfOnlyURL, hasMirrorURL)
	return "", ""
}

func failedHFModelTask(id, sourceURL string) core.DownloadTask {
	return core.DownloadTask{
		TaskId:    id,
		Kind:      "model",
		State:     "failed",
		SourceUrl: sourceURL,
		Error: &core.ApiError{
			Code:    "cli_error",
			Details: map[string]any{"failure_cause": "network_timeout"},
		},
	}
}

func TestIsHuggingFaceURLRecognizesHFMirror(t *testing.T) {
	if !isHuggingFaceURL("https://huggingface.co/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected huggingface.co recognized")
	}
	if !isHuggingFaceURL("https://hf-mirror.com/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected hf-mirror.com recognized as Hugging Face URL")
	}
	if isHuggingFaceURL("https://modelscope.cn/models/org/repo/blob/master/demo.gguf") {
		t.Fatal("expected modelscope.cn not recognized as Hugging Face URL")
	}
}

func TestModelDownloadSourceGuidanceAccountsForActiveHFMirrorUI(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	hfOnlyURL, hasMirrorURL := sampleCatalogURLsForGuidanceTest(t)

	for _, tc := range []struct {
		name      string
		sourceURL string
	}{
		{name: "hf_only_catalog", sourceURL: hfOnlyURL},
		{name: "has_modelscope_mirror_catalog", sourceURL: hasMirrorURL},
		{name: "custom_hf_mirror_url", sourceURL: "https://hf-mirror.com/org/repo/blob/main/demo.gguf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := readyState("models")
			s.settings = core.SettingsResponse{
				Settings: core.UserSettings{
					UseHFMirror:   true,
					DownloadProxy: ptr("http://127.0.0.1:7890"),
				},
				Effective: core.EffectiveSettings{
					UseHFMirror:         true,
					EffectiveHFEndpoint: core.HFMirrorEndpoint,
					HFEndpointSource:    core.HFEndpointSourceMirrorSetting,
				},
			}
			task := failedHFModelTask("dl-"+tc.name, tc.sourceURL)
			tt := renderThemed(func(c *ui.Context) {
				s.modelDownloadSourceGuidance(c, task)
			}, 720, 240)
			settleFrames(tt)

			joined := strings.Join(tt.Texts(), "\n")
			if strings.TrimSpace(joined) == "" {
				t.Fatalf("expected non-empty guidance when HF mirror is active for %s", tc.name)
			}
			if !strings.Contains(joined, "Hugging Face Mirror") {
				t.Fatalf("expected active HF mirror guidance to reference Hugging Face Mirror, got: %q", joined)
			}
			if strings.Contains(joined, "Settings > Download Proxy") {
				t.Fatalf("active HF mirror guidance must not tell user to check Settings > Download Proxy, got: %q", joined)
			}
		})
	}
}

func TestIsEffectiveHFMirrorActive(t *testing.T) {
	cases := []struct {
		name     string
		settings core.SettingsResponse
		want     bool
	}{
		{
			name:     "default_off",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{HFEndpointSource: core.HFEndpointSourceDefault, EffectiveHFEndpoint: "https://huggingface.co"}},
			want:     false,
		},
		{
			name:     "settings_flag_on",
			settings: core.SettingsResponse{Settings: core.UserSettings{UseHFMirror: true}},
			want:     true,
		},
		{
			name:     "effective_flag_on",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{UseHFMirror: true}},
			want:     true,
		},
		{
			name:     "mirror_setting_source",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{HFEndpointSource: core.HFEndpointSourceMirrorSetting}},
			want:     true,
		},
		{
			name: "env_override_non_origin_mirror",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{
				HFEndpointSource:    core.HFEndpointSourceEnv,
				EffectiveHFEndpoint: "https://mirror.corp.example/hf",
			}},
			want: true,
		},
		{
			name: "env_override_origin_hf_co",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{
				HFEndpointSource:    core.HFEndpointSourceEnv,
				EffectiveHFEndpoint: "https://hf.co",
			}},
			want: false,
		},
		{
			name: "env_override_origin_subdomain",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{
				HFEndpointSource:    core.HFEndpointSourceEnv,
				EffectiveHFEndpoint: "https://cdn.huggingface.co.",
			}},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isEffectiveHFMirrorActive(tc.settings); got != tc.want {
				t.Fatalf("isEffectiveHFMirrorActive(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestModelDownloadSourceHintMirrorAndProxyModes(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	hfOnlyURL, hasMirrorURL := sampleCatalogURLsForGuidanceTest(t)
	hfOnlyMirrorURL := strings.Replace(hfOnlyURL, "https://huggingface.co/", "https://hf-mirror.com/", 1)
	hasMirrorHFMirrorURL := strings.Replace(hasMirrorURL, "https://huggingface.co/", "https://hf-mirror.com/", 1)
	generalHFURL := "https://huggingface.co/custom-org/custom-repo/blob/main/demo.gguf"
	generalHFMirrorURL := "https://hf-mirror.com/custom-org/custom-repo/blob/main/demo.gguf"

	for _, locale := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(locale, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(locale))

			// Active HF mirror returns mirror-specific hints regardless of DownloadProxy.
			for _, proxyConfigured := range []bool{false, true} {
				if got, want := modelDownloadSourceHint(failedHFModelTask("t1", hfOnlyURL), proxyConfigured, true), l10n.TR("downloads.model.hf_only_mirror_active_hint"); got != want {
					t.Fatalf("hfOnly mirror active (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t1m", hfOnlyMirrorURL), proxyConfigured, true), l10n.TR("downloads.model.hf_only_mirror_active_hint"); got != want {
					t.Fatalf("hfOnly hf-mirror.com URL (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t2", hasMirrorURL), proxyConfigured, true), l10n.TR("downloads.model.hf_mirror_active_ms_hint"); got != want {
					t.Fatalf("hasMirror mirror active (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t2m", hasMirrorHFMirrorURL), proxyConfigured, true), l10n.TR("downloads.model.hf_mirror_active_ms_hint"); got != want {
					t.Fatalf("hasMirror hf-mirror.com URL (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t3", generalHFURL), proxyConfigured, true), l10n.TR("downloads.model.hf_mirror_active_hint"); got != want {
					t.Fatalf("general HF mirror active (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t3m", generalHFMirrorURL), proxyConfigured, true), l10n.TR("downloads.model.hf_mirror_active_hint"); got != want {
					t.Fatalf("general hf-mirror.com URL active (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
			}

			// Inactive HF mirror preserves existing proxy hints untouched.
			if got, want := modelDownloadSourceHint(failedHFModelTask("p1", hfOnlyURL), true, false), l10n.TR("downloads.model.hf_only_proxy_hint.configured"); got != want {
				t.Fatalf("hfOnly proxy configured = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p2", hfOnlyURL), false, false), l10n.TR("downloads.model.hf_only_proxy_hint.unconfigured"); got != want {
				t.Fatalf("hfOnly proxy unconfigured = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p3", hasMirrorURL), false, false), l10n.TR("downloads.model.hf_mirror_hint"); got != want {
				t.Fatalf("hasMirror non-mirror = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p4", generalHFMirrorURL), true, false), l10n.TR("downloads.model.hf_proxy_hint.configured"); got != want {
				t.Fatalf("general hf-mirror.com non-mirror proxy configured = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p5", generalHFURL), false, false), l10n.TR("downloads.model.hf_proxy_hint.unconfigured"); got != want {
				t.Fatalf("general HF non-mirror proxy unconfigured = %q, want %q", got, want)
			}

			// Non-HF URLs and non-network failures return empty hint.
			if got := modelDownloadSourceHint(failedHFModelTask("ms", "https://modelscope.cn/models/org/repo/blob/master/demo.gguf"), false, true); got != "" {
				t.Fatalf("expected empty hint for ModelScope URL, got %q", got)
			}
			nonNet := failedHFModelTask("nonnet", generalHFURL)
			nonNet.Error = &core.ApiError{Code: "cli_error", Details: map[string]any{"failure_cause": "checksum_mismatch"}}
			if got := modelDownloadSourceHint(nonNet, false, true); got != "" {
				t.Fatalf("expected empty hint for non-network failure, got %q", got)
			}
		})
	}

	// Custom HF_ENDPOINT env host is also recognized as an HF URL.
	t.Setenv("HF_ENDPOINT", "https://mirror.corp.example:8443")
	if !isHuggingFaceURL("https://mirror.corp.example:8443/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected custom HF_ENDPOINT host recognized as Hugging Face URL")
	}
}
