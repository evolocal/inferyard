//go:build windows

package localnode

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func assertWindowsProtectedUserDACL(t *testing.T, path string, wantSID string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatalf("sd.Control(%s): %v", path, err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("%s DACL is not protected (control=0x%x)", path, ctrl)
	}
	sddl := sd.String()
	if !strings.Contains(sddl, "D:P") {
		t.Fatalf("%s SDDL missing D:P: %s", path, sddl)
	}
	if !strings.Contains(sddl, wantSID) {
		t.Fatalf("%s SDDL missing current user SID %s: %s", path, wantSID, sddl)
	}
	if strings.Contains(sddl, ";WD)") || strings.Contains(sddl, ";AU)") || strings.Contains(sddl, ";BU)") {
		t.Fatalf("%s SDDL unexpectedly grants broad user access: %s", path, sddl)
	}
}

func TestWindowsPrivateUserACLAppliedToStateDirLockDBAndSocket(t *testing.T) {
	wantSID, err := currentUserSIDString()
	if err != nil {
		t.Fatalf("currentUserSIDString: %v", err)
	}
	stateDir := filepath.Join(testStateDir(t), "node-priv")
	d, err := Start(Config{StateDir: stateDir, Version: "1.0.0"})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = d.Close() }()

	assertWindowsProtectedUserDACL(t, stateDir, wantSID)
	assertWindowsProtectedUserDACL(t, filepath.Join(stateDir, DefaultLockName), wantSID)
	assertWindowsProtectedUserDACL(t, filepath.Join(stateDir, DefaultDBName), wantSID)
	assertWindowsProtectedUserDACL(t, d.SocketPath(), wantSID)
}
