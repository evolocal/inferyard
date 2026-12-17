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
		want     hfMirrorMode
	}{
		{
			name:     "default_off",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{HFEndpointSource: core.HFEndpointSourceDefault, EffectiveHFEndpoint: "https://huggingface.co"}},
			want:     hfMirrorOff,
		},
		{
			name:     "settings_flag_on",
			settings: core.SettingsResponse{Settings: core.UserSettings{UseHFMirror: true}},
			want:     hfMirrorBySetting,
		},
		{
			name:     "effective_flag_on",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{UseHFMirror: true}},
			want:     hfMirrorBySetting,
		},
		{
			name:     "mirror_setting_source",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{HFEndpointSource: core.HFEndpointSourceMirrorSetting}},
			want:     hfMirrorBySetting,
		},
		{
			name: "env_override_non_origin_mirror",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{
				HFEndpointSource:    core.HFEndpointSourceEnv,
				EffectiveHFEndpoint: "https://mirror.corp.example/hf",
			}},
			want: hfMirrorByEnv,
		},
		{
			name: "env_override_hf_mirror_com",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{
				HFEndpointSource:    core.HFEndpointSourceEnv,
				EffectiveHFEndpoint: "https://hf-mirror.com",
			}},
			want: hfMirrorByEnv,
		},
		{
			name: "env_override_origin_hf_co",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{
				HFEndpointSource:    core.HFEndpointSourceEnv,
				EffectiveHFEndpoint: "https://hf.co",
			}},
			want: hfMirrorOff,
		},
		{
			name: "env_override_origin_subdomain",
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{
				HFEndpointSource:    core.HFEndpointSourceEnv,
				EffectiveHFEndpoint: "https://cdn.huggingface.co.",
			}},
			want: hfMirrorOff,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := effectiveHFMirrorMode(tc.settings); got != tc.want {
				t.Fatalf("effectiveHFMirrorMode(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestIsHFMirrorURL(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	if isHFMirrorURL("https://huggingface.co/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected huggingface.co not treated as HF mirror URL")
	}
	if isHFMirrorURL("https://hf.co/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected hf.co not treated as HF mirror URL")
	}
	if isHFMirrorURL("https://modelscope.cn/models/org/repo/blob/master/demo.gguf") {
		t.Fatal("expected modelscope.cn not treated as HF mirror URL")
	}
	if !isHFMirrorURL("https://hf-mirror.com/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected hf-mirror.com treated as HF mirror URL")
	}
	t.Setenv("HF_ENDPOINT", "https://mirror.corp.example:8443")
	if !isHFMirrorURL("https://mirror.corp.example:8443/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected custom non-origin HF_ENDPOINT URL treated as HF mirror URL")
	}
	t.Setenv("HF_ENDPOINT", "https://huggingface.co")
	if isHFMirrorURL("https://huggingface.co/org/repo/blob/main/demo.gguf") {
		t.Fatal("expected origin HF_ENDPOINT URL not treated as HF mirror URL")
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

			// Active HF mirror via Settings returns mirror-setting hints regardless of DownloadProxy.
			for _, proxyConfigured := range []bool{false, true} {
				if got, want := modelDownloadSourceHint(failedHFModelTask("t1", hfOnlyURL), proxyConfigured, hfMirrorBySetting), l10n.TR("downloads.model.hf_only_mirror_active_hint"); got != want {
					t.Fatalf("hfOnly mirror setting (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t1m", hfOnlyMirrorURL), proxyConfigured, hfMirrorBySetting), l10n.TR("downloads.model.hf_only_mirror_active_hint"); got != want {
					t.Fatalf("hfOnly hf-mirror.com URL setting (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t2", hasMirrorURL), proxyConfigured, hfMirrorBySetting), l10n.TR("downloads.model.hf_mirror_active_ms_hint"); got != want {
					t.Fatalf("hasMirror mirror setting (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t2m", hasMirrorHFMirrorURL), proxyConfigured, hfMirrorBySetting), l10n.TR("downloads.model.hf_mirror_active_ms_hint"); got != want {
					t.Fatalf("hasMirror hf-mirror.com URL setting (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t3", generalHFURL), proxyConfigured, hfMirrorBySetting), l10n.TR("downloads.model.hf_mirror_active_hint"); got != want {
					t.Fatalf("general HF mirror setting (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("t3m", generalHFMirrorURL), proxyConfigured, hfMirrorBySetting), l10n.TR("downloads.model.hf_mirror_active_hint"); got != want {
					t.Fatalf("general hf-mirror.com URL setting (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}

				// Active HF mirror via HF_ENDPOINT env returns env-specific hints regardless of DownloadProxy.
				if got, want := modelDownloadSourceHint(failedHFModelTask("e1", hfOnlyURL), proxyConfigured, hfMirrorByEnv), l10n.TR("downloads.model.hf_only_mirror_env_hint"); got != want {
					t.Fatalf("hfOnly mirror env (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("e2", hasMirrorURL), proxyConfigured, hfMirrorByEnv), l10n.TR("downloads.model.hf_mirror_env_ms_hint"); got != want {
					t.Fatalf("hasMirror mirror env (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
				if got, want := modelDownloadSourceHint(failedHFModelTask("e3", generalHFURL), proxyConfigured, hfMirrorByEnv), l10n.TR("downloads.model.hf_mirror_env_hint"); got != want {
					t.Fatalf("general HF mirror env (proxy=%v) = %q, want %q", proxyConfigured, got, want)
				}
			}

			// Inactive HF mirror preserves existing proxy hints untouched.
			if got, want := modelDownloadSourceHint(failedHFModelTask("p1", hfOnlyURL), true, hfMirrorOff), l10n.TR("downloads.model.hf_only_proxy_hint.configured"); got != want {
				t.Fatalf("hfOnly proxy configured = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p2", hfOnlyURL), false, hfMirrorOff), l10n.TR("downloads.model.hf_only_proxy_hint.unconfigured"); got != want {
				t.Fatalf("hfOnly proxy unconfigured = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p3", hasMirrorURL), false, hfMirrorOff), l10n.TR("downloads.model.hf_mirror_hint"); got != want {
				t.Fatalf("hasMirror non-mirror = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p4", generalHFMirrorURL), true, hfMirrorOff), l10n.TR("downloads.model.hf_proxy_hint.configured"); got != want {
				t.Fatalf("general hf-mirror.com non-mirror proxy configured = %q, want %q", got, want)
			}
			if got, want := modelDownloadSourceHint(failedHFModelTask("p5", generalHFURL), false, hfMirrorOff), l10n.TR("downloads.model.hf_proxy_hint.unconfigured"); got != want {
				t.Fatalf("general HF non-mirror proxy unconfigured = %q, want %q", got, want)
			}

			// Non-HF URLs and non-network failures return empty hint.
			if got := modelDownloadSourceHint(failedHFModelTask("ms", "https://modelscope.cn/models/org/repo/blob/master/demo.gguf"), false, hfMirrorBySetting); got != "" {
				t.Fatalf("expected empty hint for ModelScope URL, got %q", got)
			}
			nonNet := failedHFModelTask("nonnet", generalHFURL)
			nonNet.Error = &core.ApiError{Code: "cli_error", Details: map[string]any{"failure_cause": "checksum_mismatch"}}
			if got := modelDownloadSourceHint(nonNet, false, hfMirrorBySetting); got != "" {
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

func TestDownloadTaskCardConnectionErrorActiveHFMirrorUI(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	hfOnlyURL, hasMirrorURL := sampleCatalogURLsForGuidanceTest(t)

	for _, locale := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(locale, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(locale))
			wantStage := l10n.TR("downloads.failure_stage.download_open")

			t.Run("mirror_setting_active", func(t *testing.T) {
				for _, tc := range []struct {
					name      string
					sourceURL string
					apiErr    *core.ApiError
				}{
					{
						name:      "failure_cause_connection_error",
						sourceURL: hfOnlyURL,
						apiErr: &core.ApiError{
							Code: "cli_error",
							Details: map[string]any{
								"failure_stage": "download_open",
								"failure_cause": "connection_error",
							},
						},
					},
					{
						name:      "code_connection_error",
						sourceURL: hasMirrorURL,
						apiErr: &core.ApiError{
							Code: "connection_error",
							Details: map[string]any{
								"failure_stage": "download_open",
							},
						},
					},
					{
						name:      "cli_blocked_limitation_connection_error",
						sourceURL: hfOnlyURL,
						apiErr: &core.ApiError{
							Code:        "cli_blocked",
							Limitations: []string{"connection_error"},
							Details: map[string]any{
								"failure_stage": "download_open",
							},
						},
					},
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
						task := core.DownloadTask{
							TaskId:      "dl-card-setting-" + tc.name,
							Kind:        "model",
							State:       "failed",
							DisplayName: "Demo HF Model",
							SourceUrl:   tc.sourceURL,
							Error:       tc.apiErr,
						}
						tt := renderThemed(func(c *ui.Context) {
							s.downloadTaskCard(c, task)
						}, 760, 420)
						settleFrames(tt)

						joined := strings.Join(tt.Texts(), "\n")
						for _, forbidden := range []string{"proxy settings", "Settings > Download Proxy", "代理配置"} {
							if strings.Contains(joined, forbidden) {
								t.Fatalf("active mirror_setting card must not contain %q, got:\n%s", forbidden, joined)
							}
						}
						if !strings.Contains(joined, wantStage) {
							t.Fatalf("expected failure stage %q preserved, got:\n%s", wantStage, joined)
						}
						if !strings.Contains(joined, l10n.TR("downloads.error.connection_error_direct")) {
							t.Fatalf("expected direct connection error line in mirror_setting card, got:\n%s", joined)
						}
						wantDisable := "disable Hugging Face Mirror"
						if locale == l10n.LanguageZhHans {
							wantDisable = "关闭「Hugging Face 镜像」"
						}
						if !strings.Contains(joined, wantDisable) {
							t.Fatalf("expected mirror_setting card to mention %q, got:\n%s", wantDisable, joined)
						}
					})
				}
			})

			t.Run("hf_endpoint_env_active", func(t *testing.T) {
				s := readyState("models")
				s.settings = core.SettingsResponse{
					Settings: core.UserSettings{
						UseHFMirror:   false,
						DownloadProxy: ptr("http://127.0.0.1:7890"),
					},
					Effective: core.EffectiveSettings{
						UseHFMirror:         false,
						EffectiveHFEndpoint: "https://mirror.corp.example/hf",
						HFEndpointSource:    core.HFEndpointSourceEnv,
					},
				}
				task := core.DownloadTask{
					TaskId:      "dl-card-env",
					Kind:        "model",
					State:       "failed",
					DisplayName: "Demo HF Model",
					SourceUrl:   hfOnlyURL,
					Error: &core.ApiError{
						Code: "cli_error",
						Details: map[string]any{
							"failure_stage": "download_open",
							"failure_cause": "connection_error",
						},
					},
				}
				tt := renderThemed(func(c *ui.Context) {
					s.downloadTaskCard(c, task)
				}, 760, 420)
				settleFrames(tt)

				joined := strings.Join(tt.Texts(), "\n")
				for _, forbidden := range []string{
					"proxy settings", "Settings > Download Proxy", "代理配置",
					"disable Hugging Face Mirror", "关闭「Hugging Face 镜像」",
				} {
					if strings.Contains(joined, forbidden) {
						t.Fatalf("HF_ENDPOINT env card must not contain %q, got:\n%s", forbidden, joined)
					}
				}
				if !strings.Contains(joined, wantStage) {
					t.Fatalf("expected failure stage %q preserved, got:\n%s", wantStage, joined)
				}
				if !strings.Contains(joined, l10n.TR("downloads.error.connection_error_direct")) {
					t.Fatalf("expected direct connection error line in HF_ENDPOINT env card, got:\n%s", joined)
				}
				if !strings.Contains(joined, "HF_ENDPOINT") {
					t.Fatalf("expected HF_ENDPOINT env card to mention HF_ENDPOINT, got:\n%s", joined)
				}
			})

			t.Run("control_mirror_off_preserves_proxy_error_and_hint", func(t *testing.T) {
				s := readyState("models")
				s.settings = core.SettingsResponse{
					Effective: core.EffectiveSettings{
						HFEndpointSource:    core.HFEndpointSourceDefault,
						EffectiveHFEndpoint: "https://huggingface.co",
					},
				}
				task := core.DownloadTask{
					TaskId:      "dl-card-off",
					Kind:        "model",
					State:       "failed",
					DisplayName: "Demo HF Model",
					SourceUrl:   hfOnlyURL,
					Error: &core.ApiError{
						Code: "cli_error",
						Details: map[string]any{
							"failure_stage": "download_open",
							"failure_cause": "connection_error",
						},
					},
				}
				tt := renderThemed(func(c *ui.Context) {
					s.downloadTaskCard(c, task)
				}, 760, 420)
				settleFrames(tt)

				joined := strings.Join(tt.Texts(), "\n")
				if !strings.Contains(joined, l10n.TR("err.connection_error")) {
					t.Fatalf("expected non-mirror card to preserve err.connection_error, got:\n%s", joined)
				}
				if !strings.Contains(joined, l10n.TR("downloads.model.hf_only_proxy_hint.unconfigured")) {
					t.Fatalf("expected non-mirror card to preserve proxy guidance, got:\n%s", joined)
				}
			})
		})
	}
}

func TestRenderRemoteDownloadRowConnectionErrorHFMirrorUI(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	hfOnlyURL, _ := sampleCatalogURLsForGuidanceTest(t)
	hfOnlyMirrorURL := strings.Replace(hfOnlyURL, "https://huggingface.co/", "https://hf-mirror.com/", 1)
	node := core.NodeSnapshot{
		Record: core.NodeRecord{NodeID: "node-remote-1", DisplayName: "Remote GPU"},
		Online: true,
	}

	for _, locale := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run(locale, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(locale))

			mirrorSettingOn := core.SettingsResponse{
				Settings: core.UserSettings{UseHFMirror: true},
				Effective: core.EffectiveSettings{
					UseHFMirror:         true,
					EffectiveHFEndpoint: core.HFMirrorEndpoint,
					HFEndpointSource:    core.HFEndpointSourceMirrorSetting,
				},
			}
			mirrorCases := []struct {
				name      string
				sourceURL string
				settings  core.SettingsResponse
				apiErr    *core.ApiError
			}{
				{
					name:      "hf_mirror_url_with_mirror_setting_on",
					sourceURL: hfOnlyMirrorURL,
					settings:  mirrorSettingOn,
					apiErr: &core.ApiError{
						Code:    "model_download_failed",
						Message: "model_download_failed",
						Details: map[string]any{
							"failure_stage": "download_open",
							"failure_cause": "connection_error",
						},
					},
				},
				{
					name:      "canonical_hf_url_with_mirror_setting_on",
					sourceURL: hfOnlyURL,
					settings:  mirrorSettingOn,
					apiErr: &core.ApiError{
						Code: "connection_error",
					},
				},
				{
					name:      "cli_blocked_limitation_connection_error_with_mirror_setting",
					sourceURL: hfOnlyURL,
					settings:  mirrorSettingOn,
					apiErr: &core.ApiError{
						Code:        "cli_blocked",
						Limitations: []string{"connection_error"},
						Details:     map[string]any{"failure_cause": "connection_error"},
					},
				},
			}

			for _, tc := range mirrorCases {
				t.Run(tc.name, func(t *testing.T) {
					s := readyState("nodes")
					s.settings = tc.settings
					dl := core.RemoteDownloadTask{
						TaskID:    "remote-" + tc.name,
						Kind:      "model",
						Title:     "HF Only Model",
						Source:    core.DownloadSourceHuggingFace,
						SourceURL: tc.sourceURL,
						State:     "failed",
						Error:     tc.apiErr,
					}
					tt := renderThemed(func(c *ui.Context) {
						s.renderRemoteDownloadRow(c, node, dl)
					}, 760, 320)
					settleFrames(tt)

					joined := strings.Join(tt.Texts(), "\n")
					lower := strings.ToLower(joined)
					if strings.Contains(lower, "proxy") || strings.Contains(joined, "代理") {
						t.Fatalf("remote mirror row must not contain proxy wording, got:\n%s", joined)
					}
					if !strings.Contains(joined, l10n.TR("downloads.error.connection_error_direct")) {
						t.Fatalf("expected direct connection error line in remote mirror row, got:\n%s", joined)
					}
					if !strings.Contains(joined, l10n.TR("downloads.model.hf_only_remote_mirror_hint")) {
						t.Fatalf("expected HF-only mirror connectivity hint in remote mirror row, got:\n%s", joined)
					}
				})
			}

			proxyPreservedCases := []struct {
				name      string
				sourceURL string
				settings  core.SettingsResponse
			}{
				{
					name:      "canonical_hf_without_mirror_preserves_proxy_hint",
					sourceURL: hfOnlyURL,
					settings: core.SettingsResponse{
						Effective: core.EffectiveSettings{
							HFEndpointSource:    core.HFEndpointSourceDefault,
							EffectiveHFEndpoint: "https://huggingface.co",
						},
					},
				},
				{
					name:      "local_hf_endpoint_env_with_switch_off_preserves_proxy_hint",
					sourceURL: hfOnlyURL,
					settings: core.SettingsResponse{
						Settings: core.UserSettings{UseHFMirror: false},
						Effective: core.EffectiveSettings{
							UseHFMirror:         false,
							HFEndpointSource:    core.HFEndpointSourceEnv,
							EffectiveHFEndpoint: "https://hf-mirror.com",
						},
					},
				},
				{
					name:      "hf_mirror_url_with_switch_off_preserves_proxy_hint",
					sourceURL: hfOnlyMirrorURL,
					settings: core.SettingsResponse{
						Settings: core.UserSettings{UseHFMirror: false},
						Effective: core.EffectiveSettings{
							UseHFMirror:         false,
							HFEndpointSource:    core.HFEndpointSourceDefault,
							EffectiveHFEndpoint: "https://huggingface.co",
						},
					},
				},
			}

			for _, tc := range proxyPreservedCases {
				t.Run(tc.name, func(t *testing.T) {
					s := readyState("nodes")
					s.settings = tc.settings
					dl := core.RemoteDownloadTask{
						TaskID:    "remote-" + tc.name,
						Kind:      "model",
						Title:     "HF Only Model",
						Source:    core.DownloadSourceHuggingFace,
						SourceURL: tc.sourceURL,
						State:     "failed",
						Error: &core.ApiError{
							Code:    "model_download_failed",
							Message: "model_download_failed",
							Details: map[string]any{
								"failure_stage": "download_open",
								"failure_cause": "connection_error",
							},
						},
					}
					tt := renderThemed(func(c *ui.Context) {
						s.renderRemoteDownloadRow(c, node, dl)
					}, 760, 320)
					settleFrames(tt)

					joined := strings.Join(tt.Texts(), "\n")
					if !strings.Contains(joined, l10n.TR("err.connection_error")) {
						t.Fatalf("expected non-mirror remote row to preserve err.connection_error, got:\n%s", joined)
					}
					if !strings.Contains(joined, l10n.TR("downloads.model.hf_only_remote_hint")) {
						t.Fatalf("expected non-mirror remote row to include downloads.model.hf_only_remote_hint, got:\n%s", joined)
					}
					if strings.Contains(joined, l10n.TR("downloads.error.connection_error_direct")) {
						t.Fatalf("non-mirror remote row must not include downloads.error.connection_error_direct, got:\n%s", joined)
					}
					if strings.Contains(joined, l10n.TR("downloads.model.hf_only_remote_mirror_hint")) {
						t.Fatalf("non-mirror remote row must not include downloads.model.hf_only_remote_mirror_hint, got:\n%s", joined)
					}
				})
			}
		})
	}
}
