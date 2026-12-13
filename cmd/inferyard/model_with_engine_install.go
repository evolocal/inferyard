package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
)

func isSafeEngineDirRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		r == '.' || r == '_' || r == '-'
}

func defaultAutoEngineDirName(b provisioning.AutoEngineBuildSpec) string {
	raw := b.Family
	if b.Version != "" {
		raw += "-" + b.Version
	}
	var sb strings.Builder
	for _, r := range raw {
		if isSafeEngineDirRune(r) {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('-')
		}
	}
	return strings.Trim(sb.String(), "-._")
}

func promptConfirmStderr(prompt string) bool {
	_, _ = fmt.Fprint(os.Stderr, prompt)
	line, _ := bufio.NewReader(modelAcquirePromptReader).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

func confirmAutoEngineAction(
	action string, res provisioning.AutoEngineResolution, targetDir string,
) (map[string]any, error) {
	if !modelAcquireIsTTY() {
		return nil, provisioning.NewPrepError("engine_install_confirmation_required", exitBlocked, map[string]any{
			"reason": "engine_install_confirmation_required",
			"hint":   "pass --yes to confirm automatic engine installation or repair, or omit --with-engine",
			"engine": map[string]any{
				"action": action, "family": res.Family, "version": res.Build.Version,
				"out_dir": targetDir, "mode": string(res.Build.InstallMode),
			},
		})
	}
	prompt := fmt.Sprintf("Install engine %s %s into %s? [y/N]: ", res.Family, res.Build.Version, targetDir)
	if action == "repair_mlx_vlm" {
		prompt = fmt.Sprintf("Install mlx-vlm %s into existing mlx-lm venv at %s? [y/N]: ", provisioning.MLXVLMVersion, targetDir)
	}
	if !promptConfirmStderr(prompt) {
		return map[string]any{
			"status": "skipped_by_user", "action": action, "family": res.Family,
			"version": res.Build.Version, "out_dir": targetDir,
		}, nil
	}
	return nil, nil
}

func executeAutoEngineAction(
	ctx context.Context, action string, res provisioning.AutoEngineResolution, targetDir string,
	opts provisioning.ModelAcquireOptions, emitter *provisioning.ProgressEmitter,
) (map[string]any, error) {
	if action == "repair_mlx_vlm" {
		return repairMLXVLMAutoEngine(ctx, targetDir, opts, emitter)
	}
	b := res.Build
	switch b.InstallMode {
	case provisioning.AutoEngineInstallDirect:
		return installDirectAutoEngine(ctx, b, targetDir, opts, emitter)
	case provisioning.AutoEngineInstallManagedVenv:
		return installManagedVenvAutoEngine(ctx, b, targetDir, opts, emitter)
	case provisioning.AutoEngineInstallManagedSetup:
		return installManagedSetupAutoEngine(ctx, b, targetDir, opts, emitter)
	default:
		return nil, provisioning.NewPrepError("engine_install_failed", exitBlocked, map[string]any{"failure_cause": "unsupported_auto_install_mode"})
	}
}

func installedEngineResult(b provisioning.AutoEngineBuildSpec, targetDir string) map[string]any {
	return map[string]any{
		"status": "installed", "action": "install", "family": b.Family,
		"version": b.Version, "mode": string(b.InstallMode), "out_dir": targetDir,
	}
}

func repairMLXVLMAutoEngine(
	ctx context.Context, targetDir string, opts provisioning.ModelAcquireOptions, emitter *provisioning.ProgressEmitter,
) (map[string]any, error) {
	out, err := modelAcquirePrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
		OutDir: targetDir, Family: "mlx-lm", WheelURLs: provisioning.MLXVLMRepairWheelURLs(), Packages: provisioning.MLXVLMRepairPackages(),
		ProxyOrigin: opts.ProxyOrigin, Upgrade: true, Emitter: emitter,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status": "repaired", "action": "repair_mlx_vlm", "family": "mlx-lm", "out_dir": targetDir,
		"mlx_vlm_version": provisioning.MLXVLMVersion, "installation_path": stringField(out, "installation_path"),
	}, nil
}

func ensureDirectEngineInstallation(ctx context.Context, family, engPath, targetDir string) string {
	if engPath == "" {
		return ""
	}
	instPath := filepath.Join(targetDir, "installation.json")
	if _, err := os.Stat(instPath); !os.IsNotExist(err) {
		return instPath
	}
	initRes, err := modelAcquireInitInstallation(ctx, engines.InitInstallationOptions{
		Family: family, Executable: engPath, OutPath: instPath, WorkingDirectory: targetDir,
	})
	if err != nil || initRes == nil || initRes.ExitCode != 0 {
		return ""
	}
	return instPath
}

func installDirectAutoEngine(
	ctx context.Context, b provisioning.AutoEngineBuildSpec, targetDir string,
	opts provisioning.ModelAcquireOptions, emitter *provisioning.ProgressEmitter,
) (map[string]any, error) {
	out, err := modelAcquirePrepareEngine(ctx, provisioning.EnginePrepareOptions{
		Source: b.SourceURL, OutDir: targetDir, ExpectedSHA256: b.ExpectedSHA256,
		Profile: b.Profile, RuntimeSources: b.RuntimeSources,
		ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: opts.Timeout, Emitter: emitter,
	})
	if err != nil {
		return nil, err
	}
	engPath := stringField(out, "engine")
	result := installedEngineResult(b, targetDir)
	result["path"] = engPath
	result["installation_path"] = ensureDirectEngineInstallation(ctx, b.Family, engPath, targetDir)
	return result, nil
}

func installManagedVenvAutoEngine(
	ctx context.Context, b provisioning.AutoEngineBuildSpec, targetDir string,
	opts provisioning.ModelAcquireOptions, emitter *provisioning.ProgressEmitter,
) (map[string]any, error) {
	out, err := modelAcquirePrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
		OutDir: targetDir, Family: b.Family, Python: b.Python, WheelURLs: b.WheelURLs, Packages: b.Packages,
		Version: b.Version, ReleaseID: b.ReleaseID, BuildID: b.BuildID, ProxyOrigin: opts.ProxyOrigin, Emitter: emitter,
	})
	if err != nil {
		return nil, err
	}
	result := installedEngineResult(b, targetDir)
	result["installation_path"] = stringField(out, "installation_path")
	return result, nil
}

func installManagedSetupAutoEngine(
	ctx context.Context, b provisioning.AutoEngineBuildSpec, targetDir string,
	opts provisioning.ModelAcquireOptions, emitter *provisioning.ProgressEmitter,
) (map[string]any, error) {
	var out map[string]any
	var err error
	if b.Family == "strata" {
		out, err = modelAcquirePrepareStrata(ctx, provisioning.StrataPrepareOptions{
			OutDir: targetDir, TerminalSource: b.SourceURL, ExpectedSHA256: b.ExpectedSHA256,
			FeedURL: b.FeedURL, ReleaseVersion: b.Version, ProxyOrigin: opts.ProxyOrigin, Timeout: opts.Timeout, Emitter: emitter,
		})
	} else {
		out, err = modelAcquirePreparePolystrata(ctx, provisioning.PolystrataPrepareOptions{
			OutDir: targetDir, Source: b.SourceURL, ExpectedSHA256: b.ExpectedSHA256,
			PrebuiltSource: b.PrebuiltURL, PrebuiltExpectedSHA256: b.PrebuiltSHA256, Backend: b.Backend,
			EngineOnly: true, ProxyOrigin: opts.ProxyOrigin, Timeout: opts.Timeout, Emitter: emitter,
		})
	}
	if err != nil {
		return nil, err
	}
	result := installedEngineResult(b, targetDir)
	result["installation_path"] = stringField(out, "installation_path")
	return result, nil
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}
