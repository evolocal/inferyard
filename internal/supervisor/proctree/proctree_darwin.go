//go:build darwin

package proctree

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	darwinProcAllPIDs     uint32 = 1
	darwinProcPIDTBSDInfo int32  = 3
	darwinProcStatusZomb  uint32 = 5
	darwinProcFlagInExit  uint32 = 4 // PROC_FLAG_INEXIT
)

type darwinLibprocFuncs struct {
	pidinfo  func(pid int32, flavor int32, arg uint64, buf unsafe.Pointer, size int32) int32
	listpids func(kind uint32, typeinfo uint32, buf unsafe.Pointer, bufsize int32) int32
}

var loadDarwinLibproc = sync.OnceValues(func() (darwinLibprocFuncs, error) {
	handle, err := purego.Dlopen("/usr/lib/libproc.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return darwinLibprocFuncs{}, err
	}
	var fn darwinLibprocFuncs
	purego.RegisterLibFunc(&fn.pidinfo, handle, "proc_pidinfo")
	purego.RegisterLibFunc(&fn.listpids, handle, "proc_listpids")
	return fn, nil
})

type darwinProcBSDInfo struct {
	Flags, Status, ExitStatus, PID, PPID, UID, GID, RUID, RGID, SVUID, SVGID, Reserved uint32
	Comm                                                                               [16]byte
	Name                                                                               [32]byte
	Files, PGID, JobCount, Device, TPGID                                               uint32
	Nice                                                                               int32
	Seconds, Microseconds                                                              uint64
}

func procPIDBSDInfo(fn darwinLibprocFuncs, pid int64, info *darwinProcBSDInfo) bool {
	size := int32(unsafe.Sizeof(*info))
	return fn.pidinfo(int32(pid), darwinProcPIDTBSDInfo, 0, unsafe.Pointer(info), size) == size
}

func readDarwinBSDInfo(pid int64) (darwinProcBSDInfo, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return darwinProcBSDInfo{}, os.ErrNotExist
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return darwinProcBSDInfo{}, err
	}
	var info darwinProcBSDInfo
	if !procPIDBSDInfo(fn, pid, &info) {
		killErr := syscall.Kill(int(pid), 0)
		if killErr == syscall.ESRCH || (killErr == nil && IsZombieOrExitedDarwinPID(pid)) {
			return darwinProcBSDInfo{}, os.ErrNotExist
		}
		return darwinProcBSDInfo{}, os.ErrPermission
	}
	if info.Status == darwinProcStatusZomb {
		return darwinProcBSDInfo{}, os.ErrNotExist
	}
	if info.Flags&darwinProcFlagInExit != 0 && IsZombieOrExitedDarwinPID(pid) {
		return darwinProcBSDInfo{}, os.ErrNotExist
	}
	return info, nil
}

func runPSBounded(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", args...)
	var output BoundedOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return output.String(), nil
}

// ClassifyDarwinPSState interprets a macOS `ps -o state=` output string.
func ClassifyDarwinPSState(raw string) (deadOrZombie bool, exiting bool) {
	state := strings.TrimSpace(raw)
	if state == "" || strings.HasPrefix(state, "Z") {
		return true, false
	}
	return false, strings.Contains(state, "E")
}

// IsZombieOrExitedDarwinPID reports whether pid on macOS is dead, zombie, or finished exiting.
func IsZombieOrExitedDarwinPID(pid int64) bool {
	if pid <= 0 || pid > math.MaxInt32 {
		return true
	}
	fn, libErr := loadDarwinLibproc()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if syscall.Kill(int(pid), 0) == syscall.ESRCH {
			return true
		}
		if libErr == nil {
			var info darwinProcBSDInfo
			if procPIDBSDInfo(fn, pid, &info) {
				if info.Status == darwinProcStatusZomb {
					return true
				}
				if info.Flags&darwinProcFlagInExit == 0 {
					return false
				}
				if time.Now().After(deadline) {
					return true
				}
				time.Sleep(5 * time.Millisecond)
				continue
			}
		}
		out, err := runPSBounded("-p", strconv.FormatInt(pid, 10), "-o", "state=")
		if err != nil {
			return syscall.Kill(int(pid), 0) == syscall.ESRCH
		}
		dead, exiting := ClassifyDarwinPSState(out)
		if dead {
			return true
		}
		if !exiting || time.Now().After(deadline) {
			return exiting
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// StartTicks returns a monotonic process start timestamp (microseconds) for pid on macOS,
// or os.ErrNotExist when the process has exited or become a zombie.
func StartTicks(pid int64) (int64, error) {
	info, err := readDarwinBSDInfo(pid)
	if err != nil {
		return 0, err
	}
	return int64(math.RoundToEven((float64(info.Seconds) + float64(info.Microseconds)/1e6) * 1e6)), nil
}

// ReadGroup returns the OS process group ID for pid on macOS via libproc.
func ReadGroup(pid int64) (int64, error) {
	info, err := readDarwinBSDInfo(pid)
	if err != nil {
		return 0, err
	}
	return int64(info.PGID), nil
}

// ReadParent returns the OS parent PID for pid on macOS via libproc.
func ReadParent(pid int64) (int64, error) {
	info, err := readDarwinBSDInfo(pid)
	if err != nil {
		return 0, err
	}
	return int64(info.PPID), nil
}

func listDarwinAllPIDs(fn darwinLibprocFuncs) ([]int32, error) {
	byteHint := fn.listpids(darwinProcAllPIDs, 0, nil, 0)
	if byteHint <= 0 {
		return nil, errors.New("proc_listpids_failed")
	}
	capCount := max(int(byteHint)/4, 64) + 128
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]int32, capCount)
		actual := fn.listpids(darwinProcAllPIDs, 0, unsafe.Pointer(&buf[0]), int32(len(buf)*4))
		if actual <= 0 {
			return nil, errors.New("proc_listpids_failed")
		}
		count := min(int(actual)/4, len(buf))
		if count < len(buf) || attempt == 2 {
			return buf[:count], nil
		}
		capCount *= 2
	}
	return nil, errors.New("proc_listpids_failed")
}

func tableViaLibproc() ([]Row, error) {
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, err
	}
	pids, err := listDarwinAllPIDs(fn)
	if err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(pids))
	seen := make(map[int32]struct{}, len(pids))
	var info darwinProcBSDInfo
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		if _, dup := seen[pid]; dup {
			continue
		}
		seen[pid] = struct{}{}
		info = darwinProcBSDInfo{}
		if !procPIDBSDInfo(fn, int64(pid), &info) || info.PID == 0 || info.PID != uint32(pid) || info.Status == darwinProcStatusZomb {
			continue
		}
		rows = append(rows, Row{
			PID:    int64(info.PID),
			Parent: int64(info.PPID),
			Group:  int64(info.PGID),
		})
	}
	if len(rows) == 0 {
		return nil, errors.New("libproc_table_empty")
	}
	return rows, nil
}

func tableViaPS() ([]Row, error) {
	out, err := runPSBounded("-axo", "pid=,ppid=,pgid=")
	if err != nil {
		return nil, err
	}
	var rows []Row
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return nil, os.ErrInvalid
		}
		var vals [3]int64
		for i, field := range fields {
			n, err := strconv.ParseInt(field, 10, 64)
			if err != nil || n < 0 {
				return nil, os.ErrInvalid
			}
			vals[i] = n
		}
		rows = append(rows, Row{PID: vals[0], Parent: vals[1], Group: vals[2]})
	}
	return rows, nil
}

// tableRaw returns an uncached snapshot of accessible processes with PID, PPID, and PGID on macOS
// via libproc, falling back to /bin/ps only if libproc fails.
func tableRaw() ([]Row, error) {
	rows, err := tableViaLibproc()
	if err == nil {
		return rows, nil
	}
	return tableViaPS()
}
