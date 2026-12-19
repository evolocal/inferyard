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
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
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
		case "GIT_EXEC_PATH", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_SYSTEM",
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

func TestSanitizeInstallGitEnvIsolatesRealGitSubprocess(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}

	tmp := t.TempDir()
	poisonCfg := filepath.Join(tmp, "poison.gitconfig")
	cfgBody := "[credential]\n\thelper = /nonexistent/session-helper\n[url \"ssh://git@github.com/\"]\n\tinsteadOf = https://github.com/\n"
	if err := os.WriteFile(poisonCfg, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}

	poisonedEnv := append(os.Environ(),
		"GIT_EXEC_PATH="+filepath.Join(tmp, "fake-exec-path"),
		"GIT_CONFIG_GLOBAL="+poisonCfg,
		"GIT_CONFIG_PARAMETERS='http.extraHeader=X-Poison: 1'",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=/nonexistent/env-helper",
		"GIT_ASKPASS=/nonexistent/askpass",
	)

	cmd := exec.Command(gitBin, "config", "--list", "--show-origin")
	cmd.Dir = tmp
	cmd.Env = SanitizeInstallGitEnv(poisonedEnv)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real git config with sanitized env failed: %v\noutput:\n%s", err, string(out))
	}
	text := string(out)
	if strings.Contains(text, "session-helper") || strings.Contains(text, "env-helper") || strings.Contains(text, "X-Poison") || strings.Contains(text, "insteadOf") {
		t.Fatalf("poisoned git config leaked into subprocess:\n%s", text)
	}
	if !strings.Contains(text, "credential.helper=") {
		t.Fatalf("expected explicit empty credential.helper in git config output:\n%s", text)
	}
}
