package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/platforms"
)

func decodeJSONMap(t *testing.T, label string, raw []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("%s invalid JSON: %v\nraw=%s", label, err, string(raw))
	}
	return doc
}

func buildBinary(t *testing.T, root, name, pkg string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, pkg)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s (%s) failed: %v\n%s", name, pkg, err, out)
	}
	return bin
}

func runCLI(t *testing.T, dir string, env []string, name string, args ...string) (int, []byte, []byte) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("exec %s %v failed: %v", name, args, err)
		}
	}
	return code, []byte(stdout.String()), []byte(stderr.String())
}

func TestMemoryCheckCLIAndSelfReExec(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	root := repoRoot(t)
	goBin := buildBinary(t, root, "inferyard", "./cmd/inferyard")
	env := os.Environ()

	// 1. --help exits 0.
	for _, args := range [][]string{{"memory-check", "--help"}, {"memory-check", "--protect-pid", "1", "--help"}} {
		code, out, _ := runCLI(t, root, env, goBin, args...)
		if code != 0 || !strings.Contains(string(out), "usage: inferyard memory-check") {
			t.Fatalf("%v: exit=%d out=%s", args, code, out)
		}
	}

	// 2. Invalid --protect-pid (0, -1, non-int) exits 2 with invalid_input.
	for _, bad := range []string{"0", "-1", "abc"} {
		code, out, _ := runCLI(t, root, env, goBin, "memory-check", "--protect-pid", bad)
		if code != 2 {
			t.Fatalf("--protect-pid %s exit=%d want 2 (out=%s)", bad, code, out)
		}
		doc := decodeJSONMap(t, "bad pid "+bad, out)
		if doc["command"] != "memory-check" || doc["status"] != "blocked" {
			t.Fatalf("--protect-pid %s unexpected envelope: %+v", bad, doc)
		}
	}

	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return
	}

	// 3. Real compiled binary running memory-check --protect-pid <self> --out <newdir>,
	//    exercising self-re-exec `_internal sample-memory` end-to-end.
	selfPID := strconv.Itoa(os.Getpid())
	outDir := filepath.Join(t.TempDir(), "mem-check-out")
	code, out, stderr := runCLI(t, root, env, goBin, "memory-check", "--protect-pid", selfPID, "--out", outDir)
	if code != 0 && code != 3 {
		t.Fatalf("memory-check exit=%d stderr=%s out=%s", code, stderr, out)
	}
	parsed, err := canonicaljson.ParseStrict(out)
	if err != nil {
		t.Fatalf("memory-check stdout invalid JSON: %v\nraw=%s", err, out)
	}
	doc := parsed.(map[string]any)
	if doc["command"] != "memory-check" {
		t.Fatalf("command=%v want memory-check", doc["command"])
	}
	details, ok := doc["details"].(map[string]any)
	if !ok {
		t.Fatalf("missing details object: %+v", doc)
	}
	if err := platforms.ValidateMemoryCheckResult(details); err != nil {
		t.Fatalf("ValidateMemoryCheckResult failed: %v", err)
	}
	reqs, _ := details["protected_requests"].([]any)
	if len(reqs) != 1 || reqs[0].(map[string]any)["status"] != "verified" {
		t.Fatalf("expected self PID verified in protected_requests, got %+v", reqs)
	}

	diskRaw, err := os.ReadFile(filepath.Join(outDir, "memory-check.json"))
	if err != nil {
		t.Fatalf("read memory-check.json: %v", err)
	}
	diskVal, err := canonicaljson.ParseStrict(diskRaw)
	if err != nil {
		t.Fatalf("parse memory-check.json: %v", err)
	}
	if err := platforms.ValidateMemoryCheckResult(diskVal.(map[string]any)); err != nil {
		t.Fatalf("on-disk memory-check.json failed validation: %v", err)
	}

	// 4. Existing --out rejected with exit 4 io_error.
	dupCode, dupOut, _ := runCLI(t, root, env, goBin, "memory-check", "--out", outDir)
	if dupCode != 4 {
		t.Fatalf("existing --out exit=%d want 4 (out=%s)", dupCode, dupOut)
	}
	dupDoc := decodeJSONMap(t, "existing mem out", dupOut)
	if dupDoc["status"] != "error" {
		t.Fatalf("existing --out status=%v want error", dupDoc["status"])
	}
}

func TestInternalSampleMemoryAllShippedBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	root := repoRoot(t)
	env := os.Environ()
	binaries := []struct {
		name string
		pkg  string
	}{
		{"inferyard", "./cmd/inferyard"},
		{"inferyard-studio", "./studio"},
		{"inferyardd", "./studio/cmd/inferyardd"},
	}
	for _, target := range binaries {
		t.Run(target.name, func(t *testing.T) {
			bin := buildBinary(t, root, target.name, target.pkg)

			// Public --help must not expose _internal.
			hCode, hOut, hErr := runCLI(t, root, env, bin, "--help")
			if hCode != 0 {
				t.Fatalf("%s --help exit=%d stderr=%s", target.name, hCode, hErr)
			}
			if strings.Contains(string(hOut)+string(hErr), "_internal") {
				t.Fatalf("%s --help must hide _internal:\nstdout=%s\nstderr=%s", target.name, hOut, hErr)
			}

			// Invalid --max-processes exits 2 without starting GUI/daemon.
			if badCode, _, badErr := runCLI(t, root, env, bin, "_internal", "sample-memory", "--max-processes", "0"); badCode != 2 || strings.TrimSpace(string(badErr)) == "" {
				t.Fatalf("%s bad max-processes: exit=%d stderr=%q", target.name, badCode, badErr)
			}

			if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
				return
			}
			// Real `_internal sample-memory` runs cleanly without GUI/daemon startup.
			code, out, errOut := runCLI(t, root, env, bin, "_internal", "sample-memory", "--max-processes", "4")
			if code != 0 {
				t.Fatalf("%s _internal sample-memory exit=%d stderr=%s", target.name, code, errOut)
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) < 2 {
				t.Fatalf("%s expected host + done JSONL lines, got %q", target.name, out)
			}
			var first, last []any
			if err := json.Unmarshal([]byte(lines[0]), &first); err != nil || len(first) != 2 || first[0] != "host" {
				t.Fatalf("%s first line must be host record, got %q (err=%v)", target.name, lines[0], err)
			}
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || len(last) != 2 || last[0] != "done" {
				t.Fatalf("%s last line must be done record, got %q (err=%v)", target.name, lines[len(lines)-1], err)
			}
		})
	}
}
