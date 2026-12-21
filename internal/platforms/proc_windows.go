//go:build windows

package platforms

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winCreateNoWindow, winWMClose, winMaxSIDBytes, winInterfMaxPIDs         = 0x08000000, 0x0010, 68, 4096
	winEnvMaxBytes, winEnvChunkBytes                                uintptr = 4 * 1024 * 1024, 32 * 1024
	winTCPTableListener, winTCPTableAll                             uint32  = 3, 5
	winMIBTCPStateListen, winMIBTCPStateEstab                       uint32  = 2, 5
	winTCP4RowSize, winTCP6RowSize                                          = 24, 56
)

var (
	winPsapi, winUser32, winIphlpapi = windows.NewLazySystemDLL("psapi.dll"), windows.NewLazySystemDLL("user32.dll"), windows.NewLazySystemDLL("iphlpapi.dll")
	winK32GetProcMemInfo             = modKernel32.NewProc("K32GetProcessMemoryInfo")
	winPsapiGetProcMemInfo           = winPsapi.NewProc("GetProcessMemoryInfo")
	winEnumWindows                   = winUser32.NewProc("EnumWindows")
	winGetWindowThread               = winUser32.NewProc("GetWindowThreadProcessId")
	winIsWindowVisible               = winUser32.NewProc("IsWindowVisible")
	winPostMessageW                  = winUser32.NewProc("PostMessageW")
	procGetExtendedTcpTable          = winIphlpapi.NewProc("GetExtendedTcpTable")
)

type (
	winProcessMemoryCountersEx struct {
		CB, PageFaultCount                                                                                           uint32
		PeakWorkingSetSize, WorkingSetSize, QuotaPeakPagedPoolUsage, QuotaPagedPoolUsage, QuotaPeakNonPagedPoolUsage uintptr
		QuotaNonPagedPoolUsage, PagefileUsage, PeakPagefileUsage, PrivateUsage                                       uintptr
	}
	winSnapEntry struct {
		ppid int
		name string
	}
	procTreeSnapshot struct{}
)

func winFiletimeU64(ft windows.Filetime) uint64 {
	return (uint64(ft.HighDateTime) << 32) | uint64(ft.LowDateTime)
}
func processStartTicksPlatform(pid int) (int64, error) { return StartTicks(pid) }
func durabilityMeta() map[string]any {
	return map[string]any{"file_contents": "fsync", "snapshot_publication": "MoveFileExW:WRITE_THROUGH", "directory_fsync": false}
}
func applyNoWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= winCreateNoWindow
}
func winOpenLimited(pid int) (windows.Handle, error) {
	if pid <= 0 {
		return 0, os.ErrNotExist
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	return pick(errors.Is(err, windows.ERROR_INVALID_PARAMETER), windows.Handle(0), h), pick(errors.Is(err, windows.ERROR_INVALID_PARAMETER), os.ErrNotExist, err)
}
func fileDeviceInodePlatform(path string) (uint64, uint64, bool) {
	p16, err := windows.UTF16PtrFromString(path)
	h := tryGet(&err, func() (windows.Handle, error) {
		return windows.CreateFile(p16, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	})
	if err != nil {
		return 0, 0, false
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &fi) != nil {
		return 0, 0, false
	}
	return uint64(fi.VolumeSerialNumber), (uint64(fi.FileIndexHigh) << 32) | uint64(fi.FileIndexLow), true
}
func winListToolhelpProcs() ([]int, map[int]winSnapEntry, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, nil, err
	}
	defer windows.CloseHandle(snap)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snap, &entry); err != nil {
		return nil, nil, err
	}
	entries := map[int]winSnapEntry{}
	for {
		if pid := int(entry.ProcessID); entries[pid].name == "" && entries[pid].ppid == 0 {
			entries[pid] = winSnapEntry{int(entry.ParentProcessID), windows.UTF16ToString(entry.ExeFile[:])}
		}
		if windows.Process32Next(snap, &entry) != nil {
			break
		}
	}
	return slices.Sorted(maps.Keys(entries)), entries, nil
}
func winQueryMemory(h windows.Handle) (rss, priv int64, hasPriv bool, err error) {
	pmc, proc := winProcessMemoryCountersEx{CB: uint32(unsafe.Sizeof(winProcessMemoryCountersEx{}))}, winK32GetProcMemInfo
	if proc.Find() != nil {
		proc = winPsapiGetProcMemInfo
	}
	if r1, _, callErr := proc.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); r1 == 0 {
		return 0, 0, false, pick(callErr != nil && callErr != syscall.Errno(0), error(callErr), errors.New("memory_info_failed"))
	}
	if uint64(pmc.WorkingSetSize) > math.MaxInt64 {
		return 0, 0, false, errors.New("invalid_measurement")
	}
	okPriv := uint64(pmc.PrivateUsage) <= math.MaxInt64
	return int64(pmc.WorkingSetSize), pick(okPriv, int64(pmc.PrivateUsage), int64(0)), okPriv, nil
}
func winQueryExeHandle(h windows.Handle) string {
	buf, size := make([]uint16, 1024), uint32(1024)
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil || size == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:min(int(size), len(buf))])
}
func winQueryPPIDHandle(h windows.Handle, fallback int) (int, error) {
	var pbi windows.PROCESS_BASIC_INFORMATION
	var retLen uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), &retLen); err != nil {
		return fallback, err
	}
	ok := pbi.InheritedFromUniqueProcessId <= math.MaxInt32
	return pick(ok, int(pbi.InheritedFromUniqueProcessId), fallback), pick(ok, error(nil), errors.New("invalid_parent_pid"))
}
func winTokenUser(pid int) (*windows.SID, error) {
	h, err := winOpenLimited(pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return nil, err
	}
	defer tok.Close()
	if tu, err := tok.GetTokenUser(); err == nil && tu != nil && tu.User.Sid != nil {
		return tu.User.Sid, nil
	}
	return nil, errors.New("token_user_unavailable")
}
func windowsProcessUsername(pid int) (string, error) {
	sid, err := winTokenUser(pid)
	if err != nil {
		return "", err
	}
	account, domain, _, err := sid.LookupAccount("")
	if err != nil || account == "" {
		return "", errors.New("account_lookup_failed")
	}
	return pick(domain != "", domain+`\`+account, account), nil
}
func winOwnerSIDSession(pid int) (string, int, error) {
	sid, err := winTokenUser(pid)
	if err != nil {
		return "", 0, err
	}
	var session uint32
	if sidLen := sid.Len(); sidLen <= 0 || sidLen > winMaxSIDBytes {
		return "", 0, errors.New("sid_unavailable")
	} else if err := windows.ProcessIdToSessionId(uint32(pid), &session); err != nil {
		return "", 0, err
	} else {
		return hex.EncodeToString(unsafe.Slice((*byte)(unsafe.Pointer(sid)), sidLen)), int(session), nil
	}
}
func winReadPEBParams(pid int) (windows.Handle, windows.RTL_USER_PROCESS_PARAMETERS, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		return 0, windows.RTL_USER_PROCESS_PARAMETERS{}, pick(errors.Is(err, windows.ERROR_INVALID_PARAMETER), os.ErrNotExist, err)
	}
	var (
		pbi    windows.PROCESS_BASIC_INFORMATION
		retLen uint32
		peb    windows.PEB
		params windows.RTL_USER_PROCESS_PARAMETERS
		nRead  uintptr
	)
	if windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), &retLen) != nil || pbi.PebBaseAddress == nil ||
		windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(pbi.PebBaseAddress)), (*byte)(unsafe.Pointer(&peb)), unsafe.Sizeof(peb), &nRead) != nil || nRead != unsafe.Sizeof(peb) || peb.ProcessParameters == nil ||
		windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(peb.ProcessParameters)), (*byte)(unsafe.Pointer(&params)), unsafe.Sizeof(params), &nRead) != nil || nRead != unsafe.Sizeof(params) {
		_ = windows.CloseHandle(h)
		return 0, params, errors.New("process_parameters_unavailable")
	}
	return h, params, nil
}
func windowsReadRemoteUTF16(h windows.Handle, us windows.NTUnicodeString) (string, error) {
	if us.Buffer == nil || us.Length == 0 || us.Length%2 != 0 {
		return "", errors.New("invalid_unicode_string")
	}
	buf := make([]uint16, int(us.Length)/2)
	var nRead uintptr
	if err := windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(us.Buffer)), (*byte)(unsafe.Pointer(&buf[0])), uintptr(us.Length), &nRead); err != nil || nRead != uintptr(us.Length) {
		return "", errors.New("read_process_memory_failed")
	}
	for len(buf) > 0 && buf[len(buf)-1] == 0 {
		buf = buf[:len(buf)-1]
	}
	return pick(slices.Contains(buf, 0), "", string(utf16.Decode(buf))), pick(slices.Contains(buf, 0), errors.New("embedded_nul_in_process_string"), error(nil))
}
func windowsReadProcessParams(pid int) ([]string, string, error) {
	h, params, err := winReadPEBParams(pid)
	if err != nil {
		return nil, "", err
	}
	defer windows.CloseHandle(h)
	cmdLine, err := windowsReadRemoteUTF16(h, params.CommandLine)
	if err != nil || cmdLine == "" {
		return nil, "", errors.New("empty_command_line")
	}
	var argc int32
	cmdPtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return nil, "", errors.New("empty_argv")
	}
	argvPtr, err := windows.CommandLineToArgv(cmdPtr, &argc)
	if err != nil || argc <= 0 {
		return nil, "", errors.New("empty_argv")
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argvPtr)))
	argv := mapSlice(unsafe.Slice((**uint16)(unsafe.Pointer(argvPtr)), int(argc)), windows.UTF16PtrToString)
	if cwd, err := windowsReadRemoteUTF16(h, params.CurrentDirectory.DosPath); err != nil || cwd == "" {
		return nil, "", errors.New("process_cwd_unreadable")
	} else {
		return argv, cwd, nil
	}
}
func readProcessEnvVarPlatform(pid int, key string) (string, bool, error) {
	h, params, err := winReadPEBParams(pid)
	if err != nil {
		return "", false, err
	}
	defer windows.CloseHandle(h)
	if params.Environment == nil {
		return "", false, errors.New("process_environment_unavailable")
	}
	envAddr, maxBytes := uintptr(params.Environment), params.EnvironmentSize
	if maxBytes == 0 {
		var mbi windows.MemoryBasicInformation
		if windows.VirtualQueryEx(h, envAddr, &mbi, unsafe.Sizeof(mbi)) == nil && mbi.RegionSize > 0 && mbi.BaseAddress+mbi.RegionSize > envAddr {
			maxBytes = mbi.BaseAddress + mbi.RegionSize - envAddr
		}
	}
	if maxBytes == 0 || maxBytes > winEnvMaxBytes {
		maxBytes = winEnvMaxBytes
	}
	maxBytes &^= 1
	var all []uint16
	for offset, prevZero := uintptr(0), false; offset < maxBytes; {
		toRead := min(maxBytes-offset, winEnvChunkBytes)
		chunk := make([]uint16, int(toRead/2))
		var got uintptr
		rErr := windows.ReadProcessMemory(h, envAddr+offset, (*byte)(unsafe.Pointer(&chunk[0])), toRead, &got)
		if got < 2 {
			if len(all) == 0 && rErr != nil {
				return "", false, errors.New("environment_read_failed")
			}
			break
		}
		chunk, done := chunk[:int(got/2)], false
		for i, w := range chunk {
			if w == 0 && (prevZero || (len(all) == 0 && i == 0)) {
				all, done = append(all, chunk[:i+1]...), true
				break
			}
			prevZero = w == 0
		}
		if done {
			break
		}
		if all, offset = append(all, chunk...), offset+uintptr(len(chunk)*2); rErr != nil {
			break
		}
	}
	val, ok := parseUTF16EnvBlock(all, key)
	return val, ok, nil
}
func inspectLiveProcessPlatform(pid int) (LiveProcessSnapshot, error) {
	before, e1 := StartTicks(pid)
	rawExe, e2 := ProcessExecutable(pid)
	argv, rawCWD, e3 := windowsReadProcessParams(pid)
	if err := cmp.Or(e1, e2, e3); err != nil {
		return LiveProcessSnapshot{}, err
	}
	owner, err1 := windowsProcessUsername(pid)
	curUser, err2 := windowsProcessUsername(os.Getpid())
	exe, cwd, err := finishLiveProcessSnapshot(pid, before, rawExe, rawCWD, argv, StartTicks)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	return LiveProcessSnapshot{PID: pid, StartTicks: before, Executable: exe, Argv: argv, CWD: cwd, Username: owner, SameUser: cmp.Or(err1, err2) == nil && owner != "" && curUser != "" && strings.EqualFold(curUser, owner)}, nil
}
func snapshotProcTreePlatform() (*procTreeSnapshot, error) { return nil, nil }
func (*procTreeSnapshot) parentPID(pid int) (int, error)   { return processParentPIDPlatform(pid) }
func (*procTreeSnapshot) directChildren(pid int) (map[int]struct{}, error) {
	parentTicks, e1 := StartTicks(pid)
	_, entries, e2 := winListToolhelpProcs()
	if err := cmp.Or(e1, e2); err != nil {
		return nil, err
	}
	out := map[int]struct{}{}
	for candPID, ent := range entries {
		if candPID > 0 && candPID != pid && ent.ppid == pid {
			if candTicks, tErr := StartTicks(candPID); tErr == nil && candTicks >= parentTicks {
				out[candPID] = struct{}{}
			}
		}
	}
	return out, nil
}
func processParentPIDPlatform(pid int) (int, error) {
	if _, err := StartTicks(pid); err != nil {
		return 0, err
	}
	h, err := winOpenLimited(pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	return winQueryPPIDHandle(h, 0)
}
func isSameUserPIDPlatform(pid int) bool {
	owner, e1 := windowsProcessUsername(pid)
	cur, e2 := windowsProcessUsername(os.Getpid())
	return cmp.Or(e1, e2) == nil && owner != "" && cur != "" && strings.EqualFold(cur, owner)
}
func isEphemeralTelemetryProbePlatform(int, int, LiveProcessSnapshot, map[int]struct{}) bool {
	return false
}
func isWindowsSystemDaemonPath(exe, sysRoot string) bool {
	if exe == "" {
		return false
	}
	low, root := strings.ToLower(strings.ReplaceAll(exe, "/", `\`)), firstNonBlankText(sysRoot, `c:\windows`)
	return strings.HasPrefix(low, root+`\system32\`) || strings.HasPrefix(low, root+`\syswow64\`) || strings.HasPrefix(low, root+`\winsxs\`)
}
func isSystemDaemonPathPlatform(exe string) bool {
	return isWindowsSystemDaemonPath(exe, strings.ToLower(strings.TrimRight(os.Getenv("SystemRoot"), `\/`)))
}
func gracefulCloseProcessPlatform(pid int) error {
	if pid <= 4 {
		return os.ErrInvalid
	}
	posted := 0
	_, _, _ = winEnumWindows.Call(syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var winPID uint32
		_, _, _ = winGetWindowThread.Call(hwnd, uintptr(unsafe.Pointer(&winPID)))
		if winPID == uint32(pid) {
			if vis, _, _ := winIsWindowVisible.Call(hwnd); vis != 0 {
				if ret, _, _ := winPostMessageW.Call(hwnd, winWMClose, 0, 0); ret != 0 {
					posted++
				}
			}
		}
		return 1
	}), 0)
	if posted > 0 {
		return nil
	}
	h, err := winOpenLimited(pid)
	if err != nil {
		return pick(errors.Is(err, windows.ERROR_ACCESS_DENIED), os.ErrPermission, err)
	}
	_ = windows.CloseHandle(h)
	return errGracefulCloseUnavailable
}
func sampleProcessesPlatform(ctx context.Context, withArgv bool) ([]rawProcSample, error) {
	pids, snapMap, err := winListToolhelpProcs()
	if err != nil {
		return nil, err
	}
	sysRoot := strings.ToLower(strings.TrimRight(os.Getenv("SystemRoot"), `\/`))
	myOwner, _, myOwnerErr := winOwnerSIDSession(os.Getpid())
	limit := min(len(pids), winInterfMaxPIDs)
	out := make([]rawProcSample, 0, limit)
	for _, pid := range pids[:limit] {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if pid <= 4 {
			continue
		}
		snap := snapMap[pid]
		sample := rawProcSample{PID: pid, PPID: snap.ppid, Name: strings.TrimSpace(snap.name)}
		if h, openErr := winOpenLimited(pid); openErr == nil {
			var ctime, etime, ktime, utime windows.Filetime
			if windows.GetProcessTimes(h, &ctime, &etime, &ktime, &utime) == nil {
				if created := winFiletimeU64(ctime); created > 0 && created <= math.MaxInt64 {
					sample.StartTicks = int64(created)
				}
				if total100 := winFiletimeU64(utime) + winFiletimeU64(ktime); total100 <= math.MaxInt64/100 {
					sample.CPUTimeNS, sample.HasCPU = int64(total100)*100, true
				}
			}
			if withArgv || sample.StartTicks <= 0 {
				sample.Executable = winQueryExeHandle(h)
			}
			if rss, _, _, mErr := winQueryMemory(h); mErr == nil && rss > 0 {
				sample.RSSBytes = rss
			}
			_ = windows.CloseHandle(h)
		}
		if withArgv || sample.StartTicks <= 0 {
			sample.SystemPath = isWindowsSystemDaemonPath(sample.Executable, sysRoot)
			if myOwnerErr == nil && myOwner != "" {
				if owner, _, oErr := winOwnerSIDSession(pid); oErr == nil && owner == myOwner {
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
func readNativeBootID() (string, error)            { return "", errors.ErrUnsupported }
func readNativeClockTicksPerSecond() (int64, bool) { return 0, false }
func readNativePageSize() (int64, bool)            { ps := int64(os.Getpagesize()); return ps, ps > 0 }
func readNativeProcessCPU(int, int64) (procCPUCounters, string) {
	return procCPUCounters{}, "source_unavailable"
}
func readNativeHostCPU() ([]int64, string)            { return nil, "source_unavailable" }
func readNativeSwap(int64) (map[string]int64, string) { return nil, "source_unavailable" }
func newPlatformSensors(_, _ string) samplerSensors   { return noopSamplerSensors() }
func memPlatformSupported() bool                      { return true }
func memPlatformIsWindows() bool                      { return true }
func readNativeMemAvailable() (int64, string) {
	_, a, _, ok := readWindowsMemory()
	return pick(ok && a >= 0, a, int64(0)), pick(ok && a >= 0, "", "sensor_unavailable")
}
func winErrFlags(err error) (perm, gone bool) {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_INVALID_PARAMETER)
}
func readNativeSingleRSS(pid int, startTicks int64) (int64, string, bool, bool) {
	rss, reason, err := readWithStableTicks(pid, startTicks, StartTicks, func() (int64, error) {
		h, err := winOpenLimited(pid)
		if err != nil {
			return 0, err
		}
		r, _, _, mErr := winQueryMemory(h)
		_ = windows.CloseHandle(h)
		return r, mErr
	})
	if reason != "" {
		p, g := winErrFlags(err)
		return 0, reason, p, g
	}
	return pick(rss >= 0, rss, int64(0)), pick(rss >= 0, "", "sensor_unavailable"), false, false
}
func listRecursiveChildPIDs(rootPID int) ([]int, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	_, entries, err := winListToolhelpProcs()
	if err != nil {
		return nil, err
	}
	children := make(map[int][]int, len(entries))
	for pid, ent := range entries {
		if pid > 0 && ent.ppid > 0 && pid != ent.ppid {
			children[ent.ppid] = append(children[ent.ppid], pid)
		}
	}
	return bfsChildPIDs(rootPID, func(pid int) []int { return children[pid] }), nil
}
func winMemErrorReason(pid int, err error) string {
	if pid == 0 || pid == 4 {
		return "system_identity_unavailable"
	}
	perm, gone := winErrFlags(err)
	return pick(gone, "process_exited", pick(perm, "access_denied", "identity_or_query_unavailable"))
}
func winExecutableIdentity(exePath string) *memBundleInfo {
	var err error
	if exePath == "" {
		return nil
	}
	resolved := tryGet(&err, func() (string, error) { return filepath.EvalSymlinks(exePath) })
	resolved = tryGet(&err, func() (string, error) { return filepath.Abs(resolved) })
	if _, ok := isRegFile(resolved); err != nil || !ok {
		return nil
	}
	if vol, ino, ok := fileDeviceInodePlatform(resolved); ok && ino != 0 {
		return &memBundleInfo{fmt.Sprintf("%s:%d:%d", strings.ToLower(resolved), vol, ino), filepath.Base(resolved), resolved}
	}
	return nil
}
func memCollectPlatformSnapshot(ctx context.Context, maxProcesses int) (*memSnapshot, error) {
	started := time.Now()
	pids, snapMap, err := winListToolhelpProcs()
	if err != nil {
		return nil, err
	}
	total, avail := memReadingErr(memWindowsMemTotalSource, "host_memory_unavailable"), memReadingErr(memWindowsMemAvailSource, "host_memory_unavailable")
	if t, a, _, ok := readWindowsMemory(); ok {
		total, avail = memReadingVal(t, memWindowsMemTotalSource), memReadingVal(a, memWindowsMemAvailSource)
	}
	snap := &memSnapshot{MemoryTotal: total, MemoryAvailable: avail, CallerPID: os.Getpid(), CollectorPID: os.Getpid()}
	if owner, sess, err := winOwnerSIDSession(os.Getpid()); err == nil {
		snap.CallerOwner, snap.CallerSession = strPtr(owner), intPtr(sess)
	}
	if raw := os.Getenv("SystemRoot"); raw != "" {
		snap.SystemRoot = strPtr(raw)
	}
	return memCollectSnapshotLoop(ctx, started, pids, maxProcesses, snap, func(pid int) memRawRow {
		se, row := snapMap[pid], memRawRow{PID: pid, Name: "unavailable", OwnershipMissingReason: strPtr("ownership_or_session_unavailable"), RSS: memReadingErr(memWindowsRSSSource, "unavailable"), PrivateCommit: memReadingPtr(memReadingErr(memWindowsPrivateSource, "unavailable"))}
		fail := func(reason string) memRawRow {
			row.MissingReason, row.OwnershipMissingReason, row.StartIdentity, row.ParentStartIdentity, row.Image, row.ParentIdentityMissingReason, row.Owner, row.Session = strPtr(reason), strPtr("ownership_or_session_unavailable"), nil, nil, nil, nil, nil, nil
			row.RSS, row.PrivateCommit = memReadingErr(memWindowsRSSSource, reason), memReadingPtr(memReadingErr(memWindowsPrivateSource, reason))
			return row
		}
		startID, e1 := StartTicks(pid)
		h, e2 := winOpenLimited(pid)
		if err := cmp.Or(e1, e2); err != nil {
			if h != 0 {
				_ = windows.CloseHandle(h)
			}
			return fail(winMemErrorReason(pid, err))
		}
		defer windows.CloseHandle(h)
		row.StartIdentity = int64Ptr(startID)
		if se.name != "" {
			runes := []rune(se.name)
			row.Name = pick(len(runes) > 128, string(runes[:min(len(runes), 128)]), se.name)
		}
		ppid, _ := winQueryPPIDHandle(h, se.ppid)
		row.ParentPID = ppid
		row.ParentStartIdentity, row.ParentIdentityMissingReason = memParentIdentity(ppid, StartTicks)
		if owner, sess, oErr := winOwnerSIDSession(pid); oErr == nil {
			row.Owner, row.Session, row.OwnershipMissingReason = strPtr(owner), intPtr(sess), nil
		}
		if exe := winQueryExeHandle(h); exe != "" {
			row.Executable, row.Image = strPtr(exe), winExecutableIdentity(exe)
		}
		rss, priv, hasPriv, mErr := winQueryMemory(h)
		if mErr != nil {
			return fail(winMemErrorReason(pid, mErr))
		}
		row.RSS, row.PrivateCommit = memReadingVal(rss, memWindowsRSSSource), memReadingPtr(pick(hasPriv, memReadingVal(priv, memWindowsPrivateSource), memReadingErr(memWindowsPrivateSource, "private_commit_unavailable")))
		finalPPID, _ := winQueryPPIDHandle(h, ppid)
		memReconcileParent(&row, finalPPID, StartTicks, true)
		if row.Owner != nil {
			if curOwner, curSess, oErr := winOwnerSIDSession(pid); oErr != nil {
				row.Owner, row.Session, row.OwnershipMissingReason = nil, nil, strPtr("ownership_or_session_unavailable")
			} else if curOwner != *row.Owner || row.Session == nil || curSess != *row.Session {
				return fail("identity_changed")
			}
		}
		if afterStart, sErr := StartTicks(pid); sErr != nil {
			return fail(winMemErrorReason(pid, sErr))
		} else if afterStart != startID {
			return fail("identity_changed")
		}
		return row
	}), nil
}
func fetchWindowsTCPTable(af, class uint32, ipv6 bool) ([]byte, bool, bool) {
	var size uint32
	for i := range 7 {
		var ptr uintptr
		var buf []byte
		if i > 0 {
			if size < 4 {
				return nil, true, false
			}
			buf = make([]byte, size)
			ptr = uintptr(unsafe.Pointer(&buf[0]))
		}
		switch r, _, _ := procGetExtendedTcpTable.Call(ptr, uintptr(unsafe.Pointer(&size)), 0, uintptr(af), uintptr(class), 0); windows.Errno(r) {
		case windows.NO_ERROR:
			return buf, true, false
		case windows.ERROR_NO_DATA:
			return nil, true, false
		case windows.ERROR_NOT_SUPPORTED, windows.WSAEAFNOSUPPORT:
			return nil, false, !ipv6
		case windows.ERROR_INSUFFICIENT_BUFFER:
		default:
			return nil, false, true
		}
	}
	return nil, false, true
}
func parseWindowsTCPSockets(buf []byte, ipv6 bool, includePIDs map[int]struct{}, excludePIDs map[int]bool, allowZeroPID bool, out *[]TCPSocket) bool {
	if len(buf) < 4 {
		return len(buf) == 0
	}
	rowSize, count := uint64(pick(ipv6, winTCP6RowSize, winTCP4RowSize)), uint64(binary.LittleEndian.Uint32(buf[:4]))
	if 4+count*rowSize > uint64(len(buf)) {
		return false
	}
	for i := range count {
		row := buf[4+i*rowSize : 4+(i+1)*rowSize]
		var (
			rawState          uint32
			pid, lport, rport int
			localIP, remoteIP netip.Addr
		)
		if ipv6 {
			rawState, pid = binary.LittleEndian.Uint32(row[48:52]), int(binary.LittleEndian.Uint32(row[52:56]))
			lport, rport = int(binary.BigEndian.Uint16(row[20:22])), int(binary.BigEndian.Uint16(row[44:46]))
			localIP, remoteIP = netip.AddrFrom16([16]byte(row[0:16])), netip.AddrFrom16([16]byte(row[24:40]))
		} else {
			rawState, pid = binary.LittleEndian.Uint32(row[0:4]), int(binary.LittleEndian.Uint32(row[20:24]))
			lport, rport = int(binary.BigEndian.Uint16(row[8:10])), int(binary.BigEndian.Uint16(row[16:18]))
			localIP, remoteIP = netip.AddrFrom4([4]byte(row[4:8])), netip.AddrFrom4([4]byte(row[12:16]))
		}
		if (rawState != winMIBTCPStateListen && rawState != winMIBTCPStateEstab) || (!allowZeroPID && pid <= 0) || lport < 1 || lport > 65535 {
			continue
		}
		if includePIDs != nil {
			if _, ok := includePIDs[pid]; !ok {
				continue
			}
		} else if excludePIDs[pid] {
			continue
		}
		if rawState == winMIBTCPStateListen {
			*out = append(*out, TCPSocket{PID: pid, State: TCPSocketListen, LocalIP: localIP, LocalPort: lport})
		} else if rport >= 1 && rport <= 65535 {
			*out = append(*out, TCPSocket{pid, TCPSocketEstablished, localIP, remoteIP, lport, rport})
		}
	}
	return true
}
func listWindowsTCPSockets(includePIDs map[int]struct{}, excludePIDs map[int]bool) ([]TCPSocket, error) {
	v4, ok4, _ := fetchWindowsTCPTable(windows.AF_INET, winTCPTableAll, false)
	if !ok4 {
		return nil, errors.New("windows tcp4 table unavailable")
	}
	var out []TCPSocket
	parseWindowsTCPSockets(v4, false, includePIDs, excludePIDs, false, &out)
	if v6, ok6, _ := fetchWindowsTCPTable(windows.AF_INET6, winTCPTableAll, true); ok6 {
		parseWindowsTCPSockets(v6, true, includePIDs, excludePIDs, false, &out)
	}
	return out, nil
}
func ListProcessTreeTCPSockets(pids []int) ([]TCPSocket, error) {
	set := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if pid > 0 {
			set[pid] = struct{}{}
		}
	}
	return listWindowsTCPSockets(set, nil)
}
func FindLoopbackTCPClientOwners(port int, clientPorts, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	socks, err := listWindowsTCPSockets(nil, excludePIDs)
	if port <= 0 || len(clientPorts) == 0 || err != nil {
		return nil, false
	}
	remaining, owners := maps.Clone(clientPorts), []LoopbackClientOwner(nil)
	for _, s := range socks {
		if s.State == TCPSocketEstablished && s.RemotePort == port && IsLoopbackAddr(s.RemoteIP) && clientPorts[s.LocalPort] {
			owners = append(owners, LoopbackClientOwner{PID: s.PID, LocalIP: s.LocalIP, LocalPort: s.LocalPort, RemoteIP: s.RemoteIP, RemotePort: s.RemotePort})
			delete(remaining, s.LocalPort)
		}
	}
	return owners, len(remaining) == 0 && len(owners) > 0
}
func collectWindowsListenerSockets(allowZeroPID bool) (socks []TCPSocket, readable int, incomplete bool) {
	for i, af := range []uint32{windows.AF_INET, windows.AF_INET6} {
		if raw, ok, inc := fetchWindowsTCPTable(af, winTCPTableListener, i == 1); ok {
			readable, incomplete = readable+1, incomplete || !parseWindowsTCPSockets(raw, i == 1, nil, nil, allowZeroPID, &socks)
		} else {
			incomplete = incomplete || inc
		}
	}
	return
}
func verifyTCPListenerOwnerPlatform(targetAddr netip.Addr, port, rootPID int, allowed map[int]struct{}) (int, error) {
	socks, readable, incomplete := collectWindowsListenerSockets(true)
	if readable == 0 || incomplete {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	return selectTCPListenerOwner(rootPID, allowed, matchTCPListenerSockets(socks, targetAddr, port))
}
func collectListenersPlatform(ctx context.Context) ([]listenerProcess, map[string]struct{}, error) {
	socks, readable, incomplete := collectWindowsListenerSockets(false)
	if readable == 0 {
		return nil, nil, &discoveryError{code: "listener_enumeration_failed"}
	}
	lims := map[string]struct{}{}
	if incomplete {
		lims["listener_table_incomplete"] = struct{}{}
	}
	byPID := map[int][]listenerEndpoint{}
	for _, s := range socks {
		if s.State == TCPSocketListen {
			if host, ok := loopbackHostAddr(s.LocalIP); ok {
				byPID[s.PID] = append(byPID[s.PID], listenerEndpoint{host, s.LocalPort})
			}
		}
	}
	if len(byPID) == 0 {
		return nil, lims, nil
	}
	procs := make([]listenerProcess, 0, len(byPID))
	for _, pid := range slices.Sorted(maps.Keys(byPID)) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		ticks, e1 := StartTicks(pid)
		exe, e2 := ProcessExecutable(pid)
		if cmp.Or(e1, e2) != nil {
			lims["listener_ownership_incomplete"] = struct{}{}
		} else if proc, ok := verifyListenerProcess(pid, byPID[pid], ticks, exe, StartTicks, lims); ok {
			procs = append(procs, proc)
		}
	}
	return procs, lims, nil
}
