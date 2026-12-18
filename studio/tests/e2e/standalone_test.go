package e2e

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"inferyard/internal/store"
	"inferyard/studio/internal/core"
)

func copyExecutableFile(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

const windowsFakeServerCS = `using System;
using System.IO;
using System.Net;
using System.Net.Sockets;
using System.Text;

class S {
  static string Esc(string s) {
    return s.Replace("\\", "\\\\").Replace("\"", "\\\"");
  }
  static void Main(string[] a) {
    if (Array.IndexOf(a, "--version") >= 0) {
      Console.WriteLine("version: 10743 (adfffbe41)");
      Environment.Exit(0);
    }
    string host = "127.0.0.1", model = "", alias = "";
    int port = 0; long nctx = 0;
    for (int i = 0; i + 1 < a.Length; i++) {
      if (a[i] == "--host") { host = a[++i]; }
      else if (a[i] == "--port") { int.TryParse(a[++i], out port); }
      else if (a[i] == "-m" || a[i] == "--model") { model = a[++i]; }
      else if (a[i] == "--alias") { alias = a[++i]; }
      else if (a[i] == "-c" || a[i] == "--ctx-size") { long.TryParse(a[++i], out nctx); }
    }
    if (alias == "" && model != "") alias = Path.GetFileName(model);
    if (port <= 0 || model == "" || nctx <= 0) Environment.Exit(2);
    var l = new TcpListener(IPAddress.Parse(host), port);
    l.Start();
    for (;;) {
      using (var c = l.AcceptTcpClient())
      using (var ns = c.GetStream())
      using (var r = new StreamReader(ns, Encoding.ASCII)) {
        string line = r.ReadLine();
        if (line == null) continue;
        string[] parts = line.Split(' ');
        string path = parts.Length > 1 ? parts[1] : "/";
        string h;
        while ((h = r.ReadLine()) != null && h.Length > 0) {}
        string body = "{}";
        if (path == "/health") body = "{\"status\":\"ok\"}";
        else if (path == "/v1/models") body = "{\"data\":[{\"id\":\"" + Esc(alias) + "\",\"object\":\"model\"}]}";
        else if (path == "/props") body = "{\"model_path\":\"" + Esc(model) + "\",\"default_generation_settings\":{\"n_ctx\":" + nctx + "}}";
        byte[] b = Encoding.UTF8.GetBytes(body);
        byte[] resp = Encoding.ASCII.GetBytes("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: " + b.Length + "\r\n\r\n");
        ns.Write(resp, 0, resp.Length);
        ns.Write(b, 0, b.Length);
      }
    }
  }
}
`

func setupWindowsCommunityFake(t *testing.T, workspace string) {
	t.Helper()
	profilePath := filepath.Join("..", "..", "..", "internal", "embedded", "data", "community", "profile", "prism-b10743-adfffbe-win-cpu-x64.json")
	rawProfile, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read Windows community profile: %v", err)
	}
	profileDigest := hex.EncodeToString(sha256Of(rawProfile))
	var profile struct {
		Profile                string            `json:"profile"`
		Platform               string            `json:"platform"`
		Architecture           string            `json:"architecture"`
		Mode                   string            `json:"mode"`
		EngineRelease          string            `json:"engine_release"`
		Archives               json.RawMessage   `json:"archives"`
		EngineBinary           string            `json:"engine_binary"`
		RuntimeLibraryManifest string            `json:"runtime_library_manifest"`
		Libraries              map[string]string `json:"libraries"`
		Members                []struct {
			Role  string `json:"role"`
			Path  string `json:"path"`
			Bytes int64  `json:"bytes"`
		} `json:"members"`
	}
	if err := json.Unmarshal(rawProfile, &profile); err != nil {
		t.Fatalf("parse Windows community profile: %v", err)
	}
	root := filepath.Join(workspace, "engines", "fake-llama")
	manifestPath := filepath.Join(root, filepath.FromSlash(profile.RuntimeLibraryManifest))
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, manifestPath, profile.Libraries)

	var exeBytes int64
	for _, m := range profile.Members {
		if m.Role == "" || m.Path == "" {
			t.Fatalf("unexpected empty role/path in profile member: %+v", m)
		}
		rel := m.Role + "/" + m.Path
		dst := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if filepath.ToSlash(rel) == filepath.ToSlash(profile.EngineBinary) {
			exeBytes = m.Bytes
			continue
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(m.Bytes); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}
	if exeBytes <= 0 {
		t.Fatalf("profile %q missing engine binary member %q", profile.Profile, profile.EngineBinary)
	}

	csc := filepath.Join(os.Getenv("SystemRoot"), "Microsoft.NET", "Framework64", "v4.0.30319", "csc.exe")
	srcPath := filepath.Join(t.TempDir(), "fake_server.cs")
	if err := os.WriteFile(srcPath, []byte(windowsFakeServerCS), 0o600); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(root, filepath.FromSlash(profile.EngineBinary))
	if out, err := exec.Command(csc, "/nologo", "/optimize+", "/target:exe", "/out:"+exePath, srcPath).CombinedOutput(); err != nil {
		t.Fatalf("compile Windows fake server with csc.exe failed: %v\n%s", err, string(out))
	}
	info, err := os.Stat(exePath)
	if err != nil || info.Size() > exeBytes {
		t.Fatalf("compiled fake llama-server.exe stat/size mismatch: err=%v info=%v max=%d", err, info, exeBytes)
	}
	if err := os.Truncate(exePath, exeBytes); err != nil {
		t.Fatalf("pad fake llama-server.exe to %d bytes: %v", exeBytes, err)
	}

	writeJSONFile(t, filepath.Join(root, "runtime-receipt.json"), map[string]any{
		"kind": "community_runtime_receipt.v1", "schema_version": 3,
		"profile": profile.Profile, "profile_sha256": profileDigest,
		"platform": profile.Platform, "architecture": profile.Architecture,
		"mode": profile.Mode, "engine_release": profile.EngineRelease,
		"archives": profile.Archives, "engine_binary": profile.EngineBinary,
		"runtime_library_manifest": profile.RuntimeLibraryManifest,
		"engine_sha256":            profile.Libraries["llama-server.exe"],
		"libraries":                profile.Libraries,
		"version":                  map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": "ok", "stderr": ""},
		"model_requests_sent":      0, "ready_to_run": false,
	})
}

func TestStandaloneServeLifecycle(t *testing.T) {
	allowParallel(t)
	env := NewEnv(t, "")
	ctx := context.Background()

	assets := writeFakeAssets(t)
	placeFakeModel(t, env.Models, assets.Model)
	wantModelPath := evalPath(filepath.Join(env.Models, filepath.Base(assets.Model)))

	if runtime.GOOS == "windows" {
		setupWindowsCommunityFake(t, env.Workspace)
	} else {
		stageFakeEngineBinary(t, filepath.Join(env.Workspace, "engines", "fake-llama", "llama-server"), "standalone")
	}

	service := newTestService(t, env, 30*time.Second, false)
	updateSettings(t, service, map[string]any{"workspace_root": env.Workspace})
	_ = service.RefreshAssets()
	if !service.ServeSupported(ctx) {
		t.Fatalf("expected built-in Studio core to support standalone serve")
	}
	modelName, engineName := discoverFakeAssets(t, service, func(m core.ModelAsset) bool {
		return strings.HasSuffix(m.Name, ".gguf")
	})

	const wantCtx int64 = 2048
	state, apiErr := service.StartStandalone(ctx, core.StandaloneStartRequest{
		Model: modelName, Engine: engineName, ContextSize: wantCtx,
	})
	if apiErr != nil {
		t.Fatalf("StartStandalone failed: %+v", apiErr)
	}
	if state.Origin != core.EngineOriginStandalone {
		t.Fatalf("origin=%q want standalone", state.Origin)
	}
	waitEngineRunning(t, service, 30*time.Second)
	running := service.Engine()

	status, body := httpGetBody(t, running.Endpoint+"/v1/models")
	var modelsResp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &modelsResp) != nil ||
		len(modelsResp.Data) != 1 || modelsResp.Data[0].ID != DisplayName {
		t.Fatalf("unexpected /v1/models response: status=%d body=%s (want exact id %q)", status, string(body), DisplayName)
	}

	propsStatus, propsBody := httpGetBody(t, running.Endpoint+"/props")
	var props struct {
		ModelPath string `json:"model_path"`
		Settings  struct {
			NCtx int64 `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if propsStatus != http.StatusOK || json.Unmarshal(propsBody, &props) != nil {
		t.Fatalf("unexpected /props response: status=%d body=%s", propsStatus, string(propsBody))
	}
	if props.Settings.NCtx != wantCtx || filepath.Clean(evalPath(props.ModelPath)) != filepath.Clean(wantModelPath) {
		t.Fatalf("fake engine received wrong args: n_ctx=%d (want %d), model=%q (want %q)", props.Settings.NCtx, wantCtx, props.ModelPath, wantModelPath)
	}

	serviceID := core.ServiceIDFor(modelName, engineName)
	checkOwnerInDB := func(wantPresent bool) {
		t.Helper()
		wdb, err := store.OpenWorkspaceDB(env.Workspace, store.OpenOptions{RootDir: env.Workspace, AllowDeleteFallback: true})
		if err != nil {
			t.Fatalf("OpenWorkspaceDB: %v", err)
		}
		defer func() { _ = wdb.Close() }()
		row, found, err := wdb.GetServiceOwner(ctx, serviceID)
		if err != nil {
			t.Fatalf("GetServiceOwner(%s): %v", serviceID, err)
		}
		if wantPresent {
			if !found || !strings.Contains(row.OwnerJSON, `"origin":"standalone"`) {
				t.Fatalf("expected standalone owner row in workspace.db: found=%v raw=%s", found, row.OwnerJSON)
			}
		} else if found {
			t.Fatalf("expected owner row removed from workspace.db after stop, got %+v", row)
		}
	}
	checkOwnerInDB(true)
	ownerFile := filepath.Join(env.Workspace, "engine-owners", serviceID+".json")
	if _, err := os.Stat(ownerFile); !os.IsNotExist(err) {
		t.Fatalf("expected no legacy disk owner file at %s, err=%v", ownerFile, err)
	}

	if _, stopErr := service.StopEngine(); stopErr != nil {
		t.Fatalf("StopEngine failed: %+v", stopErr)
	}
	waitEngineStopped(t, service, 15*time.Second)
	checkOwnerInDB(false)

	planMark := markCachedServePlan(t, env.Workspace)
	if _, apiErr := service.StartStandalone(ctx, core.StandaloneStartRequest{
		Model: modelName, Engine: engineName, ContextSize: wantCtx,
	}); apiErr != nil {
		t.Fatalf("2nd StartStandalone failed: %+v", apiErr)
	}
	waitEngineRunning(t, service, 30*time.Second)
	assertServePlanReused(t, env.Workspace, planMark)
	if _, stopErr := service.StopEngine(); stopErr != nil {
		t.Fatalf("2nd StopEngine failed: %+v", stopErr)
	}
}
