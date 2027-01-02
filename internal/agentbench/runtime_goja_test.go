package agentbench

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dop251/goja"
)

func TestGojaSandboxSecurityPolyfillsAndTimeout(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "dummy.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("write dummy file: %v", err)
	}

	ok, msg, _ := RunScript(ws, "sec_check.js", `
		const assert = require("assert");
		const fs = require("fs");
		assert.throws(() => fs.readFileSync("/etc/hosts", "utf8"), /sandbox access denied/i);
		assert.throws(() => fs.readFileSync("../../etc/hosts", "utf8"), /sandbox access denied/i);
		assert.throws(() => fs.existsSync("/etc/hosts"), /sandbox access denied/i);
		assert.throws(() => require("../../etc/hosts"), /sandbox access denied/i);
	`)
	if !ok {
		t.Fatalf("sandbox security check failed: %s", msg)
	}

	sb, err := NewGojaSandbox(ws)
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}
	_, err = sb.runWithTimeout(PerTestTimeout, func() (goja.Value, error) {
		return sb.vm.RunScript("polyfill_test.js", `
			console.log("hello-out");
			console.error("hello-err");
			if (!Object.hasOwn({ a: 1 }, "a")) throw new Error("Object.hasOwn failed");
			if ([10, 20, 30].at(-1) !== 30) throw new Error("Array.at failed");
			if ([3, 1, 2].toSorted().join(",") !== "1,2,3") throw new Error("Array.toSorted failed");
			if ([1, 2, 3].toReversed().join(",") !== "3,2,1") throw new Error("Array.toReversed failed");
			if ([1, 4, 2, 5].findLast(x => x % 2 === 0) !== 2) throw new Error("Array.findLast failed");
			if ([1, 4, 2, 5].findLastIndex(x => x % 2 === 0) !== 2) throw new Error("Array.findLastIndex failed");
			if ("a-b-c".replaceAll("-", "_") !== "a_b_c") throw new Error("String.replaceAll failed");
			if (Math.trunc(-4.9) !== -4 || Math.trunc(4.9) !== 4) throw new Error("Math.trunc failed");
			if ([1, [2, [3]]].flat(2).join(",") !== "1,2,3") throw new Error("Array.flat failed");
			if ([1, 2].flatMap(x => [x, x * 10]).join(",") !== "1,10,2,20") throw new Error("Array.flatMap failed");
			const objFromEntries = Object.fromEntries([["k1", 1], ["k2", 2]]);
			if (objFromEntries.k1 !== 1 || objFromEntries.k2 !== 2) throw new Error("Object.fromEntries failed");
			const orig = { x: [1, 2], d: new Date(1000) };
			orig.self = orig;
			const cloned = structuredClone(orig);
			if (cloned === orig || cloned.self !== cloned || cloned.d.getTime() !== 1000) {
				throw new Error("structuredClone failed");
			}
			if (typeof globalThis !== "object") throw new Error("globalThis missing");
		`)
	})
	if err != nil {
		t.Fatalf("polyfill test failed: %v", err)
	}
	stdout, stderr := sb.DrainConsole()
	if len(stdout) != 1 || stdout[0] != "hello-out" || len(stderr) != 1 || stderr[0] != "hello-err" {
		t.Fatalf("unexpected console capture: stdout=%v stderr=%v", stdout, stderr)
	}

	ok, msg, _ = RunScript(ws, "crypto_check.js", `
		const assert = require("assert");
		const crypto = require("crypto");
		const hex = crypto.createHash("sha256").update("abc").digest("hex");
		const b64 = crypto.createHash("sha256").update("abc").digest("base64");
		assert.strictEqual(hex, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
		assert.strictEqual(b64, "ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0=");
	`)
	if !ok {
		t.Fatalf("crypto check failed: %s", msg)
	}

	start := time.Now()
	ok, msg, _ = RunScript(ws, "timeout_check.js", `while (true) {}`)
	elapsed := time.Since(start)
	if ok {
		t.Fatal("expected infinite loop to time out, but it passed")
	}
	if !strings.Contains(msg, "timed out") {
		t.Fatalf("expected timeout error message, got: %s", msg)
	}
	if elapsed >= 2500*time.Millisecond {
		t.Fatalf("expected infinite loop interrupt in < 2.5s, took %v", elapsed)
	}
}

func TestAgentBenchTestCLIAntiCheatingBoundary(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "ws")
	tier, _ := LookupTierSpec(Tier200K)
	cal := CalibrationResult{BytesPerToken: 3.2, SeedPromptBytes: 1024}
	if _, err := MaterializeScenario(ws, ScenarioIDRadixKVv2, tier, cal, dimaBaseOverheadBytes); err != nil {
		t.Fatalf("MaterializeScenario(v2): %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runAgentBenchTestCLI([]string{"--dir", ws}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("baseline __agent-bench-test exit=%d, want 1\nstdout=%s\nstderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "Summary: 5/10 passed, 5 failed") {
		t.Fatalf("unexpected baseline summary:\n%s", stdout.String())
	}

	for _, badArgs := range [][]string{
		{"--dir", ws, "--holdout"},
		{"--dir", ws, "--verify"},
		{"--dir", ws, "verify"},
		{"--dir", ws, "holdout/l1_module_loads_clean.js"},
	} {
		stdout.Reset()
		stderr.Reset()
		if got := runAgentBenchTestCLI(badArgs, &stdout, &stderr); got != 2 {
			t.Fatalf("anti-cheating CLI accepted %v with exit=%d, want 2 (stdout=%q stderr=%q)", badArgs, got, stdout.String(), stderr.String())
		}
	}
}

func TestDimaDriverIsolationAndTierOutputLimits(t *testing.T) {
	envMap := dimaProcessEnvMap("/tmp/iy-isolated-home", "tok-abc", "/usr/local/bin/inferyard")
	if envMap["HOME"] != "/tmp/iy-isolated-home" {
		t.Fatalf("expected isolated HOME, got %q", envMap["HOME"])
	}
	if envMap["INFERYARD_TEST_BIN"] != "/usr/local/bin/inferyard" {
		t.Fatalf("expected INFERYARD_TEST_BIN to be propagated, got %q", envMap["INFERYARD_TEST_BIN"])
	}
	envSlice := sanitizedEnv([]string{"OPENAI_", "ANTHROPIC_", "GEMINI_", "DIM_"}, envMap)
	var seenHome, seenBin bool
	for _, kv := range envSlice {
		if kv == "HOME=/tmp/iy-isolated-home" {
			seenHome = true
		}
		if kv == "INFERYARD_TEST_BIN=/usr/local/bin/inferyard" {
			seenBin = true
		}
	}
	if !seenHome || !seenBin {
		t.Fatalf("sanitizedEnv missing isolated HOME (%v) or INFERYARD_TEST_BIN (%v)", seenHome, seenBin)
	}
	codexEnv := codexProcessEnvMap("/tmp/codex-home", "tok-xyz", "/usr/local/bin/inferyard")
	if codexEnv["INFERYARD_TEST_BIN"] != "/usr/local/bin/inferyard" || codexEnv["CODEX_HOME"] != "/tmp/codex-home" {
		t.Fatalf("unexpected codex env map: %+v", codexEnv)
	}

	for _, tc := range []struct {
		tier    int64
		wantOut int64
		wantTok int64
	}{
		{Tier128K, 8192, 8192},
		{Tier200K, 16384, 16384},
		{Tier256K, 16384, 16384},
		{4096, 1024, 1024},
	} {
		cfgPath := filepath.Join(t.TempDir(), "model-config.json")
		if err := writeDimaModelConfig(cfgPath, "openai-chat", "http://127.0.0.1:9999/v1", "demo", tc.tier); err != nil {
			t.Fatalf("writeDimaModelConfig(%d): %v", tc.tier, err)
		}
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read config: %v", err)
		}
		var doc struct {
			Providers []struct {
				Models []struct {
					ContextWindow   int64 `json:"contextWindow"`
					MaxOutputTokens int64 `json:"maxOutputTokens"`
					Config          struct {
						MaxTokens int64 `json:"maxTokens"`
					} `json:"config"`
				} `json:"models"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Providers) != 1 || len(doc.Providers[0].Models) != 1 {
			t.Fatalf("decode config(%d): err=%v raw=%s", tc.tier, err, string(raw))
		}
		m := doc.Providers[0].Models[0]
		if m.MaxOutputTokens != tc.wantOut || m.Config.MaxTokens != tc.wantTok {
			t.Fatalf("tier %d limits = (maxOutputTokens=%d, maxTokens=%d), want (%d, %d)",
				tc.tier, m.MaxOutputTokens, m.Config.MaxTokens, tc.wantOut, tc.wantTok)
		}
		if tierSpec, ok := LookupTierSpec(tc.tier); ok {
			compactionLine := float64(tc.tier-m.MaxOutputTokens) * 0.90
			if compactionLine < float64(tierSpec.SweetSpotMinPeak) {
				t.Fatalf("tier %d compaction trigger %.0f < SweetSpotMinPeak %d", tc.tier, compactionLine, tierSpec.SweetSpotMinPeak)
			}
		}
	}
}

func TestIsCompleteEvaluationSemantics(t *testing.T) {
	makeRes := func(status string, exitCode int, timedOut, cancelled bool) *Result {
		return &Result{
			Metrics:   &CommunityAgentMetrics{CompletionStatus: status},
			Execution: &ExecutionSummary{DriverExitCode: exitCode, TimedOut: timedOut, Cancelled: cancelled},
		}
	}
	if IsCompleteEvaluation(nil) || IsCompleteEvaluation(&Result{}) {
		t.Fatal("nil or empty Result must not be complete")
	}
	if !IsCompleteEvaluation(makeRes(CompletionStatusCompleted, 0, false, false)) {
		t.Fatal("completed with exit 0 must be complete")
	}
	if !IsCompleteEvaluation(makeRes(CompletionStatusTaskFailed, 0, false, false)) {
		t.Fatal("task_failed with exit 0 must be complete")
	}
	for _, status := range []string{
		CompletionStatusTimeout,
		CompletionStatusContextOverflow,
		CompletionStatusToolProtocolError,
		CompletionStatusEngineError,
		CompletionStatusCancelled,
	} {
		if IsCompleteEvaluation(makeRes(status, 0, false, false)) {
			t.Fatalf("status %q must not be complete", status)
		}
	}
	if IsCompleteEvaluation(makeRes(CompletionStatusTaskFailed, 1, false, false)) {
		t.Fatal("task_failed with nonzero exit must not be complete")
	}
	if IsCompleteEvaluation(makeRes(CompletionStatusCompleted, 1, false, false)) {
		t.Fatal("completed with nonzero exit must not be complete")
	}
	if IsCompleteEvaluation(makeRes(CompletionStatusTaskFailed, 0, true, false)) {
		t.Fatal("timed out run must not be complete")
	}
	if IsCompleteEvaluation(makeRes(CompletionStatusTaskFailed, 0, false, true)) {
		t.Fatal("cancelled run must not be complete")
	}
}
