//go:build windows

package remotenode

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"inferyard/internal/supervisor/proctree"
)

const (
	sioUDPConnReset           uint32 = 0x9800000C
	winCreateNewProcessGroup         = 0x00000200
	winCreateNoWindow                = 0x08000000
	winDetachedProcess               = 0x00000008
	fileAttributeReparsePoint        = 0x0400
)

func restrictPlatformACL(ctx context.Context, path string, isDir bool, cfg *savePairingConfig) error {
	return restrictWindowsACLTarget(ctx, cfg, path, isDir)
}

func currentUID() int { return 0 }
func configureDetachedServiceCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: winCreateNewProcessGroup | winCreateNoWindow}
}
func configureDetachedUpgradeCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: winCreateNewProcessGroup | winDetachedProcess}
}

func startWindowsBackgroundAgent(stateDir string, argv []string) (int, error) {
	pidPath := filepath.Join(stateDir, AgentPIDFilename)
	if id, ok := readAgentPIDIdentity(pidPath); ok {
		if same, err := (proctree.Ops{}).SameProcess(id); err == nil && same {
			return int(id.PID), nil
		}
	}
	logFile, err := os.OpenFile(filepath.Join(stateDir, "agent.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = stateDir, nil, logFile, logFile
	configureDetachedServiceCmd(cmd)
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		return 0, startErr
	}
	pid := cmd.Process.Pid
	ticks, _ := proctree.StartTicks(int64(pid))
	_ = writeAtomicPrivateJSON(pidPath, map[string]any{"pid": pid, "start_ticks": ticks})
	_ = cmd.Process.Release()
	return pid, nil
}

func openDiscoveryUDPSocket(ctx context.Context, bindIP string) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, rawConn syscall.RawConn) error {
		var sockErr error
		if err := rawConn.Control(func(fd uintptr) {
			handle := syscall.Handle(fd)
			sockErr = syscall.SetsockoptInt(handle, syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
			var flag, bytesReturned uint32
			_ = syscall.WSAIoctl(handle, sioUDPConnReset, (*byte)(unsafe.Pointer(&flag)), uint32(unsafe.Sizeof(flag)), nil, 0, &bytesReturned, nil, 0)
		}); err != nil {
			return err
		}
		return sockErr
	}}
	return lc.ListenPacket(ctx, "udp4", net.JoinHostPort(bindIP, "0"))
}

func isLinkOrReparse(info os.FileInfo) bool {
	if info == nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	winData, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && winData.FileAttributes&fileAttributeReparsePoint != 0
}
