//go:build linux

package localnode

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func verifyPeerCredentials(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return nil
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return fmt.Errorf("peer credentials syscall conn: %w", err)
	}
	var cred *unix.Ucred
	var sockErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); ctrlErr != nil {
		return fmt.Errorf("peer credentials control: %w", ctrlErr)
	}
	if sockErr != nil {
		return fmt.Errorf("peer credentials getsockopt: %w", sockErr)
	}
	wantUID := uint32(os.Getuid())
	if cred == nil || cred.Uid != wantUID {
		gotUID := uint32(0)
		if cred != nil {
			gotUID = cred.Uid
		}
		return fmt.Errorf("%w: peer uid=%d want=%d", ErrPeerUIDMismatch, gotUID, wantUID)
	}
	return nil
}
