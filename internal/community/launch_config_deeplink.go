package community

import (
	"errors"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/preparation"
)

const deepLinkStringPrefix = "str:"

var (
	deepLinkIntRe   = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)$`)
	deepLinkFloatRe = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)
)

func ParseLaunchDeepLink(rawURL string) (DeepLinkLaunchTarget, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_url")
	}
	if !strings.EqualFold(u.Scheme, "inferyard") {
		return DeepLinkLaunchTarget{}, errors.New("unsupported_deeplink_scheme")
	}
	action := strings.ToLower(strings.Trim(strings.TrimSpace(u.Host)+strings.TrimSpace(u.Path), "/"))
	if action != "launch" {
		return DeepLinkLaunchTarget{}, errors.New("unsupported_deeplink_action")
	}
	q := u.Query()
	artifactID := strings.TrimSpace(q.Get("artifact_id"))
	title := strings.TrimSpace(q.Get("title"))
	if artifactID == "" && title == "" {
		return DeepLinkLaunchTarget{}, errors.New("missing_deeplink_model")
	}
	target := DeepLinkLaunchTarget{
		ArtifactID:     truncateRunes(artifactID, 160),
		Title:          truncateRunes(title, 160),
		Engine:         truncateRunes(strings.ToLower(strings.TrimSpace(q.Get("engine"))), 64),
		Formal:         q.Get("formal") == "1" || strings.EqualFold(q.Get("formal"), "true"),
		MemoryOverride: q.Get("memory_override") == "1" || strings.EqualFold(q.Get("memory_override"), "true"),
	}
	if rawCtx := strings.TrimSpace(q.Get("context_size")); rawCtx != "" {
		n, err := strconv.ParseInt(rawCtx, 10, 64)
		if err != nil || n < 1 || n > 10_000_000 {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_context_size")
		}
		target.ContextSize = n
	}
	if rawGPU := strings.TrimSpace(q.Get("gpu_layers")); rawGPU != "" {
		n, err := strconv.Atoi(rawGPU)
		if err != nil || n < -1 || n > 9999 {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_gpu_layers")
		}
		target.GPULayers = &n
	}
	if rawThreads := strings.TrimSpace(q.Get("threads")); rawThreads != "" {
		n, err := strconv.Atoi(rawThreads)
		if err != nil || n < 1 || n > 4096 {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_threads")
		}
		target.Threads = &n
	}
	if rawArgs := q["arg"]; len(rawArgs) > 0 {
		cleaned, err := preparation.SanitizeExtraArgs(rawArgs)
		if err != nil {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_args")
		}
		for _, tok := range cleaned {
			if isLaunchCredentialToken(tok) {
				return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_args")
			}
		}
		target.ExtraArgs = cleaned
	}
	if err := parseDeepLinkTuningFields(q, &target); err != nil {
		return DeepLinkLaunchTarget{}, err
	}
	return target, nil
}

func parseDeepLinkTuningFields(q url.Values, target *DeepLinkLaunchTarget) error {
	if rawEnvs := q["env"]; len(rawEnvs) > 0 {
		if len(rawEnvs) > MaxLaunchEnvEntries {
			return errors.New("invalid_deeplink_env")
		}
		env := make(map[string]string, len(rawEnvs))
		for _, pair := range rawEnvs {
			k, v, ok := strings.Cut(pair, "=")
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if !ok || !isSafeLaunchEnvPair(k, v) {
				return errors.New("invalid_deeplink_env")
			}
			env[k] = v
		}
		target.Env = env
	}
	if rawReqs := q["req_param"]; len(rawReqs) > 0 {
		if len(rawReqs) > MaxLaunchRequestParams {
			return errors.New("invalid_deeplink_req_params")
		}
		reqs := make(map[string]any, len(rawReqs))
		for _, pair := range rawReqs {
			k, rawV, ok := strings.Cut(pair, "=")
			k = strings.TrimSpace(k)
			if !ok || !launchReqParamKeyRe.MatchString(k) || isSecretLaunchKey(k) {
				return errors.New("invalid_deeplink_req_params")
			}
			val, valid := parseDeepLinkScalar(rawV)
			if !valid {
				return errors.New("invalid_deeplink_req_params")
			}
			reqs[k] = val
		}
		target.RequestParams = reqs
	}
	src := strings.TrimSpace(q.Get("tune_source"))
	cls := strings.ToLower(strings.TrimSpace(q.Get("tune_class")))
	mode := strings.ToLower(strings.TrimSpace(q.Get("tune_mode")))
	if src != "" || cls != "" || mode != "" {
		if !validLaunchTuningSources[src] {
			return errors.New("invalid_deeplink_tuning")
		}
		if cls != "" && !validLaunchAnswerClasses[cls] {
			return errors.New("invalid_deeplink_tuning")
		}
		if mode != "" && !validLaunchTuningModes[mode] {
			return errors.New("invalid_deeplink_tuning")
		}
		target.Tuning = &LaunchTuning{Source: src, AnswerClass: cls, Mode: mode}
	}
	return nil
}

func parseDeepLinkScalar(raw string) (any, bool) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return nil, false
	}
	if strings.HasPrefix(t, deepLinkStringPrefix) {
		return sanitizeLaunchReqValue(strings.TrimPrefix(t, deepLinkStringPrefix))
	}
	switch t {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	if deepLinkIntRe.MatchString(t) {
		if i, err := strconv.ParseInt(t, 10, 64); err == nil {
			return i, true
		}
	}
	if deepLinkFloatRe.MatchString(t) {
		if f, err := strconv.ParseFloat(t, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	}
	return sanitizeLaunchReqValue(t)
}
