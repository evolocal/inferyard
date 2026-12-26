package clientconnect

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/toml"
)

func testDeclarativeDeps(home string, found bool) declarativeDeps {
	return declarativeDeps{
		lookPath: func(bin string) (string, error) {
			if !found {
				return "", errors.New("not found")
			}
			return "/usr/local/bin/" + bin, nil
		},
		userHomeDir:  func() (string, error) { return home, nil },
		getenv:       func(string) string { return "" },
		readFile:     os.ReadFile,
		writeFile:    atomicWriteFile,
		removeFile:   os.Remove,
		probeVersion: func(context.Context, string, []string) string { return "1.0.0" },
	}
}

func TestHelpersKindAndSpecValidation(t *testing.T) {
	orig := GatewayInfo{
		BaseURL:      "http://127.0.0.1:11435/v1",
		Running:      true,
		CurrentModel: "current",
		Routes:       []GatewayRoute{{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", IsCurrent: true}},
	}
	overridden := WithModel(orig, "  gemma-27b  ")
	if overridden.CurrentModel != "gemma-27b" || len(overridden.Routes) != 1 || overridden.Routes[0].ModelID != "qwen3-8b" {
		t.Fatalf("WithModel override unexpected: %+v", overridden)
	}
	overridden.Routes[0].ModelID = "mutated"
	if orig.Routes[0].ModelID != "qwen3-8b" {
		t.Fatal("WithModel did not clone Routes")
	}
	if unchanged := WithModel(orig, "   "); unchanged.CurrentModel != "current" {
		t.Fatalf("WithModel empty should preserve CurrentModel, got %q", unchanged.CurrentModel)
	}

	if got := FormatLaunchSnippet("codex", ""); got != "inferyard launch codex" {
		t.Fatalf("FormatLaunchSnippet empty = %q", got)
	}
	if got := FormatLaunchSnippet("CODEX", "current"); got != "inferyard launch codex" {
		t.Fatalf("FormatLaunchSnippet current = %q", got)
	}
	if got := FormatLaunchSnippet("codex", "qwen3-8b"); got != "inferyard launch codex --model qwen3-8b" {
		t.Fatalf("FormatLaunchSnippet simple = %q", got)
	}
	if got := FormatLaunchSnippet("codex", "my 'model'"); got != `inferyard launch codex --model 'my '\''model'\'''` {
		t.Fatalf("FormatLaunchSnippet quoted = %q", got)
	}

	desk, err := ParseClientSpec([]byte(`{"schema_version":1,"id":"desk","display_name":"Desk","kind":"desktop","detect":{"binary":"desk"}}`))
	if err != nil || desk.Kind != ClientKindDesktop {
		t.Fatalf("desktop spec failed: spec=%+v err=%v", desk, err)
	}
	if _, err := ParseClientSpec([]byte(`{"schema_version":1,"id":"badk","display_name":"Bad","kind":"web","detect":{"binary":"x"}}`)); err == nil {
		t.Fatal("expected error for invalid kind")
	}
	if _, err := ParseClientSpec([]byte(`{"schema_version":1,"id":"bade","display_name":"Bad","detect":{"binary":"x"},"launch":{"env":{"0BAD":"v"}}}`)); err == nil {
		t.Fatal("expected error for invalid launch.env key")
	}

	dima, _ := Lookup("dima")
	if SupportsRestore(dima) || !SupportsLaunch(dima) || dima.Meta().Kind != ClientKindCLI {
		t.Fatalf("built-in dima capabilities unexpected: meta=%+v", dima.Meta())
	}
	codex, _ := Lookup("codex")
	if !SupportsRestore(codex) || !SupportsLaunch(codex) || codex.Meta().Kind != ClientKindCLI {
		t.Fatalf("built-in codex capabilities unexpected: meta=%+v", codex.Meta())
	}
	noLaunch, _ := NewDeclarativeConnector(desk, true)
	if SupportsRestore(noLaunch) || SupportsLaunch(noLaunch) {
		t.Fatal("read-only no-launch spec should report SupportsRestore=false and SupportsLaunch=false")
	}
	stub := &stubConnector{meta: ClientMeta{ID: "stub", DisplayName: "Stub"}}
	if SupportsRestore(stub) || SupportsLaunch(stub) {
		t.Fatal("stub connector should not support restore/launch")
	}
	if _, err := Restore(context.Background(), stub, orig); err == nil {
		t.Fatal("expected Restore error on unsupported connector")
	}
	if _, err := PrepareLaunch(context.Background(), stub, orig, LaunchOptions{}); err == nil {
		t.Fatal("expected PrepareLaunch error on unsupported connector")
	}
}

func TestRestoreAllFiveModes(t *testing.T) {
	ctx := context.Background()
	gw := GatewayInfo{
		BaseURL:      "http://127.0.0.1:11435/v1",
		Running:      true,
		CurrentModel: "current",
		Routes:       []GatewayRoute{{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", IsCurrent: true}},
	}

	t.Run("file_template", func(t *testing.T) {
		home := t.TempDir()
		spec := ClientSpec{
			SchemaVersion: ClientSpecSchemaVersion,
			ID:            "file-tmpl",
			DisplayName:   "File Tmpl",
			WireAPI:       WireAPIChatCompletions,
			Detect:        ClientDetectSpec{Binary: "file-tmpl", ConfigPath: "~/.inferyard/clients/file-tmpl.json", ConfiguredSubstrings: []string{"inferyard"}},
			ConfigWrite: ClientWriteSpec{
				Mode:     "file_template",
				Path:     "~/.inferyard/clients/file-tmpl.json",
				Template: `{"baseUrl":"{{gateway_base_url}}","model":"{{current_model}}","ctx":{{context_window}},"out":{{max_output_tokens}},"compact":{{auto_compact_limit}}}`,
			},
		}
		conn, _ := newDeclarativeConnectorWithDeps(&spec, false, testDeclarativeDeps(home, true))
		res0, err := Restore(ctx, conn, gw)
		if err != nil || res0.Removed {
			t.Fatalf("restore missing file: res=%+v err=%v", res0, err)
		}
		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		res1, err := Restore(ctx, conn, gw)
		if err != nil || !res1.Removed {
			t.Fatalf("restore applied file: res=%+v err=%v", res1, err)
		}
		if _, err := os.Stat(res1.ConfigPath); !os.IsNotExist(err) {
			t.Fatalf("expected file removed, stat err=%v", err)
		}
		res2, err := Restore(ctx, conn, gw)
		if err != nil || res2.Removed {
			t.Fatalf("double restore should be idempotent: res=%+v err=%v", res2, err)
		}
	})

	t.Run("json_merge_pi", func(t *testing.T) {
		home := t.TempDir()
		conn, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[2], false, testDeclarativeDeps(home, true))
		cfgPath := filepath.Join(home, ".pi", "agent", "models.json")

		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("fresh restore: res=%+v err=%v", res, err)
		}
		if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
			t.Fatalf("expected empty JSON file deleted, err=%v", err)
		}

		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, []byte(`{"theme":"dark","providers":{"openai":{"baseUrl":"https://api.openai.com/v1"}}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("sibling restore: res=%+v err=%v", res, err)
		}
		var doc map[string]any
		raw, _ := os.ReadFile(cfgPath)
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("restored JSON invalid: %v\n%s", err, raw)
		}
		provs, _ := doc["providers"].(map[string]any)
		if doc["theme"] != "dark" || provs["openai"] == nil || provs["inferyard"] != nil {
			t.Fatalf("unexpected restored JSON: %+v", doc)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || res.Removed {
			t.Fatalf("double restore should report Removed=false: res=%+v err=%v", res, err)
		}

		if err := os.WriteFile(cfgPath, []byte(`{"theme":"dark"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("prune ancestor restore: res=%+v err=%v", res, err)
		}
		raw, _ = os.ReadFile(cfgPath)
		doc = nil
		if err := json.Unmarshal(raw, &doc); err != nil || doc["theme"] != "dark" || doc["providers"] != nil {
			t.Fatalf("expected pruned providers map, got %s", raw)
		}

		if err := os.WriteFile(cfgPath, []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(ctx, conn, gw); err == nil {
			t.Fatal("expected Restore error on corrupt JSON")
		}
		if raw, _ := os.ReadFile(cfgPath); string(raw) != "{corrupt" {
			t.Fatalf("corrupt JSON was overwritten: %q", string(raw))
		}
	})

	t.Run("toml_section_codex", func(t *testing.T) {
		home := t.TempDir()
		conn, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[1], false, testDeclarativeDeps(home, true))
		cfgPath := filepath.Join(home, ".codex", "config.toml")

		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("fresh TOML restore: res=%+v err=%v", res, err)
		}
		if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
			t.Fatalf("expected empty TOML file removed, err=%v", err)
		}

		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		orig := "model = \"o3\"\n\n[model_providers.\"inferyard\"]\nname = \"InferYard\"\nbase_url = \"http://127.0.0.1:11435/v1\"\n\n[features]\nshell_tool = true\n"
		if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("sibling TOML restore: res=%+v err=%v", res, err)
		}
		var parsed map[string]any
		raw, _ := os.ReadFile(cfgPath)
		if _, err := toml.Decode(string(raw), &parsed); err != nil {
			t.Fatalf("restored TOML invalid: %v\n%s", err, raw)
		}
		if parsed["model"] != "o3" || parsed["features"] == nil || strings.Contains(string(raw), "inferyard") {
			t.Fatalf("unexpected restored TOML:\n%s", raw)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || res.Removed {
			t.Fatalf("double TOML restore: res=%+v err=%v", res, err)
		}

		if err := os.WriteFile(cfgPath, []byte("[broken\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(ctx, conn, gw); err == nil {
			t.Fatal("expected Restore error on corrupt TOML")
		}
		if raw, _ := os.ReadFile(cfgPath); string(raw) != "[broken\n" {
			t.Fatalf("corrupt TOML was overwritten: %q", string(raw))
		}
	})

	t.Run("yaml_delimited_block_dsh", func(t *testing.T) {
		home := t.TempDir()
		conn, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[3], false, testDeclarativeDeps(home, true))
		cfgPath := filepath.Join(home, ".dsh", "cordis.patch.yml")

		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("fresh YAML delim restore: res=%+v err=%v", res, err)
		}
		if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
			t.Fatalf("expected empty YAML delim file removed, err=%v", err)
		}

		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		userPatch := "- insert:\n    - id: llm-pi-ai-user\n      name: '@deepseek-ai/dsh-llm-pi-ai/provider'\n"
		if err := os.WriteFile(cfgPath, []byte(userPatch), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("sibling YAML delim restore: res=%+v err=%v", res, err)
		}
		raw, _ := os.ReadFile(cfgPath)
		if string(raw) != userPatch {
			t.Fatalf("restored YAML delim mismatch:\ngot:\n%s\nwant:\n%s", raw, userPatch)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || res.Removed {
			t.Fatalf("double YAML delim restore: res=%+v err=%v", res, err)
		}
	})

	t.Run("yaml_provider_block", func(t *testing.T) {
		home := t.TempDir()
		spec, err := ParseClientSpec([]byte(`{
			"schema_version": 1, "id": "custom-yaml", "display_name": "Custom YAML",
			"detect": {"binary": "custom-yaml", "config_path": "~/.custom/settings.yaml"},
			"config_write": {
				"mode": "yaml_provider_block", "provider_id": "inferyard",
				"yaml_section_path": ["llm-pi-ai", "providers"],
				"template": "inferyard:\n  baseURL: \"{{gateway_base_url}}\""
			}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		conn, _ := newDeclarativeConnectorWithDeps(spec, true, testDeclarativeDeps(home, true))
		cfgPath := filepath.Join(home, ".custom", "settings.yaml")

		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("fresh YAML provider restore: res=%+v err=%v", res, err)
		}
		if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
			t.Fatalf("expected empty YAML provider file removed, err=%v", err)
		}

		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		existing := "theme: dark\nllm-pi-ai:\n  providers:\n    deepseek:\n      baseURL: \"https://api.deepseek.com/v1\"\n"
		if err := os.WriteFile(cfgPath, []byte(existing), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Apply(ctx, gw); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("sibling YAML provider restore: res=%+v err=%v", res, err)
		}
		raw, _ := os.ReadFile(cfgPath)
		if string(raw) != existing {
			t.Fatalf("restored YAML provider mismatch:\ngot:\n%s\nwant:\n%s", raw, existing)
		}

		unmarked := existing + "    inferyard:\n      baseURL: \"http://127.0.0.1:11435/v1\"\n"
		if err := os.WriteFile(cfgPath, []byte(unmarked), 0o600); err != nil {
			t.Fatal(err)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || !res.Removed {
			t.Fatalf("unmarked YAML provider restore: res=%+v err=%v", res, err)
		}
		raw, _ = os.ReadFile(cfgPath)
		if string(raw) != existing {
			t.Fatalf("unmarked YAML provider restore mismatch:\ngot:\n%s\nwant:\n%s", raw, existing)
		}
		if res, err := Restore(ctx, conn, gw); err != nil || res.Removed {
			t.Fatalf("double YAML provider restore: res=%+v err=%v", res, err)
		}
	})
}

func TestPrepareLaunchAllBuiltins(t *testing.T) {
	home := t.TempDir()
	ctx := context.Background()
	gw := GatewayInfo{BaseURL: "http://127.0.0.1:11435/v1", Running: true, CurrentModel: "current"}

	cases := []struct {
		idx       int
		opts      LaunchOptions
		wantArgs  []string
		wantEnv   map[string]string
		wantUnset []string
		wantMod   string
	}{
		{
			idx:      0,
			opts:     LaunchOptions{WorkDir: "/repo/app", ExtraArgs: []string{"--verbose"}},
			wantArgs: []string{"--verbose"},
			wantEnv: map[string]string{
				"DIM_BASE_URL":           "http://127.0.0.1:11435/v1",
				"DIM_API_FORMAT":         "openai-chat",
				"DIM_MODEL":              "current",
				"DIM_MAX_CONTEXT_TOKENS": "32768",
				"DIM_MAX_OUTPUT_TOKENS":  "8192",
			},
			wantUnset: []string{"DIM_API_KEY", "DIM_AUTH_TOKEN"},
			wantMod:   "current",
		},
		{
			idx:  1,
			opts: LaunchOptions{},
			wantArgs: []string{
				"-c", `model_provider="inferyard"`,
				"-c", `model_providers.inferyard.name="InferYard"`,
				"-c", `model_providers.inferyard.base_url="http://127.0.0.1:11435/v1"`,
				"-c", `model_providers.inferyard.wire_api="responses"`,
				"-c", `model_providers.inferyard.env_key="INFERYARD_API_KEY"`,
				"-c", `model="current"`,
				"-c", `web_search="disabled"`,
				"-c", `features.apps=false`,
				"-c", `model_context_window=32768`,
				"-c", `model_auto_compact_token_limit=29491`,
			},
			wantEnv: map[string]string{"INFERYARD_API_KEY": "not-needed"},
			wantMod: "current",
		},
		{
			idx:  1,
			opts: LaunchOptions{Model: "qwen3-8b", WorkDir: "/tmp/proj", ExtraArgs: []string{"--full-auto"}},
			wantArgs: []string{
				"-c", `model_provider="inferyard"`,
				"-c", `model_providers.inferyard.name="InferYard"`,
				"-c", `model_providers.inferyard.base_url="http://127.0.0.1:11435/v1"`,
				"-c", `model_providers.inferyard.wire_api="responses"`,
				"-c", `model_providers.inferyard.env_key="INFERYARD_API_KEY"`,
				"-c", `model="qwen3-8b"`,
				"-c", `web_search="disabled"`,
				"-c", `features.apps=false`,
				"-c", `model_context_window=32768`,
				"-c", `model_auto_compact_token_limit=29491`,
				"--full-auto",
			},
			wantEnv: map[string]string{"INFERYARD_API_KEY": "not-needed"},
			wantMod: "qwen3-8b",
		},
		{
			idx:      2,
			opts:     LaunchOptions{Model: "gemma-27b", ExtraArgs: []string{"--no-session"}},
			wantArgs: []string{"--model", "inferyard/gemma-27b", "--no-session"},
			wantMod:  "gemma-27b",
		},
		{
			idx:      3,
			opts:     LaunchOptions{Model: "qwen3-8b", ExtraArgs: []string{"--port", "3000"}},
			wantArgs: []string{"web", "--port", "3000"},
			wantEnv:  map[string]string{"INFERYARD_API_KEY": "not-needed"},
			wantMod:  "qwen3-8b",
		},
	}

	for _, tc := range cases {
		spec := builtinDeclarativeSpecs[tc.idx]
		conn, err := newDeclarativeConnectorWithDeps(&spec, false, testDeclarativeDeps(home, true))
		if err != nil {
			t.Fatal(err)
		}
		plan, err := PrepareLaunch(ctx, conn, gw, tc.opts)
		if err != nil {
			t.Fatalf("%s PrepareLaunch: %v", spec.ID, err)
		}
		if plan.ClientID != spec.ID || plan.Binary != "/usr/local/bin/"+spec.Detect.Binary || !plan.Interactive ||
			plan.Model != tc.wantMod || plan.GatewayURL != gw.BaseURL || plan.WorkDir != tc.opts.WorkDir ||
			!slices.Equal(plan.Args, tc.wantArgs) || !slices.Equal(plan.UnsetEnv, tc.wantUnset) {
			t.Fatalf("%s unexpected plan: %+v", spec.ID, plan)
		}
		for k, v := range tc.wantEnv {
			if plan.Env[k] != v {
				t.Fatalf("%s env[%s]=%q, want %q", spec.ID, k, plan.Env[k], v)
			}
		}
	}

	missing, _ := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[1], false, testDeclarativeDeps(home, false))
	if _, err := PrepareLaunch(ctx, missing, gw, LaunchOptions{}); err == nil {
		t.Fatal("expected PrepareLaunch error when binary is missing")
	}
}

func TestRestoreFileTemplatePreservesUnmanagedUserFile(t *testing.T) {
	home := t.TempDir()
	spec := ClientSpec{
		SchemaVersion: ClientSpecSchemaVersion,
		ID:            "acme",
		DisplayName:   "Acme",
		WireAPI:       WireAPIChatCompletions,
		Detect:        ClientDetectSpec{Binary: "acme", ConfiguredSubstrings: []string{"inferyard"}},
		ConfigWrite:   ClientWriteSpec{Mode: "file_template", Path: "~/acme.json", Template: `{"provider":"inferyard"}`},
	}
	conn, err := newDeclarativeConnectorWithDeps(&spec, false, testDeclarativeDeps(home, true))
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(home, "acme.json")
	for _, orig := range []string{
		`{"provider":"local","theme":"dark"}`,
		`{"provider":"inferyard","theme":"dark"}`,
	} {
		if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := Restore(context.Background(), conn, GatewayInfo{})
		if err != nil || res.Removed {
			t.Fatalf("Restore on unmanaged file (%s) = %+v, err=%v; want Removed=false", orig, res, err)
		}
		raw, err := os.ReadFile(cfgPath)
		if err != nil || string(raw) != orig {
			t.Fatalf("unmanaged user file altered/deleted: raw=%q err=%v", string(raw), err)
		}
	}
}
