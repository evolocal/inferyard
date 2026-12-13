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

	// 1. ResolveModelURL with use_hf_mirror=true connects to hf-mirror.com:443.
	if _, rErr := s.ResolveModelURL(context.Background(), "https://huggingface.co/org/repo/blob/main/model.gguf", ""); rErr == nil {
		t.Fatal("expected ResolveModelURL to fail against 502 proxy")
	}
	if got := takeTargets(); !slices.Contains(got, "hf-mirror.com:443") || slices.Contains(got, "huggingface.co:443") {
		t.Fatalf("ResolveModelURL(mirror=true) targets = %v, want only hf-mirror.com:443", got)
	}

	// 2. CreateModelDownload with use_hf_mirror=true connects to hf-mirror.com:443.
	task, dErr := s.CreateModelDownload(CreateDownloadRequest{SourceUrl: pinnedURL, OutName: "mirror-model"}, "")
	mustAPI(t, dErr)
	waitDownloadState(t, s, func(d DownloadTask) bool { return d.TaskId == task.TaskId && d.State == "failed" })
	if got := takeTargets(); !slices.Contains(got, "hf-mirror.com:443") || slices.Contains(got, "huggingface.co:443") {
		t.Fatalf("CreateModelDownload(mirror=true) targets = %v, want only hf-mirror.com:443", got)
	}

	// 3. WizardExecute model acquire with use_hf_mirror=true connects to hf-mirror.com:443.
	wizOut := filepath.Join(ws, "wizard-mirror")
	_, _ = s.WizardExecute(context.Background(), WizardRequest{
		Command: "inferyard model acquire --source " + pinnedURL + " --out " + quoteWizardArg(wizOut) + " --timeout-seconds 5",
	})
	if got := takeTargets(); !slices.Contains(got, "hf-mirror.com:443") || slices.Contains(got, "huggingface.co:443") {
		t.Fatalf("WizardExecute(mirror=true) targets = %v, want only hf-mirror.com:443", got)
	}

	// 4. Disabling use_hf_mirror routes ResolveModelURL back to huggingface.co:443.
	_, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	if _, rErr := s.ResolveModelURL(context.Background(), "https://huggingface.co/org/repo/blob/main/model.gguf", ""); rErr == nil {
		t.Fatal("expected ResolveModelURL(mirror=false) to fail against 502 proxy")
	}
	if got := takeTargets(); !slices.Contains(got, "huggingface.co:443") || slices.Contains(got, "hf-mirror.com:443") {
		t.Fatalf("ResolveModelURL(mirror=false) targets = %v, want only huggingface.co:443", got)
	}
}
