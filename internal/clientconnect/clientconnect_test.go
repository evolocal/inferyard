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

type stubConnector struct {
	meta ClientMeta
}

func (s *stubConnector) Meta() ClientMeta                                  { return s.meta }
func (s *stubConnector) Detect(context.Context, GatewayInfo) ClientStatus  { return ClientStatus{ClientID: s.meta.ID} }
func (s *stubConnector) Apply(context.Context, GatewayInfo) (ApplyResult, error) {
	return ApplyResult{Message: "ok"}, nil
}

func TestRegistryOrderingHeadersAndProcessExcludes(t *testing.T) {
	t.Cleanup(func() {
		SetExternalConnectors(nil)
		registryMu.Lock()
		delete(builtinConns, "magpie")
		registryMu.Unlock()
	})

	if !ValidClientID("dima") || !ValidClientID("custom-cli_1.0") || ValidClientID("Bad") || ValidClientID("") || ValidClientID(strings.Repeat("x", 33)) {
		t.Fatal("ValidClientID check failed")
	}

	// Default built-ins in deterministic order.
	got := listIDs()
	want := []string{"dima", "codex", "pi", "dsh"}
	if !slices.Equal(got, want) {
		t.Fatalf("initial built-in order = %v, want %v", got, want)
	}

	// Registering magpie built-in places it first via priority 10.
	magpie := &stubConnector{meta: ClientMeta{
		ID:                  "magpie",
		DisplayName:         "Magpie",
		WireAPI:             WireAPIChatCompletions,
		Builtin:             true,
		StripHeaderPrefixes: []string{"X-Magpie-"},
		ProcessExcludes:     []string{"magpie"},
		ExecutableExcludes:  []string{"magpie.app"},
	}}
	if err := RegisterBuiltin(magpie); err != nil {
		t.Fatalf("RegisterBuiltin(magpie): %v", err)
	}
	if err := RegisterBuiltin(magpie); err == nil {
		t.Fatal("expected duplicate RegisterBuiltin error")
	}

	// External registration rejects nil, invalid ID, built-in collision, and duplicate.
	errs := SetExternalConnectors([]Connector{
		nil,
		&stubConnector{meta: ClientMeta{ID: "BAD_ID", DisplayName: "Bad"}},
		&stubConnector{meta: ClientMeta{ID: "dima", DisplayName: "Shadow Dima"}},
		&stubConnector{meta: ClientMeta{
			ID:                  "zed-cli",
			DisplayName:         "Zed CLI",
			WireAPI:             WireAPIChatCompletions,
			External:            true,
			StripHeaderPrefixes: []string{"X-Zed-"},
			ProcessExcludes:     []string{"zed-helper"},
			ExecutableExcludes:  []string{"Zed.app"},
		}},
		&stubConnector{meta: ClientMeta{
			ID:          "aider",
			DisplayName: "Aider",
			WireAPI:     WireAPIChatCompletions,
			External:    true,
		}},
		&stubConnector{meta: ClientMeta{ID: "aider", DisplayName: "Dup Aider"}},
	})
	if len(errs) != 4 {
		t.Fatalf("expected 4 rejection errors, got %d: %v", len(errs), errs)
	}

	got = listIDs()
	want = []string{"magpie", "dima", "codex", "pi", "dsh", "aider", "zed-cli"}
	if !slices.Equal(got, want) {
		t.Fatalf("combined order = %v, want %v", got, want)
	}
	if c, ok := Lookup("CODEX"); !ok || c.Meta().WireAPI != WireAPIResponses {
		t.Fatalf("Lookup(CODEX) unexpected: ok=%v", ok)
	}
	if !IsBuiltin("dima") || IsBuiltin("aider") {
		t.Fatal("IsBuiltin mismatch")
	}

	prefixes := AllStripHeaderPrefixes()
	if !slices.Equal(prefixes, []string{"x-magpie-", "x-zed-"}) {
		t.Fatalf("AllStripHeaderPrefixes = %v", prefixes)
	}

	if !IsExcludedProcess("Magpie", "") ||
		!IsExcludedProcess("svc", "/Applications/Magpie.app/Contents/MacOS/svc") ||
		!IsExcludedProcess("helper", "/Users/u/Library/Application Support/Magpie/helper") ||
		!IsExcludedProcess("inferyard-studio", "") ||
		!IsExcludedProcess("InferYard Studio", "") ||
		!IsExcludedProcess("studio", "/Applications/InferYard Studio.app/Contents/MacOS/InferYard Studio") ||
		!IsExcludedProcess("bin", "/tmp/inferyard-studio") ||
		!IsExcludedProcess("zed-helper-worker", "") ||
		!IsExcludedProcess("bin", "/Applications/Zed.app/Contents/MacOS/bin") ||
		IsExcludedProcess("fake-engine", "/Users/u/inferyard-2/studio/build/fake-engine") ||
		IsExcludedProcess("llama-server", "/usr/local/bin/llama-server") {
		t.Fatal("IsExcludedProcess mismatch")
	}
}

func listIDs() []string {
	all := List()
	out := make([]string, len(all))
	for i, c := range all {
		out[i] = c.Meta().ID
	}
	return out
}

func TestParseClientSpecValidation(t *testing.T) {
	valid := `{
		"schema_version": 1,
		"id": "custom-cli",
		"display_name": "Custom CLI",
		"wire_api": "chat_completions",
		"detect": {"binary": "custom-cli", "config_path": "~/.custom/config.json"},
		"config_write": {"mode": "json_merge", "json_path": ["providers", "inferyard"], "template": "{\"url\":\"{{gateway_base_url}}\"}"}
	}`
	spec, err := ParseClientSpec([]byte(valid))
	if err != nil || spec.ID != "custom-cli" {
		t.Fatalf("ParseClientSpec(valid): spec=%+v err=%v", spec, err)
	}
	if _, err := ParseClientSpec([]byte(`{
		"schema_version": 1,
		"id": "yaml-delim",
		"display_name": "YAML Delim",
		"wire_api": "chat_completions",
		"detect": {"binary": "yaml-delim", "config_path": "~/.yaml-delim/patch.yml"},
		"config_write": {"mode": "yaml_delimited_block", "template": "- insert: []"}
	}`)); err != nil {
		t.Fatalf("ParseClientSpec(yaml_delimited_block): %v", err)
	}
	if vars := buildTemplateVars(GatewayInfo{}, ""); vars.GatewayBaseURL != "http://127.0.0.1:11435/v1" {
		t.Fatalf("default gateway base URL = %q, want http://127.0.0.1:11435/v1", vars.GatewayBaseURL)
	}

	cases := []string{
		``,
		`{"schema_version":2,"id":"x","display_name":"X","detect":{"binary":"x"}}`,
		`{"schema_version":1,"id":"x","display_name":"X","unknown":1,"detect":{"binary":"x"}}`,
		`{"schema_version":1,"id":"BAD","display_name":"X","detect":{"binary":"x"}}`,
		`{"schema_version":1,"id":"x","display_name":"X","wire_api":"grpc","detect":{"binary":"x"}}`,
		`{"schema_version":1,"id":"x","display_name":"X","detect":{"binary":"x"},"config_write":{"mode":"json_merge","template":"{}"}}`,
		`{"schema_version":1,"id":"x","display_name":"X","detect":{"binary":"x"},"config_write":{"mode":"toml_section","template":"a=1"}}`,
	}
	for i, tc := range cases {
		if _, err := ParseClientSpec([]byte(tc)); err == nil {
			t.Fatalf("case %d: expected error for invalid spec %s", i, tc)
		}
	}
}

func TestDeclarativeDetectPhasesAndApplyAllBuiltins(t *testing.T) {
	home := t.TempDir()
	gwRunning := GatewayInfo{
		BaseURL:      "http://127.0.0.1:48857/v1",
		Running:      true,
		CurrentModel: "current",
		Routes:       []GatewayRoute{{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", IsCurrent: true}},
	}
	gwNoModel := GatewayInfo{BaseURL: "http://127.0.0.1:48857/v1", Running: true, CurrentModel: "current"}
	gwDown := GatewayInfo{BaseURL: "http://127.0.0.1:48857/v1", Running: false, Error: "port busy"}
	gwNewPort := GatewayInfo{
		BaseURL:      "http://127.0.0.1:48858/v1",
		Running:      true,
		CurrentModel: "current",
		Routes:       gwRunning.Routes,
	}

	makeDeps := func(found bool) declarativeDeps {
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
			probeVersion: func(context.Context, string, []string) string { return "1.2.3" },
		}
	}

	// Verify Detect phase progression on dima.
	dimaMissing, err := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[0], false, makeDeps(false))
	if err != nil {
		t.Fatal(err)
	}
	st := dimaMissing.Detect(context.Background(), gwRunning)
	if st.Installed || st.Phase != PhaseMissing || st.PrimaryAction.Kind != ActionOpenURL {
		t.Fatalf("missing status unexpected: %+v", st)
	}

	dima, err := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[0], false, makeDeps(true))
	if err != nil {
		t.Fatal(err)
	}
	if st := dima.Detect(context.Background(), gwDown); st.Phase != PhaseGatewayDown || !st.Installed || st.Version != "1.2.3" {
		t.Fatalf("gateway_down status unexpected: %+v", st)
	}
	if st := dima.Detect(context.Background(), gwRunning); st.Phase != PhaseNeedsConnect || st.PrimaryAction.Kind != ActionWriteConfig {
		t.Fatalf("needs_connect status unexpected: %+v", st)
	}
	if _, err := dima.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("dima Apply: %v", err)
	}
	if st := dima.Detect(context.Background(), gwNoModel); st.Phase != PhaseNoModel || st.PrimaryAction.Kind != ActionStartModel {
		t.Fatalf("no_model status unexpected: %+v", st)
	}
	if st := dima.Detect(context.Background(), gwNewPort); st.Phase != PhaseNeedsUpdate || st.PrimaryAction.Kind != ActionWriteConfig {
		t.Fatalf("needs_update status unexpected: %+v", st)
	}
	if st := dima.Detect(context.Background(), gwRunning); st.Phase != PhaseReady || !st.Ready || !st.UsesGateway ||
		st.PrimaryAction.Kind != ActionLaunch || st.PrimaryAction.LabelKey != "client.action.launch" ||
		st.Kind != ClientKindCLI || !st.CanConfigure || !st.CanLaunch || !st.CanRestore || st.LaunchSnippet != "inferyard launch dima" {
		t.Fatalf("ready status unexpected: %+v", st)
	}

	// Verify codex TOML section merge preserves unrelated sections and is idempotent.
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
		t.Fatal(err)
	}
	origCodex := "model = \"o3\"\n\n[model_providers.openai]\nname = \"OpenAI\"\nbase_url = \"https://api.openai.com/v1\"\n"
	if err := os.WriteFile(codexPath, []byte(origCodex), 0o600); err != nil {
		t.Fatal(err)
	}
	codex, err := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[1], false, makeDeps(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := codex.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("codex Apply 1: %v", err)
	}
	after1, _ := os.ReadFile(codexPath)
	if !strings.Contains(string(after1), "[model_providers.openai]") || !strings.Contains(string(after1), "[model_providers.inferyard]") || !strings.Contains(string(after1), gwRunning.BaseURL) {
		t.Fatalf("unexpected codex config after apply 1:\n%s", string(after1))
	}
	if _, err := codex.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("codex Apply 2: %v", err)
	}
	after2, _ := os.ReadFile(codexPath)
	if string(after1) != string(after2) {
		t.Fatalf("codex Apply not idempotent:\n---1---\n%s\n---2---\n%s", after1, after2)
	}
	if _, err := codex.Apply(context.Background(), gwNewPort); err != nil {
		t.Fatalf("codex Apply new port: %v", err)
	}
	after3, _ := os.ReadFile(codexPath)
	if strings.Count(string(after3), "[model_providers.inferyard]") != 1 || !strings.Contains(string(after3), gwNewPort.BaseURL) {
		t.Fatalf("codex update failed:\n%s", string(after3))
	}

	// Verify pi JSON merge preserves siblings and rejects corrupt JSON without clobbering.
	piPath := filepath.Join(home, ".pi", "agent", "models.json")
	if err := os.MkdirAll(filepath.Dir(piPath), 0o755); err != nil {
		t.Fatal(err)
	}
	origPi := `{"theme":"dark","providers":{"openai":{"baseUrl":"https://api.openai.com/v1"}}}` + "\n"
	if err := os.WriteFile(piPath, []byte(origPi), 0o600); err != nil {
		t.Fatal(err)
	}
	piConn, err := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[2], false, makeDeps(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := piConn.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("pi Apply: %v", err)
	}
	piRaw, _ := os.ReadFile(piPath)
	var piDoc map[string]any
	if err := json.Unmarshal(piRaw, &piDoc); err != nil {
		t.Fatalf("pi merged JSON invalid: %v\n%s", err, piRaw)
	}
	provs, _ := piDoc["providers"].(map[string]any)
	if piDoc["theme"] != "dark" || provs["openai"] == nil || provs["inferyard"] == nil {
		t.Fatalf("pi JSON merge lost sibling keys: %+v", piDoc)
	}
	iyProv, _ := provs["inferyard"].(map[string]any)
	compat, _ := iyProv["compat"].(map[string]any)
	if compat["supportsDeveloperRole"] != false || compat["maxTokensField"] != "max_tokens" {
		t.Fatalf("pi compat fields missing or unexpected: %+v", iyProv)
	}
	if piConn.Meta().WebsiteURL != "https://github.com/earendil-works/pi" {
		t.Fatalf("pi WebsiteURL = %q", piConn.Meta().WebsiteURL)
	}
	if st := piConn.Detect(context.Background(), gwRunning); st.Phase != PhaseReady {
		t.Fatalf("pi Detect after Apply: %+v", st)
	}
	// Corrupt JSON must fail cleanly without overwriting.
	corrupt := "{bad json"
	if err := os.WriteFile(piPath, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := piConn.Apply(context.Background(), gwRunning); err == nil {
		t.Fatal("expected error applying json_merge onto corrupt JSON")
	}
	if raw, _ := os.ReadFile(piPath); string(raw) != corrupt {
		t.Fatalf("corrupt JSON was overwritten: %q", string(raw))
	}

	// Verify dsh yaml_delimited_block on ~/.dsh/cordis.patch.yml (fresh, merge preserving user insert, idempotent, update).
	dshPath := filepath.Join(home, ".dsh", "cordis.patch.yml")
	dshConn, err := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[3], false, makeDeps(true))
	if err != nil {
		t.Fatal(err)
	}
	// 1) Empty / missing file.
	if _, err := dshConn.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("dsh Apply fresh: %v", err)
	}
	dsh1, _ := os.ReadFile(dshPath)
	if !strings.Contains(string(dsh1), "# inferyard:begin") || !strings.Contains(string(dsh1), "# inferyard:end") || !strings.Contains(string(dsh1), "id: llm-pi-ai-inferyard") || !strings.Contains(string(dsh1), "maxTokensField: max_tokens") || !strings.Contains(string(dsh1), gwRunning.BaseURL) {
		t.Fatalf("dsh fresh cordis.patch.yml unexpected:\n%s", dsh1)
	}
	if st := dshConn.Detect(context.Background(), gwRunning); st.Phase != PhaseReady || st.CommandSnippet != "INFERYARD_API_KEY=not-needed dsh web" || !strings.Contains(st.ConfigSnippet, "# inferyard:begin") {
		t.Fatalf("dsh Detect after Apply: %+v", st)
	}
	// 2) Existing file with user Cordis patch insert entry.
	existingDSH := "- insert:\n    - id: llm-pi-ai-user\n      name: '@deepseek-ai/dsh-llm-pi-ai/provider'\n      config:\n        provider: user\n        baseURL: \"https://api.example.com/v1\"\n\n"
	if err := os.WriteFile(dshPath, []byte(existingDSH), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dshConn.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("dsh Apply merge existing: %v", err)
	}
	dshMerged1, _ := os.ReadFile(dshPath)
	if !strings.Contains(string(dshMerged1), "id: llm-pi-ai-user") || !strings.Contains(string(dshMerged1), "id: llm-pi-ai-inferyard") || !strings.Contains(string(dshMerged1), "# inferyard:begin") {
		t.Fatalf("dsh merged cordis.patch.yml lost user entry:\n%s", dshMerged1)
	}
	// 3) Idempotent re-apply.
	if _, err := dshConn.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("dsh Apply idempotent: %v", err)
	}
	dshMerged2, _ := os.ReadFile(dshPath)
	if string(dshMerged1) != string(dshMerged2) {
		t.Fatalf("dsh Apply not idempotent:\n---1---\n%s\n---2---\n%s", dshMerged1, dshMerged2)
	}
	// 4) Update gateway URL in place.
	if _, err := dshConn.Apply(context.Background(), gwNewPort); err != nil {
		t.Fatalf("dsh Apply update URL: %v", err)
	}
	dshUpdated, _ := os.ReadFile(dshPath)
	if strings.Count(string(dshUpdated), "# inferyard:begin") != 1 || !strings.Contains(string(dshUpdated), gwNewPort.BaseURL) || strings.Contains(string(dshUpdated), gwRunning.BaseURL) || !strings.Contains(string(dshUpdated), "id: llm-pi-ai-user") {
		t.Fatalf("dsh update URL unexpected:\n%s", dshUpdated)
	}
}

func TestCustomYAMLProviderBlockConnector(t *testing.T) {
	home := t.TempDir()
	spec, err := ParseClientSpec([]byte(`{
		"schema_version": 1,
		"id": "custom-yaml",
		"display_name": "Custom YAML",
		"wire_api": "chat_completions",
		"detect": {"binary": "custom-yaml", "config_path": "~/.custom-yaml/settings.yaml", "configured_substrings": ["inferyard:", "openai-completions"]},
		"config_write": {
			"mode": "yaml_provider_block",
			"path": "~/.custom-yaml/settings.yaml",
			"provider_id": "inferyard",
			"yaml_section_path": ["llm-pi-ai", "providers"],
			"template": "inferyard:\n  api: openai-completions\n  baseURL: \"{{gateway_base_url}}\""
		},
		"command_template": "custom-yaml --provider inferyard"
	}`))
	if err != nil {
		t.Fatalf("ParseClientSpec: %v", err)
	}
	deps := declarativeDeps{
		lookPath:     func(bin string) (string, error) { return "/usr/local/bin/" + bin, nil },
		userHomeDir:  func() (string, error) { return home, nil },
		getenv:       func(string) string { return "" },
		readFile:     os.ReadFile,
		writeFile:    atomicWriteFile,
		probeVersion: func(context.Context, string, []string) string { return "1.0.0" },
	}
	conn, err := newDeclarativeConnectorWithDeps(spec, true, deps)
	if err != nil {
		t.Fatal(err)
	}
	gw1 := GatewayInfo{BaseURL: "http://127.0.0.1:11435/v1", Running: true, CurrentModel: "current", Routes: []GatewayRoute{{ModelID: "m", IsCurrent: true}}}
	gw2 := GatewayInfo{BaseURL: "http://127.0.0.1:11436/v1", Running: true, CurrentModel: "current", Routes: gw1.Routes}
	cfgPath := filepath.Join(home, ".custom-yaml", "settings.yaml")

	if _, err := conn.Apply(context.Background(), gw1); err != nil {
		t.Fatalf("Apply fresh: %v", err)
	}
	fresh, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(fresh), "llm-pi-ai:") || !strings.Contains(string(fresh), "# inferyard:begin") || !strings.Contains(string(fresh), gw1.BaseURL) {
		t.Fatalf("fresh yaml_provider_block unexpected:\n%s", fresh)
	}
	if st := conn.Detect(context.Background(), gw1); st.Phase != PhaseReady || st.PrimaryAction.Kind != ActionCopySnippet || st.CanLaunch || !st.CanRestore || st.Kind != ClientKindCLI || st.LaunchSnippet != "" {
		t.Fatalf("Detect after fresh apply: %+v", st)
	}

	existing := "theme: dark\nllm-pi-ai:\n  defaultModel: deepseek/chat\n  providers:\n    deepseek:\n      baseURL: \"https://api.deepseek.com/v1\"\n"
	if err := os.WriteFile(cfgPath, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Apply(context.Background(), gw1); err != nil {
		t.Fatalf("Apply merge: %v", err)
	}
	merged1, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(merged1), "theme: dark") || !strings.Contains(string(merged1), "deepseek:") || !strings.Contains(string(merged1), "# inferyard:begin") {
		t.Fatalf("merged yaml_provider_block lost siblings:\n%s", merged1)
	}
	if _, err := conn.Apply(context.Background(), gw1); err != nil {
		t.Fatalf("Apply idempotent: %v", err)
	}
	merged2, _ := os.ReadFile(cfgPath)
	if string(merged1) != string(merged2) {
		t.Fatalf("yaml_provider_block not idempotent:\n---1---\n%s\n---2---\n%s", merged1, merged2)
	}
	if _, err := conn.Apply(context.Background(), gw2); err != nil {
		t.Fatalf("Apply update URL: %v", err)
	}
	updated, _ := os.ReadFile(cfgPath)
	if strings.Count(string(updated), "# inferyard:begin") != 1 || !strings.Contains(string(updated), gw2.BaseURL) || !strings.Contains(string(updated), "deepseek:") {
		t.Fatalf("yaml_provider_block update unexpected:\n%s", updated)
	}
}

func TestTOMLSectionQuotedHeaderAndValidation(t *testing.T) {
	home := t.TempDir()
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
		t.Fatal(err)
	}
	initial := "[model_providers.\"inferyard\"]\nname = \"InferYard\"\nbase_url = \"http://127.0.0.1:11435/v1\"\nwire_api = \"responses\"\n\n[features]\nshell_tool = true\n"
	if err := os.WriteFile(codexPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	deps := declarativeDeps{
		lookPath:     func(string) (string, error) { return "/usr/local/bin/codex", nil },
		userHomeDir:  func() (string, error) { return home, nil },
		getenv:       func(string) string { return "" },
		readFile:     os.ReadFile,
		writeFile:    atomicWriteFile,
		probeVersion: func(context.Context, string, []string) string { return "0.180.0" },
	}
	codex, err := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[1], false, deps)
	if err != nil {
		t.Fatal(err)
	}
	gwOld := GatewayInfo{Running: true, BaseURL: "http://127.0.0.1:11435/v1", Routes: []GatewayRoute{{ModelID: "demo"}}}
	if st := codex.Detect(context.Background(), gwOld); st.Phase != PhaseReady {
		t.Fatalf("quoted matching TOML should detect ready, got %+v", st)
	}
	gwNew := GatewayInfo{Running: true, BaseURL: "http://127.0.0.1:11436/v1", Routes: []GatewayRoute{{ModelID: "demo"}}}
	if st := codex.Detect(context.Background(), gwNew); st.Phase != PhaseNeedsUpdate || st.PrimaryAction.Kind != ActionWriteConfig {
		t.Fatalf("quoted stale TOML should need update, got %+v", st)
	}
	if _, err := codex.Apply(context.Background(), gwNew); err != nil {
		t.Fatalf("Apply onto quoted TOML: %v", err)
	}
	var parsed map[string]any
	if _, err := toml.DecodeFile(codexPath, &parsed); err != nil {
		t.Fatalf("resulting TOML invalid: %v", err)
	}
	if parsed["features"] == nil {
		t.Fatalf("sibling [features] table lost: %+v", parsed)
	}
	if st := codex.Detect(context.Background(), gwNew); st.Phase != PhaseReady {
		t.Fatalf("Detect after Apply = %+v, want ready", st)
	}

	// Corrupt TOML must fail Apply without overwriting and must not detect ready.
	corrupt := "[model_providers.inferyard]\nbase_url = \"http://127.0.0.1:11436/v1\"\n[broken\n"
	if err := os.WriteFile(codexPath, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := codex.Detect(context.Background(), gwNew); st.Phase == PhaseReady {
		t.Fatalf("corrupt TOML must not report ready: %+v", st)
	}
	if _, err := codex.Apply(context.Background(), gwNew); err == nil {
		t.Fatal("expected error applying toml_section onto corrupt TOML")
	}
	if raw, _ := os.ReadFile(codexPath); string(raw) != corrupt {
		t.Fatalf("corrupt TOML was clobbered:\n%s", raw)
	}
}
