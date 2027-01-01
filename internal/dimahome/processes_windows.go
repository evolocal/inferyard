//go:build windows

package dimahome

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const windowsCreateNoWindow = 0x08000000

type boundedBuffer struct {
	bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 4<<20 {
		return 0, os.ErrInvalid
	}
	return b.Buffer.Write(p)
}

func listProcesses() ([]procEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	script := `Get-CimInstance Win32_Process | ForEach-Object { if ($_.CommandLine) { "{0}` + "`t" + `{1}` + "`t" + `{2}" -f $_.ProcessId, $_.ParentProcessId, ($_.CommandLine -replace "[\r\n]+", " ") } }`
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windowsCreateNoWindow}
	var out boundedBuffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return parseWindowsProcessOutput(out.String()), nil
}

func parseWindowsProcessOutput(raw string) []procEntry {
	lines := strings.Split(raw, "\n")
	out := make([]procEntry, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		pid, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		ppid, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		out = append(out, procEntry{
			PID:     pid,
			PPID:    ppid,
			Command: strings.TrimSpace(parts[2]),
		})
	}
	return out
}

func signalTerminate(pid int) error {
	return signalKill(pid)
}

func signalKill(pid int) error {
	if pid <= 0 {
		return os.ErrInvalid
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer proc.Release()
	return proc.Kill()
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	procs, err := listProcesses()
	if err != nil {
		return false
	}
	for _, proc := range procs {
		if proc.PID == pid {
			return true
		}
	}
	return false
}
