package core

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestInstallAndUpgradeSanitizeUTF8MultiByteANSIAndCredentials(t *testing.T) {
	rawOutput := []byte(strings.Repeat("下载引擎依赖包失败，请检查镜像源配置。", 18) +
		"\n\x1b[31mERROR: Failed to fetch https://alice:supersecret@pypi.example.com/simple/vllm/ with token hf_mysecret99999: 连接超时（中文诊断尾部）\x1b[0m\n")

	assertCleanTail := func(t *testing.T, label string, apiErr *ApiError) {
		t.Helper()
		if apiErr == nil {
			t.Fatalf("%s: expected non-nil ApiError", label)
		}
		tail, _ := apiErr.Details["log_tail"].(string)
		if tail == "" || !utf8.ValidString(tail) ||
			strings.Contains(tail, "\x1b") || strings.Contains(tail, "supersecret") || strings.Contains(tail, "hf_mysecret99999") ||
			!strings.Contains(tail, "连接超时（中文诊断尾部）") || !strings.Contains(tail, "https://[REDACTED]@pypi.example.com") {
			t.Fatalf("%s: invalid sanitized log_tail: %q (details=%+v)", label, tail, apiErr.Details)
		}
	}

	t.Run("ManagedEngineInstall", func(t *testing.T) {
		origCmd := managedEngineCommandOutput
		t.Cleanup(func() { managedEngineCommandOutput = origCmd })
		managedEngineCommandOutput = func(context.Context, string, ...string) ([]byte, error) {
			return rawOutput, errors.New("exit status 1")
		}
		svc := newTestService(t, Options{})
		assertCleanTail(t, "ManagedEngineInstall", svc.runManagedEngineCommand(context.Background(), "/opt/uv/uv", "pip", "install", "vllm"))
	})

	t.Run("VenvEngineUpgrade", func(t *testing.T) {
		dir := t.TempDir()
		mlxInst, _, _ := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.31.0.dist-info", "0.31.0")
		svc := newTestService(t, Options{
			SettingsPath: filepath.Join(dir, "settings.json"),
			EngineUpdate: EngineUpdateOptions{
				Platform: "darwin/arm64",
				ExecUpgrade: func(context.Context, string, ...string) (CommandOutput, error) {
					return CommandOutput{ExitCode: 1, Stderr: rawOutput}, errors.New("exit status 1")
				},
			},
		})
		configureTestService(svc, "", mlxInst)
		_, apiErr := svc.UpdateEngine(svc.Registry().Engines[0].Name)
		mustAPI(t, apiErr)
		var failedErr *ApiError
		wait(t, func() bool {
			if dls := svc.Downloads(); len(dls) > 0 && dls[0].State == "failed" {
				failedErr = dls[0].Error
				return true
			}
			return false
		})
		assertCleanTail(t, "VenvEngineUpgrade", failedErr)
	})
}
