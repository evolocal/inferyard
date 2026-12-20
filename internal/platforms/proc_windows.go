//go:build windows

package platforms

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winCreateNoWindow            = 0x08000000
	winWMClose                   = 0x0010
	winMaxSIDBytes               = 68
	winEnvMaxBytes       uintptr = 4 * 1024 * 1024
	winEnvChunkBytes     uintptr = 32 * 1024
	winInterfMaxPIDs             = 4096
	winTCPTableListener  uint32  = 3
	winTCPTableAll       uint32  = 5
	winMIBTCPStateListen uint32  = 2
	winMIBTCPStateEstab  uint32  = 5
	winTCP4RowSize               = 24
	winTCP6RowSize               = 56
)

var (
	winPsapi                = windows.NewLazySystemDLL("psapi.dll")
	winUser32               = windows.NewLazySystemDLL("user32.dll")
	winIphlpapi             = windows.NewLazySystemDLL("iphlpapi.dll")
	winK32GetProcMemInfo    = modKernel32.NewProc("K32GetProcessMemoryInfo")
	winPsapiGetProcMemInfo  = winPsapi.NewProc("GetProcessMemoryInfo")
	winEnumWindows          = winUser32.NewProc("EnumWindows")
	winGetWindowThread      = winUser32.NewProc("GetWindowThreadProcessId")
	winIsWindowVisible      = winUser32.NewProc("IsWindowVisible")
	winPostMessageW         = winUser32.NewProc("PostMessageW")
	procGetExtendedTcpTable = winIphlpapi.NewProc("GetExtendedTcpTable")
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

func applyNoWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= winCreateNoWindow
}

func durabilityMeta() map[string]any {
	return map[string]any{"file_contents": "fsync", "snapshot_publication": "MoveFileExW:WRITE_THROUGH", "directory_fsync": false}
}

func winOpenLimited(pid int) (windows.Handle, error) {
	if pid <= 0 {
		return 0, os.ErrNotExist
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return 0, os.ErrNotExist
	}
	return h, err
}

func fileDeviceInodePlatform(path string) (uint64, uint64, bool) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	h, err := windows.CreateFile(p16, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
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

func statDeviceID(path string) (uint64, bool) {
	dev, _, ok := fileDeviceInodePlatform(path)
	return dev, ok
}
func processStartTicksPlatform(pid int) (int64, error) { return StartTicks(pid) }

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
	entries := make(map[int]winSnapEntry)
	for {
		if pid := int(entry.ProcessID); entries[pid].name == "" && entries[pid].ppid == 0 {
			entries[pid] = winSnapEntry{int(entry.ParentProcessID), windows.UTF16ToString(entry.ExeFile[:])}
		}
		if windows.Process32Next(snap, &entry) != nil {
			break
		}
	}
	pids := make([]int, 0, len(entries))
	for pid := range entries {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	return pids, entries, nil
}

func winQueryMemory(h windows.Handle) (rss, priv int64, hasPriv bool, err error) {
	pmc, proc := winProcessMemoryCountersEx{CB: uint32(unsafe.Sizeof(winProcessMemoryCountersEx{}))}, winK32GetProcMemInfo
	if proc.Find() != nil {
		proc = winPsapiGetProcMemInfo
	}
	if r1, _, callErr := proc.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); r1 == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return 0, 0, false, callErr
		}
		return 0, 0, false, errors.New("memory_info_failed")
	}
	if uint64(pmc.WorkingSetSize) > math.MaxInt64 {
		return 0, 0, false, errors.New("invalid_measurement")
	}
	if uint64(pmc.PrivateUsage) > math.MaxInt64 {
		return int64(pmc.WorkingSetSize), 0, false, nil
	}
	return int64(pmc.WorkingSetSize), int64(pmc.PrivateUsage), true, nil
}

func winQueryExeHandle(h windows.Handle) string {
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil || size == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func winQueryPPIDHandle(h windows.Handle, fallback int) (int, error) {
	var pbi windows.PROCESS_BASIC_INFORMATION
	var retLen uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), &retLen); err != nil {
		return fallback, err
	}
	if pbi.InheritedFromUniqueProcessId > math.MaxInt32 {
		return fallback, errors.New("invalid_parent_pid")
	}
	return int(pbi.InheritedFromUniqueProcessId), nil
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
	if domain != "" {
		return domain + `\` + account, nil
	}
	return account, nil
}

func winOwnerSIDSession(pid int) (string, int, error) {
	sid, err := winTokenUser(pid)
	if err != nil {
		return "", 0, err
	}
	sidLen := sid.Len()
	if sidLen <= 0 || sidLen > winMaxSIDBytes {
		return "", 0, errors.New("sid_unavailable")
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(pid), &session); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(unsafe.Slice((*byte)(unsafe.Pointer(sid)), sidLen)), int(session), nil
}

func winReadPEBParams(pid int) (windows.Handle, windows.RTL_USER_PROCESS_PARAMETERS, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return 0, windows.RTL_USER_PROCESS_PARAMETERS{}, os.ErrNotExist
		}
		return 0, windows.RTL_USER_PROCESS_PARAMETERS{}, err
	}
	var pbi windows.PROCESS_BASIC_INFORMATION
	var retLen uint32
	var peb windows.PEB
	var params windows.RTL_USER_PROCESS_PARAMETERS
	var nRead uintptr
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
	for _, r := range buf {
		if r == 0 {
			return "", errors.New("embedded_nul_in_process_string")
		}
	}
	return string(utf16.Decode(buf)), nil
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
	cmdPtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return nil, "", err
	}
	var argc int32
	argvPtr, err := windows.CommandLineToArgv(cmdPtr, &argc)
	if err != nil || argc <= 0 {
		return nil, "", errors.New("empty_argv")
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argvPtr)))
	ptrs, argv := unsafe.Slice((**uint16)(unsafe.Pointer(argvPtr)), int(argc)), make([]string, int(argc))
	for i := range argv {
		argv[i] = windows.UTF16PtrToString(ptrs[i])
	}
	cwd, err := windowsReadRemoteUTF16(h, params.CurrentDirectory.DosPath)
	if err != nil || cwd == "" {
		return nil, "", errors.New("process_cwd_unreadable")
	}
	return argv, cwd, nil
}

// ReadProcessEnvVar inspects one live process environment variable on Windows via PEB.
func ReadProcessEnvVar(pid int, key string) (string, bool, error) {
	if pid <= 0 {
		return "", false, os.ErrNotExist
	}
	if key == "" || strings.ContainsAny(key, "=\x00") {
		return "", false, os.ErrInvalid
	}
	before, err := StartTicks(pid)
	if err != nil {
		return "", false, err
	}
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
	prevZero := false
	for offset := uintptr(0); offset < maxBytes; {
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
			prevZero = (w == 0)
		}
		if done {
			break
		}
		all, offset = append(all, chunk...), offset+uintptr(len(chunk)*2)
		if rErr != nil {
			break
		}
	}
	val, ok := parseUTF16EnvBlock(all, key)
	if after, err := StartTicks(pid); err != nil || after != before {
		return "", false, preflightErr("service_process_identity_changed")
	}
	return val, ok, nil
}

func inspectLiveProcessPlatform(pid int) (LiveProcessSnapshot, error) {
	before, err := StartTicks(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	owner, err1 := windowsProcessUsername(pid)
	curUser, err2 := windowsProcessUsername(os.Getpid())
	rawExe, err := ProcessExecutable(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	argv, rawCWD, err := windowsReadProcessParams(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	exe, cwd, err := finalizeLiveProcess(rawExe, rawCWD, argv)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	if after, err := StartTicks(pid); err != nil || after != before {
		return LiveProcessSnapshot{}, preflightErr("service_process_identity_changed")
	}
	return LiveProcessSnapshot{
		PID: pid, StartTicks: before, Executable: exe, Argv: argv, CWD: cwd, Username: owner,
		SameUser: err1 == nil && err2 == nil && owner != "" && curUser != "" && strings.EqualFold(curUser, owner),
	}, nil
}

func snapshotProcTreePlatform() (*procTreeSnapshot, error) { return nil, nil }
func (*procTreeSnapshot) parentPID(pid int) (int, error)   { return processParentPIDPlatform(pid) }
func (*procTreeSnapshot) directChildren(pid int) (map[int]struct{}, error) {
	parentTicks, err := StartTicks(pid)
	if err != nil {
		return nil, err
	}
	_, entries, err := winListToolhelpProcs()
	if err != nil {
		return nil, err
	}
	out := make(map[int]struct{})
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
	owner, err1 := windowsProcessUsername(pid)
	cur, err2 := windowsProcessUsername(os.Getpid())
	return err1 == nil && err2 == nil && owner != "" && cur != "" && strings.EqualFold(cur, owner)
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
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return os.ErrPermission
		}
		return err
	}
	_ = windows.CloseHandle(h)
	return errGracefulCloseUnavailable
}

func sampleProcessesPlatform(ctx context.Context, withArgv bool) ([]rawProcSample, error) {
	pids, snapMap, err := winListToolhelpProcs()
	if err != nil {
		return nil, err
	}
	sysRoot, myOwner, _, myOwnerErr := strings.ToLower(strings.TrimRight(os.Getenv("SystemRoot"), `\/`)), "", 0, error(nil)
	myOwner, _, myOwnerErr = winOwnerSIDSession(os.Getpid())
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
				if created := (uint64(ctime.HighDateTime) << 32) | uint64(ctime.LowDateTime); created > 0 && created <= math.MaxInt64 {
					sample.StartTicks = int64(created)
				}
				if total100 := ((uint64(utime.HighDateTime) << 32) | uint64(utime.LowDateTime)) + ((uint64(ktime.HighDateTime) << 32) | uint64(ktime.LowDateTime)); total100 <= math.MaxInt64/100 {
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

// --- Native live sampler & memory check helpers on Windows ---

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
	if _, avail, _, ok := readWindowsMemory(); ok && avail >= 0 {
		return avail, ""
	}
	return 0, "sensor_unavailable"
}

func winErrFlags(err error) (perm, gone bool) {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, os.ErrPermission),
		errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_INVALID_PARAMETER)
}

func readNativeSingleRSS(pid int, startTicks int64) (int64, string, bool, bool) {
	if t1, err := StartTicks(pid); err != nil {
		p, g := winErrFlags(err)
		return 0, "source_unavailable", p, g
	} else if t1 != startTicks {
		return 0, "source_changed", false, false
	}
	h, err := winOpenLimited(pid)
	if err != nil {
		p, g := winErrFlags(err)
		return 0, "source_unavailable", p, g
	}
	rss, _, _, mErr := winQueryMemory(h)
	_ = windows.CloseHandle(h)
	if mErr != nil {
		p, _ := winErrFlags(mErr)
		return 0, "source_unavailable", p, false
	}
	if t2, err := StartTicks(pid); err != nil {
		p, g := winErrFlags(err)
		return 0, "source_unavailable", p, g
	} else if t2 != startTicks {
		return 0, "source_changed", false, false
	}
	if rss < 0 {
		return 0, "sensor_unavailable", false, false
	}
	return rss, "", false, false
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
	seen, out := map[int]struct{}{rootPID: {}}, make([]int, 0)
	for q := []int{rootPID}; len(q) > 0 && len(seen) < maxWorkerTreeNodes; q = q[1:] {
		for _, child := range children[q[0]] {
			if _, ok := seen[child]; !ok {
				seen[child], out, q = struct{}{}, append(out, child), append(q, child)
			}
		}
	}
	return out, nil
}

func winMemErrorReason(pid int, err error) string {
	if pid == 0 || pid == 4 {
		return "system_identity_unavailable"
	}
	if perm, gone := winErrFlags(err); gone {
		return "process_exited"
	} else if perm {
		return "access_denied"
	}
	return "identity_or_query_unavailable"
}

func winExecutableIdentity(exePath string) *memBundleInfo {
	resolved, err := filepath.EvalSymlinks(exePath)
	if exePath == "" || err != nil {
		return nil
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return nil
	}
	if info, err := os.Stat(resolved); err != nil || !info.Mode().IsRegular() {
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
	snap := &memSnapshot{TotalPIDs: len(pids), MemoryTotal: total, MemoryAvailable: avail, CallerPID: os.Getpid(), CollectorPID: os.Getpid()}
	if owner, sess, err := winOwnerSIDSession(os.Getpid()); err == nil {
		snap.CallerOwner, snap.CallerSession = strPtr(owner), intPtr(sess)
	}
	if raw := os.Getenv("SystemRoot"); raw != "" {
		snap.SystemRoot = strPtr(raw)
	}
	limit := len(pids)
	if limit > maxProcesses {
		limit, snap.TruncationReason = maxProcesses, strPtr("process_limit")
	}
	snap.Rows = make([]memRawRow, 0, limit)
	for _, pid := range pids[:limit] {
		if ctx != nil && ctx.Err() != nil {
			snap.TruncationReason = strPtr("deadline")
			break
		}
		snap.Rows = append(snap.Rows, winObserveMemPID(pid, snapMap[pid]))
	}
	snap.CollectionNS = max(time.Since(started).Nanoseconds(), 0)
	return snap, nil
}

func winObserveMemPID(pid int, snap winSnapEntry) memRawRow {
	row := memRawRow{
		PID: pid, Name: "unavailable", OwnershipMissingReason: strPtr("ownership_or_session_unavailable"),
		RSS:           memReadingErr(memWindowsRSSSource, "unavailable"),
		PrivateCommit: memReadingPtr(memReadingErr(memWindowsPrivateSource, "unavailable")),
	}
	fail := func(reason string) memRawRow {
		row.MissingReason, row.OwnershipMissingReason = strPtr(reason), strPtr("ownership_or_session_unavailable")
		row.StartIdentity, row.ParentStartIdentity, row.Image, row.ParentIdentityMissingReason, row.Owner, row.Session = nil, nil, nil, nil, nil, nil
		row.RSS, row.PrivateCommit = memReadingErr(memWindowsRSSSource, reason), memReadingPtr(memReadingErr(memWindowsPrivateSource, reason))
		return row
	}
	startID, err := StartTicks(pid)
	if err != nil {
		return fail(winMemErrorReason(pid, err))
	}
	h, err := winOpenLimited(pid)
	if err != nil {
		return fail(winMemErrorReason(pid, err))
	}
	defer windows.CloseHandle(h)

	row.StartIdentity = int64Ptr(startID)
	if snap.name != "" {
		if runes := []rune(snap.name); len(runes) > 128 {
			row.Name = string(runes[:128])
		} else {
			row.Name = snap.name
		}
	}
	ppid, _ := winQueryPPIDHandle(h, snap.ppid)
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
	row.RSS = memReadingVal(rss, memWindowsRSSSource)
	if hasPriv {
		row.PrivateCommit = memReadingPtr(memReadingVal(priv, memWindowsPrivateSource))
	} else {
		row.PrivateCommit = memReadingPtr(memReadingErr(memWindowsPrivateSource, "private_commit_unavailable"))
	}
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
}

// --- Windows TCP socket enumeration & listener verification ---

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
		r, _, _ := procGetExtendedTcpTable.Call(ptr, uintptr(unsafe.Pointer(&size)), 0, uintptr(af), uintptr(class), 0)
		switch windows.Errno(r) {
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
	rowSize := uint64(winTCP4RowSize)
	if ipv6 {
		rowSize = winTCP6RowSize
	}
	count := uint64(binary.LittleEndian.Uint32(buf[:4]))
	if 4+count*rowSize > uint64(len(buf)) {
		return false
	}
	for i := uint64(0); i < count; i++ {
		row := buf[4+i*rowSize : 4+(i+1)*rowSize]
		var rawState uint32
		var pid, lport, rport int
		var localIP, remoteIP netip.Addr
		if ipv6 {
			rawState, pid = binary.LittleEndian.Uint32(row[48:52]), int(binary.LittleEndian.Uint32(row[52:56]))
			lport, rport = int(binary.BigEndian.Uint16(row[20:22])), int(binary.BigEndian.Uint16(row[44:46]))
			localIP, remoteIP = netip.AddrFrom16([16]byte(row[0:16])), netip.AddrFrom16([16]byte(row[24:40]))
		} else {
			rawState, pid = binary.LittleEndian.Uint32(row[0:4]), int(binary.LittleEndian.Uint32(row[20:24]))
			lport, rport = int(binary.BigEndian.Uint16(row[8:10])), int(binary.BigEndian.Uint16(row[16:18]))
			localIP, remoteIP = netip.AddrFrom4([4]byte(row[4:8])), netip.AddrFrom4([4]byte(row[12:16]))
		}
		state := TCPSocketListen
		if rawState == winMIBTCPStateEstab {
			state = TCPSocketEstablished
		} else if rawState != winMIBTCPStateListen {
			continue
		}
		if (!allowZeroPID && pid <= 0) || lport < 1 || lport > 65535 {
			continue
		}
		if includePIDs != nil {
			if _, ok := includePIDs[pid]; !ok {
				continue
			}
		} else if excludePIDs[pid] {
			continue
		}
		if state == TCPSocketListen {
			*out = append(*out, TCPSocket{PID: pid, State: state, LocalIP: localIP, LocalPort: lport})
		} else if rport >= 1 && rport <= 65535 {
			*out = append(*out, TCPSocket{PID: pid, State: state, LocalIP: localIP, LocalPort: lport, RemoteIP: remoteIP, RemotePort: rport})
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

// ListProcessTreeTCPSockets lists LISTEN and ESTABLISHED TCP sockets held by pids.
func ListProcessTreeTCPSockets(pids []int) ([]TCPSocket, error) {
	set := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if pid > 0 {
			set[pid] = struct{}{}
		}
	}
	return listWindowsTCPSockets(set, nil)
}

// FindLoopbackTCPClientOwners locates local processes owning loopback TCP client sockets connecting to port.
func FindLoopbackTCPClientOwners(port int, clientPorts, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	if port <= 0 || len(clientPorts) == 0 {
		return nil, false
	}
	socks, err := listWindowsTCPSockets(nil, excludePIDs)
	if err != nil {
		return nil, false
	}
	remaining := make(map[int]bool, len(clientPorts))
	for p := range clientPorts {
		remaining[p] = true
	}
	var owners []LoopbackClientOwner
	for _, s := range socks {
		if s.State == TCPSocketEstablished && s.RemotePort == port && IsLoopbackAddr(s.RemoteIP) && clientPorts[s.LocalPort] {
			owners = append(owners, LoopbackClientOwner{PID: s.PID, LocalIP: s.LocalIP, LocalPort: s.LocalPort, RemoteIP: s.RemoteIP, RemotePort: s.RemotePort})
			delete(remaining, s.LocalPort)
		}
	}
	return owners, len(remaining) == 0 && len(owners) > 0
}

func collectWindowsListenerSockets(allowZeroPID bool) ([]TCPSocket, int, bool) {
	var socks []TCPSocket
	readable, incomplete := 0, false
	for i, af := range []uint32{windows.AF_INET, windows.AF_INET6} {
		if raw, ok, inc := fetchWindowsTCPTable(af, winTCPTableListener, i == 1); ok {
			readable++
			if !parseWindowsTCPSockets(raw, i == 1, nil, nil, allowZeroPID, &socks) {
				incomplete = true
			}
		} else if inc {
			incomplete = true
		}
	}
	return socks, readable, incomplete
}

func verifyTCPListenerOwnerPlatform(targetAddr netip.Addr, port, rootPID int, allowed map[int]struct{}) (int, error) {
	socks, readable, incomplete := collectWindowsListenerSockets(true)
	if readable == 0 || incomplete {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	var matched []tcpListenerMatch
	for _, s := range socks {
		if s.State == TCPSocketListen && s.LocalPort == port && listenerAddrMatches(s.LocalIP, targetAddr) {
			matched = append(matched, tcpListenerMatch{s.PID, s.PID > 0})
		}
	}
	return selectTCPListenerOwner(rootPID, allowed, matched)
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
	pids := make([]int, 0, len(byPID))
	for pid := range byPID {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	procs := make([]listenerProcess, 0, len(pids))
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		ticks, err1 := StartTicks(pid)
		exe, err2 := ProcessExecutable(pid)
		if err1 != nil || err2 != nil {
			lims["listener_ownership_incomplete"] = struct{}{}
			continue
		}
		name := executableBaseName(exe)
		if after, err := StartTicks(pid); err != nil {
			lims["listener_ownership_incomplete"] = struct{}{}
		} else if name == "" || ticks <= 0 || after != ticks {
			lims["process_identity_unavailable"] = struct{}{}
		} else {
			procs = append(procs, buildListenerProcess(pid, name, ticks, byPID[pid], exe))
		}
	}
	return procs, lims, nil
}
