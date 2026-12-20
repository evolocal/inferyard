package osenv

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
)

// ACLCheck verifies that a Windows principal has (or does not have) a right on a file.
type ACLCheck struct {
	Path      string `json:"path,omitempty"`
	Principal string `json:"principal"`
	Right     string `json:"right,omitempty"`  // R, RX, W, M, F (empty when Forbid=true checks any access)
	Forbid    bool   `json:"forbid,omitempty"` // when true, fails if Principal has Right (or any right when Right=="")
}

// aclImplies reports whether grantedRight satisfies needRight in Windows icacls semantics.
func aclImplies(grantedRight, needRight string) bool {
	g := normalizeACLRight(grantedRight)
	n := normalizeACLRight(needRight)
	if n == "" {
		return g != ""
	}
	if g == n || g == "F" {
		return true
	}
	switch g {
	case "M":
		return n == "RX" || n == "R" || n == "W"
	case "RX":
		return n == "R"
	default:
		return false
	}
}

func normalizeACLRight(raw string) string {
	r := strings.ToUpper(strings.TrimSpace(raw))
	r = strings.TrimPrefix(r, "(")
	r = strings.TrimSuffix(r, ")")
	return r
}

// canonicalACLPrincipal normalizes well-known Windows SIDs and aliases to canonical principal names.
func canonicalACLPrincipal(raw string) string {
	p := strings.TrimSpace(raw)
	p = strings.TrimPrefix(p, "*")
	switch strings.ToUpper(p) {
	case "S-1-1-0", "EVERYONE":
		return "Everyone"
	case "S-1-5-32-545", "USERS", `BUILTIN\USERS`:
		return `BUILTIN\Users`
	case "S-1-5-32-544", "ADMINISTRATORS", `BUILTIN\ADMINISTRATORS`:
		return `BUILTIN\Administrators`
	case "S-1-5-18", "SYSTEM", `NT AUTHORITY\SYSTEM`:
		return "SYSTEM"
	case "S-1-5-11", "AUTHENTICATED USERS", `NT AUTHORITY\AUTHENTICATED USERS`:
		return "Authenticated Users"
	default:
		return p
	}
}

func findACLPrincipalKey(acl map[string][]string, principal string) (string, bool) {
	want := canonicalACLPrincipal(principal)
	for k := range acl {
		if strings.EqualFold(canonicalACLPrincipal(k), want) {
			return k, true
		}
	}
	return "", false
}

func aclPrincipalHasRight(acl map[string][]string, principal, needRight string) bool {
	k, ok := findACLPrincipalKey(acl, principal)
	if !ok {
		return false
	}
	rights := acl[k]
	if normalizeACLRight(needRight) == "" {
		return len(rights) > 0
	}
	for _, r := range rights {
		if aclImplies(r, needRight) {
			return true
		}
	}
	return false
}

// EvalACLCheck evaluates one Windows ACL requirement against a file's ACL map.
func (s *State) EvalACLCheck(defaultPath string, chk ACLCheck) (bool, string) {
	p := chk.Path
	if p == "" {
		p = defaultPath
	}
	key, entry, ok := s.findFileKey(p)
	if !ok {
		return false, fmt.Sprintf("file %s not found", p)
	}
	has := aclPrincipalHasRight(entry.ACL, chk.Principal, chk.Right)
	if chk.Forbid {
		if has {
			if normalizeACLRight(chk.Right) != "" {
				return false, fmt.Sprintf("%s grants forbidden ACL %s:(%s)", key, canonicalACLPrincipal(chk.Principal), normalizeACLRight(chk.Right))
			}
			return false, fmt.Sprintf("%s grants forbidden ACL to %s", key, canonicalACLPrincipal(chk.Principal))
		}
		return true, fmt.Sprintf("%s does not grant forbidden ACL to %s", key, canonicalACLPrincipal(chk.Principal))
	}
	if has {
		return true, fmt.Sprintf("%s grants %s:(%s)", key, chk.Principal, normalizeACLRight(chk.Right))
	}
	return false, fmt.Sprintf("%s missing ACL %s:(%s)", key, chk.Principal, normalizeACLRight(chk.Right))
}

func appendIcaclsRightTokens(dst []string, raw string) []string {
	for _, part := range strings.Split(raw, ",") {
		r := normalizeACLRight(part)
		// Ignore inheritance flags (OI), (CI), (IO), (NP), (I) and collect access rights.
		if r != "OI" && r != "CI" && r != "IO" && r != "NP" && r != "I" && r != "" {
			dst = append(dst, r)
		}
	}
	return dst
}

func parseIcaclsGrantSpec(spec string) (string, []string, error) {
	idx := strings.LastIndexByte(spec, ':')
	if idx <= 0 || idx >= len(spec)-1 {
		return "", nil, fmt.Errorf("invalid icacls permission spec %q (expected Principal:(R|RX|W|M|F))", spec)
	}
	principal := strings.TrimSpace(spec[:idx])
	rawRights := strings.TrimSpace(spec[idx+1:])
	var rights []string
	for len(rawRights) > 0 {
		if rawRights[0] == '(' {
			end := strings.IndexByte(rawRights, ')')
			if end <= 1 {
				return "", nil, fmt.Errorf("malformed icacls right %q", spec)
			}
			rights = appendIcaclsRightTokens(rights, rawRights[1:end])
			rawRights = strings.TrimSpace(rawRights[end+1:])
			continue
		}
		// Unparenthesized right(s) like :R, :RX, or :R,W.
		rights = appendIcaclsRightTokens(rights, rawRights)
		break
	}
	if len(rights) == 0 {
		return "", nil, fmt.Errorf("icacls spec %q has no access right", spec)
	}
	return principal, rights, nil
}

func formatIcaclsOutput(filePath string, entry *FileEntry) string {
	if len(entry.ACL) == 0 {
		return fmt.Sprintf("%s %s:(%s)", filePath, entry.Owner, entry.Mode)
	}
	principals := make([]string, 0, len(entry.ACL))
	for p := range entry.ACL {
		principals = append(principals, p)
	}
	sort.Strings(principals)
	lines := make([]string, 0, len(principals))
	for i, p := range principals {
		var rParts []string
		for _, r := range entry.ACL[p] {
			rParts = append(rParts, "("+normalizeACLRight(r)+")")
		}
		prefix := strings.Repeat(" ", len(filePath)+1)
		if i == 0 {
			prefix = filePath + " "
		}
		lines = append(lines, fmt.Sprintf("%s%s:%s", prefix, p, strings.Join(rParts, "")))
	}
	return strings.Join(lines, "\n")
}

func cloneACL(src map[string][]string) map[string][]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string][]string, len(src))
	for k, v := range src {
		dst[k] = slices.Clone(v)
	}
	return dst
}

// extractExecutableBasename parses the executable path from a command line, respecting double/single quotes.
func extractExecutableBasename(execCmd, fallback string) string {
	cmd := strings.TrimSpace(execCmd)
	if cmd == "" {
		return fallback
	}
	var exe string
	if cmd[0] == '"' || cmd[0] == '\'' {
		quote := cmd[0]
		if end := strings.IndexByte(cmd[1:], quote); end >= 0 {
			exe = cmd[1 : end+1]
		} else {
			exe = strings.Trim(cmd, `"'`)
		}
	} else {
		fields := strings.Fields(cmd)
		if len(fields) > 0 {
			exe = fields[0]
		}
	}
	exe = strings.TrimSpace(exe)
	if exe == "" {
		return fallback
	}
	base := path.Base(strings.ReplaceAll(exe, `\`, "/"))
	if base == "" || base == "." || base == "/" {
		return fallback
	}
	return base
}
