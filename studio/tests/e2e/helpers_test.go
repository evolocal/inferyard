package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func mustJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

func llamaServerBinaryName() string {
	if runtime.GOOS == "windows" {
		return "llama-server.exe"
	}
	return "llama-server"
}

func freePortInt(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newTestService(t *testing.T, env *Env, shutdownTimeout time.Duration, forceStop bool) *core.Service {
	t.Helper()
	svc, err := core.New(context.Background(), env.Options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if forceStop {
			_ = svc.ShutdownWithOptions(shutCtx, true)
		} else {
			_ = svc.Shutdown(shutCtx)
		}
	})
	return svc
}

func updateSettings(t *testing.T, svc *core.Service, fields map[string]any) {
	t.Helper()
	patch := make(map[string]json.RawMessage, len(fields))
	for k, v := range fields {
		patch[k] = mustJSON(v)
	}
	if _, apiErr := svc.UpdateSettings(patch); apiErr != nil {
		t.Fatalf("UpdateSettings(%v): %+v", fields, apiErr)
	}
}

func waitUntil(t *testing.T, timeout, interval time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(interval)
	}
	t.Fatalf("timed out after %s: %s", timeout, desc)
}

func waitEngineStopped(t *testing.T, svc *core.Service, timeout time.Duration) {
	t.Helper()
	waitUntil(t, timeout, 100*time.Millisecond, "engine did not stop", func() bool {
		return svc.Engine().State == "stopped"
	})
}

func waitManagedServiceStopped(t *testing.T, service *core.Service, serviceID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, ok := service.ManagedService(serviceID)
		if (!ok || st.State == "stopped") && len(service.ManagedServices()) == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	st, _ := service.ManagedService(serviceID)
	t.Fatalf("managed service %s did not stop in time: state=%+v active=%+v", serviceID, st, service.ManagedServices())
}

func splitLines(data []byte) [][]byte {
	var lines [][]byte
	start := 0
	for i, b := range data {
		if b == '\n' {
			if i > start {
				lines = append(lines, data[start:i])
			}
			start = i + 1
		}
	}
	if start < len(data) {
		lines = append(lines, data[start:])
	}
	return lines
}

type servePlanCacheMark struct {
	inMemory bool
	path     string
	modTime  time.Time
	sha256   string
}

func markCachedServePlan(t *testing.T, workspace string) servePlanCacheMark {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(workspace, "serve", "*", "serve-plan.json"))
	if err != nil {
		t.Fatalf("glob serve-plan.json under %s/serve: %v", workspace, err)
	}
	// Wave 3B keeps standalone serve plans in memory (SkipWritePlan=true) without writing
	// workspace/serve/*/serve-plan.json to disk.
	if len(matches) == 0 {
		return servePlanCacheMark{inMemory: true}
	}
	if len(matches) != 1 {
		t.Fatalf("expected 0 (in-memory) or 1 serve-plan.json under %s/serve, got %v", workspace, matches)
	}
	planPath := matches[0]
	sentinel := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(planPath, sentinel, sentinel); err != nil {
		t.Fatalf("chtimes %s: %v", planPath, err)
	}
	info, err := os.Stat(planPath)
	if err != nil {
		t.Fatalf("stat %s: %v", planPath, err)
	}
	return servePlanCacheMark{
		path:    planPath,
		modTime: info.ModTime(),
		sha256:  sha256File(t, planPath),
	}
}

func assertServePlanReused(t *testing.T, workspace string, mark servePlanCacheMark) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(workspace, "serve", "*", "serve-plan.json"))
	if err != nil {
		t.Fatalf("glob serve-plan.json under %s/serve: %v", workspace, err)
	}
	if mark.inMemory {
		if len(matches) != 0 {
			t.Fatalf("expected in-memory serve plan reuse without writing disk serve-plan.json, got %v", matches)
		}
		return
	}
	if len(matches) != 1 || matches[0] != mark.path {
		t.Fatalf("expected cached serve-plan.json %s reused, got %v (err=%v)", mark.path, matches, err)
	}
	info, err := os.Stat(mark.path)
	if err != nil {
		t.Fatalf("stat %s: %v", mark.path, err)
	}
	if !info.ModTime().Equal(mark.modTime) || sha256File(t, mark.path) != mark.sha256 {
		t.Fatalf("serve-plan.json %s was rewritten instead of reused (mtime %v -> %v)", mark.path, mark.modTime, info.ModTime())
	}
}

func httpGetBody(t *testing.T, rawURL string) (int, []byte) {
	t.Helper()
	resp, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s failed: %v", rawURL, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, body
}

func evalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
		return resolved
	}
	return p
}

func discoverFakeAssets(t *testing.T, svc *core.Service, matchModel func(core.ModelAsset) bool) (string, string) {
	t.Helper()
	var modelName, engineName string
	waitUntil(t, 30*time.Second, 100*time.Millisecond, "discover fake assets in registry", func() bool {
		reg := svc.Registry()
		for _, m := range reg.Models {
			if m.Available && matchModel(m) {
				modelName = m.Name
			}
		}
		for _, e := range reg.Engines {
			if strings.Contains(e.Path, "fake-llama") || strings.Contains(e.Name, "fake-llama") {
				engineName = e.Name
			}
		}
		return modelName != "" && engineName != ""
	})
	return modelName, engineName
}
