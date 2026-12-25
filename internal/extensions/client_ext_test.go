package extensions

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"inferyard/internal/clientconnect"
)

func TestParseClientManifest(t *testing.T) {
	valid := `{
		"schema_version": 1,
		"id": "my-rpc-client",
		"version": "1.0.0",
		"display_name": "My RPC Client",
		"process_excludes": ["my-rpc-helper"],
		"strip_header_prefixes": ["x-my-rpc-"],
		"command": "python3",
		"args": ["client.py"]
	}`
	m, err := ParseClientManifest([]byte(valid))
	if err != nil {
		t.Fatalf("ParseClientManifest(valid): %v", err)
	}
	if m.WireAPI != clientconnect.WireAPIChatCompletions {
		t.Fatalf("expected default wire_api chat_completions, got %q", m.WireAPI)
	}

	badCases := []string{
		``,
		`{"schema_version":2,"id":"c","version":"1","display_name":"C","command":"py"}`,
		`{"schema_version":1,"id":"c","version":"1","display_name":"C","command":"py","unknown":true}`,
		`{"schema_version":1,"id":"BAD","version":"1","display_name":"C","command":"py"}`,
		`{"schema_version":1,"id":"c","version":"1","display_name":"C","command":"py","wire_api":"grpc"}`,
		`{"schema_version":1,"id":"c","version":"1","display_name":"C","command":"py","env":{"0BAD":"v"}}`,
	}
	for i, tc := range badCases {
		if _, err := ParseClientManifest([]byte(tc)); err == nil {
			t.Fatalf("case %d: expected error for %s", i, tc)
		}
	}
}

func TestClientExtensionRPCAndDeclarativeLoading(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	t.Cleanup(func() { ApplyToCore(nil) })

	extRoot := t.TempDir()
	// 1. Stage declarative client example.
	copyFileForTest(t, filepath.Join("examples", "clients", "custom-cli.client.json"), filepath.Join(extRoot, "clients", "custom-cli.client.json"))

	// 2. Stage an RPC client extension.
	rpcDir := filepath.Join(extRoot, "clients", "rpc_demo")
	if err := os.MkdirAll(rpcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const pyClient = `import json, sys
for raw in sys.stdin:
    line = raw.strip()
    if not line:
        continue
    req = json.loads(line)
    m, p, rid = req.get("method"), req.get("params") or {}, req.get("id")
    if m == "manifest":
        res = {"schema_version": 1, "id": "rpc-demo", "version": "1.0.0", "display_name": "RPC Demo"}
    elif m == "detect":
        gw = p.get("gateway") or {}
        res = {"client_id": "rpc-demo", "display_name": "RPC Demo", "installed": True, "configured": True, "ready": bool(gw.get("running")), "uses_gateway": True, "phase": "ready" if gw.get("running") else "gateway_down"}
    elif m == "apply":
        gw = p.get("gateway") or {}
        res = {"config_path": "/tmp/rpc-demo.json", "message": "connected to " + str(gw.get("base_url") or "")}
    else:
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": rid, "error": {"code": -32601, "message": "unknown"}}) + "\n")
        sys.stdout.flush()
        continue
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": rid, "result": res}) + "\n")
    sys.stdout.flush()
`
	if err := os.WriteFile(filepath.Join(rpcDir, "client.py"), []byte(pyClient), 0o644); err != nil {
		t.Fatal(err)
	}
	rpcManifest := `{
		"schema_version": 1,
		"id": "rpc-demo",
		"version": "1.0.0",
		"display_name": "RPC Demo",
		"wire_api": "responses",
		"process_excludes": ["rpc-demo-daemon"],
		"strip_header_prefixes": ["x-rpc-demo-"],
		"command": "python3",
		"args": ["client.py"]
	}`
	if err := os.WriteFile(filepath.Join(rpcDir, "extension.json"), []byte(rpcManifest), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := Reload(extRoot)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if len(reg.Clients) != 2 || len(reg.Diagnostics) != 0 {
		t.Fatalf("expected 2 clients & 0 diags, got clients=%d diags=%+v", len(reg.Clients), reg.Diagnostics)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if diags := CheckAll(ctx, reg); len(diags) != 0 {
		t.Fatalf("CheckAll returned diagnostics: %+v", diags)
	}

	// Verify both clients are registered in clientconnect core registry.
	if c, ok := clientconnect.Lookup("custom-cli"); !ok || !c.Meta().External {
		t.Fatalf("clientconnect.Lookup(custom-cli) failed: ok=%v", ok)
	}
	rpcConn, ok := clientconnect.Lookup("rpc-demo")
	if !ok || rpcConn.Meta().WireAPI != clientconnect.WireAPIResponses {
		t.Fatalf("clientconnect.Lookup(rpc-demo) failed: ok=%v", ok)
	}
	if _, ok := LookupClient("rpc-demo"); !ok {
		t.Fatal("extensions.LookupClient(rpc-demo) failed")
	}

	// Verify header prefixes and process exclusions flow through clientconnect.
	prefixes := clientconnect.AllStripHeaderPrefixes()
	if !slices.Contains(prefixes, "x-custom-cli-") || !slices.Contains(prefixes, "x-rpc-demo-") {
		t.Fatalf("missing external strip header prefixes: %v", prefixes)
	}
	if !clientconnect.IsExcludedProcess("custom-cli-helper", "") || !clientconnect.IsExcludedProcess("rpc-demo-daemon", "") {
		t.Fatal("external process exclusions not active")
	}

	// Verify live RPC Detect and Apply.
	gw := clientconnect.GatewayInfo{BaseURL: "http://127.0.0.1:48857/v1", Running: true, CurrentModel: "current"}
	st := rpcConn.Detect(ctx, gw)
	if !st.Installed || !st.Ready || st.Phase != clientconnect.PhaseReady || st.ClientID != "rpc-demo" {
		t.Fatalf("unexpected RPC client Detect: %+v", st)
	}
	applied, err := rpcConn.Apply(ctx, gw)
	if err != nil || applied.ConfigPath != "/tmp/rpc-demo.json" {
		t.Fatalf("unexpected RPC client Apply: res=%+v err=%v", applied, err)
	}
}
