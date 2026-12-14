package config

import (
	"errors"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func TestValidateEndpointRejectsUnsafeWithoutEchoingSecret(t *testing.T) {
	badURLs := []string{
		"http://example.com",
		"http://192.168.1.1",
		"file:///tmp/a",
		"http://127.0.0.1:0",
		"http://user:fixture-secret-7f39@localhost",
		"http://localhost?api_key=fixture-secret-7f39",
		"http://localhost/#anything",
		"http://localhost/v1",
		"http://localhost:invalid",
		"http://localhοst",
		"http://localhost\n",
		"http://[::ffff:192.168.1.1]",
		"http://[::ffff:10.0.0.1]:8080",
		"http://127.0.0.1:70000",
	}
	for _, u := range badURLs {
		err := ValidateEndpoint(u)
		var ce *evidence.ContractError
		if !errors.As(err, &ce) {
			t.Fatalf("ValidateEndpoint(%q) = %v, want ContractError", u, err)
		}
		if strings.Contains(err.Error(), "fixture-secret-7f39") {
			t.Fatalf("ValidateEndpoint(%q) leaked secret in error: %s", u, err)
		}
	}
	goodURLs := []string{
		"http://127.0.0.1:8080",
		"https://127.0.0.1:8443/",
		"http://localhost:8080",
		"http://LOCALHOST:8080",
		"HTTP://LocalHost:8080/",
		"http://[::1]:8080",
		"http://[::ffff:127.0.0.1]:8080",
		"http://127.0.0.2",
	}
	for _, u := range goodURLs {
		if err := ValidateEndpoint(u); err != nil {
			t.Fatalf("ValidateEndpoint(%q) unexpected error: %v", u, err)
		}
	}
}

func TestValidateRuntimeConfigRejections(t *testing.T) {
	fixture := validFixturePath(t)
	base, err := LoadConfig(fixture)
	if err != nil {
		t.Fatal(err)
	}

	// max_tokens > context_size
	badCtx := deepCopyMap(base)
	badCtx["generation"].(map[string]any)["max_tokens"] = int64(8192)
	if err := ValidateRuntimeConfig(badCtx); err == nil {
		t.Fatal("expected error when max_tokens > context_size")
	}

	// credential flag in startup_args
	for _, badArg := range []string{"--api-key", "sk-secret123", "--proxy=http://u:p@127.0.0.1:8080"} {
		badCred := deepCopyMap(base)
		badCred["engine"].(map[string]any)["startup_args"] = []any{badArg}
		if err := ValidateRuntimeConfig(badCred); err == nil {
			t.Fatalf("expected credential rejection for %q", badArg)
		}
	}

	// float where integer required (context_size = 4096.0)
	badInt := deepCopyMap(base)
	badInt["conditions"].(map[string]any)["context_size"] = float64(4096)
	if err := ValidateRuntimeConfig(badInt); err == nil {
		t.Fatal("expected strict integer error for float64 context_size")
	}

	// schema_version = 2 raises UnsupportedFormatError
	badVer := deepCopyMap(base)
	badVer["schema_version"] = int64(2)
	var ufe *evidence.UnsupportedFormatError
	if err := ValidateRuntimeConfig(badVer); !errors.As(err, &ufe) {
		t.Fatalf("schema_version=2 err = %v, want UnsupportedFormatError", err)
	}

	// macos_power_policy inconsistency
	badPP := deepCopyMap(base)
	badPP["conditions"].(map[string]any)["macos_power_policy"] = map[string]any{
		"source":               "macos.iokit.power-policy.v1",
		"ac_online":            true,
		"low_power_mode":       int64(0),
		"power_mode":           int64(1),
		"power_mode_supported": false,
	}
	if err := ValidateRuntimeConfig(badPP); err == nil {
		t.Fatal("expected error for inconsistent macos_power_policy")
	}
	goodPP := deepCopyMap(base)
	goodPP["conditions"].(map[string]any)["macos_power_policy"] = map[string]any{
		"source":               "macos.iokit.power-policy.v1",
		"ac_online":            true,
		"low_power_mode":       int64(0),
		"power_mode":           "unsupported",
		"power_mode_supported": false,
	}
	if err := ValidateRuntimeConfig(goodPP); err != nil {
		t.Fatalf("valid macos_power_policy failed: %v", err)
	}
}
