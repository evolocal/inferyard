package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	iyconfig "inferyard/internal/config"
)

func newNoCLICandidateService(t *testing.T, workspace string) *Service {
	t.Helper()
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	mustWriteFile(t, settingsPath, []byte(fmt.Sprintf(`{"workspace_root": %q}`, workspace)), 0o600)
	return newTestService(t, Options{SettingsPath: settingsPath})
}

func TestDescribeCandidateErrorsAndEviction(t *testing.T) {
	workspace, err := canonical(t.TempDir())
	must(t, err)
	s := newNoCLICandidateService(t, workspace)

	// Invalid credential arg produces cli_blocked + invalid_input without leaking secret.
	credDir := filepath.Join(workspace, "candidates", "cred")
	exe, err := os.Executable()
	must(t, err)
	writeLegacyCandidateConfig(t, credDir, exe, []string{"--host", "127.0.0.1", "--port", "48857", "--api-key=super-secret"})
	_, apiErr := s.DescribeCandidate(context.Background(), credDir)
	if apiErr == nil || apiErr.Code != "cli_blocked" || !slices.Equal(apiErr.Limitations, []string{"invalid_input"}) ||
		apiErr.Details["field"] == "" || apiErr.Details["reason"] == "" || strings.Contains(fmt.Sprint(apiErr.Details), "super-secret") {
		t.Fatalf("unexpected credential contract error: %+v", apiErr)
	}

	// Tampered installation.json triggers PreflightError -> cli_blocked + identity_hash_mismatch and evicts cache.
	if _, _, err := iyconfig.CheckFamilyPlatform("llama-cpp"); err == nil {
		assets := prepareLocalQueueAssets(t, workspace, "llama-cpp")
		bundlePath := filepath.Join(workspace, "bundles", "zh-core.json")
		writeTestV3Bundle(t, bundlePath, "zh-core-v3")
		localPath := filepath.Join(workspace, "candidates", "tampered", "candidate.toml")
		body := fmt.Sprintf(
			localCandidateTOMLTemplate,
			assets.modelKind, assets.modelPath, assets.templatePath, assets.tplSHA,
			"llama-cpp", assets.backend, assets.runtimePath, assets.runtimeSHA,
			"", formatTOMLStringSlice([]string{"--host", "127.0.0.1", "--port", "48857"}), assets.workDir,
			"http://127.0.0.1:48857", bundlePath, filepath.Join(workspace, "results"),
		)
		mustWriteFile(t, localPath, []byte(body), 0o600)
		_, firstErr := s.DescribeCandidate(context.Background(), localPath)
		mustAPI(t, firstErr)

		mustWriteFile(t, assets.runtimePath, []byte(`{"tampered":true}`), 0o600)
		_, tamperErr := s.DescribeCandidate(context.Background(), localPath)
		if tamperErr == nil || tamperErr.Code != "cli_blocked" || !slices.Equal(tamperErr.Limitations, []string{"identity_hash_mismatch"}) {
			t.Fatalf("expected cli_blocked/identity_hash_mismatch, got %+v", tamperErr)
		}
		s.caches.mu.Lock()
		_, stillCached := s.caches.candidates[localPath]
		s.caches.mu.Unlock()
		if stillCached {
			t.Fatal("expected failed DescribeCandidate to evict cached entry")
		}
	}
}

func TestStartupCachedEvictsWhenLocalEngineExecutableOrModelRemoved(t *testing.T) {
	if _, _, err := iyconfig.CheckFamilyPlatform("llama-cpp"); err != nil {
		t.Skipf("llama-cpp not supported on host: %v", err)
	}

	writeLocalCand := func(t *testing.T, workspace, name string, assets localQueueAssets) string {
		t.Helper()
		bundlePath := filepath.Join(workspace, "bundles", "zh-core.json")
		writeTestV3Bundle(t, bundlePath, "zh-core-v3")
		localPath := filepath.Join(workspace, "candidates", name, "candidate.toml")
		body := fmt.Sprintf(
			localCandidateTOMLTemplate,
			assets.modelKind, assets.modelPath, assets.templatePath, assets.tplSHA,
			"llama-cpp", assets.backend, assets.runtimePath, assets.runtimeSHA,
			"", formatTOMLStringSlice([]string{"--host", "127.0.0.1", "--port", "48857"}), assets.workDir,
			"http://127.0.0.1:48857", bundlePath, filepath.Join(workspace, "results"),
		)
		mustWriteFile(t, localPath, []byte(body), 0o600)
		return localPath
	}

	t.Run("missing_engine_executable", func(t *testing.T) {
		workspace, err := canonical(t.TempDir())
		must(t, err)
		s := newNoCLICandidateService(t, workspace)
		assets := prepareLocalQueueAssets(t, workspace, "llama-cpp")
		candPath := writeLocalCand(t, workspace, "stale-engine", assets)

		startup, apiErr := s.StartupCached(candPath)
		mustAPI(t, apiErr)
		if startup.Path == "" {
			t.Fatalf("expected non-empty startup executable path, got %+v", startup)
		}
		s.caches.mu.Lock()
		_, cached := s.caches.candidates[candPath]
		s.caches.mu.Unlock()
		if !cached {
			t.Fatal("expected StartupCached to populate candidate cache before engine removal")
		}

		// Removing the local engine executable must invalidate StartupCached immediately.
		must(t, os.Remove(startup.Path))
		_, staleErr := s.StartupCached(candPath)
		if staleErr == nil || staleErr.Code != "cli_blocked" || !slices.Equal(staleErr.Limitations, []string{"local_engine_locator_missing"}) {
			t.Fatalf("expected cli_blocked/local_engine_locator_missing after engine removal, got %+v", staleErr)
		}
	})

	t.Run("missing_model_file", func(t *testing.T) {
		workspace, err := canonical(t.TempDir())
		must(t, err)
		s := newNoCLICandidateService(t, workspace)
		assets := prepareLocalQueueAssets(t, workspace, "llama-cpp")
		candPath := writeLocalCand(t, workspace, "stale-model", assets)

		_, apiErr := s.StartupCached(candPath)
		mustAPI(t, apiErr)
		s.caches.mu.Lock()
		_, cached := s.caches.candidates[candPath]
		s.caches.mu.Unlock()
		if !cached {
			t.Fatal("expected StartupCached to populate candidate cache before model removal")
		}

		must(t, os.Remove(assets.modelPath))
		_, staleErr := s.StartupCached(candPath)
		if staleErr == nil || staleErr.Code != "cli_blocked" || !slices.Equal(staleErr.Limitations, []string{"local_engine_model_unreadable"}) {
			t.Fatalf("expected cli_blocked/local_engine_model_unreadable after model removal, got %+v", staleErr)
		}
	})
}

func TestIncompleteRunErrorPreservesExitDiagnostics(t *testing.T) {
	task := RunTask{
		State: "done",
		Exit: &RunExit{
			ExitCode:     3,
			CliStatus:    ptr("stopped"),
			Completeness: ptr("incomplete"),
			StopReason:   ptr("memory_safety_threshold_reached"),
			Limitations:  []string{"memory_safety_threshold_reached"},
		},
	}
	err := IncompleteRunError(task)
	if err == nil || err.Code != "run_incomplete" {
		t.Fatalf("expected run_incomplete error, got %+v", err)
	}
	if !slices.Equal(err.Limitations, []string{"memory_safety_threshold_reached"}) {
		t.Fatalf("expected limitations preserved, got %+v", err.Limitations)
	}
	if err.Details["stop_reason"] != "memory_safety_threshold_reached" ||
		err.Details["exit_code"] != int64(3) ||
		err.Details["cli_status"] != "stopped" ||
		err.Details["completeness"] != "incomplete" {
		t.Fatalf("expected exit diagnostics in Details, got %+v", err.Details)
	}
}
