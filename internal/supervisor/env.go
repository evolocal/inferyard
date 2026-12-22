// Package supervisor provides shared, headless engine supervision primitives
// for Studio core, localnode, remotenode, and matrix: child environment
// sanitization, credential argument validation, HTTP health probing, Strata
// model unloading, and cross-platform process-tree RSS + NVML VRAM sampling.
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
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor/proctree"
)

// ErrCredentialArgumentForbidden indicates a service launch attempted to pass
// plaintext secrets or embedded URL credentials via command-line arguments.
var ErrCredentialArgumentForbidden = errors.New("credential_argument_forbidden")

// EnvOptions configures SanitizeProcessEnv for launching a local engine process.
type EnvOptions struct {
	// Base is the inherited environment slice; nil defaults to os.Environ().
	Base []string
	// Overrides holds explicit key/value pairs (for example from a serve plan).
	Overrides map[string]string
	// ExtraPairs holds explicit KEY=VALUE pairs (for example from RPC params).
	ExtraPairs []string
	// Family is the engine family used for fast-start defaults and vLLM loopback IPC.
	Family string
	// LANAccess disables vLLM loopback-only IPC defaults when true.
	LANAccess bool
	// SkipLongTmpRewrite disables clamping >60-byte TMPDIR values to /tmp on Unix.
	SkipLongTmpRewrite bool
	// ApplyFastStart applies preparation.ApplyFastStartEnvDefaults for Family.
	ApplyFastStart bool
}

var (
	forbiddenCredentialPrefixes = []string{
		"sk-",
		"hf_",
		"ghp_",
		"gho_",
		"ghu_",
		"ghs_",
		"ghr_",
		"github_pat_",
	}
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

// SanitizeProcessEnv constructs a sorted child process environment by stripping
// blocked loader hooks, secrets, tokens, and embedded URL credentials, clamping
// overlong Unix TMPDIR values, injecting loopback vLLM IPC defaults when
// LANAccess is false, and optionally applying engine fast-start env defaults.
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
		environment = preparation.ApplyFastStartEnvDefaults(family, environment)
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

// ValidateCommandCredentials rejects commands or arguments carrying secret
// flags, known token prefixes, credential headers, or embedded URL userinfo credentials.
func ValidateCommandCredentials(cmd string, args []string) error {
	if proctree.HasEmbeddedURLCredentials(cmd) || hasCredentialToken(strings.ToLower(cmd)) || credentialHeaderRe.MatchString(cmd) {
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
		if hasCredentialToken(lower) || credentialHeaderRe.MatchString(arg) || proctree.HasEmbeddedURLCredentials(arg) {
			return fmt.Errorf("%w: credential value in arguments", ErrCredentialArgumentForbidden)
		}
		prevIsEnv = !hasEq && (option == "--env" || option == "-e")
	}
	return nil
}

func hasCredentialToken(lower string) bool {
	tokens := strings.FieldsFunc(lower, func(r rune) bool {
		return r == '=' || r == '"' || r == '\'' || r == ',' || r == ';' ||
			r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	for _, tok := range tokens {
		if hasCredentialPrefix(tok) {
			return true
		}
	}
	return false
}

func hasCredentialPrefix(s string) bool {
	for _, prefix := range forbiddenCredentialPrefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
