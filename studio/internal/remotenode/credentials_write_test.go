package remotenode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/studio/internal/remote"
)

func TestSavePairingNoOverwriteWindowsACLAndRollback(t *testing.T) {
	bundle := makeTestCertBundle(t, true, "127.0.0.1")
	resp := PairingResponse{
		OK:            true,
		Decision:      string(remote.PairingApprove),
		NodeID:        "node-acl-1",
		CACertPEM:     bundle.caPEM,
		ClientCertPEM: bundle.leafPEM,
		ClientKeyPEM:  bundle.leafKeyPEM,
		HubAddrs:      []string{"127.0.0.1:48860"},
	}

	// 1. Windows ACL command generation & SID parsing.
	sid, err := ParseWindowsSIDOutput("\"DESKTOP\\alice\",\"S-1-5-21-100-200-300-1001\"\r\n")
	if err != nil || sid != "S-1-5-21-100-200-300-1001" {
		t.Fatalf("ParseWindowsSIDOutput = (%q, %v)", sid, err)
	}
	if _, err := ParseWindowsSIDOutput("invalid-line"); err == nil {
		t.Fatal("expected error for invalid whoami output")
	}
	dirCmd, err := WindowsACLCommand(`C:\Users\alice\.inferyard\node`, sid, true)
	if err != nil || !slices.Equal(dirCmd, []string{"icacls", `C:\Users\alice\.inferyard\node`, "/inheritance:r", "/grant:r", "*" + sid + ":(OI)(CI)F"}) {
		t.Fatalf("unexpected dir WindowsACLCommand: %#v (err=%v)", dirCmd, err)
	}
	fileCmd, err := WindowsACLCommand(`C:\Users\alice\.inferyard\node\client.key`, sid, false)
	if err != nil || fileCmd[4] != "*"+sid+":F" {
		t.Fatalf("unexpected file WindowsACLCommand: %#v (err=%v)", fileCmd, err)
	}
	if _, err := WindowsACLCommand("C:\\x", "S-1-5\n", false); err == nil {
		t.Fatal("expected newline in SID to be rejected")
	}

	// 2. SavePairing with simulated Windows ACL runner tightens directory ACL BEFORE writing private keys.
	stateDir := filepath.Join(t.TempDir(), "win-acl")
	var calls [][]string
	dirACLApplied := false
	_, err = SavePairing(stateDir, resp, bundle.caSPKIHex, "windows",
		WithACLGOOS("windows"),
		WithACLRunner(func(_ context.Context, argv []string) ([]byte, error) {
			calls = append(calls, slices.Clone(argv))
			if argv[0] == "whoami" {
				return []byte("\"HOST\\u\",\"S-1-5-21-999\"\r\n"), nil
			}
			if argv[0] == "icacls" && strings.HasSuffix(argv[4], ":(OI)(CI)F") {
				dirACLApplied = true
				for _, name := range secretCredentialNames {
					if _, statErr := os.Lstat(filepath.Join(stateDir, name)); !errors.Is(statErr, os.ErrNotExist) {
						t.Errorf("directory icacls must run BEFORE %s is written (statErr=%v)", name, statErr)
					}
				}
			} else if argv[0] == "icacls" && strings.HasSuffix(argv[4], ":F") {
				if !dirACLApplied {
					t.Errorf("file icacls for %s ran before directory icacls", argv[1])
				}
				if _, statErr := os.Lstat(argv[1]); statErr != nil {
					t.Errorf("file icacls target %s must exist on disk: %v", argv[1], statErr)
				}
			}
			return nil, nil
		}),
	)
	if err != nil {
		t.Fatalf("SavePairing(windows simulated): %v", err)
	}
	if len(calls) != 6 || calls[0][0] != "whoami" || calls[1][0] != "icacls" || !strings.HasSuffix(calls[1][4], ":(OI)(CI)F") || !strings.HasSuffix(calls[2][4], ":F") {
		t.Fatalf("unexpected Windows ACL call sequence: %#v", calls)
	}

	// 3. Refuses overwrite when any credential file already exists.
	if _, err := SavePairing(stateDir, resp, bundle.caSPKIHex, "none"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected os.ErrExist on overwrite, got %v", err)
	}

	// 4. Rolls back all 4 files if ACL restriction fails mid-way.
	failDir := filepath.Join(t.TempDir(), "win-acl-fail")
	icaclsCount := 0
	_, err = SavePairing(failDir, resp, bundle.caSPKIHex, "windows",
		WithACLGOOS("windows"),
		WithACLSID("S-1-5-21-999"),
		WithACLRunner(func(_ context.Context, _ []string) ([]byte, error) {
			icaclsCount++
			if icaclsCount == 3 {
				return nil, errors.New("icacls failed")
			}
			return nil, nil
		}),
	)
	if err == nil {
		t.Fatal("expected SavePairing error when icacls fails")
	}
	for _, name := range secretCredentialNames {
		if _, statErr := os.Lstat(filepath.Join(failDir, name)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %s rolled back after ACL failure, statErr=%v", name, statErr)
		}
	}

	// 5. RemoveCredentials deletes files and refuses symlinked credential.
	if err := RemoveCredentials(stateDir); err != nil {
		t.Fatalf("RemoveCredentials: %v", err)
	}
	for _, name := range secretCredentialNames {
		if _, statErr := os.Lstat(filepath.Join(stateDir, name)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %s removed, statErr=%v", name, statErr)
		}
	}
	if runtime.GOOS != "windows" {
		target := filepath.Join(t.TempDir(), "real.key")
		_ = os.WriteFile(target, []byte("secret"), 0o600)
		_ = os.Symlink(target, filepath.Join(stateDir, clientKeyFileName))
		if err := RemoveCredentials(stateDir); err == nil {
			t.Fatal("RemoveCredentials must refuse symlinked credentials")
		}
	}
}
