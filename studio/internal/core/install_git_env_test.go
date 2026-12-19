package core

import (
	"context"
	"os"
	"slices"
	"testing"

	"inferyard/studio/internal/core/sysproxy"
)

func TestManagedEngineInstallAndUpgradeSanitizeGitEnv(t *testing.T) {
	poisoned := []string{
		"PATH=/usr/bin:/bin",
		"GIT_EXEC_PATH=/tmp/session-git-helper",
		"GIT_CONFIG_GLOBAL=/tmp/session.gitconfig",
		"GIT_CONFIG_PARAMETERS='credential.helper=/tmp/session-helper'",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=/tmp/session-helper",
		"GIT_ASKPASS=/tmp/askpass",
		"GIT_SSL_CAINFO=/etc/ssl/corp-ca.pem",
	}

	ctx := sysproxy.WithInstallProxy(context.Background(), "http://127.0.0.1:7890")
	ctx = withInstallDownloadSource(ctx, DownloadSourceHuggingFace)

	cases := []struct {
		name string
		env  []string
	}{
		{name: "installCommand", env: buildInstallCommandEnv(ctx, poisoned)},
		{name: "venvUpgrade", env: buildVenvUpgradeEnv(ctx, poisoned, "", "")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, want := range []string{
				"HTTPS_PROXY=http://127.0.0.1:7890",
				"GIT_SSL_CAINFO=/etc/ssl/corp-ca.pem",
				"GIT_TERMINAL_PROMPT=0",
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_CONFIG_GLOBAL=" + os.DevNull,
				"GIT_CONFIG_COUNT=1",
				"GIT_CONFIG_KEY_0=credential.helper",
				"GIT_CONFIG_VALUE_0=",
			} {
				if !slices.Contains(tc.env, want) {
					t.Fatalf("%s: expected %q in env, got %v", tc.name, want, tc.env)
				}
			}
			for _, bad := range []string{
				"GIT_EXEC_PATH=/tmp/session-git-helper",
				"GIT_CONFIG_GLOBAL=/tmp/session.gitconfig",
				"GIT_CONFIG_PARAMETERS='credential.helper=/tmp/session-helper'",
				"GIT_CONFIG_VALUE_0=/tmp/session-helper",
				"GIT_ASKPASS=/tmp/askpass",
			} {
				if slices.Contains(tc.env, bad) {
					t.Fatalf("%s: unexpected poisoned env entry %q in %v", tc.name, bad, tc.env)
				}
			}
		})
	}
}
