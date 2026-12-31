package supervisor

import (
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

var ErrCredentialArgumentForbidden = errors.New("credential_argument_forbidden")

type EnvOptions struct {
	Base               []string
	Overrides          map[string]string
	ExtraPairs         []string
	Family             string
	LANAccess          bool
	SkipLongTmpRewrite bool
	ApplyFastStart     bool
}

var (
	forbiddenCredentialPrefixes = append([]string(nil), redaction.CredentialValuePrefixes...)
	forbiddenSecretFlags = map[string]bool{
		"--api-key":        true,
		"--api-key-file":   true,
		"--openai-api-key": true,
		"--password":       true,
		"--passwd":         true,
		"--secret":         true,
		"--client-secret":  true,
		"--token":          true,
		"--auth-token":     true,
		"--access-token":   true,
		"--hf-token":       true,
		"--hf_token":       true,
		"-hft":             true,
		"-k":               true,
	}
	credentialHeaderRe = regexp.MustCompile(`(?i)(?:^|[\s"'=;,])(?:(?:proxy-)?authorization|x-api-key|apikey)[ \t]*:`)
)

func SanitizeProcessEnv(opts EnvOptions) []string {
	base := opts.Base
	if base == nil {
		base = os.Environ()
	}
	environment := make(map[string]string, len(base)+len(opts.Overrides)+len(opts.ExtraPairs)+4)
	applyScrubbedEnvPairs(environment, base, false)

	if runtime.GOOS != "windows" && !opts.SkipLongTmpRewrite && len(environment["TMPDIR"]) > 60 {
		if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
			environment["TMPDIR"] = "/tmp"
		}
	}

	for key, value := range opts.Overrides {
		if !isSafeEnvKeyValue(key, value) {
			continue
		}
		if proctree.IsBlockedEnv(key, value) {
			delete(environment, key)
			continue
		}
		environment[key] = value
	}
	applyScrubbedEnvPairs(environment, opts.ExtraPairs, true)

	family := strings.TrimSpace(opts.Family)
	if caps, ok := engine.CapabilitiesOf(family); ok && caps.RequiresLoopbackHostIP && !opts.LANAccess {
		injectVLLMLoopbackIPC(environment)
	}
	if opts.ApplyFastStart && family != "" {
		environment = applyFastStartEnvDefaults(family, environment)
	}

	keys := make([]string, 0, len(environment))
	for key, value := range environment {
		if isSafeEnvKeyValue(key, value) && !proctree.IsBlockedEnv(key, value) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+environment[key])
	}
	return out
}

func applyFastStartEnvDefaults(family string, env map[string]string) map[string]string {
	drv, ok := engine.Lookup(family)
	if !ok {
		return env
	}
	hook, ok := engine.As[engine.EnvHookProvider](drv)
	if !ok {
		return env
	}
	defaults := hook.DefaultLaunchEnv()
	if len(defaults) == 0 {
		return env
	}
	if env == nil {
		env = make(map[string]string, len(defaults))
	}
	ci := runtime.GOOS == "windows"
	for k, v := range defaults {
		matchedKey, hasVal := "", false
		for ek, ev := range env {
			if (ci && strings.EqualFold(ek, k)) || (!ci && ek == k) {
				matchedKey = ek
				if strings.TrimSpace(ev) != "" {
					hasVal = true
					break
				}
			}
		}
		if !hasVal {
			if matchedKey != "" {
				env[matchedKey] = v
			} else {
				env[k] = v
			}
		}
	}
	return env
}

func injectVLLMLoopbackIPC(environment map[string]string) {
	if strings.TrimSpace(environment["VLLM_HOST_IP"]) == "" {
		environment["VLLM_HOST_IP"] = "127.0.0.1"
	}
	if strings.TrimSpace(environment["GLOO_SOCKET_IFNAME"]) == "" {
		for _, name := range []string{"lo0", "lo"} {
			if iface, err := net.InterfaceByName(name); err == nil && iface.Flags&net.FlagLoopback != 0 {
				environment["GLOO_SOCKET_IFNAME"] = name
				break
			}
		}
	}
}

func applyScrubbedEnvPairs(dst map[string]string, pairs []string, deleteBlocked bool) {
	for _, pair := range pairs {
		key, value, ok := parseSafeEnvPair(pair)
		if !ok {
			continue
		}
		if proctree.IsBlockedEnv(key, value) {
			if deleteBlocked {
				delete(dst, key)
			}
			continue
		}
		dst[key] = value
	}
}

func isSafeEnvKeyValue(key, value string) bool {
	return key != "" && !strings.ContainsRune(key, '=') && !strings.ContainsRune(key, 0) && !strings.ContainsRune(value, 0)
}

func parseSafeEnvPair(pair string) (string, string, bool) {
	key, value, ok := strings.Cut(pair, "=")
	if !ok || !isSafeEnvKeyValue(key, value) {
		return "", "", false
	}
	return key, value, true
}

func ValidateCommandCredentials(cmd string, args []string) error {
	if proctree.HasEmbeddedURLCredentials(cmd) || redaction.HasCredentialValue(cmd) || credentialHeaderRe.MatchString(cmd) {
		return fmt.Errorf("%w: credential value in command", ErrCredentialArgumentForbidden)
	}
	prevIsEnv := false
	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		lower := strings.ToLower(trimmed)
		option, _, hasEq := strings.Cut(lower, "=")
		_, rawAfterEq, _ := strings.Cut(trimmed, "=")
		if forbiddenSecretFlags[option] {
			return fmt.Errorf("%w: forbidden argument %q", ErrCredentialArgumentForbidden, option)
		}
		if !hasEq && ((strings.HasPrefix(option, "-hft") && len(option) > 4) ||
			(strings.HasPrefix(option, "-k") && !strings.HasPrefix(option, "--") && len(option) > 2)) {
			return fmt.Errorf("%w: forbidden argument %q", ErrCredentialArgumentForbidden, option)
		}
		if (option == "--env" || option == "-e") && hasEq {
			if k, v, ok := strings.Cut(rawAfterEq, "="); ok && proctree.IsBlockedEnv(k, v) {
				return fmt.Errorf("%w: credential value in arguments", ErrCredentialArgumentForbidden)
			}
		}
		if prevIsEnv {
			if k, v, ok := strings.Cut(trimmed, "="); ok && proctree.IsBlockedEnv(k, v) {
				return fmt.Errorf("%w: credential value in arguments", ErrCredentialArgumentForbidden)
			}
		}
		if redaction.HasCredentialValue(arg) || credentialHeaderRe.MatchString(arg) || proctree.HasEmbeddedURLCredentials(arg) {
			return fmt.Errorf("%w: credential value in arguments", ErrCredentialArgumentForbidden)
		}
		prevIsEnv = !hasEq && (option == "--env" || option == "-e")
	}
	return nil
}
