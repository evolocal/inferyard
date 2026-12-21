//go:build !windows

package remotenode

import (
	"context"
	"net"
	"os"
	"os/exec"
	"syscall"
)

func restrictPlatformACL(_ context.Context, path string, isDir bool, _ *savePairingConfig) error {
	if isDir {
		return os.Chmod(path, 0o700)
	}
	return os.Chmod(path, 0o600)
}

func currentUID() int                                               { return os.Getuid() }
func startWindowsBackgroundAgent(_ string, _ []string) (int, error) { return 0, nil }
func configureDetachedServiceCmd(cmd *exec.Cmd)                     { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func configureDetachedUpgradeCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
func isLinkOrReparse(info os.FileInfo) bool { return info != nil && info.Mode()&os.ModeSymlink != 0 }

func openDiscoveryUDPSocket(ctx context.Context, bindIP string) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, rawConn syscall.RawConn) error {
		var sockErr error
		if err := rawConn.Control(func(fd uintptr) {
			sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
		}); err != nil {
			return err
		}
		return sockErr
	}}
	return lc.ListenPacket(ctx, "udp4", net.JoinHostPort(bindIP, "0"))
}
