//go:build darwin || linux

package dimahome

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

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
	if runtime.GOOS == "linux" {
		if procs, err := listLinuxProcFS(); err == nil {
			return procs, nil
		}
	}
	return listProcessesViaPS()
}

func listProcessesViaPS() ([]procEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-axww", "-o", "pid=,ppid=,state=,command=")
	var out boundedBuffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return parsePSOutput(out.String()), nil
}

func parsePSOutput(raw string) []procEntry {
	lines := strings.Split(raw, "\n")
	out := make([]procEntry, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		pidStr, rest, ok := cutField(trimmed)
		if !ok {
			continue
		}
		ppidStr, rest, ok := cutField(strings.TrimLeft(rest, " \t"))
		if !ok {
			continue
		}
		stateStr, cmdStr, ok := cutField(strings.TrimLeft(rest, " \t"))
		if !ok || strings.HasPrefix(stateStr, "Z") {
			continue
		}
		pid, err1 := strconv.Atoi(pidStr)
		ppid, err2 := strconv.Atoi(ppidStr)
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		out = append(out, procEntry{
			PID:     pid,
			PPID:    ppid,
			Command: strings.TrimSpace(cmdStr),
		})
	}
	return out
}

func cutField(s string) (string, string, bool) {
	idx := strings.IndexAny(s, " \t")
	if idx < 0 {
		return "", "", false
	}
	return s[:idx], s[idx:], true
}

func listLinuxProcFS() ([]procEntry, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	out := make([]procEntry, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		rawCmd, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "cmdline"))
		if err != nil || len(rawCmd) == 0 {
			continue
		}
		cmdStr := strings.TrimSpace(string(bytes.ReplaceAll(rawCmd, []byte{0}, []byte{' '})))
		if cmdStr == "" {
			continue
		}
		ppid, alive := readLinuxProcStat(filepath.Join("/proc", ent.Name(), "stat"))
		if !alive {
			continue
		}
		out = append(out, procEntry{
			PID:     pid,
			PPID:    ppid,
			Command: cmdStr,
		})
	}
	return out, nil
}

func readLinuxProcStat(statPath string) (int, bool) {
	raw, err := os.ReadFile(statPath)
	if err != nil {
		return 0, false
	}
	idx := bytes.LastIndexByte(raw, ')')
	if idx < 0 || idx+2 >= len(raw) {
		return 0, true
	}
	fields := strings.Fields(string(raw[idx+2:]))
	if len(fields) < 2 {
		return 0, true
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, true
	}
	return ppid, true
}

func signalTerminate(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func signalKill(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func ProbeUpdateLock(lockPath string) (bool, error) {
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		if os.IsPermission(err) {
			f, err = os.Open(lockPath)
		}
		if err != nil {
			return false, err
		}
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}
