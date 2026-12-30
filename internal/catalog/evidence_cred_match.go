package catalog

import (
	"strings"

	"inferyard/internal/config"
)

var evCredValuePrefixesLower = []string{
	"sk-",
	"hf_",
	"ghp_",
	"gho_",
	"ghu_",
	"ghs_",
	"ghr_",
	"github_pat_",
	"ms-",
	"sb_publishable_",
	"sb_secret_",
	"tskey-",
}

func evHasCredValuePrefix(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "AKIA") || strings.HasPrefix(s, "eyJ") {
		return true
	}
	low := strings.ToLower(s)
	for _, prefix := range evCredValuePrefixesLower {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func evIsSecretLaunchKey(key string) bool {
	up := strings.ToUpper(strings.TrimSpace(key))
	if up == "" || strings.HasPrefix(up, "DYLD_") {
		return true
	}
	sanitized := strings.ReplaceAll(up, "TOKENIZER", "")
	if sanitized == "" {
		return false
	}
	return config.IsSecretTuningKey(sanitized)
}

func evIsValidChangedArg(raw string) bool {
	flag := strings.TrimSpace(raw)
	if !config.TuningArgFlagRe.MatchString(flag) || evIsPortOrHostFlag(flag) {
		return false
	}
	if evIsSecretLaunchKey(flag) {
		return false
	}
	return config.IsValidTuningChangedArg(flag) || strings.Contains(strings.ToUpper(flag), "TOKENIZER")
}

func evIsValidChangedEnv(raw string) bool {
	k := strings.TrimSpace(raw)
	return config.TuningEnvKeyRe.MatchString(k) && !evIsSecretLaunchKey(k)
}

func evIsValidChangedReqParam(raw string) bool {
	k := strings.TrimSpace(raw)
	return config.TuningRequestParamRe.MatchString(k) && !evIsSecretLaunchKey(k)
}

func evSanitizeKeySlice(in []string, maxItems int, valid func(string) bool) []string {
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

func evSanitizeChangedArgs(in []string) []string {
	return evSanitizeKeySlice(in, config.MaxTuningChangedArgs, evIsValidChangedArg)
}

func evSanitizeChangedEnv(in []string) []string {
	return evSanitizeKeySlice(in, config.MaxTuningChangedEnv, evIsValidChangedEnv)
}

func evSanitizeChangedReqParams(in []string) []string {
	return evSanitizeKeySlice(in, config.MaxTuningChangedRequestParams, evIsValidChangedReqParam)
}
