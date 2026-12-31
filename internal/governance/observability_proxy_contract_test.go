package governance

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestObservabilityProxyAgentDriverBoundary(t *testing.T) {
	root := repoRoot(t)
	typesSrc, err := os.ReadFile(filepath.Join(root, "internal", "agentbench", "types.go"))
	if err != nil {
		t.Fatalf("read types.go: %v", err)
	}
	extSrc, err := os.ReadFile(filepath.Join(root, "internal", "extensions", "agent_ext.go"))
	if err != nil {
		t.Fatalf("read agent_ext.go: %v", err)
	}
	if errs := validateAgentDriverBoundary(typesSrc, extSrc); len(errs) > 0 {
		t.Fatalf("agent driver L7 proxy boundary violations:\n%s", strings.Join(errs, "\n"))
	}
}

func TestObservabilityProxyBuiltinAndExampleAgentDrivers(t *testing.T) {
	root := repoRoot(t)
	builtinMatches, err := filepath.Glob(filepath.Join(root, "internal", "agentbench", "driver_*.go"))
	if err != nil {
		t.Fatalf("glob builtin agent drivers: %v", err)
	}
	var checkedBuiltin int
	for _, abs := range builtinMatches {
		if strings.HasSuffix(abs, "_test.go") {
			continue
		}
		rel, _ := filepath.Rel(root, abs)
		raw, readErr := os.ReadFile(abs)
		if readErr != nil {
			t.Fatalf("read %s: %v", rel, readErr)
		}
		checkedBuiltin++
		if errs := validateBuiltinAgentDriver(filepath.ToSlash(rel), raw); len(errs) > 0 {
			t.Errorf("%s", strings.Join(errs, "\n"))
		}
	}
	if checkedBuiltin == 0 {
		t.Fatal("expected at least one built-in agent driver under internal/agentbench/driver_*.go")
	}

	exampleMatches, err := filepath.Glob(filepath.Join(root, "internal", "extensions", "examples", "agents", "*", "*_agent.py"))
	if err != nil {
		t.Fatalf("glob example agent drivers: %v", err)
	}
	if len(exampleMatches) == 0 {
		t.Fatal("expected at least one example agent script under internal/extensions/examples/agents")
	}
	for _, abs := range exampleMatches {
		rel, _ := filepath.Rel(root, abs)
		raw, readErr := os.ReadFile(abs)
		if readErr != nil {
			t.Fatalf("read %s: %v", rel, readErr)
		}
		if errs := validateExampleAgentScript(filepath.ToSlash(rel), raw); len(errs) > 0 {
			t.Errorf("%s", strings.Join(errs, "\n"))
		}
	}
}

func TestObservabilityProxyMetricsSingleSourceOfTruth(t *testing.T) {
	root := repoRoot(t)
	orchSrc, err := os.ReadFile(filepath.Join(root, "internal", "agentbench", "orchestrator.go"))
	if err != nil {
		t.Fatalf("read orchestrator.go: %v", err)
	}
	analyzeSrc, err := os.ReadFile(filepath.Join(root, "internal", "agentbench", "analyze.go"))
	if err != nil {
		t.Fatalf("read analyze.go: %v", err)
	}
	metricsSrc, err := os.ReadFile(filepath.Join(root, "internal", "agentbench", "metrics.go"))
	if err != nil {
		t.Fatalf("read metrics.go: %v", err)
	}
	if errs := validateMetricsSingleSource(orchSrc, analyzeSrc, metricsSrc); len(errs) > 0 {
		t.Fatalf("L7 proxy single-source metrics violations:\n%s", strings.Join(errs, "\n"))
	}
}

func TestObservabilityProxyAgnosticAndProtocolBridge(t *testing.T) {
	root := repoRoot(t)
	var checkedProxy int
	err := filepath.WalkDir(filepath.Join(root, "internal", "proxy"), func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return walkErr
		}
		rel, _ := filepath.Rel(root, p)
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		checkedProxy++
		if errs := validateProxyIsolation(filepath.ToSlash(rel), raw); len(errs) > 0 {
			t.Errorf("%s", strings.Join(errs, "\n"))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/proxy: %v", err)
	}
	if checkedProxy == 0 {
		t.Fatal("expected non-test Go files under internal/proxy")
	}

	servicesSrc, err := os.ReadFile(filepath.Join(root, "studio", "internal", "core", "services.go"))
	if err != nil {
		t.Fatalf("read studio/internal/core/services.go: %v", err)
	}
	launchGatewaySrc, err := os.ReadFile(filepath.Join(root, "cmd", "inferyard", "launch_gateway.go"))
	if err != nil {
		t.Fatalf("read cmd/inferyard/launch_gateway.go: %v", err)
	}
	if errs := validateProtocolBridgeWiring(servicesSrc, launchGatewaySrc); len(errs) > 0 {
		t.Fatalf("protocol bridge wiring violations:\n%s", strings.Join(errs, "\n"))
	}
}

func TestObservabilityProxyValidatorsRejectViolations(t *testing.T) {
	badTypes := []byte(`package agentbench
type extraStats struct{ WallTimeS float64 }
type DriverRunRequest struct {
	ProxyBaseURL    string
	ProxyAuthToken  string
	UpstreamBaseURL string
}
type DriverRunOutcome struct {
	ExitCode  int
	WallTimeS float64
	extraStats
}
`)
	badExt := []byte(`package extensions
type embeddedWire struct{}
type agentRunOutcomeWire struct {
	ExitCode  int     ` + "`json:\"exit_code\"`" + `
	WallTimeS float64 ` + "`json:\"wall_time_s\"`" + `
	SessionID string  ` + "`json:\"renamed_metric\"`" + `
	embeddedWire
}
type AgentExtension struct{}
func (a *AgentExtension) Run() {
	_ = map[string]any{"proxy_base_url": "x", "proxy_auth_token": "y", "upstream_base_url": "z"}
}
`)
	if errs := validateAgentDriverBoundary(badTypes, badExt); len(errs) < 7 {
		t.Fatalf("expected >=7 boundary violations on bad fixture, got %d: %v", len(errs), errs)
	}

	badDriver := []byte(`package agentbench
import "net/http"
func run(req DriverRunRequest) { _ = http.DefaultClient; _ = req.UpstreamBaseURL }
`)
	if errs := validateBuiltinAgentDriver("internal/agentbench/driver_bad.go", badDriver); len(errs) < 3 {
		t.Fatalf("expected >=3 driver violations on bad fixture, got %d: %v", len(errs), errs)
	}

	goodAliasDriver := []byte(`package agentbench
type aliasDriver struct{}
func (aliasDriver) DefaultProtocolMode(_ map[string]string) ProtocolMode { return ProtocolModeNativeChat }
func (aliasDriver) Run(req DriverRunRequest) { _, _ = req.ProxyBaseURL, req.ProxyAuthToken }
`)
	if errs := validateBuiltinAgentDriver("internal/agentbench/driver_alias.go", goodAliasDriver); len(errs) != 0 {
		t.Fatalf("expected ProtocolMode alias driver without direct proxy import to pass, got: %v", errs)
	}

	badPy := []byte("def handle_run(params):\n    u = params.get(\"upstream_base_url\")\n    return {\"exit_code\": 0, \"wall_time_s\": 42.0, \"decode_tps\": 45.0}\n")
	if errs := validateExampleAgentScript("bad_agent.py", badPy); len(errs) < 4 {
		t.Fatalf("expected >=4 python driver violations on bad fixture, got %d: %v", len(errs), errs)
	}

	badOrchDirect := []byte(`package agentbench
func Run(opts RunOptions) {
	proxySrv, _ := proxy.Start(nil, proxy.Config{})
	_ = DriverRunRequest{ProxyBaseURL: opts.UpstreamBaseURL, ProxyAuthToken: proxySrv.AuthToken()}
}
`)
	badAnalyze := []byte(`package agentbench
func verifySealedManifest() { _ = []string{"run.json"} }
func readClientEvents() { _ = "agent-events.jsonl" }
`)
	badMetrics := []byte(`package agentbench
func computeMetricsAndSummary(out DriverRunOutcome) { _ = out.SessionExportFile }
`)
	if errs := validateMetricsSingleSource(badOrchDirect, badAnalyze, badMetrics); len(errs) < 5 {
		t.Fatalf("expected >=5 metrics source violations on bad fixture, got %d: %v", len(errs), errs)
	}

	badProxy := []byte(`package proxy
import "inferyard/internal/engine"
func pick(id string) { if id == "codex" { _ = engine.All() } }
`)
	if errs := validateProxyIsolation("internal/proxy/bad.go", badProxy); len(errs) < 2 {
		t.Fatalf("expected >=2 proxy isolation violations on bad fixture, got %d: %v", len(errs), errs)
	}

	badServices := []byte("package core\nfunc startGateway() {}\n")
	badLaunchGW := []byte("package main\nfunc attachResponsesBridgeProxy() {}\n")
	if errs := validateProtocolBridgeWiring(badServices, badLaunchGW); len(errs) < 2 {
		t.Fatalf("expected >=2 protocol bridge wiring violations on bad fixture, got %d: %v", len(errs), errs)
	}
}
