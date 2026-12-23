//go:build darwin

package core

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
	"inferyard/studio/internal/l10n"
)

const darwinRenameSwap uint32 = 0x00000002

type darwinRenamexFuncs struct {
	renamex  func(from, to string, flags uint32) int32
	errnoPtr func() *int32
}

var loadDarwinRenamex = sync.OnceValues(func() (darwinRenamexFuncs, error) {
	handle, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return darwinRenamexFuncs{}, err
	}
	renamexSym, err := purego.Dlsym(handle, "renamex_np")
	if err != nil {
		return darwinRenamexFuncs{}, err
	}
	errnoSym, err := purego.Dlsym(handle, "__error")
	if err != nil {
		return darwinRenamexFuncs{}, err
	}
	var fns darwinRenamexFuncs
	purego.RegisterFunc(&fns.renamex, renamexSym)
	purego.RegisterFunc(&fns.errnoPtr, errnoSym)
	return fns, nil
})

func inspectPlatformInstallTarget(exePath string) updateInstallTarget {
	appDir, blockCode, blockMsg := resolveDarwinAppBundle(exePath)
	return updateInstallTarget{
		ExePath: exePath, AppPath: appDir, InstallDir: filepath.Dir(appDir),
		CanSelfUpdate: blockCode == "", BlockCode: blockCode, BlockMessage: blockMsg,
	}
}

func applyPlatformUpdate(ctx context.Context, plan platformApplyPlan) error {
	appDir := plan.AppPath
	if appDir == "" {
		var code, msg string
		if appDir, code, msg = resolveDarwinAppBundle(plan.ExePath); code != "" {
			return &updateCheckError{code: code, message: msg}
		}
	}
	parentDir := filepath.Dir(appDir)
	if err := checkDirWritable(parentDir); err != nil {
		return newUpdateErr("update_path_unwritable", "core.update.err.darwin_dir_unwritable_replace", err)
	}
	mountDir := filepath.Join(plan.StagingDir, "mount")
	if err := os.MkdirAll(mountDir, 0o700); err != nil {
		return newUpdateErr("update_apply_failed", "core.update.err.darwin_mount_dir_failed", err)
	}
	defer func() { _ = os.RemoveAll(mountDir) }()
	tail := func(out []byte, err error) string {
		s := cmp.Or(string(out), err.Error(), "unknown error")
		return pickStr(len(s) > 160, s[max(0, len(s)-160):], s)
	}
	if out, err := plan.RunCmd(ctx, "hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mountDir, plan.ArtifactPath); err != nil {
		return &updateCheckError{code: "update_dmg_attach_failed", message: l10n.TRf("core.update.err.darwin_dmg_attach_failed", "detail", tail(out, err)), cause: err}
	}
	mounted := true
	detachDMG := func() {
		if !mounted {
			return
		}
		mounted = false
		detachCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := plan.RunCmd(detachCtx, "hdiutil", "detach", mountDir); err != nil {
			_, _ = plan.RunCmd(detachCtx, "hdiutil", "detach", "-force", mountDir)
		}
	}
	defer detachDMG()
	mountedApp := filepath.Join(mountDir, "InferYard Studio.app")
	exeName := filepath.Base(plan.ExePath)
	if exeName == "" || exeName == "." {
		exeName = "inferyard-studio"
	}
	if !regularFileExists(filepath.Join(mountedApp, "Contents", "MacOS", exeName)) && !regularFileExists(filepath.Join(mountedApp, "Contents", "MacOS", "inferyard-studio")) {
		return newUpdateErr("update_dmg_invalid", "core.update.err.darwin_dmg_invalid")
	}
	stageApp := filepath.Join(parentDir, "."+filepath.Base(appDir)+".new-"+uuid()[:8])
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageApp)
		}
	}()
	if out, err := plan.RunCmd(ctx, "ditto", mountedApp, stageApp); err != nil {
		return &updateCheckError{code: "update_apply_failed", message: l10n.TRf("core.update.err.darwin_copy_bundle_failed", "detail", tail(out, err)), cause: err}
	}
	_, _ = plan.RunCmd(ctx, "xattr", "-dr", "com.apple.quarantine", stageApp)
	detachDMG()
	if err := renamexSwapDarwin(appDir, stageApp); err != nil {
		key := pickStr(errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS), "core.update.err.darwin_atomic_swap_unsupported", "core.update.err.darwin_swap_failed")
		return newUpdateErr("update_apply_failed", key, err)
	}
	cleanupStage = false
	_ = os.RemoveAll(stageApp)
	return finalizeUnixPlatformUpdate(plan, appDir, "core.update.err.relaunch_failed_reopen", true)
}

func renamexSwapDarwin(pathA, pathB string) error {
	if strings.IndexByte(pathA, 0) >= 0 || strings.IndexByte(pathB, 0) >= 0 {
		return syscall.EINVAL
	}
	fns, err := loadDarwinRenamex()
	if err != nil {
		return syscall.ENOSYS
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	*fns.errnoPtr() = 0
	if fns.renamex(pathA, pathB, darwinRenameSwap) == 0 {
		return nil
	}
	if eno := syscall.Errno(*fns.errnoPtr()); eno != 0 {
		return eno
	}
	return syscall.EIO
}

func hostDarwinHardwareInfo() (osVersion, cpuBrand string) {
	if v, err := unix.Sysctl("kern.osproductversion"); err == nil {
		osVersion = strings.TrimSpace(v)
	}
	if b, err := unix.Sysctl("machdep.cpu.brand_string"); err == nil {
		cpuBrand = strings.TrimSpace(b)
	}
	return osVersion, cpuBrand
}
