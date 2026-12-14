//go:build windows

package platforms

import (
	"encoding/binary"
	"errors"
	"math"
	"net/netip"
	"os"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func processStartTicksPlatform(pid int) (int64, error) { return StartTicks(pid) }

func windowsProcessUsername(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrNotExist
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	defer windows.CloseHandle(h)

	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return "", err
	}
	defer tok.Close()

	tu, err := tok.GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return "", errors.New("token_user_unavailable")
	}
	account, domain, _, err := tu.User.Sid.LookupAccount("")
	if err != nil || account == "" {
		return "", errors.New("account_lookup_failed")
	}
	if domain != "" {
		return domain + `\` + account, nil
	}
	return account, nil
}

func windowsReadRemoteUTF16(h windows.Handle, us windows.NTUnicodeString) (string, error) {
	if us.Buffer == nil || us.Length == 0 || us.Length%2 != 0 {
		return "", errors.New("invalid_unicode_string")
	}
	buf := make([]uint16, int(us.Length)/2)
	var nRead uintptr
	err := windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(us.Buffer)), (*byte)(unsafe.Pointer(&buf[0])), uintptr(us.Length), &nRead)
	if err != nil || nRead != uintptr(us.Length) {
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

func windowsSplitCommandLine(cmdLine string) ([]string, error) {
	if cmdLine == "" {
		return nil, errors.New("empty_command_line")
	}
	cmdPtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return nil, err
	}
	var argc int32
	argvPtr, err := windows.CommandLineToArgv(cmdPtr, &argc)
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argvPtr)))
	if argc <= 0 {
		return nil, errors.New("empty_argv")
	}
	ptrs := unsafe.Slice((**uint16)(unsafe.Pointer(argvPtr)), int(argc))
	args := make([]string, int(argc))
	for i := 0; i < int(argc); i++ {
		args[i] = windows.UTF16PtrToString(ptrs[i])
	}
	return args, nil
}

func windowsReadProcessParams(pid int) ([]string, string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil, "", os.ErrNotExist
		}
		return nil, "", err
	}
	defer windows.CloseHandle(h)

	var pbi windows.PROCESS_BASIC_INFORMATION
	var retLen uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), &retLen); err != nil {
		return nil, "", err
	}
	if pbi.PebBaseAddress == nil {
		return nil, "", errors.New("peb_unavailable")
	}
	var peb windows.PEB
	var nRead uintptr
	if err := windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(pbi.PebBaseAddress)), (*byte)(unsafe.Pointer(&peb)), unsafe.Sizeof(peb), &nRead); err != nil || nRead != unsafe.Sizeof(peb) {
		return nil, "", errors.New("peb_read_failed")
	}
	if peb.ProcessParameters == nil {
		return nil, "", errors.New("process_parameters_unavailable")
	}
	var params windows.RTL_USER_PROCESS_PARAMETERS
	if err := windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(peb.ProcessParameters)), (*byte)(unsafe.Pointer(&params)), unsafe.Sizeof(params), &nRead); err != nil || nRead != unsafe.Sizeof(params) {
		return nil, "", errors.New("process_parameters_read_failed")
	}
	cmdLine, err := windowsReadRemoteUTF16(h, params.CommandLine)
	if err != nil {
		return nil, "", err
	}
	argv, err := windowsSplitCommandLine(cmdLine)
	if err != nil {
		return nil, "", err
	}
	cwd, err := windowsReadRemoteUTF16(h, params.CurrentDirectory.DosPath)
	if err != nil || cwd == "" {
		return nil, "", errors.New("process_cwd_unreadable")
	}
	return argv, cwd, nil
}

func inspectLiveProcessPlatform(pid int) (LiveProcessSnapshot, error) {
	beforeTicks, err := StartTicks(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	owner, ownerErr := windowsProcessUsername(pid)
	curUser, curErr := windowsProcessUsername(os.Getpid())
	sameUser := ownerErr == nil && curErr == nil && owner != "" && curUser != "" && strings.EqualFold(curUser, owner)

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
	if afterTicks, err := StartTicks(pid); err != nil || afterTicks != beforeTicks {
		return LiveProcessSnapshot{}, preflightErr("service_process_identity_changed")
	}
	return LiveProcessSnapshot{
		PID: pid, StartTicks: beforeTicks, Executable: exe, Argv: argv, CWD: cwd, Username: owner, SameUser: sameUser,
	}, nil
}

func appendWindowsTCP4Matches(buf []byte, targetAddr netip.Addr, port int, out *[]tcpListenerMatch) bool {
	if len(buf) < 4 {
		return len(buf) == 0
	}
	count := uint64(binary.LittleEndian.Uint32(buf[0:4]))
	if 4+count*windowsTCP4RowSize > uint64(len(buf)) {
		return false
	}
	for i := uint64(0); i < count; i++ {
		row := buf[4+i*windowsTCP4RowSize : 4+(i+1)*windowsTCP4RowSize]
		if binary.LittleEndian.Uint32(row[0:4]) != windowsMIBTCPStateListen || int(binary.BigEndian.Uint16(row[8:10])) != port {
			continue
		}
		var b4 [4]byte
		copy(b4[:], row[4:8])
		if listenerAddrMatches(netip.AddrFrom4(b4), targetAddr) {
			pid := int(binary.LittleEndian.Uint32(row[20:24]))
			*out = append(*out, tcpListenerMatch{PID: pid, HasPID: pid > 0})
		}
	}
	return true
}

func appendWindowsTCP6Matches(buf []byte, targetAddr netip.Addr, port int, out *[]tcpListenerMatch) bool {
	if len(buf) < 4 {
		return len(buf) == 0
	}
	count := uint64(binary.LittleEndian.Uint32(buf[0:4]))
	if 4+count*windowsTCP6RowSize > uint64(len(buf)) {
		return false
	}
	for i := uint64(0); i < count; i++ {
		row := buf[4+i*windowsTCP6RowSize : 4+(i+1)*windowsTCP6RowSize]
		if binary.LittleEndian.Uint32(row[48:52]) != windowsMIBTCPStateListen || int(binary.BigEndian.Uint16(row[20:22])) != port {
			continue
		}
		var b16 [16]byte
		copy(b16[:], row[0:16])
		if listenerAddrMatches(netip.AddrFrom16(b16), targetAddr) {
			pid := int(binary.LittleEndian.Uint32(row[52:56]))
			*out = append(*out, tcpListenerMatch{PID: pid, HasPID: pid > 0})
		}
	}
	return true
}

func verifyTCPListenerOwnerPlatform(targetAddr netip.Addr, port int, rootPID int, allowed map[int]struct{}) (int, error) {
	var matched []tcpListenerMatch
	readable := 0
	if raw4, ok4, incomplete4 := fetchWindowsExtendedTCPTable(windows.AF_INET, false); ok4 {
		readable++
		if !appendWindowsTCP4Matches(raw4, targetAddr, port, &matched) {
			return 0, preflightErr("local_engine_listener_unverifiable")
		}
	} else if incomplete4 {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	if raw6, ok6, incomplete6 := fetchWindowsExtendedTCPTable(windows.AF_INET6, true); ok6 {
		readable++
		if !appendWindowsTCP6Matches(raw6, targetAddr, port, &matched) {
			return 0, preflightErr("local_engine_listener_unverifiable")
		}
	} else if incomplete6 {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	if readable == 0 {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	return selectTCPListenerOwner(rootPID, allowed, matched)
}

type procTreeSnapshot struct{}

func snapshotProcTreePlatform() (*procTreeSnapshot, error) { return nil, nil }

func (*procTreeSnapshot) directChildren(pid int) (map[int]struct{}, error) {
	return listDirectChildrenPlatform(pid)
}

func (*procTreeSnapshot) parentPID(pid int) (int, error) {
	return processParentPIDPlatform(pid)
}

func listDirectChildrenPlatform(pid int) (map[int]struct{}, error) {
	parentTicks, err := StartTicks(pid)
	if err != nil {
		return nil, err
	}
	_, entries, err := memWinListPIDs()
	if err != nil {
		return nil, err
	}
	out := make(map[int]struct{})
	for candPID, ent := range entries {
		if candPID <= 0 || candPID == pid || ent.ppid != pid {
			continue
		}
		if candTicks, tErr := StartTicks(candPID); tErr == nil && candTicks >= parentTicks {
			out[candPID] = struct{}{}
		}
	}
	return out, nil
}

func processParentPIDPlatform(pid int) (int, error) {
	if _, err := StartTicks(pid); err != nil {
		return 0, err
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return 0, os.ErrNotExist
		}
		return 0, err
	}
	defer windows.CloseHandle(h)

	var pbi windows.PROCESS_BASIC_INFORMATION
	var retLen uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi), uint32(unsafe.Sizeof(pbi)), &retLen); err != nil {
		return 0, err
	}
	if pbi.InheritedFromUniqueProcessId > math.MaxInt32 {
		return 0, errors.New("invalid_parent_pid")
	}
	return int(pbi.InheritedFromUniqueProcessId), nil
}

func isSameUserPIDPlatform(pid int) bool {
	owner, err1 := windowsProcessUsername(pid)
	cur, err2 := windowsProcessUsername(os.Getpid())
	return err1 == nil && err2 == nil && owner != "" && cur != "" && strings.EqualFold(cur, owner)
}

func isEphemeralTelemetryProbePlatform(int, int, LiveProcessSnapshot, map[int]struct{}) bool {
	return false
}

func fileDeviceInodePlatform(path string) (uint64, uint64, bool) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	h, err := windows.CreateFile(
		p16, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0,
	)
	if err != nil {
		return 0, 0, false
	}
	defer windows.CloseHandle(h)

	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return 0, 0, false
	}
	return uint64(fi.VolumeSerialNumber), (uint64(fi.FileIndexHigh) << 32) | uint64(fi.FileIndexLow), true
}
