package provisioning

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSanitizeInstallGitEnvStripsAmbientOverridesAndPreservesTLS(t *testing.T) {
	base := []string{
		"PATH=/usr/bin:/bin",
		"HTTPS_PROXY=http://127.0.0.1:7890",
		"GIT_SSL_CAINFO=/etc/ssl/custom-ca.pem",
		"GIT_SSL_CAPATH=/etc/ssl/certs",
		"GIT_EXEC_PATH=/tmp/broken-session-helper",
		"git_config_parameters='credential.helper=/tmp/dead-helper'",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=/tmp/dead-helper",
		"GIT_CONFIG_KEY_1=url.ssh://git@github.com/.insteadOf",
		"GIT_CONFIG_VALUE_1=https://github.com/",
		"GIT_CONFIG_GLOBAL=/tmp/session-gitconfig",
		"GIT_CONFIG_SYSTEM=/tmp/system-gitconfig",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG=/tmp/legacy-gitconfig",
		"GIT_ASKPASS=/tmp/askpass.sh",
		"SSH_ASKPASS=/tmp/ssh-askpass.sh",
		"GIT_SSH_COMMAND=ssh -i /tmp/key",
		"GIT_DIR=/tmp/repo/.git",
		"GIT_WORK_TREE=/tmp/repo",
		"GIT_TERMINAL_PROMPT=1",
	}

	got := SanitizeInstallGitEnv(base)

	for _, want := range []string{
		"PATH=/usr/bin:/bin",
		"HTTPS_PROXY=http://127.0.0.1:7890",
		"GIT_SSL_CAINFO=/etc/ssl/custom-ca.pem",
		"GIT_SSL_CAPATH=/etc/ssl/certs",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=",
	} {
		if !slices.Contains(got, want) {
			t.Fatalf("expected %q in sanitized env, got %v", want, got)
		}
	}

	for _, entry := range got {
		k, v, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(k)
		switch upper {
		case "GIT_EXEC_PATH", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_GLOBAL",
			"GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM",
			"GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1", "GIT_ASKPASS", "SSH_ASKPASS",
			"GIT_SSH_COMMAND", "GIT_DIR", "GIT_WORK_TREE":
			t.Fatalf("ambient git override %q leaked into sanitized env", entry)
		case "GIT_CONFIG_VALUE_0":
			if v != "" {
				t.Fatalf("expected empty credential.helper value, got %q", entry)
			}
		}
	}
}

func TestSanitizeInstallGitEnvIsolatesRealGitSubprocessAndPreservesUserCA(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}

	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	if err := os.MkdirAll(fakeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	userCA := filepath.Join(fakeHome, "corp-ca.pem")
	if err := os.WriteFile(userCA, []byte("dummy-ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	userGitCfg := filepath.Join(fakeHome, ".gitconfig")
	userCfgBody := "[http]\n\tsslCAInfo = " + filepath.ToSlash(userCA) + "\n[credential]\n\thelper = /nonexistent/user-helper\n"
	if err := os.WriteFile(userGitCfg, []byte(userCfgBody), 0o600); err != nil {
		t.Fatal(err)
	}

	poisonCfg := filepath.Join(tmp, "poison.gitconfig")
	poisonBody := "[credential]\n\thelper = /nonexistent/session-helper\n[url \"ssh://git@github.com/\"]\n\tinsteadOf = https://github.com/\n"
	if err := os.WriteFile(poisonCfg, []byte(poisonBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Build base env pointing HOME/USERPROFILE/XDG_CONFIG_HOME to fakeHome.
	baseEnv := make([]string, 0, len(os.Environ())+10)
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(k) {
		case "HOME", "USERPROFILE", "XDG_CONFIG_HOME":
			continue
		}
		baseEnv = append(baseEnv, entry)
	}
	poisonedEnv := append(baseEnv,
		"HOME="+fakeHome,
		"USERPROFILE="+fakeHome,
		"XDG_CONFIG_HOME="+filepath.Join(fakeHome, ".config"),
		"GIT_EXEC_PATH="+filepath.Join(tmp, "fake-exec-path"),
		"GIT_CONFIG_GLOBAL="+poisonCfg,
		"GIT_CONFIG_PARAMETERS='http.extraHeader=X-Poison: 1'",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=/nonexistent/env-helper",
		"GIT_ASKPASS=/nonexistent/askpass",
	)
	sanitized := SanitizeInstallGitEnv(poisonedEnv)

	listCmd := exec.Command(gitBin, "config", "--list", "--show-origin")
	listCmd.Dir = tmp
	listCmd.Env = sanitized
	out, err := listCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real git config --list failed: %v\noutput:\n%s", err, string(out))
	}
	lowerText := strings.ToLower(string(out))
	for _, forbidden := range []string{"session-helper", "env-helper", "x-poison", "insteadof"} {
		if strings.Contains(lowerText, forbidden) {
			t.Fatalf("poisoned git config token %q leaked into subprocess:\n%s", forbidden, string(out))
		}
	}

	// User gitconfig http.sslCAInfo must remain intact.
	caCmd := exec.Command(gitBin, "config", "--get", "http.sslCAInfo")
	caCmd.Dir = tmp
	caCmd.Env = sanitized
	caOut, err := caCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("expected user http.sslCAInfo to be preserved, got err=%v out=%q", err, string(caOut))
	}
	if gotCA := strings.TrimSpace(string(caOut)); gotCA != filepath.ToSlash(userCA) {
		t.Fatalf("http.sslCAInfo = %q, want %q", gotCA, filepath.ToSlash(userCA))
	}

	// Final credential.helper entry must be empty to reset any earlier helpers.
	credCmd := exec.Command(gitBin, "config", "--get-all", "credential.helper")
	credCmd.Dir = tmp
	credCmd.Env = sanitized
	credOut, err := credCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git config --get-all credential.helper failed: %v out=%q", err, string(credOut))
	}
	lines := strings.Split(strings.TrimSuffix(string(credOut), "\n"), "\n")
	if len(lines) == 0 || lines[len(lines)-1] != "" {
		t.Fatalf("expected credential.helper list to end with empty reset entry, got %q", string(credOut))
	}
}
