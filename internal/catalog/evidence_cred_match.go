package catalog

import "strings"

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
