package core

import (
	"cmp"
	"context"
	"errors"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func venvUpgradeTargetSpecs(info EngineUpdateInfo, pkg string) []string {
	if len(info.WheelURLs) > 0 || len(info.Packages) > 0 {
		specs := make([]string, 0, len(info.WheelURLs)+len(info.Packages))
		specs = append(specs, info.WheelURLs...)
		specs = append(specs, info.Packages...)
		return specs
	}
	ver := ""
	if trimmed := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v"); trimmed != "" {
		if _, ok := version.ParseSemverVersion(trimmed); ok {
			ver = trimmed
		}
	}
	return provisioning.ManagedVenvUpgradePackages(pkg, ver)
}

func venvUpgradeError(out CommandOutput, execErr error) *ApiError {
	rawOut := string(out.Stderr)
	if strings.TrimSpace(rawOut) == "" {
		rawOut = string(out.Stdout)
	}
	var details map[string]any
	if tail := summarizeLogTail(rawOut, 8); tail != "" {
		details = map[string]any{"log_tail": tail}
	} else if execErr != nil {
		if detail := sanitizeErrorDetail(execErr.Error()); detail != "" {
			details = map[string]any{"detail": detail}
		}
	}
	return &ApiError{Code: "engine_upgrade_failed", Message: l10n.TR("core.engine_update.err.upgrade_failed"), Details: details}
}

func (s *Service) finalizeVenvEngineUpgrade(entry registryEntry, info EngineUpdateInfo) {
	if entry.installation != "" {
		installDir := filepath.Dir(entry.installation)
		if receipt, ok := readManagedEngineReceipt(installDir); ok && receipt.InstallMode == managedEngineVenvInstallMode {
			if ver := cmp.Or(readVenvPackageVersion(entry, info.Family), strings.TrimSpace(info.LatestVersion)); ver != "" {
				receipt.Version = ver
			}
			_ = writeManagedEngineReceipt(installDir, receipt)
		}
	}
	if s.engineUpdater != nil {
		s.engineUpdater.clearBinaryVersion(resolveEngineExecutablePath(entry))
	}
	s.InvalidateEngineChecks()
	s.VerifyEngines()
	_ = s.RefreshAssets()
}

func (s *Service) runVenvEngineUpgrade(ctx context.Context, d *downloadEntry, entry registryEntry, info EngineUpdateInfo, venvPython, pkg string) {
	defer s.postSetupWG.Done()
	defer d.cancel()
	ctx = sysproxy.WithInstallProxy(ctx, s.downloadProxy())
	ctx = withInstallDownloadSource(ctx, s.DownloadSource())
	hasMockExec := s.engineUpdater != nil && s.engineUpdater.opts.ExecUpgrade != nil
	targetSpecs := venvUpgradeTargetSpecs(info, pkg)
	var wheelCleanup func()
	var execErr error
	if !hasMockExec && provisioning.HasPinnedTier2Wheel(targetSpecs) {
		targetSpecs, wheelCleanup, execErr = s.stageVenvUpgradeWheels(ctx, targetSpecs)
		if wheelCleanup != nil {
			defer wheelCleanup()
		}
	}
	var out CommandOutput
	if execErr == nil && ctx.Err() == nil {
		cmdName, args := s.resolveVenvUpgradeCommand(ctx, venvPython, hasMockExec, targetSpecs)
		if ctx.Err() == nil {
			s.setManagedEngineStage(d, "installing_packages", 2)
			installCtx := withInstallLineSink(ctx, s.managedInstallerSink(d))
			out, execErr = s.runVenvUpgradeCommand(installCtx, hasMockExec, cmdName, args)
		}
	}
	if wheelCleanup != nil {
		wheelCleanup()
		wheelCleanup = nil
	}
	cancelled := ctx.Err() != nil || out.ExitCode == inferyard.ExitCancelled
	failed := !cancelled && (execErr != nil || out.ExitCode != 0)
	if !cancelled && !failed {
		if !s.sealDownloadCommit(ctx, d) {
			cancelled = true
		}
	}
	if !cancelled && !failed {
		s.setManagedEngineStage(d, "verifying_installation", 3)
		s.finalizeVenvEngineUpgrade(entry, info)
	}

	s.mu.Lock()
	if !d.commitSealed && ctx.Err() != nil {
		cancelled = true
	}
	prev := d.Task
	d.Task.FinishedAt = ptr(now())
	d.Task.Stage = ""
	switch {
	case !d.commitSealed && cancelled:
		d.Task.State = "cancelled"
	case !d.commitSealed && failed:
		d.Task.State = "failed"
		d.Task.Error = venvUpgradeError(out, execErr)
	default:
		d.Task.State = "done"
		d.Task.Percent = ptr(100.0)
		advanceDownloadProgress(&d.Task, prev)
	}
	doneOK, taskSnap := d.Task.State == "done", clone(d.Task)
	s.pruneTerminalDownloadsLocked()
	s.mu.Unlock()

	if doneOK {
		s.publishEngineUpdatesEvent(false)
	}
	s.Bus.Publish("download.state", map[string]any{"task": taskSnap})
}

func (s *Service) stageVenvUpgradeWheels(ctx context.Context, targetSpecs []string) ([]string, func(), error) {
	stageDir, err := os.MkdirTemp("", "inferyard-wheels-*")
	if err != nil {
		return targetSpecs, nil, nil
	}
	cleanup := func() { _ = os.RemoveAll(stageDir) }
	staged, err := provisioning.StagePinnedWheels(ctx, targetSpecs, stageDir, provisioning.StagePinnedWheelsOptions{
		ProxyOrigin: s.downloadProxy(),
	})
	if err == nil {
		return staged, cleanup, nil
	}
	cleanup()
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return nil, nil, context.Canceled
	}
	if provisioning.IsWheelStageNetworkError(ctx, err) {
		return targetSpecs, nil, nil
	}
	return nil, nil, err
}

func (s *Service) venvHasPip(ctx context.Context, venvPython string) bool {
	if !s.beginExec() {
		return false
	}
	defer s.execWG.Done()
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, venvPython, "-m", "pip", "--version")
	proctree.ConfigureSubprocessGroup(cmd)
	return cmd.Run() == nil
}

func (s *Service) resolveVenvUpgradeCommand(ctx context.Context, venvPython string, hasMockExec bool, targetSpecs []string) (string, []string) {
	toolsDir := s.toolsDir()
	var uvPath string
	if hasMockExec {
		uvPath = FindUV(toolsDir)
	} else if s.beginExec() {
		uvPath, _ = managedEngineFindUV(ctx, toolsDir)
		s.execWG.Done()
	}
	if uvPath == "" && !hasMockExec && toolsDir != "" && !s.venvHasPip(ctx, venvPython) {
		if dlUV, failure := managedEngineDownloadUV(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), toolsDir); failure == nil {
			uvPath = dlUV
		}
	}
	if uvPath != "" {
		return uvPath, append([]string{"pip", "install", "--python", venvPython, "--upgrade"}, targetSpecs...)
	}
	return venvPython, append([]string{"-m", "pip", "install", "--upgrade"}, targetSpecs...)
}

func buildVenvUpgradeEnv(ctx context.Context, baseEnv []string, fallbackSource, fallbackProxy string) []string {
	proxy := cmp.Or(sysproxy.InstallProxyFromContext(ctx), fallbackProxy)
	source := cmp.Or(installDownloadSourceFromContext(ctx), fallbackSource)
	env := sysproxy.StripInstallColorEnv(sysproxy.ApplyInstallProxyConfigEnv(baseEnv, sysproxy.EffectiveSubprocessConfig(proxy)))
	env = applyInstallMirrorEnv(env, source, proxy)
	env = provisioning.SanitizeInstallGitEnv(env)
	return append(env, "PYTHONUNBUFFERED=1")
}

func (s *Service) runVenvUpgradeCommand(ctx context.Context, hasMockExec bool, cmdName string, args []string) (CommandOutput, error) {
	if !s.beginExec() {
		return CommandOutput{ExitCode: inferyard.ExitCancelled}, context.Canceled
	}
	defer s.execWG.Done()
	if hasMockExec {
		return s.engineUpdater.opts.ExecUpgrade(ctx, cmdName, args...)
	}
	cmd := exec.CommandContext(ctx, cmdName, args...)
	proctree.ConfigureSubprocessGroup(cmd)
	cmd.Env = buildVenvUpgradeEnv(ctx, os.Environ(), s.DownloadSource(), s.downloadProxy())
	var stdout, stderr strings.Builder
	var err error
	if sink := installLineSinkFromContext(ctx); sink != nil {
		splits := provisioning.NewLineSplitWriters(2, sink)
		cmd.Stdout = io.MultiWriter(&stdout, splits[0])
		cmd.Stderr = io.MultiWriter(&stderr, splits[1])
		err = cmd.Run()
		splits[0].Flush()
		splits[1].Flush()
	} else {
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = cmd.Run()
	}
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode, err = exitErr.ExitCode(), nil
		} else {
			exitCode = 1
		}
	}
	return CommandOutput{Stdout: []byte(stdout.String()), Stderr: []byte(stderr.String()), ExitCode: exitCode}, err
}
