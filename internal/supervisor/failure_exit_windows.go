//go:build windows

package supervisor

import "os"

func ExtractProcessExit(ps *os.ProcessState, _ error) (int, string) {
	if ps == nil {
		return 0, ""
	}
	return ps.ExitCode(), ""
}
