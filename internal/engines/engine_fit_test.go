package engines

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/embedded"
)

func TestEngineFitEnginesMaterializesAndRunsHelp(t *testing.T) {
	ctx := context.Background()
	stateDir := filepath.Join(t.TempDir(), "node-state")

	res, err := EngineFitEngines(ctx, stateDir)
	if err != nil {
		t.Fatalf("EngineFitEngines error: %v", err)
	}
	if res.ExitCode != 0 || res.Status != "listed" || res.Completeness != "complete" || len(res.Limitations) != 0 {
		t.Fatalf("unexpected execution metadata: %+v", res)
	}
	if res.Details["schema_version"] != 3 ||
		res.Details["definition"] != "engine_fit_capabilities.v1" ||
		res.Details["diagnostic"] != true ||
		res.Details["performance_comparison_qualified"] != false {
		t.Fatalf("unexpected top-level details: %v", res.Details)
	}

	enginesList, ok := res.Details["engines"].([]any)
	if !ok || len(enginesList) != 4 {
		t.Fatalf("expected 4 engine entries, got %T %v", res.Details["engines"], res.Details["engines"])
	}
	wantIDs := []string{"vllm", "llama-cpp", "mlx-lm", "ollama"}
	var serverScript string
	for i, wantID := range wantIDs {
		entry := enginesList[i].(map[string]any)
		if entry["id"] != wantID {
			t.Fatalf("engines[%d].id = %v, want %s", i, entry["id"], wantID)
		}
		if wantID == "mlx-lm" {
			serverScript, _ = entry["server_script"].(string)
		}
		if wantID == "ollama" {
			if entry["idle_source"] != nil || entry["execution"] != "blocked" {
				t.Fatalf("unexpected ollama entry: %v", entry)
			}
			plats, ok := entry["platforms"].([]string)
			if !ok || len(plats) != 0 {
				t.Fatalf("expected empty platforms slice for ollama, got %#v", entry["platforms"])
			}
		}
	}

	if serverScript == "" {
		t.Fatal("mlx-lm server_script is empty")
	}
	if !strings.HasSuffix(filepath.ToSlash(serverScript), "/engine_fit/mlx_server.py") {
		t.Fatalf("unexpected server_script path: %s", serverScript)
	}
	if !isRegularFile(serverScript) {
		t.Fatalf("server_script does not exist on disk: %s", serverScript)
	}

	// Verify BOTH engine_fit/mlx_server.py and sibling local_engine/mlx_server.py exist immediately.
	formalScript := filepath.Join(filepath.Dir(filepath.Dir(serverScript)), "local_engine", "mlx_server.py")
	if !isRegularFile(formalScript) {
		t.Fatalf("sibling formal mlx_server.py does not exist on disk: %s", formalScript)
	}

	diagWant, formalWant, err := embedded.MLXScriptBytes()
	if err != nil {
		t.Fatalf("embedded.MLXScriptBytes: %v", err)
	}
	diagGot, err := os.ReadFile(serverScript)
	if err != nil || string(diagGot) != string(diagWant) {
		t.Fatalf("diagnostic script mismatch: err=%v len=%d want=%d", err, len(diagGot), len(diagWant))
	}
	formalGot, err := os.ReadFile(formalScript)
	if err != nil || string(formalGot) != string(formalWant) {
		t.Fatalf("formal script mismatch: err=%v len=%d want=%d", err, len(formalGot), len(formalWant))
	}

	// If a host python3 interpreter is present, also verify the embedded mlx_server.py parses --help.
	if pyBin, err := exec.LookPath("python3"); err == nil {
		cmd := exec.CommandContext(ctx, pyBin, "-B", serverScript, "--help")
		out, runErr := cmd.CombinedOutput()
		if runErr != nil {
			t.Fatalf("python3 %s --help failed: %v\noutput:\n%s", serverScript, runErr, string(out))
		}
		if !strings.Contains(string(out), "--model") {
			t.Fatalf("expected --model in --help output, got:\n%s", string(out))
		}
	}
}
