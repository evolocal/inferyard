package extensions

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"inferyard/internal/agentbench"
)

func TestParseAgentManifest(t *testing.T) {
	valid := `{
		"schema_version": 1,
		"id": "pi",
		"version": "1.0.0",
		"display_name": "Pi",
		"command": "python3",
		"args": ["pi_agent.py"]
	}`
	m, err := ParseAgentManifest([]byte(valid))
	if err != nil {
		t.Fatalf("ParseAgentManifest(valid): %v", err)
	}
	if m.ProtocolMode != string(agentbench.ProtocolModeNativeChat) {
		t.Fatalf("expected default protocol_mode native_chat, got %q", m.ProtocolMode)
	}

	ext, err := NewAgentExtension("/tmp", m)
	if err != nil || ext.DefaultProtocolMode(nil) != agentbench.ProtocolModeNativeChat {
		t.Fatalf("NewAgentExtension: ext=%v err=%v", ext, err)
	}

	respManifest, err := ParseAgentManifest([]byte(`{
		"schema_version": 1,
		"id": "codex-ext",
		"version": "1.0.0",
		"display_name": "Codex Ext",
		"protocol_mode": "native_responses",
		"base_overhead_bytes": 1234,
		"command": "python3"
	}`))
	if err != nil {
		t.Fatalf("ParseAgentManifest(native_responses): %v", err)
	}
	extResp, err := NewAgentExtension("/tmp", respManifest)
	if err != nil || extResp.DefaultProtocolMode(nil) != agentbench.ProtocolModeNativeResponses || extResp.BaseOverheadBytes() != 1234 {
		t.Fatalf("unexpected native_responses agent ext: %+v err=%v", extResp, err)
	}

	badCases := []string{
		``,
		`{"schema_version":2,"id":"pi","version":"1","display_name":"Pi","command":"py"}`,
		`{"schema_version":1,"id":"pi","version":"1","display_name":"Pi","command":"py","extra":1}`,
		`{"schema_version":1,"id":"BAD","version":"1","display_name":"Pi","command":"py"}`,
		`{"schema_version":1,"id":"pi","version":"1","display_name":"Pi","command":"py","protocol_mode":"grpc"}`,
		`{"schema_version":1,"id":"pi","version":"1","display_name":"Pi","command":"py","base_overhead_bytes":-1}`,
		`{"schema_version":1,"id":"pi","version":"1","display_name":"Pi","command":"py","env":{"1BAD":"x"}}`,
	}
	for i, tc := range badCases {
		if _, err := ParseAgentManifest([]byte(tc)); err == nil {
			t.Fatalf("case %d: expected error for %s", i, tc)
		}
	}
}

func TestAgentExtensionReferencePiAndDSHDrivers(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake agent scripts skipped on Windows")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Test pi_py reference driver end-to-end with a fake pi binary.
	piDir := filepath.Join("examples", "agents", "pi_py")
	piRaw, err := os.ReadFile(filepath.Join(piDir, "extension.json"))
	if err != nil {
		t.Fatalf("read pi extension.json: %v", err)
	}
	piMan, err := ParseAgentManifest(piRaw)
	if err != nil {
		t.Fatalf("ParseAgentManifest(pi): %v", err)
	}
	piExt, err := NewAgentExtension(piDir, piMan)
	if err != nil {
		t.Fatalf("NewAgentExtension(pi): %v", err)
	}
	if err := piExt.Check(ctx); err != nil {
		t.Fatalf("piExt.Check: %v", err)
	}

	fakePi := filepath.Join(t.TempDir(), "fake-pi")
	fakePiScript := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "pi 0.9.1"
  exit 0
fi
PROMPT=$(cat)
if [ ! -f "$PI_CODING_AGENT_DIR/models.json" ]; then
  echo "missing models.json" >&2
  exit 2
fi
CFG=$(cat "$PI_CODING_AGENT_DIR/models.json")
echo "{\"type\":\"session\",\"session_id\":\"pi-sess-42\",\"args\":\"$*\",\"prompt\":\"$PROMPT\",\"has_cfg\":true}"
echo "$CFG" >&2
`
	if err := os.WriteFile(fakePi, []byte(fakePiScript), 0o755); err != nil {
		t.Fatal(err)
	}
	piInfo := piExt.Detect(ctx, fakePi)
	if !piInfo.Available || piInfo.ID != "pi" || !piInfo.External || piInfo.Version != "pi 0.9.1" || piInfo.BinarySHA256 == nil || len(*piInfo.BinarySHA256) != 64 {
		t.Fatalf("unexpected pi Detect: %+v", piInfo)
	}
	piRunDir := t.TempDir()
	piWS := t.TempDir()
	piOut, err := piExt.Run(ctx, agentbench.DriverRunRequest{
		WorkspaceDir:   piWS,
		RunDir:         piRunDir,
		ProxyBaseURL:   "http://127.0.0.1:41234/v1",
		ProxyAuthToken: "tok-pi",
		ServedModel:    "qwen3-8b",
		ContextTier:    agentbench.Tier128K,
		InitialPrompt:  "fix bug",
		BinaryPath:     fakePi,
		Timeout:        10 * time.Second,
	})
	if err != nil {
		t.Fatalf("piExt.Run: %v", err)
	}
	if piOut.ExitCode != 0 || piOut.SessionID != "pi-sess-42" || piOut.EventsFile != "agent-events.jsonl" || piOut.StderrFile != "agent-stderr.log" {
		t.Fatalf("unexpected pi Run outcome: %+v", piOut)
	}
	piEvents, _ := os.ReadFile(filepath.Join(piRunDir, piOut.EventsFile))
	if !strings.Contains(string(piEvents), "--model inferyard/qwen3-8b") || !strings.Contains(string(piEvents), "fix bug") {
		t.Fatalf("unexpected pi events: %s", piEvents)
	}
	piStderr, _ := os.ReadFile(filepath.Join(piRunDir, piOut.StderrFile))
	var piModels map[string]any
	if err := json.Unmarshal(piStderr, &piModels); err != nil || !strings.Contains(string(piStderr), "http://127.0.0.1:41234/v1") {
		t.Fatalf("pi models.json invalid or missing proxy URL: err=%v raw=%s", err, piStderr)
	}

	// 2. Test dsh_py reference driver end-to-end with a fake dsh binary.
	dshDir := filepath.Join("examples", "agents", "dsh_py")
	dshRaw, err := os.ReadFile(filepath.Join(dshDir, "extension.json"))
	if err != nil {
		t.Fatalf("read dsh extension.json: %v", err)
	}
	dshMan, err := ParseAgentManifest(dshRaw)
	if err != nil {
		t.Fatalf("ParseAgentManifest(dsh): %v", err)
	}
	dshExt, err := NewAgentExtension(dshDir, dshMan)
	if err != nil {
		t.Fatalf("NewAgentExtension(dsh): %v", err)
	}
	if err := dshExt.Check(ctx); err != nil {
		t.Fatalf("dshExt.Check: %v", err)
	}

	fakeDSH := filepath.Join(t.TempDir(), "fake-dsh")
	fakeDSHScript := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "dsh 0.4.0"
  exit 0
fi
PROMPT=$(cat)
if [ ! -f "$DSH_HOME/settings.yaml" ]; then
  echo "missing settings.yaml" >&2
  exit 2
fi
echo "{\"type\":\"session\",\"session_id\":\"dsh-sess-7\",\"args\":\"$*\",\"prompt\":\"$PROMPT\",\"tok\":\"$INFERYARD_PROXY_TOKEN\"}"
cat "$DSH_HOME/settings.yaml" >&2
`
	if err := os.WriteFile(fakeDSH, []byte(fakeDSHScript), 0o755); err != nil {
		t.Fatal(err)
	}
	dshInfo := dshExt.Detect(ctx, fakeDSH)
	if !dshInfo.Available || dshInfo.ID != "dsh" || !dshInfo.External || dshInfo.Version != "dsh 0.4.0" {
		t.Fatalf("unexpected dsh Detect: %+v", dshInfo)
	}
	dshRunDir := t.TempDir()
	dshWS := t.TempDir()
	dshOut, err := dshExt.Run(ctx, agentbench.DriverRunRequest{
		WorkspaceDir:   dshWS,
		RunDir:         dshRunDir,
		ProxyBaseURL:   "http://127.0.0.1:45678/v1",
		ProxyAuthToken: "tok-dsh",
		ServedModel:    "deepseek-r1",
		ContextTier:    agentbench.Tier128K,
		InitialPrompt:  "debug tests",
		BinaryPath:     fakeDSH,
		Timeout:        10 * time.Second,
	})
	if err != nil {
		t.Fatalf("dshExt.Run: %v", err)
	}
	if dshOut.ExitCode != 0 || dshOut.SessionID != "dsh-sess-7" {
		t.Fatalf("unexpected dsh Run outcome: %+v", dshOut)
	}
	dshEvents, _ := os.ReadFile(filepath.Join(dshRunDir, dshOut.EventsFile))
	if !strings.Contains(string(dshEvents), "--profile headless --json --model inferyard/deepseek-r1") || !strings.Contains(string(dshEvents), "tok-dsh") {
		t.Fatalf("unexpected dsh events: %s", dshEvents)
	}
	dshStderr, _ := os.ReadFile(filepath.Join(dshRunDir, dshOut.StderrFile))
	if !strings.Contains(string(dshStderr), "llm-pi-ai:") || !strings.Contains(string(dshStderr), "http://127.0.0.1:45678/v1") {
		t.Fatalf("unexpected dsh settings.yaml: %s", dshStderr)
	}
}
