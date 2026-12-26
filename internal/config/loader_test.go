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

	badCtx := deepCopyMap(base)
	badCtx["generation"].(map[string]any)["max_tokens"] = int64(8192)
	if err := ValidateRuntimeConfig(badCtx); err == nil {
		t.Fatal("expected error when max_tokens > context_size")
	}

	for _, badArg := range []string{
		"--api-key", "sk-secret123", "--proxy=http://u:p@127.0.0.1:8080",
		"sb_publishable_12345678", "--k=sb_secret_12345678", "tskey-auth-12345678",
		"AKIAIOSFODNN7EXAMPLE", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig12345", "Bearer mytok",
	} {
		badCred := deepCopyMap(base)
		badCred["engine"].(map[string]any)["startup_args"] = []any{badArg}
		if err := ValidateRuntimeConfig(badCred); err == nil {
			t.Fatalf("expected credential rejection for %q", badArg)
		}
	}
	for _, badEnv := range []string{
		"sb_publishable_12345678", "sb_secret_12345678", "tskey-auth-12345678",
		"AKIAIOSFODNN7EXAMPLE", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig12345",
	} {
		if err := validateEnvMap(map[string]any{"SAFE_KEY": badEnv}); err == nil {
			t.Fatalf("expected validateEnvMap rejection for %q", badEnv)
		}
	}
	if err := validateEnvMap(map[string]any{"SAFE_B64": "eyJhbGciOiJIUzI1NiJ9"}); err != nil {
		t.Fatalf("validateEnvMap rejected plain base64: %v", err)
	}

	badInt := deepCopyMap(base)
	badInt["conditions"].(map[string]any)["context_size"] = float64(4096)
	if err := ValidateRuntimeConfig(badInt); err == nil {
		t.Fatal("expected strict integer error for float64 context_size")
	}

	badVer := deepCopyMap(base)
	badVer["schema_version"] = int64(2)
	var ufe *evidence.UnsupportedFormatError
	if err := ValidateRuntimeConfig(badVer); !errors.As(err, &ufe) {
		t.Fatalf("schema_version=2 err = %v, want UnsupportedFormatError", err)
	}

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
