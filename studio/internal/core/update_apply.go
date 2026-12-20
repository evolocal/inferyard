package core

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/l10n"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	updateErrorRecordFile = "last-apply-error.json"
	maxUpdateTarEntries   = 500
	maxUpdateTarBytes     = 512 << 20
)

type pendingApplyErrorRecord struct {
	Version    string `json:"version"`
	ReleaseURL string `json:"release_url"`
	ExitCode   int    `json:"exit_code"`
}

func (m *updateManager) applyUpdate(ctx context.Context, confirmStopWorkloads bool) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)

	m.mu.Lock()
	if m.state.State == UpdateApplying || m.applyInFlight {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_busy", "core.update.err.applying_busy")
	}
	if m.state.State != UpdateReadyToApply || m.stagedArtifact == "" {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_not_ready", "core.update.err.not_ready")
	}
	m.applyInFlight = true
	artifact, stagingDir, expectedSHA := m.stagedArtifact, m.stagedDir, m.stagedSHA256
	var targetVer, releaseURL string
	if m.state.Release != nil {
		targetVer, releaseURL = m.state.Release.Version, m.state.Release.ReleaseURL
	}
	quitFn, runCmd, applyFn, skipRelaunch := m.requestQuit, m.opts.CommandRunner, m.opts.ApplyFunc, m.opts.SkipRelaunch
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.applyInFlight = false
		m.mu.Unlock()
	}()

	failAndRemove := func(code, l10nKey string) (UpdateState, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.removeStagedLocked()
		return m.setErrorLocked(code, l10n.TR(l10nKey))
	}
	if st, err := os.Stat(artifact); err != nil || !st.Mode().IsRegular() {
		return failAndRemove("update_artifact_missing", "core.update.err.artifact_missing")
	}
	if actualSHA, hashErr := sha256File(artifact); expectedSHA == "" || hashErr != nil || subtle.ConstantTimeCompare([]byte(actualSHA), []byte(expectedSHA)) != 1 {
		return failAndRemove("update_checksum_mismatch", "core.update.err.apply_checksum_mismatch")
	}

	workloads, apiErr, admitted := m.service.beginUpdateApplyAdmission(confirmStopWorkloads)
	if apiErr != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.cloneStateLocked(), apiErr
	}
	if !admitted {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.state.State == UpdateReadyToApply {
			m.state.Workloads = workloads
			m.publishLocked()
		}
		return m.cloneStateLocked(), ErrUpdateWorkloadActive
	}

	keepAdmissionFrozen := false
	defer func() {
		if !keepAdmissionFrozen && m.service != nil {
			m.service.endUpdateApplyAdmission()
		}
	}()

	target := m.inspectTarget()
	if !target.CanSelfUpdate || target.BlockCode != "" {
		msg := cmp.Or(target.BlockMessage, l10n.TR("core.update.err.path_unwritable_generic"))
		code := cmp.Or(target.BlockCode, "update_path_unwritable")
		m.mu.Lock()
		defer m.mu.Unlock()
		m.state.CanSelfUpdate, m.state.SelfUpdateBlock, m.state.Workloads, m.state.FallbackPath = false, msg, workloads, artifact
		return m.setErrorLocked(code, msg)
	}

	m.mu.Lock()
	if m.state.State != UpdateReadyToApply || m.stagedArtifact != artifact {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_busy", "core.update.err.state_changed")
	}
	m.opSeq++
	m.state.State, m.state.ErrorCode, m.state.ErrorMessage = UpdateApplying, "", ""
	m.state.Workloads, m.state.CanSelfUpdate, m.state.SelfUpdateBlock = UpdateActiveWorkloads{}, true, ""
	m.publishLocked()
	m.mu.Unlock()

	if runCmd == nil {
		runCmd = func(cmdCtx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(cmdCtx, name, args...).CombinedOutput()
		}
	}
	errRecordPath := m.pendingErrorRecordPath()
	if stagingDir != "" {
		errRecordPath = filepath.Join(filepath.Dir(stagingDir), updateErrorRecordFile)
	}

	plan := platformApplyPlan{
		ArtifactPath: artifact, StagingDir: stagingDir, ExePath: target.ExePath, AppPath: target.AppPath,
		InstallDir: target.InstallDir, TargetVersion: targetVer, ReleaseURL: releaseURL,
		ErrorRecordPath: errRecordPath, SkipRelaunch: skipRelaunch, RunCmd: runCmd,
		Shutdown: func() error {
			if m.service == nil {
				return nil
			}
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			return m.service.Shutdown(shutdownCtx)
		},
		RequestQuit: func() {
			if quitFn != nil {
				quitFn()
			}
		},
		PreserveDir: func() {
			m.mu.Lock()
			m.preserveStagingOnExit = true
			m.mu.Unlock()
		},
	}

	var applyErr error
	if applyFn != nil {
		applyErr = applyFn(ctx, plan)
	} else {
		applyErr = applyPlatformUpdate(ctx, plan)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if applyErr != nil {
		m.preserveStagingOnExit = false
		code, msg := "update_apply_failed", l10n.TR("core.update.err.apply_failed")
		var ce *updateCheckError
		if errors.As(applyErr, &ce) {
			code, msg = ce.code, ce.message
		}
		if st, statErr := os.Stat(artifact); statErr == nil && st.Mode().IsRegular() && retainFallbackOnApplyError(code) {
			m.state.FallbackPath = artifact
		} else {
			m.removeStagedLocked()
		}
		m.state.State, m.state.ErrorCode, m.state.ErrorMessage = UpdateError, code, msg
		m.publishLocked()
		return m.cloneStateLocked(), applyErr
	}
	keepAdmissionFrozen = true
	return m.cloneStateLocked(), nil
}

func (m *updateManager) pendingErrorRecordPath() string {
	return filepath.Join(m.stagingRootDir(), updateErrorRecordFile)
}

func (m *updateManager) consumePendingApplyError() bool {
	path := m.pendingErrorRecordPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_ = os.Remove(path)
	var rec pendingApplyErrorRecord
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF")), &rec) != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.State != UpdateIdle {
		return false
	}
	ver := strings.TrimPrefix(strings.TrimSpace(rec.Version), "v")
	urlOK := validateUpdateURL(rec.ReleaseURL, m.opts.AllowInsecureHTTP)
	if ver != "" || urlOK {
		rel := UpdateRelease{Version: ver}
		if ver != "" {
			rel.TagName, rel.Name = "v"+ver, "v"+ver
		}
		if urlOK {
			rel.ReleaseURL = rec.ReleaseURL
		}
		m.state.Release = &rel
	}
	m.state.State = UpdateError
	m.state.ErrorCode = "update_windows_install_failed"
	m.state.ErrorMessage = l10n.TR("core.update.err.windows_install_incomplete")
	m.publishLocked()
	return true
}

func retainFallbackOnApplyError(code string) bool {
	switch code {
	case "update_dmg_invalid", "update_dmg_attach_failed", "update_extract_failed", "update_artifact_missing":
		return false
	default:
		return true
	}
}

func checkDirWritable(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("empty directory")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", dir)
	}
	probe, err := os.CreateTemp(dir, ".inferyard-write-probe-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

func inspectWritableDirInstallTarget(exePath string) updateInstallTarget {
	installDir := filepath.Dir(exePath)
	if err := checkDirWritable(installDir); err != nil {
		return updateInstallTarget{
			ExePath: exePath, InstallDir: installDir,
			BlockCode: "update_path_unwritable", BlockMessage: l10n.TR("core.update.err.install_dir_unwritable"),
		}
	}
	return updateInstallTarget{ExePath: exePath, InstallDir: installDir, CanSelfUpdate: true}
}

func requireWritableInstallDir(plan platformApplyPlan) (string, error) {
	installDir := cmp.Or(plan.InstallDir, filepath.Dir(plan.ExePath))
	if err := checkDirWritable(installDir); err != nil {
		return "", newUpdateErr("update_path_unwritable", "core.update.err.install_dir_unwritable", err)
	}
	return installDir, nil
}

func resolveDarwinAppBundle(exePath string) (appBundlePath, blockCode, blockMsg string) {
	resolved := exePath
	if eval, err := filepath.EvalSymlinks(exePath); err == nil {
		resolved = eval
	}
	if strings.Contains(exePath, "/AppTranslocation/") || strings.Contains(resolved, "/AppTranslocation/") {
		return "", "update_app_translocated", l10n.TR("core.update.err.darwin_translocated")
	}
	macosDir := filepath.Dir(resolved)
	contentsDir := filepath.Dir(macosDir)
	appDir := filepath.Dir(contentsDir)
	if filepath.Base(macosDir) != "MacOS" || filepath.Base(contentsDir) != "Contents" || !strings.HasSuffix(filepath.Base(appDir), ".app") {
		return "", "update_not_app_bundle", l10n.TR("core.update.err.darwin_not_app_bundle")
	}
	if err := checkDirWritable(filepath.Dir(appDir)); err != nil {
		return "", "update_path_unwritable", l10n.TR("core.update.err.darwin_dir_unwritable")
	}
	if err := checkDirWritable(appDir); err != nil {
		return "", "update_path_unwritable", l10n.TR("core.update.err.darwin_bundle_unwritable")
	}
	return appDir, "", ""
}

func extractUpdateTarGz(archivePath, destDir string) (string, error) {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer gz.Close()

	tr, cleanDest := tar.NewReader(gz), filepath.Clean(destDir)
	var entries int
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		entries++
		if entries > maxUpdateTarEntries {
			return "", errors.New("archive contains too many entries")
		}
		cleanName := filepath.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if cleanName == "." || cleanName == "" {
			continue
		}
		if filepath.IsAbs(cleanName) || cleanName == ".." || strings.HasPrefix(cleanName, ".."+string(filepath.Separator)) || strings.ContainsRune(cleanName, 0) {
			return "", fmt.Errorf("unsafe archive entry path: %s", hdr.Name)
		}
		target := filepath.Join(cleanDest, cleanName)
		if rel, err := filepath.Rel(cleanDest, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("archive path escapes destination: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || totalBytes > maxUpdateTarBytes || hdr.Size > maxUpdateTarBytes-totalBytes {
				return "", errors.New("archive exceeds maximum allowed size")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			mode := cmp.Or(os.FileMode(hdr.Mode)&0o777, os.FileMode(0o644))
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return "", err
			}
			remaining := maxUpdateTarBytes - totalBytes
			written, copyErr := io.Copy(out, io.LimitReader(tr, min(hdr.Size, remaining)+1))
			closeErr := out.Close()
			if copyErr != nil {
				return "", copyErr
			}
			if closeErr != nil {
				return "", closeErr
			}
			if written != hdr.Size {
				return "", fmt.Errorf("truncated archive entry: %s", hdr.Name)
			}
			totalBytes += written
		default:
			return "", fmt.Errorf("unsupported archive entry type for %s", hdr.Name)
		}
	}

	if info, err := os.Stat(filepath.Join(cleanDest, "inferyard-studio")); err == nil && info.Mode().IsRegular() {
		return cleanDest, nil
	}
	dirEntries, err := os.ReadDir(cleanDest)
	if err != nil {
		return "", err
	}
	for _, entry := range dirEntries {
		if entry.IsDir() {
			candidate := filepath.Join(cleanDest, entry.Name())
			if info, err := os.Stat(filepath.Join(candidate, "inferyard-studio")); err == nil && info.Mode().IsRegular() {
				return candidate, nil
			}
		}
	}
	return "", errors.New("extracted archive does not contain inferyard-studio executable")
}

type linuxBinaryReplacement struct {
	src, dst, staged, backup string
	existed, replaced        bool
}

func applyLinuxExtracted(extractedRoot, exePath string) error {
	targetDir := filepath.Dir(exePath)
	if err := checkDirWritable(targetDir); err != nil {
		return newUpdateErr("update_path_unwritable", "core.update.err.linux_dir_unwritable", err)
	}
	repls := []linuxBinaryReplacement{{src: filepath.Join(extractedRoot, "inferyard-studio"), dst: exePath}}
	cliSrc := filepath.Join(extractedRoot, "inferyard")
	if info, err := os.Stat(cliSrc); err == nil && info.Mode().IsRegular() {
		repls = append(repls, linuxBinaryReplacement{src: cliSrc, dst: filepath.Join(targetDir, "inferyard")})
	}
	defer func() {
		for _, r := range repls {
			if r.staged != "" {
				_ = os.Remove(r.staged)
			}
			if r.backup != "" {
				_ = os.Remove(r.backup)
			}
		}
	}()
	for i := range repls {
		staged, err := stageCopyFile(repls[i].src, repls[i].dst, 0o755)
		if err != nil {
			return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", err)
		}
		repls[i].staged = staged
		if info, statErr := os.Lstat(repls[i].dst); statErr == nil && info.Mode().IsRegular() {
			bak, bakErr := backupRegularFile(repls[i].dst, info.Mode().Perm())
			if bakErr != nil {
				return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", bakErr)
			}
			repls[i].backup, repls[i].existed = bak, true
		}
	}
	for i := range repls {
		if err := os.Rename(repls[i].staged, repls[i].dst); err != nil {
			for j := i - 1; j >= 0; j-- {
				if repls[j].replaced {
					if repls[j].existed && repls[j].backup != "" {
						_ = os.Rename(repls[j].backup, repls[j].dst)
						repls[j].backup = ""
					} else if !repls[j].existed {
						_ = os.Remove(repls[j].dst)
					}
				}
			}
			return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", err)
		}
		repls[i].staged, repls[i].replaced = "", true
	}
	for _, companion := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "README.txt", "icon.png", "catalog.bundle.json"} {
		src := filepath.Join(extractedRoot, companion)
		if info, err := os.Stat(src); err == nil && info.Mode().IsRegular() {
			_ = atomicCopyFile(src, filepath.Join(targetDir, companion), 0o644)
		}
	}
	return nil
}

func backupRegularFile(dstPath string, mode os.FileMode) (string, error) {
	probe, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".update-bak-*")
	if err != nil {
		return "", err
	}
	bakPath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(bakPath)
	if err := os.Link(dstPath, bakPath); err == nil {
		return bakPath, nil
	}
	staged, err := stageCopyFile(dstPath, dstPath, mode)
	if err != nil {
		return "", err
	}
	return staged, nil
}

func stageCopyFile(srcPath, dstPath string, mode os.FileMode) (string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".update-*")
	if err != nil {
		return "", err
	}
	tmpPath, cleanup := tmp.Name(), true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

func atomicCopyFile(srcPath, dstPath string, mode os.FileMode) error {
	tmpPath, err := stageCopyFile(srcPath, dstPath, mode)
	if err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func windowsUpdateScriptContent() string {
	return `param(
  [int]$TargetPid,
  [string]$InstallerPath,
  [string]$InstallDir,
  [string]$StagingDir,
  [string]$LaunchExe,
  [string]$ErrorRecordPath,
  [string]$TargetVersion,
  [string]$ReleaseURL
)
$deadline = [DateTime]::UtcNow.AddSeconds(60)
while ([DateTime]::UtcNow -lt $deadline) {
  $proc = Get-Process -Id $TargetPid -ErrorAction SilentlyContinue
  if (-not $proc) { break }
  Start-Sleep -Milliseconds 150
}
$exitCode = -1
try {
  $dirArg = '/DIR="' + $InstallDir + '"'
  $argList = @('/SP-', '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', $dirArg)
  $res = Start-Process -FilePath $InstallerPath -ArgumentList $argList -Wait -PassThru
  if ($null -ne $res) { $exitCode = [int]$res.ExitCode }
} catch {
  $exitCode = -1
} finally {
  if ($exitCode -ne 0 -and $ErrorRecordPath) {
    try {
      $payload = @{ version = $TargetVersion; release_url = $ReleaseURL; exit_code = $exitCode } | ConvertTo-Json -Compress
      [System.IO.File]::WriteAllText($ErrorRecordPath, $payload, [System.Text.UTF8Encoding]::new($false))
    } catch {}
  }
  if ($StagingDir -and (Test-Path -LiteralPath $StagingDir)) {
    Remove-Item -LiteralPath $StagingDir -Recurse -Force -ErrorAction SilentlyContinue
  }
  if ($LaunchExe -and (Test-Path -LiteralPath $LaunchExe -PathType Leaf)) {
    Start-Process -FilePath $LaunchExe | Out-Null
  }
  if ($PSCommandPath -and (Test-Path -LiteralPath $PSCommandPath)) {
    Remove-Item -LiteralPath $PSCommandPath -Force -ErrorAction SilentlyContinue
  }
}
`
}
