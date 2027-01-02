package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/matrix"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
)

func TestEvalTTYHumanOutputAndJSONContract(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "eval-out")
	reportPath := filepath.Join(outDir, "matrix", "report", "studio.json")
	writeJSONFile(t, reportPath, M{
		"schema_version": 3,
		"kind":           "studio-report.v1",
		"runs": []any{
			M{
				"source": M{"run_id": "eval-org-repo-0123456-zh-smoke", "path": outDir},
				"model":  "model.gguf",
				"facets": M{"bundle_label": "zh-smoke"},
				"dashboard": M{
					"quality": M{"numerator": 20, "denominator": 24, "excluded": 0, "complete": true},
					"throughput": M{
						"decode_tokens_per_second": 42.5,
						"output_tokens_per_second": 38.2,
					},
				},
			},
		},
	})

	runWith := func(tty bool, args []string) (int, string, string) {
		origTTY := evalStdoutIsTTY
		t.Cleanup(func() { evalStdoutIsTTY = origTTY })
		evalStdoutIsTTY = func() bool { return tty }
		return captureStdio(t, func() int {
			deps := defaultEvalDeps()
			deps.isTTYFn = func() bool { return tty }
			deps.homeDirFn = func() (string, error) { return t.TempDir(), nil }
			deps.hostnameFn = func() (string, error) { return "test-node", nil }
			deps.inspectFn = func(context.Context, provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error) {
				return evalTestInspect(), nil
			}
			deps.inspectLocalFn = func(context.Context, modelguard.LocalInspectRequest, modelguard.Policy) (modelguard.Report, error) {
				return modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}, nil
			}
			deps.acquireFn = func(_ context.Context, o provisioning.ModelAcquireOptions, _ string, _, _ bool) (map[string]any, error) {
				return evalTestAcquireDet(o.OutDir), nil
			}
			deps.matrixRunFn = func(_ context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
				dir := o.OutDir
				return exitOK, matrix.CommandEnvelope{
					Command: "matrix run", Status: "complete", Completeness: "complete", EvidenceDir: &dir,
					Details: map[string]any{"studio_report": reportPath},
				}, nil
			}
			return runEvalWithDeps(context.Background(), args, deps)
		})
	}

	baseArgs := []string{"https://huggingface.co/org/repo", "--suite", "zh-smoke", "--out", outDir, "--yes"}

	code, humanOut, _ := runWith(true, baseArgs)
	want(t, code == exitOK, "tty eval code=%d out=%q", code, humanOut)
	want(t, !strings.HasPrefix(strings.TrimSpace(humanOut), "{"), "TTY eval without --json must not dump raw JSON: %q", humanOut)
	for _, needle := range []string{"org/repo", "zh-smoke", "20/24", "83.3%", "42.5 tok/s", reportPath, "inferyard eval "} {
		want(t, strings.Contains(humanOut, needle), "TTY eval human summary missing %q:\n%s", needle, humanOut)
	}

	code, jsonOut, _ := runWith(true, append(append([]string{}, baseArgs...), "--json"))
	env := decodeJSONEnv(t, jsonOut)
	want(t, code == exitOK && env["status"] == "completed", "TTY eval --json must emit JSON: code=%d env=%+v", code, env)

	code, pipeOut, _ := runWith(false, baseArgs)
	env = decodeJSONEnv(t, pipeOut)
	want(t, code == exitOK && env["status"] == "completed", "non-TTY eval must preserve JSON: code=%d env=%+v", code, env)
}

func TestEmitCmdErrorActionableStderrPreservesJSON(t *testing.T) {
	t.Run("preflight_includes_code_and_redacts_secret", func(t *testing.T) {
		code, stdout, stderr := captureStdio(t, func() int {
			return emitCmdError("run", &evidence.PreflightError{
				Code:    "endpoint_auth_failed",
				Message: "upstream rejected Bearer super-secret-tok-777",
			}, cmdErrCfg{})
		})
		want(t, code == exitBlocked, "code=%d", code)
		want(t, strings.Contains(stderr, "preflight blocked (endpoint_auth_failed)"), "stderr missing code: %q", stderr)
		want(t, !strings.Contains(stderr, "super-secret-tok-777"), "stderr leaked secret: %q", stderr)
		want(t, strings.Contains(strings.ToLower(stderr), "api-key") || strings.Contains(strings.ToLower(stderr), "credentials"), "stderr missing actionable hint: %q", stderr)
		var env map[string]any
		noErr(t, json.Unmarshal([]byte(strings.TrimSpace(stdout)), &env))
		det := env["details"].(map[string]any)
		want(t, det["reason"] == "endpoint_auth_failed", "stdout details.reason=%v", det["reason"])
	})

	t.Run("hostlock_includes_code_and_recovery_hint", func(t *testing.T) {
		code, stdout, stderr := captureStdio(t, func() int {
			return emitCmdError("run", &hostlock.Error{
				Code:    "host_lock_dirty",
				Message: "stale host lock found",
			}, cmdErrCfg{})
		})
		want(t, code == exitBlocked, "code=%d", code)
		want(t, strings.Contains(stderr, "preflight blocked (host_lock_dirty)"), "stderr missing code: %q", stderr)
		want(t, strings.Contains(stderr, "--recovery-confirm"), "stderr missing recovery hint: %q", stderr)
		env := decodeJSONEnv(t, stdout)
		want(t, env["status"] == "blocked", "stdout status=%v", env["status"])
	})

	t.Run("evidence_errors_include_code_and_verify_hint", func(t *testing.T) {
		for _, errVal := range []error{
			&evidence.EvidenceError{Code: "derived_evidence_damaged", Message: "summary checksum mismatch"},
			&analysis.EvidenceError{Code: "missing_evidence"},
		} {
			code, stdout, stderr := captureStdio(t, func() int {
				return emitCmdError("verify", errVal, cmdErrCfg{})
			})
			want(t, code == exitError, "code=%d", code)
			want(t, strings.Contains(stderr, "(") && strings.Contains(stderr, "verify"), "stderr missing code/hint: %q", stderr)
			env := decodeJSONEnv(t, stdout)
			want(t, env["status"] == "error", "stdout status=%v", env["status"])
		}
	})
}
