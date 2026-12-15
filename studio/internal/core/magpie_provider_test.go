package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDetectMagpieProviderState(t *testing.T) {
	cases := []struct {
		name               string
		providersJSON      string
		gatewayBaseURL     string
		wantConfigured     bool
		wantEnabled        bool
		wantMatches        bool
		wantCurrentExposed bool
	}{
		{
			name:               "configured_enabled_exact_match_omitted_models",
			providersJSON:      `{"providers":[{"id":"inferyard","name":"InferYard","chat":"http://127.0.0.1:11435/v1/"}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     true,
			wantEnabled:        true,
			wantMatches:        true,
			wantCurrentExposed: true,
		},
		{
			name:               "configured_explicit_current_model",
			providersJSON:      `{"providers":[{"id":"inferyard","name":"InferYard","chat":"http://127.0.0.1:11435/v1","models":["current"]}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     true,
			wantEnabled:        true,
			wantMatches:        true,
			wantCurrentExposed: true,
		},
		{
			name:               "configured_empty_models_array_exposes_all",
			providersJSON:      `{"providers":[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1","models":[],"noModels":false}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     true,
			wantEnabled:        true,
			wantMatches:        true,
			wantCurrentExposed: true,
		},
		{
			name:               "configured_models_missing_current",
			providersJSON:      `{"providers":[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1","models":["qwen"]}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     true,
			wantEnabled:        true,
			wantMatches:        true,
			wantCurrentExposed: false,
		},
		{
			name:               "configured_no_models_true",
			providersJSON:      `{"providers":[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1","models":["current"],"noModels":true}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     true,
			wantEnabled:        true,
			wantMatches:        true,
			wantCurrentExposed: false,
		},
		{
			name:               "configured_top_level_array_without_v1",
			providersJSON:      `[{"id":"InferYard","chat":"http://127.0.0.1:11435","off":false}]`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     true,
			wantEnabled:        true,
			wantMatches:        true,
			wantCurrentExposed: true,
		},
		{
			name:               "configured_but_disabled",
			providersJSON:      `{"providers":[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1","off":true}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     true,
			wantEnabled:        false,
			wantMatches:        true,
			wantCurrentExposed: true,
		},
		{
			name:               "configured_port_mismatch",
			providersJSON:      `{"providers":[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1"}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11436/v1",
			wantConfigured:     true,
			wantEnabled:        true,
			wantMatches:        false,
			wantCurrentExposed: true,
		},
		{
			name:               "custom_id_with_gateway_url_not_matched",
			providersJSON:      `{"providers":[{"id":"local-gw","chat":"http://127.0.0.1:11436/v1"}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11436/v1",
			wantConfigured:     false,
			wantEnabled:        false,
			wantMatches:        false,
			wantCurrentExposed: false,
		},
		{
			name:               "other_providers_only",
			providersJSON:      `{"providers":[{"id":"openai","chat":"https://api.openai.com/v1"}]}`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     false,
			wantEnabled:        false,
			wantMatches:        false,
			wantCurrentExposed: false,
		},
		{
			name:               "corrupt_providers_json",
			providersJSON:      `{not-json`,
			gatewayBaseURL:     "http://127.0.0.1:11435/v1",
			wantConfigured:     false,
			wantEnabled:        false,
			wantMatches:        false,
			wantCurrentExposed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			providersPath := filepath.Join(home, ".config", "magpie", "providers.json")
			if err := os.MkdirAll(filepath.Dir(providersPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(providersPath, []byte(tc.providersJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			deps := offlineMagpieDeps(t, home)
			deps.gatewayBaseURL = tc.gatewayBaseURL
			got := detectMagpieWithDeps(context.Background(), deps)
			if got.ProviderConfigured != tc.wantConfigured ||
				got.ProviderEnabled != tc.wantEnabled ||
				got.ProviderURLMatches != tc.wantMatches ||
				got.ProviderCurrentExposed != tc.wantCurrentExposed {
				t.Fatalf("unexpected provider state: got configured=%v enabled=%v matches=%v current=%v, want configured=%v enabled=%v matches=%v current=%v",
					got.ProviderConfigured, got.ProviderEnabled, got.ProviderURLMatches, got.ProviderCurrentExposed,
					tc.wantConfigured, tc.wantEnabled, tc.wantMatches, tc.wantCurrentExposed)
			}
			wantCLI := MagpieCLICommand(tc.gatewayBaseURL)
			if got.CLICommand != wantCLI {
				t.Fatalf("unexpected CLICommand: got %q, want %q", got.CLICommand, wantCLI)
			}
		})
	}
}

func TestDetectMagpieGatewayError(t *testing.T) {
	t.Run("deps_gateway_error_clears_links_and_match", func(t *testing.T) {
		home := t.TempDir()
		providersPath := filepath.Join(home, ".config", "magpie", "providers.json")
		if err := os.MkdirAll(filepath.Dir(providersPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(providersPath, []byte(`{"providers":[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1","models":["current"]}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		deps := offlineMagpieDeps(t, home)
		deps.gatewayError = "ports 11435-11445 unavailable"

		got := detectMagpieWithDeps(context.Background(), deps)
		if got.GatewayError != "ports 11435-11445 unavailable" {
			t.Fatalf("expected GatewayError set, got %+v", got)
		}
		if got.GatewayBaseURL != "" || got.GatewayRunning || got.ImportDeepLink != "" || got.CLICommand != "" || got.ProviderURLMatches {
			t.Fatalf("expected gateway error to clear baseURL/links/match, got %+v", got)
		}
	})

	t.Run("service_recorded_error_propagates_to_detect_magpie", func(t *testing.T) {
		svc, _ := newGatewayTestService(t)
		svc.RecordLocalGatewayError(errors.New("ports 11435-11445 unavailable"))

		got := svc.DetectMagpie(context.Background())
		if got.GatewayError != "ports 11435-11445 unavailable" || got.GatewayRunning || got.GatewayBaseURL != "" || got.ImportDeepLink != "" || got.CLICommand != "" || got.ProviderURLMatches {
			t.Fatalf("expected Service.DetectMagpie to surface recorded gateway error, got %+v", got)
		}
	})
}

func TestServiceDetectMagpieUsesLiveGatewayURL(t *testing.T) {
	svc, _ := newGatewayTestService(t)
	gw := startTestLocalGateway(t, svc)

	got := svc.DetectMagpie(context.Background())
	if !got.GatewayRunning || got.GatewayBaseURL != gw.BaseURL() {
		t.Fatalf("expected DetectMagpie to reflect live gateway %q, got %+v", gw.BaseURL(), got)
	}
	if got.ImportDeepLink != MagpieImportDeepLink(gw.BaseURL()) {
		t.Fatalf("expected ImportDeepLink for live gateway, got %q", got.ImportDeepLink)
	}
}
