package core

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/provisioning"
)

func newNoCLIW3aService(t *testing.T, ws string) *Service {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s, err := New(ctx, Options{
		SettingsPath:  filepath.Join(t.TempDir(), "settings.json"),
		HostStatePath: filepath.Join(t.TempDir(), "host.json"),
	})
	must(t, err)
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = s.ShutdownWithOptions(shutCtx, true)
	})
	s.mu.Lock()
	if ws != "" {
		s.settings.WorkspaceRoot = ptr(ws)
	}
	s.mu.Unlock()
	if p := s.Readiness().CLI; p.Status != "ok" || p.Source != "builtin" {
		t.Fatalf("expected builtin ok CLI probe, got %+v", p)
	}
	return s
}

func startConnectRecorderProxy(t *testing.T) (string, func() []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	var mu sync.Mutex
	var targets []string
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				fields := strings.Fields(line)
				if len(fields) >= 2 && strings.EqualFold(fields[0], "CONNECT") {
					mu.Lock()
					targets = append(targets, fields[1])
					mu.Unlock()
				}
				_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
			}(conn)
		}
	}()
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), targets...)
		targets = nil
		return out
	}
	return "http://" + ln.Addr().String(), take
}

func TestW3aStudioUseHFMirrorRoutesRealResolveAndAcquireThroughMirror(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	t.Setenv("INFERYARD_NO_SYSTEM_PROXY", "1")
	proxyURL, takeTargets := startConnectRecorderProxy(t)
	ws := t.TempDir()
	s := newNoCLIW3aService(t, ws)
	rev := strings.Repeat("d", 40)
	pinnedURL := "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf"

	rawProxy, err := json.Marshal(proxyURL)
	must(t, err)
	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{
		"download_proxy": rawProxy,
		"use_hf_mirror":  json.RawMessage("true"),
	})
	mustAPI(t, apiErr)

	// 1. ResolveModelURL, CreateModelDownload, and WizardExecute propagate HFMirrorEndpoint when use_hf_mirror=true.
	var gotResolveEndpoint, gotAcquireEndpoint, gotWizardEndpoint string
	restoreResolve := SetTestResolveModelURL(func(_ context.Context, opts provisioning.ModelResolveOptions) (provisioning.ModelResolve, error) {
		gotResolveEndpoint = opts.HFEndpoint
		return provisioning.ModelResolve{}, provisioning.NewPrepError("network_error", 1, nil)
	})
	_, _ = s.ResolveModelURL(context.Background(), "https://huggingface.co/org/repo/blob/main/model.gguf", "")
	restoreResolve()
	if gotResolveEndpoint != HFMirrorEndpoint {
		t.Fatalf("ResolveModelURL(mirror=true) HFEndpoint = %q, want %q", gotResolveEndpoint, HFMirrorEndpoint)
	}

	restoreAcquire := SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		if gotAcquireEndpoint == "" {
			gotAcquireEndpoint = opts.HFEndpoint
		} else {
			gotWizardEndpoint = opts.HFEndpoint
		}
		return nil, provisioning.NewPrepError("network_error", 1, nil)
	})
	task, dErr := s.CreateModelDownload(CreateDownloadRequest{SourceUrl: pinnedURL, OutName: "mirror-model"}, "")
	mustAPI(t, dErr)
	waitDownloadState(t, s, func(d DownloadTask) bool { return d.TaskId == task.TaskId && d.State == "failed" })
	wizOut := filepath.Join(ws, "wizard-mirror")
	_, _ = s.WizardExecute(context.Background(), WizardRequest{
		Command: "inferyard model acquire --source " + pinnedURL + " --out " + quoteWizardArg(wizOut) + " --timeout-seconds 5",
	})
	restoreAcquire()
	if gotAcquireEndpoint != HFMirrorEndpoint || gotWizardEndpoint != HFMirrorEndpoint {
		t.Fatalf("acquire HFEndpoint = (%q, %q), want %q", gotAcquireEndpoint, gotWizardEndpoint, HFMirrorEndpoint)
	}

	// 2. Real provisioning with HF mirror endpoint bypasses configured download_proxy directly.
	_, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("null")})
	mustAPI(t, apiErr)
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	closedMirror := "https://" + closedLn.Addr().String()
	_ = closedLn.Close()
	t.Setenv("HF_ENDPOINT", closedMirror)
	if _, rErr := s.ResolveModelURL(context.Background(), "https://huggingface.co/org/repo/blob/main/model.gguf", ""); rErr == nil {
		t.Fatal("expected ResolveModelURL against closed direct mirror to fail")
	}
	if got := takeTargets(); len(got) != 0 {
		t.Fatalf("ResolveModelURL(mirror env) must bypass download_proxy, got proxy targets %v", got)
	}

	// 3. Disabling HF mirror routes ResolveModelURL through download_proxy to huggingface.co:443.
	_, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	t.Setenv("HF_ENDPOINT", "")
	if _, rErr := s.ResolveModelURL(context.Background(), "https://huggingface.co/org/repo/blob/main/model.gguf", ""); rErr == nil {
		t.Fatal("expected ResolveModelURL(mirror=false) to fail against 502 proxy")
	}
	if got := takeTargets(); !slices.Contains(got, "huggingface.co:443") || slices.Contains(got, "hf-mirror.com:443") {
		t.Fatalf("ResolveModelURL(mirror=false) targets = %v, want only huggingface.co:443", got)
	}
}
