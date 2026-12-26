package redaction

import (
	"regexp"
	"strings"
)

var (
	CredentialValuePrefixes = []string{
		"sk-",
		"hf_",
		"ghp_",
		"gho_",
		"ghu_",
		"ghs_",
		"ghr_",
		"github_pat_",
		"sb_publishable_",
		"sb_secret_",
		"tskey-",
	}
	awsAccessKeyExactRe = regexp.MustCompile(`^AKIA[0-9A-Z]{8,}$`)
	jwtTokenExactRe     = regexp.MustCompile(`^eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{3,}\.[A-Za-z0-9_-]{3,}$`)
	bearerValueRe       = regexp.MustCompile(`(?i)(?:^|[\s"'=;,])bearer\s+\S`)
)

func IsCredentialToken(token string) bool {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range CredentialValuePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return awsAccessKeyExactRe.MatchString(trimmed) || jwtTokenExactRe.MatchString(trimmed)
}

func HasCredentialValue(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if bearerValueRe.MatchString(text) {
		return true
	}
	tokens := strings.FieldsFunc(text, func(r rune) bool {
		return r == '=' || r == '"' || r == '\'' || r == ',' || r == ';' ||
			r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	for _, tok := range tokens {
		if IsCredentialToken(tok) {
			return true
		}
	}
	return false
}
