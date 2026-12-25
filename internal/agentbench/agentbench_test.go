package agentbench

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/schemas"
)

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
