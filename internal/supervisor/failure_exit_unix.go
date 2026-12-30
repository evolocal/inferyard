//go:build !windows

package supervisor

import (
	"os"
	"syscall"
)

func ExtractProcessExit(ps *os.ProcessState, _ error) (int, string) {
	if ps == nil {
		return 0, ""
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -1, ws.Signal().String()
	}
	return ps.ExitCode(), ""
}
