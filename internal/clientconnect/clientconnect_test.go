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
		!IsExcludedProcess("zed-helper-worker", "") ||
		!IsExcludedProcess("bin", "/Applications/Zed.app/Contents/MacOS/bin") ||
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
	if st := dima.Detect(context.Background(), gwRunning); st.Phase != PhaseReady || !st.Ready || !st.UsesGateway || st.PrimaryAction.Kind != ActionCopySnippet {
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

	// Verify dsh YAML provider block across empty, existing providers, unmanaged block, and idempotent re-apply.
	dshPath := filepath.Join(home, ".dsh", "settings.yaml")
	dshConn, err := newDeclarativeConnectorWithDeps(&builtinDeclarativeSpecs[3], false, makeDeps(true))
	if err != nil {
		t.Fatal(err)
	}
	// 1) Empty / missing file.
	if _, err := dshConn.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("dsh Apply fresh: %v", err)
	}
	dsh1, _ := os.ReadFile(dshPath)
	if !strings.Contains(string(dsh1), "llm-pi-ai:") || !strings.Contains(string(dsh1), "# inferyard:begin") || !strings.Contains(string(dsh1), gwRunning.BaseURL) {
		t.Fatalf("dsh fresh YAML unexpected:\n%s", dsh1)
	}
	if st := dshConn.Detect(context.Background(), gwRunning); st.Phase != PhaseReady {
		t.Fatalf("dsh Detect after Apply: %+v", st)
	}
	// 2) Existing file with sibling providers and unrelated keys.
	existingDSH := "theme: dark\nllm-pi-ai:\n  defaultModel: deepseek/chat\n  providers:\n    deepseek:\n      displayName: DeepSeek\n      baseURL: \"https://api.deepseek.com/v1\"\n"
	if err := os.WriteFile(dshPath, []byte(existingDSH), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dshConn.Apply(context.Background(), gwRunning); err != nil {
		t.Fatalf("dsh Apply merge existing: %v", err)
	}
	dshMerged1, _ := os.ReadFile(dshPath)
	if !strings.Contains(string(dshMerged1), "theme: dark") || !strings.Contains(string(dshMerged1), "deepseek:") || !strings.Contains(string(dshMerged1), "# inferyard:begin") {
		t.Fatalf("dsh merged YAML lost sibling content:\n%s", dshMerged1)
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
	if strings.Count(string(dshUpdated), "# inferyard:begin") != 1 || !strings.Contains(string(dshUpdated), gwNewPort.BaseURL) || !strings.Contains(string(dshUpdated), "deepseek:") {
		t.Fatalf("dsh update URL unexpected:\n%s", dshUpdated)
	}
}
