package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/tuning"
)

func TestRootHelpGroupedAndComplete(t *testing.T) {
	code, out, errOut := captureStdio(t, func() int { return run([]string{"--help"}) })
	want(t, code == exitOK && errOut == "", "root --help failed: code=%d err=%q", code, errOut)
	for _, heading := range []string{"Quick start:", "Models & engines:", "Benchmarks & tuning:", "Community & maintenance:"} {
		want(t, strings.Contains(out, heading), "root --help missing section %q:\n%s", heading, out)
	}
	qsIdx := strings.Index(out, "Quick start:")
	meIdx := strings.Index(out, "Models & engines:")
	want(t, qsIdx > 0 && meIdx > qsIdx, "Quick start must lead before other sections:\n%s", out)
	quickSection := out[qsIdx:meIdx]
	for _, q := range []string{"eval", "device-check", "catalog recommend", "launch", "doctor"} {
		want(t, strings.Contains(quickSection, q), "Quick start missing %q:\n%s", q, quickSection)
	}
	allCommands := []string{
		"init", "bundles", "progress", "device-check", "memory-check", "catalogue", "catalog",
		"config", "auth", "submit", "feedback", "plan", "probe", "run", "resume", "verify",
		"agent-bench", "report", "compare", "compare-engines", "compare-plan", "assets",
		"service", "serve", "launch", "tune", "model", "runtime", "engine", "ext", "matrix",
		"eval", "clean", "doctor", "update", "mcp",
	}
	for _, cmd := range allCommands {
		want(t, strings.Contains(out, cmd), "root --help dropped command %q:\n%s", cmd, out)
	}
	want(t, !strings.Contains(out, "_internal"), "root --help must not expose _internal:\n%s", out)
}

func TestCommandHelpDoubleDashTypesEnumsDefaultsAndEvalPositional(t *testing.T) {
	code, evalOut, _ := captureStdio(t, func() int { return run([]string{"eval", "--help"}) })
	want(t, code == exitOK, "eval --help failed: %d", code)
	for _, tok := range []string{
		"usage: inferyard eval [<url>] [options]",
		"--suite <repeatable>",
		"--context <int>",
		"-y, --yes",
		"--dry-run",
		"(default: auto)",
		"(default: 1800)",
	} {
		want(t, strings.Contains(evalOut, tok), "eval --help missing %q:\n%s", tok, evalOut)
	}

	code, strataOut, _ := captureStdio(t, func() int { return run([]string{"tune", "strata", "--help"}) })
	want(t, code == exitOK, "tune strata --help failed: %d", code)
	for _, tok := range []string{
		"usage: inferyard tune strata [options]",
		"--model <string>",
		"[required]",
		"--mode <string>",
		"{quick|thorough}",
		"(default: quick)",
		"--use <string>",
		"{chat|coding}",
		"--plan",
	} {
		want(t, strings.Contains(strataOut, tok), "tune strata --help missing %q:\n%s", tok, strataOut)
	}
	for _, line := range strings.Split(strataOut, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "-") && !strings.HasPrefix(trimmed, "--") {
			want(t, len(trimmed) >= 3 && trimmed[2] == ',', "long flag rendered with single dash: %q", line)
		}
	}

	code, authOut, _ := captureStdio(t, func() int { return run([]string{"auth", "login", "--help"}) })
	want(t, code == exitOK, "auth login --help failed: %d", code)
	for _, tok := range []string{"--no-browser", "--port <int>", "--timeout-seconds <float>", "(default: 180)"} {
		want(t, strings.Contains(authOut, tok), "auth login --help missing %q:\n%s", tok, authOut)
	}

	code, bindOut, _ := captureStdio(t, func() int { return run([]string{"config", "bind", "--help"}) })
	want(t, code == exitOK, "config bind --help failed: %d", code)
	for _, tok := range []string{"--candidate <string>", "--pid <int>", "--endpoint <string>", "--out <string>", "[required]"} {
		want(t, strings.Contains(bindOut, tok), "config bind --help missing %q:\n%s", tok, bindOut)
	}
}

func TestTuneStrataNextStepsIncludeConfigBind(t *testing.T) {
	var buf bytes.Buffer
	printStrataTuneResultHuman(&buf, "Qwen4-35B-A3B", 16384, tuning.StrataTuneResult{Outcome: "tuned"}, "/tmp/strata-tuned.json", "/opt/strata/installation.json", "/tmp/base.json")
	out := buf.String()
	want(t, strings.Contains(out, "inferyard config create --installation") && strings.Contains(out, "--out ./bench-cand"),
		"next steps missing config create:\n%s", out)
	want(t, strings.Contains(out, "inferyard config bind --candidate ./bench-cand/candidate.toml --pid <server_pid> --endpoint http://127.0.0.1:48857 --out ./bench-bound"),
		"next steps missing valid config bind command:\n%s", out)
	want(t, strings.Contains(out, "inferyard run --config ./bench-bound/config.toml"),
		"next steps must run bound ./bench-bound/config.toml:\n%s", out)
	want(t, !strings.Contains(out, "inferyard run --config ./bench-cand/candidate.toml"),
		"next steps must not pass unbound candidate.toml to inferyard run:\n%s", out)
	want(t, strings.Contains(out, "inferyard submit --run"), "next steps missing submit:\n%s", out)
}

func TestCleanTTYHumanOutputAndJSONContract(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "ws")
	writeTestFile(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`), 0o644)
	writeTestFile(t, filepath.Join(ws, "candidates", "c1", "prep.json"), []byte(`{"a":1}`), 0o644)

	origTTY := cleanStdoutIsTTY
	t.Cleanup(func() { cleanStdoutIsTTY = origTTY })

	cleanStdoutIsTTY = func() bool { return true }
	code, humanOut, _ := captureStdio(t, func() int {
		return run([]string{"clean", "--workspace", ws, "--dry-run"})
	})
	want(t, code == exitOK && !strings.HasPrefix(strings.TrimSpace(humanOut), "{") && strings.Contains(strings.ToLower(humanOut), "dry run"),
		"expected human summary on TTY without --json, got code=%d out=%q", code, humanOut)

	code, jsonOut, _ := captureStdio(t, func() int {
		return run([]string{"clean", "--workspace", ws, "--dry-run", "--json"})
	})
	env := decodeJSONEnv(t, jsonOut)
	want(t, code == exitOK && env["status"] == "dry_run", "TTY with --json must emit JSON: code=%d env=%+v", code, env)

	cleanStdoutIsTTY = func() bool { return false }
	code, pipeOut, _ := captureStdio(t, func() int {
		return run([]string{"clean", "--workspace", ws, "--dry-run"})
	})
	env = decodeJSONEnv(t, pipeOut)
	want(t, code == exitOK && env["status"] == "dry_run", "non-TTY without --json must preserve JSON: code=%d env=%+v", code, env)
}
