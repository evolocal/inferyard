package pages

import "inferyard/studio/internal/core"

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

func guidanceMirrorSettings(proxy string) core.SettingsResponse {
	var proxyPtr *string
	if proxy != "" {
		proxyPtr = ptr(proxy)
	}
	return core.SettingsResponse{
		Settings: core.UserSettings{
			UseHFMirror:   ptr(true),
			DownloadProxy: proxyPtr,
		},
		Effective: core.EffectiveSettings{
			UseHFMirror:         true,
			EffectiveHFEndpoint: core.HFMirrorEndpoint,
			HFEndpointSource:    core.HFEndpointSourceMirrorSetting,
		},
	}
}

func guidanceEnvMirrorSettings(proxy, endpoint string) core.SettingsResponse {
	var proxyPtr *string
	if proxy != "" {
		proxyPtr = ptr(proxy)
	}
	return core.SettingsResponse{
		Settings: core.UserSettings{
			DownloadProxy: proxyPtr,
		},
		Effective: core.EffectiveSettings{
			UseHFMirror:         false,
			EffectiveHFEndpoint: endpoint,
			HFEndpointSource:    core.HFEndpointSourceEnv,
		},
	}
}

func guidanceDefaultHFSettings() core.SettingsResponse {
	return core.SettingsResponse{
		Settings: core.UserSettings{UseHFMirror: ptr(false)},
		Effective: core.EffectiveSettings{
			HFEndpointSource:    core.HFEndpointSourceOfficialSetting,
			EffectiveHFEndpoint: "https://huggingface.co",
		},
	}
}

func downloadOpenConnErr(code string) *core.ApiError {
	apiErr := &core.ApiError{
		Code: code,
		Details: map[string]any{
			"failure_stage": "download_open",
			"failure_cause": "connection_error",
		},
	}
	if code == "model_download_failed" {
		apiErr.Message = "model_download_failed"
	}
	return apiErr
}

func failedCardModelTask(id, sourceURL string, apiErr *core.ApiError) core.DownloadTask {
	return core.DownloadTask{
		TaskId:      id,
		Kind:        "model",
		State:       "failed",
		DisplayName: "Demo HF Model",
		SourceUrl:   sourceURL,
		Error:       apiErr,
	}
}

func failedRemoteHFDownloadTask(name, sourceURL string, apiErr *core.ApiError) core.RemoteDownloadTask {
	return core.RemoteDownloadTask{
		TaskID:    "remote-" + name,
		Kind:      "model",
		Title:     "HF Only Model",
		Source:    core.DownloadSourceHuggingFace,
		SourceURL: sourceURL,
		State:     "failed",
		Error:     apiErr,
	}
}

type effectiveHFMirrorCase struct {
	name     string
	settings core.SettingsResponse
	want     hfMirrorMode
}

func effectiveHFMirrorTestCases() []effectiveHFMirrorCase {
	return []effectiveHFMirrorCase{
		{name: "default_off", settings: guidanceDefaultHFSettings(), want: hfMirrorOff},
		{
			name:     "settings_flag_on",
			settings: core.SettingsResponse{Settings: core.UserSettings{UseHFMirror: ptr(true)}},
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
}

type downloadCardMirrorCase struct {
	name      string
	sourceURL string
	apiErr    *core.ApiError
}

func downloadCardMirrorTestCases(hfOnlyURL, hasMirrorURL string) []downloadCardMirrorCase {
	return []downloadCardMirrorCase{
		{
			name:      "failure_cause_connection_error",
			sourceURL: hfOnlyURL,
			apiErr:    downloadOpenConnErr("cli_error"),
		},
		{
			name:      "code_connection_error",
			sourceURL: hasMirrorURL,
			apiErr: &core.ApiError{
				Code:    "connection_error",
				Details: map[string]any{"failure_stage": "download_open"},
			},
		},
		{
			name:      "cli_blocked_limitation_connection_error",
			sourceURL: hfOnlyURL,
			apiErr: &core.ApiError{
				Code:        "cli_blocked",
				Limitations: []string{"connection_error"},
				Details:     map[string]any{"failure_stage": "download_open"},
			},
		},
	}
}

type remoteRowMirrorCase struct {
	name      string
	sourceURL string
	settings  core.SettingsResponse
	apiErr    *core.ApiError
}

func remoteRowMirrorTestCases(hfOnlyURL, hfOnlyMirrorURL string) []remoteRowMirrorCase {
	mirrorSettingOn := guidanceMirrorSettings("")
	return []remoteRowMirrorCase{
		{
			name:      "hf_mirror_url_with_mirror_setting_on",
			sourceURL: hfOnlyMirrorURL,
			settings:  mirrorSettingOn,
			apiErr:    downloadOpenConnErr("model_download_failed"),
		},
		{
			name:      "canonical_hf_url_with_mirror_setting_on",
			sourceURL: hfOnlyURL,
			settings:  mirrorSettingOn,
			apiErr:    &core.ApiError{Code: "connection_error"},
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
}

type remoteRowProxyPreservedCase struct {
	name      string
	sourceURL string
	settings  core.SettingsResponse
}

func remoteRowProxyPreservedTestCases(hfOnlyURL, hfOnlyMirrorURL string) []remoteRowProxyPreservedCase {
	return []remoteRowProxyPreservedCase{
		{
			name:      "canonical_hf_without_mirror_preserves_proxy_hint",
			sourceURL: hfOnlyURL,
			settings:  guidanceDefaultHFSettings(),
		},
		{
			name:      "local_hf_endpoint_env_with_switch_off_preserves_proxy_hint",
			sourceURL: hfOnlyURL,
			settings:  guidanceEnvMirrorSettings("", "https://hf-mirror.com"),
		},
		{
			name:      "hf_mirror_url_with_switch_off_preserves_proxy_hint",
			sourceURL: hfOnlyMirrorURL,
			settings: core.SettingsResponse{
				Settings: core.UserSettings{UseHFMirror: ptr(false)},
				Effective: core.EffectiveSettings{
					UseHFMirror:         false,
					HFEndpointSource:    core.HFEndpointSourceOfficialSetting,
					EffectiveHFEndpoint: "https://huggingface.co",
				},
			},
		},
	}
}
