//go:build darwin

package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os"
	"strings"
	"unsafe"
)

const darwinInterferenceMaxPIDs = 4096

func sampleProcessesPlatform(ctx context.Context, withArgv bool) ([]rawProcSample, error) {
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, err
	}
	pids, err := ListAllPIDs()
	if err != nil {
		return nil, err
	}
	tb, tbErr := loadDarwinTimebase()
	myUID := os.Getuid()
	limit := len(pids)
	if limit > darwinInterferenceMaxPIDs {
		limit = darwinInterferenceMaxPIDs
	}

	pathBuf := make([]byte, darwinProcPIDPathMaxSize)
	out := make([]rawProcSample, 0, limit)
	for _, pid := range pids[:limit] {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if pid <= 1 || pid > math.MaxInt32 {
			continue
		}
		var bsd darwinProcBSDInfo
		bsdSize := int32(unsafe.Sizeof(bsd))
		if fn.pidinfo(int32(pid), darwinProcPIDTBSDInfo, 0, unsafe.Pointer(&bsd), bsdSize) != bsdSize {
			continue
		}
		if bsd.Status == 5 { // SZOMB
			continue
		}
		name := darwinCString(bsd.Name[:])
		if name == "" {
			name = darwinCString(bsd.Comm[:])
		}
		startTicks := int64(math.RoundToEven((float64(bsd.Seconds) + float64(bsd.Microseconds)/1e6) * 1e6))

		exe := ""
		if withArgv || startTicks <= 0 {
			if n := fn.pidpath(int32(pid), unsafe.Pointer(&pathBuf[0]), darwinProcPIDPathMaxSize); n > 0 {
				if int(n) > len(pathBuf) {
					n = int32(len(pathBuf))
				}
				exe = string(pathBuf[:n])
			}
		}

		sample := rawProcSample{
			PID:        pid,
			PPID:       int(bsd.PPID),
			StartTicks: startTicks,
			Name:       name,
			Executable: exe,
			SystemPath: isDarwinSystemDaemonPath(exe),
			SameUser:   int(bsd.UID) == myUID,
		}

		var taskBuf [darwinProcTaskInfoSize]byte
		if fn.pidinfo(int32(pid), darwinProcPIDTaskInfo, 0, unsafe.Pointer(&taskBuf[0]), darwinProcTaskInfoSize) == darwinProcTaskInfoSize {
			rss := binary.LittleEndian.Uint64(taskBuf[8:16])
			if rss <= math.MaxInt64 {
				sample.RSSBytes = int64(rss)
			}
			if tbErr == nil {
				rawUser := binary.LittleEndian.Uint64(taskBuf[16:24])
				rawSys := binary.LittleEndian.Uint64(taskBuf[24:32])
				userUS, okU := machTicksToMicros(rawUser, tb)
				sysUS, okS := machTicksToMicros(rawSys, tb)
				if okU && okS && userUS >= 0 && sysUS >= 0 && userUS <= math.MaxInt64/1000-sysUS {
					sample.CPUTimeNS = (userUS + sysUS) * 1000
					sample.HasCPU = true
				}
			}
		}

		if withArgv && isScriptInterpreter(sample.Name, sample.Executable) {
			if args, aErr := ProcessArguments(pid); aErr == nil {
				sample.Argv = args
			}
		}
		out = append(out, sample)
	}
	return out, nil
}

func darwinCString(raw []byte) string {
	if idx := bytes.IndexByte(raw, 0); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(string(raw))
}

func isSystemDaemonPathPlatform(exe string) bool {
	return isDarwinSystemDaemonPath(exe)
}

func isDarwinSystemDaemonPath(exe string) bool {
	if exe == "" {
		return false
	}
	if strings.HasPrefix(exe, "/System/Applications/") || strings.HasPrefix(exe, "/System/Cryptexes/App/") {
		return false
	}
	for _, pref := range []string{"/System/", "/usr/libexec/", "/usr/sbin/", "/sbin/", "/bin/"} {
		if strings.HasPrefix(exe, pref) {
			return true
		}
	}
	return false
}
