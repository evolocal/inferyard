//go:build darwin

package core

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"inferyard/studio/internal/l10n"
)

const (
	darwinProcPIDTaskInfo            = 4
	darwinProcTaskInfoSize           = 96
	darwinGiBBytes                   = 1024.0 * 1024.0 * 1024.0
	darwinRenameSwap          uint32 = 0x00000002
)

type darwinLibprocFuncs struct {
	pidinfo func(pid int32, flavor int32, arg uint64, buf unsafe.Pointer, size int32) int32
}

var loadDarwinLibproc = sync.OnceValues(func() (darwinLibprocFuncs, error) {
	handle, err := purego.Dlopen("/usr/lib/libproc.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return darwinLibprocFuncs{}, err
	}
	var fn darwinLibprocFuncs
	purego.RegisterLibFunc(&fn.pidinfo, handle, "proc_pidinfo")
	return fn, nil
})

func sampleProcessTreeRSSNativeGB(pids []int) (*float64, bool) {
	if len(pids) == 0 {
		return nil, true
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, false
	}
	var totalBytes uint64
	found := false
	var taskBuf [darwinProcTaskInfoSize]byte
	for _, pid := range pids {
		if pid <= 0 || pid > math.MaxInt32 {
			continue
		}
		if fn.pidinfo(int32(pid), darwinProcPIDTaskInfo, 0, unsafe.Pointer(&taskBuf[0]), darwinProcTaskInfoSize) != darwinProcTaskInfoSize {
			continue
		}
		if rss := binary.LittleEndian.Uint64(taskBuf[8:16]); rss > 0 {
			totalBytes += rss
			found = true
		}
	}
	if !found || totalBytes == 0 {
		return nil, true
	}
	rounded := max(math.Round((float64(totalBytes)/darwinGiBBytes)*100)/100, 0.01)
	return &rounded, true
}

type darwinSwapFunc func(appDir, stageApp string) error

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
	return applyDarwinUpdate(ctx, plan, renamexSwapDarwin)
}

func applyDarwinUpdate(ctx context.Context, plan platformApplyPlan, swapFn darwinSwapFunc) error {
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

	if out, err := plan.RunCmd(ctx, "hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mountDir, plan.ArtifactPath); err != nil {
		return &updateCheckError{code: "update_dmg_attach_failed", message: l10n.TRf("core.update.err.darwin_dmg_attach_failed", "detail", stringsTrimmedTail(string(out), err)), cause: err}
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
	if st, err := os.Stat(filepath.Join(mountedApp, "Contents", "MacOS", exeName)); err != nil || !st.Mode().IsRegular() {
		if st2, err2 := os.Stat(filepath.Join(mountedApp, "Contents", "MacOS", "inferyard-studio")); err2 != nil || !st2.Mode().IsRegular() {
			return newUpdateErr("update_dmg_invalid", "core.update.err.darwin_dmg_invalid")
		}
	}

	stageApp := filepath.Join(parentDir, "."+filepath.Base(appDir)+".new-"+uuid()[:8])
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageApp)
		}
	}()
	if out, err := plan.RunCmd(ctx, "ditto", mountedApp, stageApp); err != nil {
		return &updateCheckError{code: "update_apply_failed", message: l10n.TRf("core.update.err.darwin_copy_bundle_failed", "detail", stringsTrimmedTail(string(out), err)), cause: err}
	}
	_, _ = plan.RunCmd(ctx, "xattr", "-dr", "com.apple.quarantine", stageApp)
	detachDMG()

	if err := swapFn(appDir, stageApp); err != nil {
		key := "core.update.err.darwin_swap_failed"
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS) {
			key = "core.update.err.darwin_atomic_swap_unsupported"
		}
		return newUpdateErr("update_apply_failed", key, err)
	}
	cleanupStage = false
	_ = os.RemoveAll(stageApp)
	if plan.StagingDir != "" {
		_ = os.RemoveAll(plan.StagingDir)
	}
	if plan.Shutdown != nil {
		_ = plan.Shutdown()
	}
	if !plan.SkipRelaunch {
		if err := spawnDarwinRelaunch(os.Getpid(), appDir); err != nil {
			return newUpdateErr("update_relaunch_failed", "core.update.err.relaunch_failed_reopen", err)
		}
	}
	if plan.RequestQuit != nil {
		plan.RequestQuit()
	}
	return nil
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

func spawnDarwinRelaunch(pid int, appDir string) error {
	script := `pid="$1"; app="$2"; i=0; while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.1; i=$((i+1)); done; exec open -n "$app"`
	cmd := exec.Command("/bin/sh", "-c", script, "relaunch", strconv.Itoa(pid), appDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

func stringsTrimmedTail(out string, err error) string {
	for _, s := range []string{out, err.Error()} {
		if len(s) > 0 {
			if len(s) > 160 {
				return s[len(s)-160:]
			}
			return s
		}
	}
	return "unknown error"
}
