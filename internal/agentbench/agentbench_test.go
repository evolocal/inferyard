package agentbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/schemas"
)

func init() {
	base := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if base != "fake-dima" {
		return
	}
	if slices.Contains(os.Args, "--version") {
		fmt.Println("dima 0.4.2-unit")
		os.Exit(0)
	}
	if !slices.Contains(os.Args, "exec") {
		os.Exit(0)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	cfgIdx := slices.Index(os.Args, "--model-config")
	if cfgIdx < 0 || cfgIdx+1 >= len(os.Args) {
		os.Exit(11)
	}
	var cfg struct {
		Providers []struct {
			BaseURL string `json:"baseUrl"`
		} `json:"providers"`
	}
	raw, err := os.ReadFile(os.Args[cfgIdx+1])
	if err != nil || json.Unmarshal(raw, &cfg) != nil || len(cfg.Providers) == 0 {
		os.Exit(12)
	}
	baseURL := cfg.Providers[0].BaseURL
	tok := os.Getenv("INFERYARD_PROXY_TOKEN")
	send := func(body string) {
		req, rErr := http.NewRequest(http.MethodPost, baseURL+"/chat/completions", strings.NewReader(body))
		if rErr != nil {
			os.Exit(13)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil || resp.StatusCode != http.StatusOK {
			os.Exit(14)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	// Primary tool-bearing turn followed by an agent auxiliary title turn.
	send(`{"model":"demo","messages":[{"role":"user","content":"debug repo"}],"tools":[{"type":"function","function":{"name":"read"}}]}`)
	send(`{"model":"demo","messages":[{"role":"user","content":"Generate short title"}]}`)
	fmt.Println(`{"type":"done"}`)
	os.Exit(0)
}

func stageFakeDimaForUnitTest(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	name := "fake-dima"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dst := filepath.Join(t.TempDir(), name)
	if runtime.GOOS != "windows" {
		if err := os.Symlink(exe, dst); err == nil {
			return dst
		}
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatalf("open test binary: %v", err)
	}
	defer src.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatalf("create fake-dima: %v", err)
	}
	if _, err := io.Copy(out, src); err != nil {
		_ = out.Close()
		t.Fatalf("copy fake-dima: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close fake-dima: %v", err)
	}
	return dst
}

func compileAgentResultSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	schemaPath := filepath.Join("..", "..", "schemas", "agent_interaction_result.schema.json")
	raw, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read schema %s: %v", schemaPath, err)
	}
	if !bytes.HasSuffix(raw, []byte("\n")) {
		t.Fatalf("schema %s missing trailing newline", schemaPath)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("parse schema JSON: %v", err)
	}
	if meta["$schema"] != schemas.Draft202012SchemaURI {
		t.Fatalf("unexpected $schema: %v", meta["$schema"])
	}
	if meta["$id"] != "urn:local-ai-bench:schema:v3:agent_interaction_result" {
		t.Fatalf("unexpected $id: %v", meta["$id"])
	}
	sch, err := schemas.CompileBytes("urn:inferyard:schema:agent_interaction_result", raw)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	return sch
}

func validateAgainstSchema(t *testing.T, sch *jsonschema.Schema, raw []byte) {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("unmarshal doc for schema validation: %v\nraw=%s", err, string(raw))
	}
	if err := sch.Validate(doc); err != nil {
		t.Fatalf("schema validation failed: %v\nraw=%s", err, string(raw))
	}
}

func TestSchemaCompileAndValidate(t *testing.T) {
	sch := compileAgentResultSchema(t)

	errRes := ErrorResult("manifest_tampered", stringPtr("/tmp/run-01"))
	errRaw, err := json.Marshal(errRes)
	if err != nil {
		t.Fatalf("marshal error result: %v", err)
	}
	validateAgainstSchema(t, sch, errRaw)

	errResNull := ErrorResult("missing_manifest", nil)
	errRawNull, err := json.Marshal(errResNull)
	if err != nil {
		t.Fatalf("marshal null-source error result: %v", err)
	}
	validateAgainstSchema(t, sch, errRawNull)

	badDoc, _ := jsonschema.UnmarshalJSON(strings.NewReader(`{"schema_version":3,"kind":"agent_interaction_result.v1","read_state":"error","error":{"code":"x","source_path":null},"extra":1}`))
	if err := sch.Validate(badDoc); err == nil {
		t.Fatal("expected schema to reject extra property")
	}
}

func TestScenarioCatalogAndDefinitionFiles(t *testing.T) {
	catPath := filepath.Join("..", "..", "benchmarks", "agent-scenarios", "catalog.json")
	rawCat, err := os.ReadFile(catPath)
	if err != nil {
		t.Fatalf("read catalog.json: %v", err)
	}
	var cat struct {
		SchemaVersion int `json:"schema_version"`
		Scenarios     []struct {
			ID                    string            `json:"id"`
			File                  string            `json:"file"`
			Version               string            `json:"version"`
			Default               bool              `json:"default"`
			DisplayName           map[string]string `json:"display_name"`
			Description           map[string]string `json:"description"`
			DefaultContextTier    int64             `json:"default_context_tier"`
			SupportedContextTiers []int64           `json:"supported_context_tiers"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal(rawCat, &cat); err != nil {
		t.Fatalf("parse catalog.json: %v", err)
	}
	if cat.SchemaVersion != 1 || len(cat.Scenarios) != 1 {
		t.Fatalf("unexpected catalog: %+v", cat)
	}
	sc := cat.Scenarios[0]
	if sc.ID != DefaultScenarioID || !sc.Default || sc.DefaultContextTier != Tier200K {
		t.Fatalf("unexpected scenario entry: %+v", sc)
	}
	if sc.DisplayName["en"] == "" || sc.DisplayName["zh-Hans"] == "" {
		t.Fatalf("missing bilingual display_name: %+v", sc.DisplayName)
	}

	defPath := filepath.Join("..", "..", "benchmarks", filepath.FromSlash(sc.File))
	rawDef, err := os.ReadFile(defPath)
	if err != nil {
		t.Fatalf("read scenario definition %s: %v", defPath, err)
	}
	var def map[string]any
	if err := json.Unmarshal(rawDef, &def); err != nil {
		t.Fatalf("parse scenario definition: %v", err)
	}
	if def["id"] != DefaultScenarioID {
		t.Fatalf("scenario def id = %v, want %s", def["id"], DefaultScenarioID)
	}
}

func TestCalibrateTokenizer(t *testing.T) {
	t.Run("tokenize_endpoint", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/v1/tokenize" {
				toks := make([]int, 1024)
				_ = json.NewEncoder(w).Encode(map[string]any{"tokens": toks})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		res := CalibrateTokenizer(context.Background(), srv.URL+"/v1", "tok-1", "test-model", srv.Client())
		if res.Source != CalibrationSourceTokenize || res.SampleTokens == nil || *res.SampleTokens != 1024 || res.BytesPerToken != 4.0 {
			t.Fatalf("unexpected tokenize calibration result: %+v", res)
		}
	})

	t.Run("chat_completions_fallback", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/tokenize":
				http.NotFound(w, r)
			case "/v1/chat/completions":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":      "cmpl-1",
					"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "."}, "finish_reason": "length"}},
					"usage":   map[string]any{"prompt_tokens": 1280, "completion_tokens": 1},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res := CalibrateTokenizer(context.Background(), srv.URL+"/v1", "tok-2", "test-model", srv.Client())
		if res.Source != CalibrationSourceChatProbe || res.SampleTokens == nil || *res.SampleTokens != 1280 || res.BytesPerToken != 3.2 {
			t.Fatalf("unexpected chat fallback calibration result: %+v", res)
		}
	})

	t.Run("heuristic_fallback", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()

		res := CalibrateTokenizer(context.Background(), srv.URL+"/v1", "tok-3", "test-model", srv.Client())
		if res.Source != CalibrationSourceHeuristic || res.SampleTokens != nil || res.BytesPerToken != defaultBytesPerToken {
			t.Fatalf("unexpected heuristic fallback calibration result: %+v", res)
		}
	})

	t.Run("seed_prompt_bytes_clamping", func(t *testing.T) {
		tier128, _ := LookupTierSpec(Tier128K)
		if got := ComputeSeedPromptBytes(tier128.TargetStart, tier128.ContextTier, dimaBaseOverheadBytes, 3.2); got < 200_000 || got > 300_000 {
			t.Fatalf("unexpected 128K dima seed prompt bytes: %d", got)
		}
		if small := ComputeSeedPromptBytes(512, tier128.ContextTier, dimaBaseOverheadBytes, 3.2); small != 0 {
			t.Fatalf("expected 0 for tiny override, got %d", small)
		}
	})
}

func TestMaterializeScenarioAndVerifier(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "workspace")
	tier, _ := LookupTierSpec(Tier128K)
	cal := CalibrationResult{
		Source:                  CalibrationSourceHeuristic,
		SampleBytes:             calibrationSampleBytes,
		BytesPerToken:           3.2,
		DriverBaseOverheadBytes: codexBaseOverheadBytes,
		SeedPromptBytes:         8192,
	}

	mat, err := MaterializeScenario(ws, DefaultScenarioID, tier, cal, codexBaseOverheadBytes)
	if err != nil {
		t.Fatalf("MaterializeScenario failed: %v", err)
	}
	if len(mat.ArchiveFiles) != 4 || len(mat.InitialPrompt) < 4096 {
		t.Fatalf("unexpected materialized scenario: archives=%d promptBytes=%d", len(mat.ArchiveFiles), len(mat.InitialPrompt))
	}

	before, _, err := VerifyWorkspace(ws)
	if err != nil {
		t.Fatalf("VerifyWorkspace before fixes failed: %v", err)
	}
	if before.Passed || before.PassedCount != 1 || before.TotalCount != 5 {
		t.Fatalf("expected 1/5 before fixes, got %+v", before)
	}

	for _, f := range fixedRepoFiles {
		if err := os.WriteFile(filepath.Join(ws, filepath.FromSlash(f.Path)), []byte(f.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	shCmd := exec.Command("sh", "scripts/verify_local.sh")
	shCmd.Dir = ws
	if out, shErr := shCmd.CombinedOutput(); shErr != nil || !strings.Contains(string(out), "ALL CHECKS PASSED") {
		t.Fatalf("verify_local.sh failed: err=%v out=%s", shErr, string(out))
	}

	after, diffText, err := VerifyWorkspace(ws)
	if err != nil {
		t.Fatalf("VerifyWorkspace after fixes failed: %v", err)
	}
	if !after.Passed || after.PassedCount != 5 || after.Score != 1.0 {
		t.Fatalf("expected 5/5 after fixes, got %+v", after)
	}
	if after.DiffSHA256 == nil || len(*after.DiffSHA256) != 64 || !strings.Contains(diffText, "BUG-01") {
		t.Fatalf("unexpected diff metadata: sha=%v len=%d", after.DiffSHA256, len(diffText))
	}
}

func TestRunRefusesOccupiedRunDirAndPreservesArtifacts(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "sealed-run")
	if err := os.MkdirAll(filepath.Join(runDir, "workspace"), 0o700); err != nil {
		t.Fatal(err)
	}
	originals := map[string]string{
		"manifest.json":         `{"sealed":true,"sentinel":"manifest"}`,
		"run.json":              `{"run_id":"orig-1"}`,
		"result.json":           `{"run_id":"orig-1","read_state":"readable"}`,
		"turns.jsonl":           `{"turn_index":1,"prompt_tokens":131072}` + "\n",
		"agent-events.jsonl":    `{"type":"orig"}` + "\n",
		"telemetry.jsonl":       `{"seq":1}` + "\n",
		"workspace/sentinel.tx": "do-not-touch",
	}
	for rel, content := range originals {
		if err := os.WriteFile(filepath.Join(runDir, filepath.FromSlash(rel)), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	_, err := Run(context.Background(), RunOptions{
		RunDir:          runDir,
		UpstreamBaseURL: "http://127.0.0.1:18080/v1",
		ServedModel:     "demo",
		AgentID:         "dima",
		ContextTier:     Tier128K,
	})
	if err == nil || !errors.Is(err, ErrRunDirOccupied) {
		t.Fatalf("expected ErrRunDirOccupied, got %v", err)
	}

	for rel, want := range originals {
		got, rErr := os.ReadFile(filepath.Join(runDir, filepath.FromSlash(rel)))
		if rErr != nil {
			t.Fatalf("artifact %s missing after refused reuse: %v", rel, rErr)
		}
		if string(got) != want {
			t.Fatalf("artifact %s modified after refused reuse: got %q want %q", rel, string(got), want)
		}
	}

	// Single existing artifact (e.g. only turns.jsonl) must also be rejected.
	partialDir := filepath.Join(t.TempDir(), "partial")
	if err := os.MkdirAll(partialDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialDir, "turns.jsonl"), []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), RunOptions{
		RunDir:          partialDir,
		UpstreamBaseURL: "http://127.0.0.1:18080/v1",
		ServedModel:     "demo",
		AgentID:         "dima",
		ContextTier:     Tier128K,
	}); !errors.Is(err, ErrRunDirOccupied) {
		t.Fatalf("expected ErrRunDirOccupied on partial dir, got %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(partialDir, "turns.jsonl"))
	if string(got) != "keep\n" {
		t.Fatalf("partial turns.jsonl modified: %q", string(got))
	}
}

func TestRunChatFallbackCalibrationDoesNotPolluteTurns(t *testing.T) {
	fakeBin := stageFakeDimaForUnitTest(t)
	var calProbeHits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/tokenize") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(body, `"max_tokens":1`) {
			calProbeHits.Add(1)
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"."},"finish_reason":"length"}],"usage":{"prompt_tokens":1024,"completion_tokens":1}}`))
			return
		}
		tokens := 64
		if strings.Contains(body, `"tools"`) {
			tokens = 131072
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":4}}`, tokens)
	}))
	defer upstream.Close()

	runDir := filepath.Join(t.TempDir(), "cal-isolated")
	res, err := Run(context.Background(), RunOptions{
		RunDir:          runDir,
		UpstreamBaseURL: upstream.URL, // Exercise base URL without /v1 suffix too.
		ServedModel:     "demo",
		AgentID:         "dima",
		AgentBinary:     fakeBin,
		ContextTier:     Tier128K,
		Timeout:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if calProbeHits.Load() != 1 {
		t.Fatalf("expected 1 direct chat calibration probe, got %d", calProbeHits.Load())
	}
	if res.Calibration == nil || res.Calibration.Source != CalibrationSourceChatProbe || res.Calibration.BytesPerToken != 4.0 {
		t.Fatalf("unexpected calibration result: %+v", res.Calibration)
	}
	// Only the 2 real agent turns (1 primary + 1 auxiliary) may appear in turns.jsonl — 0 calibration turns!
	if res.TurnsSummary == nil || res.TurnsSummary.TotalRequests != 2 || res.TurnsSummary.PrimaryTurns != 1 || res.TurnsSummary.AuxiliaryTurns != 1 {
		t.Fatalf("expected 1 primary + 1 agent auxiliary turn (0 calibration turns), got %+v", res.TurnsSummary)
	}
	if res.TurnsSummary.TotalPromptTokens == nil || *res.TurnsSummary.TotalPromptTokens != 131072+64 {
		t.Fatalf("unexpected total_prompt_tokens (calibration leaked?): %v", res.TurnsSummary.TotalPromptTokens)
	}
	rawTurns, err := os.ReadFile(filepath.Join(runDir, "turns.jsonl"))
	if err != nil {
		t.Fatalf("read turns.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawTurns)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines in turns.jsonl, got %d:\n%s", len(lines), string(rawTurns))
	}
}

func TestVerifierStripsInlineCommentsDocstringsAndStrings(t *testing.T) {
	writeSrc := func(t *testing.T, rel, content string) string {
		t.Helper()
		ws := t.TempDir()
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return ws
	}

	// Broken quota_guard must NOT false-pass via inline comment, docstring, string literal, or f-string literal.
	for _, tc := range []struct {
		name string
		src  string
	}{
		{"inline_comment", "def is_within_budget(used, limit):\n    return False  # TODO: should be used <= limit\n"},
		{"docstring_and_parens", "def is_within_budget(used, limit):\n    \"\"\"Check used <= limit\"\"\"\n    return (used > limit)\n"},
		{"single_quote_string", "def is_within_budget(used, limit):\n    msg = 'used <= limit'\n    return False\n"},
		{"fstring_literal_text", "def is_within_budget(used, limit):\n    msg = f\"used <= limit: {used}\"\n    return False\n"},
	} {
		t.Run("quota_false_pass_"+tc.name, func(t *testing.T) {
			ws := writeSrc(t, "src/quota_guard.py", tc.src)
			if res := checkBug03QuotaGuard(ws); res.Passed {
				t.Fatalf("expected checkBug03QuotaGuard to fail, got %+v", res)
			}
		})
	}

	// Valid cache_router with inline comment or docstring mentioning time.time() or '#' inside f-string must NOT false-fail.
	for _, tc := range []struct {
		name string
		src  string
	}{
		{"inline_comment", "def build_cache_key(tenant_id, prefix_version, route_key):\n    return f\"{tenant_id}:{prefix_version}:{route_key}\"  # removed time.time()\n"},
		{"docstring_mentions_time", "def build_cache_key(tenant_id, prefix_version, route_key):\n    \"\"\"No longer uses time.time() or request_timestamp.\"\"\"\n    return f\"{tenant_id}:{prefix_version}:{route_key}\"\n"},
		{"hash_in_fstring", "def build_cache_key(tenant_id, prefix_version, route_key):\n    return f\"{tenant_id}#{prefix_version}#{route_key}\"\n"},
	} {
		t.Run("cache_valid_"+tc.name, func(t *testing.T) {
			ws := writeSrc(t, "src/cache_router.py", tc.src)
			if res := checkBug02CacheRouter(ws); !res.Passed {
				t.Fatalf("expected checkBug02CacheRouter to pass, got %+v", res)
			}
		})
	}

	// Volatile timestamp inside an f-string expression must still fail.
	wsVolatile := writeSrc(t, "src/cache_router.py", "def build_cache_key(tenant_id, prefix_version, route_key):\n    return f\"{tenant_id}:{prefix_version}:{route_key}:{time.time()}\"\n")
	if res := checkBug02CacheRouter(wsVolatile); res.Passed {
		t.Fatalf("expected volatile f-string expression to fail, got %+v", res)
	}
}
