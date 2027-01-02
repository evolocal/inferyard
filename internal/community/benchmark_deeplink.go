package community

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type DeepLinkBenchmarkTarget struct {
	ArtifactID     string
	Title          string
	Engine         string
	Suite          string
	ReasoningMode  string
	ContextSize    int64
	MemoryOverride bool
}

var (
	benchmarkArtifactIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,159}$`)
	benchmarkSuiteRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	benchmarkEngineRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

func ParseBenchmarkDeepLink(rawURL string) (DeepLinkBenchmarkTarget, error) {
	trimmedRaw := strings.TrimSpace(rawURL)
	if trimmedRaw == "" || hasControlRunes(trimmedRaw) {
		return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_url")
	}
	u, err := url.Parse(trimmedRaw)
	if err != nil {
		return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_url")
	}
	if !strings.EqualFold(u.Scheme, "inferyard") {
		return DeepLinkBenchmarkTarget{}, errors.New("unsupported_deeplink_scheme")
	}
	action := strings.ToLower(strings.Trim(strings.TrimSpace(u.Host)+strings.TrimSpace(u.Path), "/"))
	if action != "benchmark" {
		return DeepLinkBenchmarkTarget{}, errors.New("unsupported_deeplink_action")
	}
	q := u.Query()
	for k, vals := range q {
		if hasControlRunes(k) || isSecretLaunchKey(k) {
			return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_param")
		}
		for _, v := range vals {
			if hasControlRunes(v) || isLaunchCredentialToken(v) {
				return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_param")
			}
		}
	}
	artifactID := strings.TrimSpace(q.Get("artifact_id"))
	if artifactID == "" || strings.Contains(artifactID, "..") || !benchmarkArtifactIDRe.MatchString(artifactID) || isLaunchCredentialToken(artifactID) {
		return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_artifact_id")
	}
	title := strings.TrimSpace(q.Get("title"))
	eng := strings.ToLower(strings.TrimSpace(q.Get("engine")))
	if eng != "" && !benchmarkEngineRe.MatchString(eng) {
		return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_engine")
	}
	suite := strings.TrimSpace(q.Get("suite"))
	if suite != "" && !benchmarkSuiteRe.MatchString(suite) {
		return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_suite")
	}
	reasoningMode := strings.ToLower(strings.TrimSpace(q.Get("reasoning_mode")))
	if reasoningMode != "" && reasoningMode != "on" && reasoningMode != "off" {
		return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_reasoning_mode")
	}
	var ctxSize int64
	if rawCtx := strings.TrimSpace(q.Get("context_size")); rawCtx != "" {
		n, err := strconv.ParseInt(rawCtx, 10, 64)
		if err != nil || n < 1 || n > 10_000_000 {
			return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_context_size")
		}
		ctxSize = n
	}
	memOverride := false
	if rawMem := strings.TrimSpace(q.Get("memory_override")); rawMem != "" {
		switch strings.ToLower(rawMem) {
		case "1", "true":
			memOverride = true
		case "0", "false":
			memOverride = false
		default:
			return DeepLinkBenchmarkTarget{}, errors.New("invalid_deeplink_memory_override")
		}
	}
	return DeepLinkBenchmarkTarget{
		ArtifactID:     artifactID,
		Title:          truncateRunes(title, 160),
		Engine:         eng,
		Suite:          suite,
		ReasoningMode:  reasoningMode,
		ContextSize:    ctxSize,
		MemoryOverride: memOverride,
	}, nil
}

func FormatBenchmarkDeepLink(t DeepLinkBenchmarkTarget) string {
	q := url.Values{}
	if id := strings.TrimSpace(t.ArtifactID); id != "" {
		q.Set("artifact_id", id)
	}
	if title := strings.TrimSpace(t.Title); title != "" {
		q.Set("title", title)
	}
	if eng := strings.ToLower(strings.TrimSpace(t.Engine)); eng != "" {
		q.Set("engine", eng)
	}
	if suite := strings.ToLower(strings.TrimSpace(t.Suite)); suite != "" {
		q.Set("suite", suite)
	}
	if mode := strings.ToLower(strings.TrimSpace(t.ReasoningMode)); mode == "on" || mode == "off" {
		q.Set("reasoning_mode", mode)
	}
	if t.ContextSize > 0 {
		q.Set("context_size", strconv.FormatInt(t.ContextSize, 10))
	}
	if t.MemoryOverride {
		q.Set("memory_override", "1")
	}
	return "inferyard://benchmark?" + q.Encode()
}
