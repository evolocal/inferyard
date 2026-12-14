package core

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

func TestServePrepareErrorPreservesMLXVLMDetails(t *testing.T) {
	msg := `model architecture "qwen4_moe" requires mlx-vlm>=0.8.4 in the mlx-lm virtual environment`
	prepErr := &provisioning.PreparationError{
		Reason: "mlx_vlm_required",
		Code:   2,
		Details: map[string]any{
			"model_type":        "qwen4_moe",
			"required_package":  "mlx-vlm",
			"min_version":       engines.MinMLXVLMVersion,
			"installed_version": "0.3.0",
			"message":           msg,
		},
		Err: errors.New(msg),
	}

	apiErr := servePrepareErrorToAPI(context.Background(), prepErr)
	if apiErr == nil || apiErr.Code != "mlx_vlm_required" {
		t.Fatalf("expected mlx_vlm_required api error, got %+v", apiErr)
	}
	if apiErr.Details == nil {
		t.Fatalf("expected non-nil details for mlx_vlm_required")
	}
	if got, _ := apiErr.Details["detail"].(string); !strings.Contains(got, "qwen4_moe") || !strings.Contains(got, "mlx-vlm>="+engines.MinMLXVLMVersion) {
		t.Fatalf("expected synthesized detail from message, got %+v", apiErr.Details)
	}
	if _, duplicated := apiErr.Details["message"]; duplicated {
		t.Fatalf("expected message key removed once promoted to detail, got %+v", apiErr.Details)
	}
	if apiErr.Details["model_type"] != "qwen4_moe" || apiErr.Details["required_package"] != "mlx-vlm" ||
		apiErr.Details["min_version"] != engines.MinMLXVLMVersion || apiErr.Details["installed_version"] != "0.3.0" {
		t.Fatalf("unexpected preserved metadata: %+v", apiErr.Details)
	}
}

func TestMLXLMUpdateRepairsMissingMLXVLMWhenMainPackageAtLatest(t *testing.T) {
	for _, tc := range []struct {
		name        string
		hasTiktoken bool
		wantMissing []string
	}{
		{name: "missing only mlx-vlm", hasTiktoken: true, wantMissing: []string{"mlx-vlm"}},
		{name: "missing both mlx-vlm and tiktoken", hasTiktoken: false, wantMissing: []string{"mlx-vlm", "tiktoken"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mlxInst, _, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.32.2.dist-info", provisioning.MLXLMVersion)
			if tc.hasTiktoken {
				mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "tiktoken-0.14.0.dist-info", "METADATA"), []byte("Name: tiktoken\nVersion: 0.14.0\n"), 0o644)
			}
			var gotArgs []string
			doneCh := make(chan struct{})
			svc := newTestService(t, Options{
				SettingsPath: filepath.Join(dir, "settings.json"),
				EngineUpdate: EngineUpdateOptions{
					Platform: "darwin/arm64",
					ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
						gotArgs = append([]string(nil), args...)
						mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "mlx_vlm-0.8.4.dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644)
						mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "tiktoken-0.14.0.dist-info", "METADATA"), []byte("Name: tiktoken\nVersion: 0.14.0\n"), 0o644)
						close(doneCh)
						return CommandOutput{ExitCode: 0}, nil
					},
				},
			})
			configureTestService(svc, "", mlxInst)
			reg := svc.Registry()
			if len(reg.Engines) != 1 {
				t.Fatalf("expected 1 registered engine, got %d", len(reg.Engines))
			}
			engName := reg.Engines[0].Name

			upd := svc.EngineUpdates()[engName]
			if !upd.HasUpdate || !upd.CanOneClickUpdate() || !upd.IsComponentRepairOnly() || upd.Action != EngineUpdateActionVenv {
				t.Fatalf("expected one-click component repair for latest mlx-lm missing components, got %+v", upd)
			}
			for _, want := range tc.wantMissing {
				if !slices.Contains(upd.MissingComponents, want) {
					t.Fatalf("expected missing component %q in %+v", want, upd.MissingComponents)
				}
			}

			task, apiErr := svc.UpdateEngine(engName)
			if apiErr != nil || task.Kind != "engine_update" {
				t.Fatalf("UpdateEngine failed: task=%+v err=%+v", task, apiErr)
			}
			waitChan(t, doneCh, "timed out waiting for RepairMLXVLM execution")
			if !slices.Contains(gotArgs, provisioning.MLXVLMWheelURL) || !slices.Contains(gotArgs, "tiktoken") {
				t.Fatalf("expected pinned mlx-vlm wheel and tiktoken in repair args, got %v", gotArgs)
			}
			waitDownloadState(t, svc, func(d DownloadTask) bool { return d.State == "done" })
			after := svc.EngineUpdates()[engName]
			if after.HasUpdate || len(after.MissingComponents) != 0 {
				t.Fatalf("expected clean mlx-lm after repair, got %+v", after)
			}
		})
	}
}

func TestRemoteMLXLMUpdateEvaluatesAndBuildsMLXVLMRepairAtLatest(t *testing.T) {
	dir := t.TempDir()
	svc := newTestService(t, Options{SettingsPath: filepath.Join(dir, "settings.json")})
	const nodeID = "node-remote-mlx"
	const remotePath = "/opt/remote/engines/mlx-lm-0.32.2/installation.json"
	rec := NodeRecord{
		NodeID:      nodeID,
		DisplayName: "Remote Mac",
		Platform:    "darwin/arm64",
		Transport:   NodeTransportMTLS,
	}
	rt := restoreNodeRuntime(rec)
	rt.Online = true
	rt.AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Engines: []inferyard.ScannedEngine{{
			Family:      "mlx-lm",
			Version:     provisioning.MLXLMVersion,
			Path:        remotePath,
			InstallMode: "managed_venv",
			Deletable:   ptr(true),
		}},
	}
	svc.nodes.mu.Lock()
	svc.nodes.records[nodeID] = rec
	svc.nodes.runtimes[nodeID] = rt
	svc.nodes.mu.Unlock()

	reg, _, _ := projectNodeRegistry(mustNodeSnapshot(t, svc, nodeID))
	if len(reg.Engines) != 1 {
		t.Fatalf("expected 1 projected remote engine, got %+v", reg.Engines)
	}
	engName := reg.Engines[0].Name

	info, ok := svc.NodeEngineUpdates(nodeID).Updates[engName]
	if !ok || !info.HasUpdate || !info.CanOneClickUpdate() || !info.IsComponentRepairOnly() || !slices.Contains(info.MissingComponents, "mlx-vlm") {
		t.Fatalf("expected remote mlx-lm missing mlx-vlm to expose repair update, got %+v", info)
	}
	req, apiErr := svc.BuildNodeEngineUpdateRequest(nodeID, engName)
	if apiErr != nil {
		t.Fatalf("BuildNodeEngineUpdateRequest failed: %+v", apiErr)
	}
	if req.ReplacePath != remotePath {
		t.Fatalf("expected ReplacePath=%q, got %q", remotePath, req.ReplacePath)
	}
	if !slices.Equal(req.WheelURLs, provisioning.MLXVLMRepairWheelURLs()) {
		t.Fatalf("expected WheelURLs=%v, got %v", provisioning.MLXVLMRepairWheelURLs(), req.WheelURLs)
	}
	if !slices.Equal(req.Packages, provisioning.MLXVLMRepairPackages()) {
		t.Fatalf("expected Packages=%v, got %v", provisioning.MLXVLMRepairPackages(), req.Packages)
	}
}

func mustNodeSnapshot(t *testing.T, svc *Service, nodeID string) NodeSnapshot {
	t.Helper()
	snap, apiErr := svc.Node(nodeID)
	if apiErr != nil {
		t.Fatalf("Node(%q) failed: %+v", nodeID, apiErr)
	}
	return snap
}
