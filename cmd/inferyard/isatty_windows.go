//go:build windows

package main

import (
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const (
	winFileTypePipe     = 3
	winFileNameInfo     = 2
	winMaxPipeNameUTF16 = 512
)

var (
	kernel32DLL               = syscall.NewLazyDLL("kernel32.dll")
	procGetFileType           = kernel32DLL.NewProc("GetFileType")
	procGetFileInfoByHandleEx = kernel32DLL.NewProc("GetFileInformationByHandleEx")
)

type winFileNameInfoBuf struct {
	FileNameLength uint32
	FileName       [winMaxPipeNameUTF16]uint16
}

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	h := syscall.Handle(f.Fd())
	var mode uint32
	if syscall.GetConsoleMode(h, &mode) == nil {
		return true
	}
	return isCygwinTerminalHandle(h)
}

func isCygwinTerminalHandle(h syscall.Handle) bool {
	if err := procGetFileType.Find(); err != nil {
		return false
	}
	ft, _, _ := procGetFileType.Call(uintptr(h))
	if ft != winFileTypePipe {
		return false
	}
	if err := procGetFileInfoByHandleEx.Find(); err != nil {
		return false
	}
	var buf winFileNameInfoBuf
	r, _, _ := procGetFileInfoByHandleEx.Call(
		uintptr(h),
		uintptr(winFileNameInfo),
		uintptr(unsafe.Pointer(&buf)),
		uintptr(unsafe.Sizeof(buf)),
	)
	if r == 0 || buf.FileNameLength == 0 {
		return false
	}
	n := min(int(buf.FileNameLength/2), len(buf.FileName))
	name := strings.ToLower(syscall.UTF16ToString(buf.FileName[:n]))
	return (strings.Contains(name, "cygwin-") || strings.Contains(name, "msys-")) &&
		strings.Contains(name, "-pty") &&
		(strings.Contains(name, "-from-master") || strings.Contains(name, "-to-master"))
}
