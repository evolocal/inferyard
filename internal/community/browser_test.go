package community

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateBrowserURL(t *testing.T) {
	if got, err := validateBrowserURL("  https://example.com/auth?a=1&b=2  "); err != nil || got != "https://example.com/auth?a=1&b=2" {
		t.Fatalf("valid URL failed: got=%q err=%v", got, err)
	}
	for _, bad := range []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"https:///missing-host",
		"https://example.com/a\nb",
		"https://example.com/a\rb",
		"https://example.com/a\x00b",
	} {
		if _, err := validateBrowserURL(bad); err == nil {
			t.Errorf("validateBrowserURL(%q) expected error, got nil", bad)
		}
	}
}

func TestBuildBrowserCommandsWindowsAvoidsCmdInjection(t *testing.T) {
	evilURL := `https://example.com/cb?a=1&b=$(whoami)|calc"'%PATH%`
	cmds := buildBrowserCommands("windows", evilURL)
	if len(cmds) != 2 {
		t.Fatalf("expected 2 Windows browser commands, got %d", len(cmds))
	}
	for i, cmd := range cmds {
		base := strings.ToLower(filepath.Base(cmd.Path))
		if base == "cmd" || base == "cmd.exe" {
			t.Fatalf("command %d must not invoke cmd.exe: %v", i, cmd.Args)
		}
	}
	if cmds[0].Args[0] != "rundll32" || cmds[0].Args[1] != "url.dll,FileProtocolHandler" || cmds[0].Args[2] != evilURL {
		t.Fatalf("unexpected primary Windows command: %v", cmds[0].Args)
	}
	ps := cmds[1]
	psBase := strings.ToLower(filepath.Base(ps.Path))
	if psBase != "powershell" && psBase != "powershell.exe" {
		t.Fatalf("expected powershell fallback, got path=%q args=%v", ps.Path, ps.Args)
	}
	for _, arg := range ps.Args {
		if strings.Contains(arg, evilURL) || strings.Contains(arg, "whoami") {
			t.Fatalf("URL must not be interpolated into PowerShell args: %v", ps.Args)
		}
	}
	wantEnv := "INFERYARD_OPEN_URL=" + evilURL
	found := false
	for _, entry := range ps.Env {
		if entry == wantEnv {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %q in PowerShell command env", wantEnv)
	}
}
