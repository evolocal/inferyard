package provisioning

import "strings"

var droppedInstallGitEnvKeys = map[string]bool{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_ASKPASS":                      true,
	"GIT_CEILING_DIRECTORIES":          true,
	"GIT_COMMON_DIR":                   true,
	"GIT_CONFIG":                       true,
	"GIT_DIR":                          true,
	"GIT_EXEC_PATH":                    true,
	"GIT_INDEX_FILE":                   true,
	"GIT_NAMESPACE":                    true,
	"GIT_OBJECT_DIRECTORY":             true,
	"GIT_PREFIX":                       true,
	"GIT_PROXY_COMMAND":                true,
	"GIT_SSH":                          true,
	"GIT_SSH_COMMAND":                  true,
	"GIT_SUPER_PREFIX":                 true,
	"GIT_TEMPLATE_DIR":                 true,
	"GIT_TERMINAL_PROMPT":              true,
	"GIT_WORK_TREE":                    true,
	"SSH_ASKPASS":                      true,
	"SSH_ASKPASS_REQUIRE":              true,
}

func isDroppedInstallGitEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if strings.HasPrefix(upper, "GIT_CONFIG_") {
		return true
	}
	return droppedInstallGitEnvKeys[upper]
}

// SanitizeInstallGitEnv strips ambient session/repository Git overrides
// (such as GIT_EXEC_PATH, GIT_CONFIG_*, GIT_ASKPASS, GIT_DIR) and resets
// credential.helper to empty for non-interactive uv/pip package fetches,
// while preserving system/user gitconfig TLS CA trust (http.sslCAInfo),
// GIT_SSL_*, and configured proxy settings.
func SanitizeInstallGitEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+4)
	for _, entry := range environ {
		if k, _, ok := strings.Cut(entry, "="); ok && isDroppedInstallGitEnvKey(k) {
			continue
		}
		out = append(out, entry)
	}
	return append(out,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0=",
	)
}
