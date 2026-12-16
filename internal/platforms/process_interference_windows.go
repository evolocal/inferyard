//go:build windows

package platforms

import (
	"context"
	"math"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

const windowsInterferenceMaxPIDs = 4096

func sampleProcessesPlatform(ctx context.Context, withArgv bool) ([]rawProcSample, error) {
	pids, snapMap, err := memWinListPIDs()
	if err != nil {
		return nil, err
	}
	sysRoot := strings.ToLower(strings.TrimRight(os.Getenv("SystemRoot"), `\/`))
	myOwner, _, myOwnerErr := memWinOwnerSession(os.Getpid())
	limit := len(pids)
	if limit > windowsInterferenceMaxPIDs {
		limit = windowsInterferenceMaxPIDs
	}

	out := make([]rawProcSample, 0, limit)
	for _, pid := range pids[:limit] {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if pid <= 4 {
			continue
		}
		snap := snapMap[pid]
		sample := rawProcSample{
			PID:  pid,
			PPID: snap.ppid,
			Name: strings.TrimSpace(snap.name),
		}

		h, openErr := windows.OpenProcess(memWinProcessQueryLimitedInf, false, uint32(pid))
		if openErr == nil {
			var ctime, etime, ktime, utime windows.Filetime
			if tErr := windows.GetProcessTimes(h, &ctime, &etime, &ktime, &utime); tErr == nil {
				created := (uint64(ctime.HighDateTime) << 32) | uint64(ctime.LowDateTime)
				if created > 0 && created <= math.MaxInt64 {
					sample.StartTicks = int64(created)
				}
				user100 := (uint64(utime.HighDateTime) << 32) | uint64(utime.LowDateTime)
				kern100 := (uint64(ktime.HighDateTime) << 32) | uint64(ktime.LowDateTime)
				total100 := user100 + kern100
				if total100 <= math.MaxInt64/100 {
					sample.CPUTimeNS = int64(total100) * 100
					sample.HasCPU = true
				}
			}
			if withArgv || sample.StartTicks <= 0 {
				sample.Executable = memWinQueryExe(h)
			}
			if rss, _, _, mErr := memWinQueryMemory(h); mErr == nil && rss > 0 {
				sample.RSSBytes = rss
			}
			_ = windows.CloseHandle(h)
		}

		if withArgv || sample.StartTicks <= 0 {
			sample.SystemPath = isWindowsSystemDaemonPath(sample.Executable, sysRoot)
			if myOwnerErr == nil && myOwner != "" {
				if owner, _, oErr := memWinOwnerSession(pid); oErr == nil && owner == myOwner {
					sample.SameUser = true
				}
			}
		}
		if withArgv && isScriptInterpreter(sample.Name, sample.Executable) {
			if argv, _, pErr := windowsReadProcessParams(pid); pErr == nil && len(argv) > 0 {
				sample.Argv = argv
			}
		}
		out = append(out, sample)
	}
	return out, nil
}

func isWindowsSystemDaemonPath(exe, sysRoot string) bool {
	if exe == "" {
		return false
	}
	low := strings.ToLower(strings.ReplaceAll(exe, "/", `\`))
	if sysRoot == "" {
		sysRoot = `c:\windows`
	}
	for _, sub := range []string{sysRoot + `\system32\`, sysRoot + `\syswow64\`, sysRoot + `\winsxs\`} {
		if strings.HasPrefix(low, sub) {
			return true
		}
	}
	return false
}
