package modelguard

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"inferyard/internal/embedded"
	"inferyard/internal/logging"
)

var (
	sha256HexRE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	revHexRE     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	advisoryIDRE = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._-]{2,63}$`)

	defaultPolicyOnce sync.Once
	defaultPolicyVal  Policy

	runtimePolicyMu  sync.RWMutex
	runtimePolicyVal *Policy
)

func guardLogger() *slog.Logger {
	return logging.Component("modelguard")
}

func ParsePolicy(raw []byte) (Policy, error) {
	var p Policy
	if err := json.Unmarshal(raw, &p); err != nil {
		return Policy{}, fmt.Errorf("parse security policy: %w", err)
	}
	if errs := ValidatePolicy(p); len(errs) > 0 {
		return Policy{}, fmt.Errorf("invalid security policy: %s", strings.Join(errs[:min(len(errs), 5)], "; "))
	}
	return normalizePolicy(p), nil
}

func LoadPolicyFile(path string) (Policy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, err
	}
	return ParsePolicy(raw)
}

func DefaultLocalPolicyPath() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".inferyard", "security-policy.local.json")
}

func LoadOptionalPolicyFile(path string) (Policy, bool, error) {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return Policy{}, false, nil
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Policy{}, false, nil
		}
		guardLogger().Warn("read_optional_policy_failed", slog.String("path", clean), slog.String("error", err.Error()))
		return Policy{}, false, err
	}
	p, err := ParsePolicy(raw)
	if err != nil {
		guardLogger().Warn("parse_optional_policy_failed", slog.String("path", clean), slog.String("error", err.Error()))
		return Policy{}, false, err
	}
	return p, true, nil
}

func DefaultPolicy() Policy {
	defaultPolicyOnce.Do(func() {
		raw := embedded.SecurityPolicyJSON()
		if len(raw) == 0 {
			defaultPolicyVal = Policy{SchemaVersion: PolicySchemaVersion, Definition: PolicyDefinition}
			return
		}
		p, err := ParsePolicy(raw)
		if err != nil {
			guardLogger().Warn("parse_embedded_policy_failed", slog.String("error", err.Error()))
			defaultPolicyVal = Policy{SchemaVersion: PolicySchemaVersion, Definition: PolicyDefinition}
			return
		}
		defaultPolicyVal = p
	})
	return clonePolicy(defaultPolicyVal)
}

func SetRuntimePolicy(p Policy) {
	if errs := ValidatePolicy(p); len(errs) > 0 {
		guardLogger().Warn("reject_invalid_runtime_policy", slog.String("error", strings.Join(errs[:min(len(errs), 3)], "; ")))
		return
	}
	cp := normalizePolicy(p)
	runtimePolicyMu.Lock()
	runtimePolicyVal = &cp
	runtimePolicyMu.Unlock()
}

func ClearRuntimePolicy() {
	runtimePolicyMu.Lock()
	runtimePolicyVal = nil
	runtimePolicyMu.Unlock()
}

func ActivePolicy() Policy {
	base := DefaultPolicy()
	runtimePolicyMu.RLock()
	rt := runtimePolicyVal
	runtimePolicyMu.RUnlock()

	overlays := make([]Policy, 0, 2)
	if rt != nil {
		overlays = append(overlays, *rt)
	}
	if localPath := DefaultLocalPolicyPath(); localPath != "" {
		if localPol, ok, err := LoadOptionalPolicyFile(localPath); err == nil && ok {
			overlays = append(overlays, localPol)
		}
	}
	if len(overlays) == 0 {
		return base
	}
	return MergePolicies(base, overlays...)
}

func MergePolicies(base Policy, overlays ...Policy) Policy {
	merged := normalizePolicy(base)
	advIndex := make(map[string]int, len(merged.Advisories))
	protectedBlocks := make(map[string]bool, len(merged.Advisories))
	for i, a := range merged.Advisories {
		advIndex[a.ID] = i
		if a.Status == "active" && a.Severity == VerdictBlock {
			protectedBlocks[a.ID] = true
		}
	}
	for _, ov := range overlays {
		norm := normalizePolicy(ov)
		for _, a := range norm.Advisories {
			if protectedBlocks[a.ID] {
				continue
			}
			if idx, exists := advIndex[a.ID]; exists {
				merged.Advisories[idx] = a
			} else {
				advIndex[a.ID] = len(merged.Advisories)
				merged.Advisories = append(merged.Advisories, a)
			}
		}
		if len(norm.TrustedChatTemplates) > 0 {
			if merged.TrustedChatTemplates == nil {
				merged.TrustedChatTemplates = make(map[string][]TrustedTemplate, len(norm.TrustedChatTemplates))
			}
			for fam, list := range norm.TrustedChatTemplates {
				existing := merged.TrustedChatTemplates[fam]
				seenHash := make(map[string]bool, len(existing))
				for _, e := range existing {
					seenHash[e.SHA256] = true
				}
				for _, e := range list {
					if !seenHash[e.SHA256] {
						seenHash[e.SHA256] = true
						existing = append(existing, e)
					}
				}
				merged.TrustedChatTemplates[fam] = existing
			}
		}
	}
	return merged
}

func effectivePolicy(p Policy) Policy {
	if p.SchemaVersion == 0 && p.Definition == "" && len(p.Advisories) == 0 && len(p.TrustedChatTemplates) == 0 {
		return ActivePolicy()
	}
	return normalizePolicy(p)
}

func clonePolicy(p Policy) Policy {
	return normalizePolicy(p)
}

func normalizePolicy(p Policy) Policy {
	out := Policy{
		SchemaVersion: cmp.Or(p.SchemaVersion, PolicySchemaVersion),
		Definition:    cmp.Or(strings.TrimSpace(p.Definition), PolicyDefinition),
		Advisories:    make([]Advisory, len(p.Advisories)),
	}
	for i, a := range p.Advisories {
		a.ID = strings.TrimSpace(a.ID)
		a.Status = strings.ToLower(strings.TrimSpace(a.Status))
		a.Severity = Verdict(strings.ToLower(strings.TrimSpace(string(a.Severity))))
		a.Scope = strings.ToLower(strings.TrimSpace(a.Scope))
		a.Platform = strings.ToLower(strings.TrimSpace(a.Platform))
		a.Repo = strings.Trim(strings.TrimSpace(a.Repo), "/")
		a.Publisher = strings.TrimSpace(a.Publisher)
		a.Revision = strings.ToLower(strings.TrimSpace(a.Revision))
		a.Vector = strings.TrimSpace(a.Vector)
		a.Summary = strings.TrimSpace(a.Summary)
		a.AddedAt = strings.TrimSpace(a.AddedAt)
		a.RevokedReason = strings.TrimSpace(a.RevokedReason)
		a.SHA256 = normalizeHexSlice(a.SHA256)
		a.TemplateSHA256 = normalizeHexSlice(a.TemplateSHA256)
		a.EvidenceURLs = slices.Clone(a.EvidenceURLs)
		out.Advisories[i] = a
	}
	if len(p.TrustedChatTemplates) > 0 {
		out.TrustedChatTemplates = make(map[string][]TrustedTemplate, len(p.TrustedChatTemplates))
		for fam, entries := range p.TrustedChatTemplates {
			key := normalizeFamilyKey(fam)
			if key == "" {
				continue
			}
			cp := make([]TrustedTemplate, 0, len(entries))
			for _, e := range entries {
				h := strings.ToLower(strings.TrimSpace(e.SHA256))
				if h == "" {
					continue
				}
				cp = append(cp, TrustedTemplate{SHA256: h, Origin: strings.TrimSpace(e.Origin), Bytes: e.Bytes})
			}
			if len(cp) > 0 {
				out.TrustedChatTemplates[key] = cp
			}
		}
	}
	return out
}

func normalizeHexSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if h := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(s, "sha256:"))); h != "" {
			out = append(out, h)
		}
	}
	return out
}

func normalizeFamilyKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.ReplaceAll(s, "_", "-")
}

func ValidatePolicy(p Policy) []string {
	var errs []string
	if p.SchemaVersion != PolicySchemaVersion {
		errs = append(errs, fmt.Sprintf("security_policy.schema_version must be %d", PolicySchemaVersion))
	}
	if strings.TrimSpace(p.Definition) != PolicyDefinition {
		errs = append(errs, fmt.Sprintf("security_policy.definition must be %q", PolicyDefinition))
	}
	seenID := map[string]bool{}
	for i, a := range p.Advisories {
		errs = append(errs, validateAdvisory(i, a, seenID)...)
	}
	for fam, entries := range p.TrustedChatTemplates {
		for j, e := range entries {
			if !sha256HexRE.MatchString(strings.ToLower(strings.TrimSpace(e.SHA256))) {
				errs = append(errs, fmt.Sprintf("trusted_chat_templates[%s][%d]: invalid sha256", fam, j))
			}
		}
	}
	return errs
}

func validateAdvisory(i int, a Advisory, seenID map[string]bool) []string {
	var errs []string
	pfx := fmt.Sprintf("advisories[%d]", i)
	id := strings.TrimSpace(a.ID)
	if !advisoryIDRE.MatchString(id) {
		errs = append(errs, pfx+": invalid advisory id")
	} else if seenID[id] {
		errs = append(errs, fmt.Sprintf("%s: duplicate advisory id %q", pfx, id))
	}
	seenID[id] = true
	st := strings.ToLower(strings.TrimSpace(a.Status))
	if st != "active" && st != "revoked" {
		errs = append(errs, pfx+": status must be active or revoked")
	}
	sev := Verdict(strings.ToLower(strings.TrimSpace(string(a.Severity))))
	if sev != VerdictBlock && sev != VerdictWarn {
		errs = append(errs, pfx+": severity must be block or warn")
	}
	if strings.TrimSpace(a.Summary) == "" {
		errs = append(errs, pfx+": summary is required")
	}
	scope := strings.ToLower(strings.TrimSpace(a.Scope))
	switch scope {
	case "repo":
		if !strings.Contains(strings.Trim(strings.TrimSpace(a.Repo), "/"), "/") {
			errs = append(errs, pfx+": repo scope requires owner/repo")
		}
	case "revision":
		if !strings.Contains(strings.Trim(strings.TrimSpace(a.Repo), "/"), "/") || !revHexRE.MatchString(strings.ToLower(strings.TrimSpace(a.Revision))) {
			errs = append(errs, pfx+": revision scope requires owner/repo and 40-char hex revision")
		}
	case "publisher":
		if strings.TrimSpace(a.Publisher) == "" {
			errs = append(errs, pfx+": publisher scope requires publisher")
		}
	case "sha256":
		if len(a.SHA256) == 0 {
			errs = append(errs, pfx+": sha256 scope requires at least one hash")
		}
	case "template_sha256":
		if len(a.TemplateSHA256) == 0 {
			errs = append(errs, pfx+": template_sha256 scope requires at least one hash")
		}
	default:
		errs = append(errs, fmt.Sprintf("%s: unsupported scope %q", pfx, a.Scope))
	}
	for _, h := range a.SHA256 {
		if !sha256HexRE.MatchString(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "sha256:")))) {
			errs = append(errs, fmt.Sprintf("%s: invalid sha256 %q", pfx, h))
		}
	}
	for _, h := range a.TemplateSHA256 {
		if !sha256HexRE.MatchString(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "sha256:")))) {
			errs = append(errs, fmt.Sprintf("%s: invalid template_sha256 %q", pfx, h))
		}
	}
	return errs
}

func familyHintMatchesKey(hint, fam string) bool {
	return fam == hint || strings.HasPrefix(hint, fam+"-")
}

func isFamilyIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '.'
}

func containsFamilyToken(text, fam string) bool {
	if fam == "" || text == "" {
		return false
	}
	for off := 0; off < len(text); {
		idx := strings.Index(text[off:], fam)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(fam)
		leftOK := start == 0 || !isFamilyIdentChar(text[start-1])
		rightOK := end == len(text) || !isFamilyIdentChar(text[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
	return false
}

func IsTrustedTemplateHash(sha256Hex, familyHint string, policy Policy) (trusted bool, familyHasBaseline bool) {
	pol := effectivePolicy(policy)
	h := strings.ToLower(strings.TrimSpace(sha256Hex))
	if h == "" || len(pol.TrustedChatTemplates) == 0 {
		return false, false
	}
	hint := normalizeFamilyKey(familyHint)
	if hint != "" {
		for fam, list := range pol.TrustedChatTemplates {
			if familyHintMatchesKey(hint, fam) {
				familyHasBaseline = true
				for _, t := range list {
					if t.SHA256 == h {
						return true, true
					}
				}
			}
		}
		return false, familyHasBaseline
	}
	for _, list := range pol.TrustedChatTemplates {
		for _, t := range list {
			if t.SHA256 == h {
				return true, false
			}
		}
	}
	return false, false
}
