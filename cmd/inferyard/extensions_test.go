package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"inferyard/internal/engine"
	"inferyard/internal/extensions"
)

func captureStdoutRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()
	code := run(args)
	_ = w.Close()
	os.Stdout = origStdout
	<-done
	_ = r.Close()
	return code, buf.String()
}

func stageExampleExtensions(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	exDir := filepath.Join(repoRoot(t), "internal", "extensions", "examples")
	copyOne := func(relSrc, relDst string) {
		raw, err := os.ReadFile(filepath.Join(exDir, relSrc))
		if err != nil {
			t.Fatalf("read example %s: %v", relSrc, err)
		}
		dst := filepath.Join(root, relDst)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
	}
	copyOne("sglang.engine.json", filepath.Join("engines", "sglang.engine.json"))
	copyOne(filepath.Join("eval_echo_py", "extension.json"), filepath.Join("evals", "echo", "extension.json"))
	copyOne(filepath.Join("eval_echo_py", "eval_echo.py"), filepath.Join("evals", "echo", "eval_echo.py"))
	copyOne(filepath.Join("tuner_py", "extension.json"), filepath.Join("tuners", "demo", "extension.json"))
	copyOne(filepath.Join("tuner_py", "tuner.py"), filepath.Join("tuners", "demo", "tuner.py"))
	copyOne(filepath.Join("agents", "pi_py", "extension.json"), filepath.Join("agents", "pi_py", "extension.json"))
	copyOne(filepath.Join("agents", "pi_py", "pi_agent.py"), filepath.Join("agents", "pi_py", "pi_agent.py"))
	copyOne(filepath.Join("agents", "dsh_py", "extension.json"), filepath.Join("agents", "dsh_py", "extension.json"))
	copyOne(filepath.Join("agents", "dsh_py", "dsh_agent.py"), filepath.Join("agents", "dsh_py", "dsh_agent.py"))
	copyOne(filepath.Join("clients", "custom-cli.client.json"), filepath.Join("clients", "custom-cli.client.json"))
	return root
}

func TestCLIExtListAndCheck(t *testing.T) {
	t.Cleanup(func() {
		extensions.ApplyToCore(nil)
		resetExtensionsLoadOnceForTest()
	})
	extDir := stageExampleExtensions(t)

	code, out := captureStdoutRun(t, "ext", "list", "--ext-dir", extDir)
	if code != exitOK {
		t.Fatalf("ext list exit=%d out=%s", code, out)
	}
	var doc struct {
		Status  string `json:"status"`
		Details struct {
			Engines []struct {
				ID         string `json:"id"`
				Registered bool   `json:"registered"`
			} `json:"engines"`
			Evals []struct {
				ID string `json:"id"`
			} `json:"evals"`
			Tuners []struct {
				ID string `json:"id"`
			} `json:"tuners"`
			Agents []struct {
				ID         string `json:"id"`
				Registered bool   `json:"registered"`
			} `json:"agents"`
			Clients []struct {
				ID         string `json:"id"`
				Kind       string `json:"kind"`
				Registered bool   `json:"registered"`
			} `json:"clients"`
			Diagnostics []any `json:"diagnostics"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal ext list: %v (%s)", err, out)
	}
	if len(doc.Details.Engines) != 1 || doc.Details.Engines[0].ID != "sglang" || !doc.Details.Engines[0].Registered {
		t.Fatalf("unexpected ext list engines: %+v", doc.Details.Engines)
	}
	if len(doc.Details.Evals) != 1 || doc.Details.Evals[0].ID != "ext:echo-demo" {
		t.Fatalf("unexpected ext list evals: %+v", doc.Details.Evals)
	}
	if len(doc.Details.Tuners) != 1 || doc.Details.Tuners[0].ID != "ext-tuner-demo" {
		t.Fatalf("unexpected ext list tuners: %+v", doc.Details.Tuners)
	}
	if len(doc.Details.Agents) != 2 || doc.Details.Agents[0].ID != "dsh" || !doc.Details.Agents[0].Registered || doc.Details.Agents[1].ID != "pi" || !doc.Details.Agents[1].Registered {
		t.Fatalf("unexpected ext list agents: %+v", doc.Details.Agents)
	}
	if len(doc.Details.Clients) != 1 || doc.Details.Clients[0].ID != "custom-cli" || doc.Details.Clients[0].Kind != "declarative" || !doc.Details.Clients[0].Registered {
		t.Fatalf("unexpected ext list clients: %+v", doc.Details.Clients)
	}
	if len(doc.Details.Diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics, got %+v", doc.Details.Diagnostics)
	}

	if _, err := exec.LookPath("python3"); err == nil {
		code, out = captureStdoutRun(t, "ext", "check", "--ext-dir", extDir)
		if code != exitOK {
			t.Fatalf("ext check exit=%d out=%s", code, out)
		}
	}

	// Corrupt one spec and confirm ext check exits blocked with diagnostics.
	if err := os.WriteFile(filepath.Join(extDir, "engines", "bad.json"), []byte(`{"schema_version":99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = captureStdoutRun(t, "ext", "check", "--ext-dir", extDir)
	if code != exitBlocked {
		t.Fatalf("ext check with invalid file: exit=%d want=%d out=%s", code, exitBlocked, out)
	}
}

func TestMetadataCommandsDoNotLoadExtensions(t *testing.T) {
	t.Cleanup(func() {
		extensions.ApplyToCore(nil)
		resetExtensionsLoadOnceForTest()
	})
	extensions.ApplyToCore(nil)
	resetExtensionsLoadOnceForTest()

	extDir := stageExampleExtensions(t)
	t.Setenv(extensions.EnvExtDir, extDir)

	for _, args := range [][]string{{"--help"}, {"--version"}, {"--schema", "config_input"}} {
		code, _ := captureStdoutRun(t, args...)
		if code != exitOK {
			t.Fatalf("args %v exit=%d", args, code)
		}
		if engine.Has("sglang") {
			t.Fatalf("metadata command %v unexpectedly loaded external extensions", args)
		}
	}
}

func TestVerifyAndReportCommandsLoadExtensionsAndSchemasAcceptExternalIDs(t *testing.T) {
	t.Cleanup(func() {
		extensions.ApplyToCore(nil)
		resetExtensionsLoadOnceForTest()
	})

	for _, cmd := range []string{"verify", "report", "mcp", "community", "engine", "serve", "config", "run"} {
		if !commandsUsingExtensions[cmd] {
			t.Fatalf("expected command %q in commandsUsingExtensions", cmd)
		}
	}

	extDir := stageExampleExtensions(t)
	t.Setenv(extensions.EnvExtDir, extDir)
	extensions.ApplyToCore(nil)
	resetExtensionsLoadOnceForTest()

	ensureExtensionsLoaded("verify")
	if !engine.Has("sglang") {
		t.Fatal("ensureExtensionsLoaded(verify) did not register external engine sglang")
	}

	// Verify manifest, engine_check, and matrix_plan schemas accept canonical external IDs.
	for _, name := range []string{"manifest", "engine_check", "matrix_plan"} {
		code, out := captureStdoutRun(t, "--schema", name)
		if code != exitOK || bytes.Contains([]byte(out), []byte(`"llama-cpp"`)) {
			// Check only that family enum was replaced by canonical pattern.
			if !bytes.Contains([]byte(out), []byte(`^[a-z0-9][a-z0-9._-]{0,39}$`)) {
				t.Fatalf("schema %s missing canonical family pattern: exit=%d", name, code)
			}
		}
	}
}

func TestCLITuneDispatchesExternalTunerStrategy(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	t.Cleanup(func() {
		extensions.ApplyToCore(nil)
		resetExtensionsLoadOnceForTest()
	})
	extensions.ApplyToCore(nil)
	resetExtensionsLoadOnceForTest()

	extDir := stageExampleExtensions(t)
	t.Setenv(extensions.EnvExtDir, extDir)

	modelDir := t.TempDir()
	code, out := captureStdoutRun(t, "tune", "sglang", "--model", modelDir, "--plan", "--json")
	if code != exitOK {
		t.Fatalf("inferyard tune sglang --plan --json exit=%d out=%s", code, out)
	}
	var doc struct {
		Status  string `json:"status"`
		Details struct {
			Engine string `json:"engine"`
			Plan   struct {
				Supported bool  `json:"supported"`
				Try       []any `json:"try"`
			} `json:"plan"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal tune output: %v (%s)", err, out)
	}
	if doc.Status != "planned" || doc.Details.Engine != "sglang" || !doc.Details.Plan.Supported || len(doc.Details.Plan.Try) == 0 {
		t.Fatalf("expected external sglang plan with arms, got %+v (raw=%s)", doc, out)
	}
}
