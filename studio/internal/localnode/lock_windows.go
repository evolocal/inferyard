//go:build windows

package localnode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

const (
	maxSunPath = 108
	winShareRW = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	winNoRep   = windows.FILE_FLAG_OPEN_REPARSE_POINT | windows.FILE_FLAG_BACKUP_SEMANTICS
)

func windowsLongPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if strings.HasPrefix(abs, `\\?\`) {
		return abs
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}

func currentUserSIDString() (string, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("resolve current Windows user SID: %w", err)
	}
	if tu == nil || tu.User.Sid == nil {
		return "", errors.New("current Windows user SID is empty")
	}
	return tu.User.Sid.String(), nil
}

func parseSDDLACEs(sddl string) (string, []string, error) {
	idx := strings.IndexByte(sddl, '(')
	if idx < 2 || !strings.HasPrefix(sddl, "D:") {
		return "", nil, fmt.Errorf("unexpected SDDL format: %s", sddl)
	}
	header := sddl[:idx]
	rest := sddl[idx:]
	var aces []string
	for len(rest) > 0 {
		if rest[0] != '(' {
			return "", nil, fmt.Errorf("malformed ACE sequence: %s", sddl)
		}
		end := strings.IndexByte(rest, ')')
		if end <= 1 {
			return "", nil, fmt.Errorf("unterminated ACE: %s", sddl)
		}
		aces = append(aces, rest[1:end])
		rest = rest[end+1:]
	}
	return header, aces, nil
}

func aceTrustee(ace string) (string, string, bool) {
	parts := strings.Split(ace, ";")
	if len(parts) != 6 {
		return "", "", false
	}
	return parts[0], parts[5], true
}

func canonicalUserTrustee(sid string) (string, error) {
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;FA;;;%s)", sid))
	if err != nil {
		return "", err
	}
	_, aces, err := parseSDDLACEs(sd.String())
	if err != nil || len(aces) != 1 {
		return sid, nil
	}
	_, trustee, ok := aceTrustee(aces[0])
	if !ok || trustee == "" {
		return sid, nil
	}
	return trustee, nil
}

func verifyPrivateUserACL(path string) error {
	sid, err := currentUserSIDString()
	if err != nil {
		return err
	}
	canonTrustee, err := canonicalUserTrustee(sid)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%w: read ACL for %s: %v", ErrUnsafeSocketDir, path, err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		return fmt.Errorf("%w: read ACL control for %s: %v", ErrUnsafeSocketDir, path, err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		return fmt.Errorf("%w: %s DACL is not protected", ErrUnsafeSocketDir, path)
	}
	sddl := sd.String()
	header, aces, err := parseSDDLACEs(sddl)
	if err != nil || !strings.Contains(header, "P") || len(aces) == 0 {
		return fmt.Errorf("%w: %s has non-private DACL: %s", ErrUnsafeSocketDir, path, sddl)
	}
	for _, ace := range aces {
		aceType, trustee, ok := aceTrustee(ace)
		if !ok || aceType != "A" || (trustee != sid && trustee != canonTrustee) {
			return fmt.Errorf("%w: %s grants non-owner ACL entry (%s): %s", ErrUnsafeSocketDir, path, ace, sddl)
		}
	}
	return nil
}

func applyPrivateUserACL(path string, isDir bool) error {
	sid, err := currentUserSIDString()
	if err != nil {
		return err
	}
	sddl := fmt.Sprintf("D:P(A;;FA;;;%s)", sid)
	if isDir {
		sddl = fmt.Sprintf("D:P(A;OICI;FA;;;%s)", sid)
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("build private DACL for %s: %w", path, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extract private DACL for %s: %w", path, err)
	}
	flags := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, flags, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set private ACL on %s: %w", path, err)
	}
	return nil
}

func openNoReparseWin(path string, access, disposition uint32) (windows.Handle, windows.ByHandleFileInformation, error) {
	var zero windows.ByHandleFileInformation
	ptr, err := windows.UTF16PtrFromString(windowsLongPath(path))
	if err != nil {
		return windows.InvalidHandle, zero, err
	}
	h, err := windows.CreateFile(ptr, access, winShareRW, nil, disposition, winNoRep, 0)
	if err != nil {
		return windows.InvalidHandle, zero, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return windows.InvalidHandle, zero, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(h)
		return windows.InvalidHandle, zero, fmt.Errorf("%w: reparse point rejected: %s", ErrUnsafeSocketDir, path)
	}
	return h, info, nil
}

func AcquireExclusiveLock(lockPath string) (*InstanceLock, error) {
	const rw = windows.GENERIC_READ | windows.GENERIC_WRITE
	h, info, err := openNoReparseWin(lockPath, rw, windows.CREATE_NEW)
	if errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		h, info, err = openNoReparseWin(lockPath, rw, windows.OPEN_EXISTING)
	}
	if err != nil {
		return nil, fmt.Errorf("open instance lock: %w", err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("instance lock is a directory: %s", lockPath)
	}
	var ov windows.Overlapped
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ov); err != nil {
		_ = windows.CloseHandle(h)
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("lock instance file: %w", err)
	}
	if err := applyPrivateUserACL(lockPath, false); err != nil {
		_ = windows.UnlockFileEx(h, 0, 1, 0, &ov)
		_ = windows.CloseHandle(h)
		return nil, err
	}
	return &InstanceLock{file: os.NewFile(uintptr(h), lockPath)}, nil
}

func chmodSocket(sockPath string) error       { return applyPrivateUserACL(sockPath, false) }
func hardenPrivateFile(filePath string) error { return applyPrivateUserACL(filePath, false) }

func checkDirNoReparseWin(dir string) error {
	h, info, err := openNoReparseWin(dir, 0, windows.OPEN_EXISTING)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrUnsafeSocketDir, dir, err)
	}
	_ = windows.CloseHandle(h)
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%w: %s is not a directory", ErrUnsafeSocketDir, dir)
	}
	return nil
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := checkDirNoReparseWin(dir); err != nil {
		return err
	}
	if err := applyPrivateUserACL(dir, true); err != nil {
		return err
	}
	return verifyPrivateUserACL(dir)
}

func validateSocketDir(dir string) error {
	if err := checkDirNoReparseWin(dir); err != nil {
		return err
	}
	return verifyPrivateUserACL(dir)
}
