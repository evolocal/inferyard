package config

import (
	"math"
	"regexp"
	"strings"
)

const (
	MaxTuningChangedArgs          = 16
	MaxTuningChangedEnv           = 8
	MaxTuningChangedRequestParams = 8
	MaxTuningSpeedTPS             = 100000.0
)

var (
	TuningArgFlagRe      = regexp.MustCompile(`^--?[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	TuningEnvKeyRe       = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	TuningRequestParamRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

	tuningSecretWords = []string{
		"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD",
		"AUTH", "CREDENTIAL", "COOKIE", "PRIVATE", "BEARER",
	}
	tuningBlockedLoaderEnv = map[string]bool{
		"DYLD_INSERT_LIBRARIES": true, "DYLD_LIBRARY_PATH": true, "DYLD_FRAMEWORK_PATH": true,
		"LD_PRELOAD": true, "PYTHONINSPECT": true, "PYTHONSTARTUP": true,
	}
	tuningForbiddenArgFlagsLower = map[string]bool{
		// Credential flags.
		"--api-key": true, "--api_key": true, "--api-key-file": true, "-k": true,
		"--password": true, "--passwd": true, "--secret": true, "--token": true,
		"--auth-token": true, "--access-token": true, "--bearer-token": true,
		"-hft": true, "--hf-token": true, "--hf_token": true,
		"--openai-api-key": true, "--client-secret": true,
		// Forbidden startup flags (port / host / context).
		"--port": true, "-p": true, "--host": true,
		"-c": true, "--ctx-size": true, "--context-length": true, "--max-model-len": true,
	}
)

// HasEmbeddedURLCredentials reports whether s contains a URL authority carrying userinfo (`user@host`).
func HasEmbeddedURLCredentials(s string) bool {
	return hasEmbeddedURLCredentials(s)
}

// IsValidTuningSpeedTPS reports whether v is a finite positive decode/output speed within (0, 100000].
func IsValidTuningSpeedTPS(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 && v <= MaxTuningSpeedTPS
}

// IsSecretTuningKey reports whether a flag/env/param identifier matches blocked loader keys or sensitive words.
func IsSecretTuningKey(key string) bool {
	up := strings.ToUpper(strings.TrimSpace(key))
	if up == "" || tuningBlockedLoaderEnv[up] || strings.HasPrefix(up, "DYLD_") {
		return true
	}
	for _, w := range tuningSecretWords {
		if strings.Contains(up, w) {
			return true
		}
	}
	return false
}

// IsValidTuningChangedArg reports whether raw is a safe, standalone CLI flag name (without value).
func IsValidTuningChangedArg(raw string) bool {
	flag := strings.TrimSpace(raw)
	if !TuningArgFlagRe.MatchString(flag) {
		return false
	}
	if flag == "-H" || tuningForbiddenArgFlagsLower[strings.ToLower(flag)] {
		return false
	}
	return !IsSecretTuningKey(flag)
}

// IsValidTuningChangedEnv reports whether raw is a safe non-secret environment variable key.
func IsValidTuningChangedEnv(raw string) bool {
	k := strings.TrimSpace(raw)
	return TuningEnvKeyRe.MatchString(k) && !IsSecretTuningKey(k)
}

// IsValidTuningChangedRequestParam reports whether raw is a safe non-secret per-request parameter key.
func IsValidTuningChangedRequestParam(raw string) bool {
	k := strings.TrimSpace(raw)
	return TuningRequestParamRe.MatchString(k) && !IsSecretTuningKey(k)
}

// SanitizeTuningChangedArgs deduplicates and filters flag names, preserving input order up to 16 entries.
func SanitizeTuningChangedArgs(in []string) []string {
	return sanitizeTuningKeySlice(in, MaxTuningChangedArgs, IsValidTuningChangedArg)
}

// SanitizeTuningChangedEnv deduplicates and filters env keys, preserving input order up to 8 entries.
func SanitizeTuningChangedEnv(in []string) []string {
	return sanitizeTuningKeySlice(in, MaxTuningChangedEnv, IsValidTuningChangedEnv)
}

// SanitizeTuningChangedRequestParams deduplicates and filters request parameter keys, preserving input order up to 8 entries.
func SanitizeTuningChangedRequestParams(in []string) []string {
	return sanitizeTuningKeySlice(in, MaxTuningChangedRequestParams, IsValidTuningChangedRequestParam)
}

func sanitizeTuningKeySlice(in []string, maxItems int, valid func(string) bool) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, min(len(in), maxItems))
	out := make([]string, 0, min(len(in), maxItems))
	for _, raw := range in {
		if len(out) >= maxItems {
			break
		}
		item := strings.TrimSpace(raw)
		if !valid(item) {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
