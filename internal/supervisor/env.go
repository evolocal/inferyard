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
	"runtime"
	"sort"
	"strings"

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

var forbiddenCredentialPrefixes = []string{
	"sk-",
	"hf_",
	"ghp_",
	"gho_",
	"ghu_",
	"ghs_",
	"ghr_",
}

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
	if strings.EqualFold(family, "vllm") && !opts.LANAccess {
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
// flags, known token prefixes, or embedded URL userinfo credentials.
func ValidateCommandCredentials(cmd string, args []string) error {
	if proctree.HasEmbeddedURLCredentials(cmd) {
		return fmt.Errorf("%w: credential value in command", ErrCredentialArgumentForbidden)
	}
	for _, arg := range args {
		option, val, _ := strings.Cut(strings.ToLower(strings.TrimSpace(arg)), "=")
		switch option {
		case "--api-key", "--api-key-file", "--password", "--token", "-hft", "--hf-token":
			return fmt.Errorf("%w: forbidden argument %q", ErrCredentialArgumentForbidden, option)
		}
		if hasCredentialPrefix(option) || hasCredentialPrefix(val) || proctree.HasEmbeddedURLCredentials(arg) {
			return fmt.Errorf("%w: credential value in arguments", ErrCredentialArgumentForbidden)
		}
	}
	return nil
}

func hasCredentialPrefix(s string) bool {
	for _, prefix := range forbiddenCredentialPrefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
