//go:build linux

package platforms

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const linuxInterferenceMaxPIDs = 4096

func sampleProcessesPlatform(ctx context.Context, withArgv bool) ([]rawProcSample, error) {
	return sampleProcessesLinuxFrom(ctx, "/proc", loadLinuxClkTck(), int64(os.Getpagesize()), withArgv)
}

func sampleProcessesLinuxFrom(ctx context.Context, procRoot string, clkTck, pageSize int64, withArgv bool) ([]rawProcSample, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	if clkTck <= 0 {
		clkTck = 100
	}
	if pageSize <= 0 {
		pageSize = 4096
	}

	myUID := uint32(os.Getuid())
	out := make([]rawProcSample, 0, min(len(entries), linuxInterferenceMaxPIDs))
	for _, entry := range entries {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(out) >= linuxInterferenceMaxPIDs {
			break
		}
		if !entry.IsDir() {
			continue
		}
		pid, pErr := strconv.Atoi(entry.Name())
		if pErr != nil || pid <= 1 {
			continue
		}
		pidDir := filepath.Join(procRoot, entry.Name())
		sample, ok := readLinuxProcSample(pid, pidDir, clkTck, pageSize, myUID, withArgv)
		if !ok {
			continue
		}
		out = append(out, sample)
	}
	return out, nil
}

func readLinuxProcSample(pid int, pidDir string, clkTck, pageSize int64, myUID uint32, withArgv bool) (rawProcSample, bool) {
	rawStat, err := os.ReadFile(filepath.Join(pidDir, "stat"))
	if err != nil {
		return rawProcSample{}, false
	}
	text := string(rawStat)
	openIdx := strings.IndexByte(text, '(')
	closeIdx := strings.LastIndexByte(text, ')')
	if openIdx < 0 || closeIdx <= openIdx || closeIdx+1 >= len(text) {
		return rawProcSample{}, false
	}
	comm := strings.TrimSpace(text[openIdx+1 : closeIdx])
	fields := strings.Fields(text[closeIdx+1:])
	if len(fields) <= 21 {
		return rawProcSample{}, false
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return rawProcSample{}, false
	}
	ppid, _ := strconv.Atoi(fields[1])
	utime, uErr := strconv.ParseInt(fields[11], 10, 64)
	stime, sErr := strconv.ParseInt(fields[12], 10, 64)
	startTicks, _ := strconv.ParseInt(fields[19], 10, 64)
	rssPages, rErr := strconv.ParseInt(fields[21], 10, 64)

	var rssBytes int64
	if rErr == nil && rssPages > 0 && rssPages <= math.MaxInt64/pageSize {
		rssBytes = rssPages * pageSize
	}

	exe := ""
	sameUser := false
	if withArgv || startTicks <= 0 {
		exe, _ = os.Readlink(filepath.Join(pidDir, "exe"))
		exe = strings.TrimSuffix(exe, " (deleted)")
		if info, sErr := os.Stat(pidDir); sErr == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				sameUser = st.Uid == myUID
			}
		}
	}

	sample := rawProcSample{
		PID:        pid,
		PPID:       ppid,
		StartTicks: startTicks,
		Name:       comm,
		Executable: exe,
		RSSBytes:   rssBytes,
		SystemPath: isLinuxSystemDaemonPath(exe),
		SameUser:   sameUser,
	}
	if uErr == nil && sErr == nil && utime >= 0 && stime >= 0 {
		totalTicks := utime + stime
		if totalTicks <= math.MaxInt64/1_000_000_000 {
			sample.CPUTimeNS = totalTicks * 1_000_000_000 / clkTck
			sample.HasCPU = true
		} else {
			sample.CPUTimeNS = int64(float64(totalTicks) / float64(clkTck) * 1e9)
			sample.HasCPU = true
		}
	}

	if withArgv && isScriptInterpreter(sample.Name, sample.Executable) {
		if rawCmd, cErr := os.ReadFile(filepath.Join(pidDir, "cmdline")); cErr == nil && len(rawCmd) > 0 {
			sample.Argv = parseLinuxNullDelimitedArgs(rawCmd)
		}
	}
	return sample, true
}

func parseLinuxNullDelimitedArgs(raw []byte) []string {
	parts := bytes.Split(raw, []byte{0})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out
}

func isSystemDaemonPathPlatform(exe string) bool {
	return isLinuxSystemDaemonPath(exe)
}

func isLinuxSystemDaemonPath(exe string) bool {
	if exe == "" {
		return true
	}
	for _, pref := range []string{"/usr/libexec/", "/lib/systemd/", "/usr/lib/systemd/", "/sbin/", "/usr/sbin/"} {
		if strings.HasPrefix(exe, pref) {
			return true
		}
	}
	return false
}
