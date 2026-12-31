//go:build windows

package localnode

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func readSDDL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}
	return sd.String()
}

func TestWindowsPrivateUserACLAppliedToStateDirLockDBAndSocket(t *testing.T) {
	stateDir := filepath.Join(testStateDir(t), "node-priv")
	d, err := Start(Config{StateDir: stateDir, Version: "1.0.0"})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = d.Close() }()

	for _, target := range []string{
		stateDir,
		filepath.Join(stateDir, DefaultLockName),
		filepath.Join(stateDir, DefaultDBName),
		d.SocketPath(),
	} {
		if err := verifyPrivateUserACL(target); err != nil {
			t.Fatalf("verifyPrivateUserACL(%s) failed: %v (sddl=%s)", target, err, readSDDL(t, target))
		}
	}
}

func TestWindowsExternalSocketDirRejectedWithoutMutatingACL(t *testing.T) {
	stateDir := filepath.Join(testStateDir(t), "node-state")
	extDir := filepath.Join(testStateDir(t), "external-shared")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	beforeSDDL := readSDDL(t, extDir)

	if d, err := Start(Config{
		StateDir:   stateDir,
		SocketPath: filepath.Join(extDir, DefaultSocketName),
		Version:    "1.0.0",
	}); !errors.Is(err, ErrUnsafeSocketDir) {
		if d != nil {
			_ = d.Close()
		}
		t.Fatalf("expected ErrUnsafeSocketDir for non-private external dir, got %v (sddl=%s)", err, readSDDL(t, extDir))
	}

	afterSDDL := readSDDL(t, extDir)
	if afterSDDL != beforeSDDL {
		t.Fatalf("validateSocketDir mutated external directory ACL: before=%s after=%s", beforeSDDL, afterSDDL)
	}
}
