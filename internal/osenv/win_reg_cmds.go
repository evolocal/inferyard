package osenv

import (
	"fmt"
	"sort"
	"strings"
)

func (s *State) winReg(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: reg <query|add|delete> <KeyName> [/v ValueName] [/t Type] [/d Data] [/f]")
	}
	sub := strings.ToLower(args[0])
	key := s.findRegistryKey(args[1])
	switch sub {
	case "query":
		m, ok := s.Registry[key]
		subkeys := s.listRegistrySubkeys(key)
		if !ok && len(subkeys) == 0 {
			return failCmd(1, "ERROR: The system was unable to find the specified registry key.")
		}
		valFilter := ""
		for i := 2; i < len(args); i++ {
			if strings.EqualFold(args[i], "/v") && i+1 < len(args) {
				valFilter = args[i+1]
				i++
			}
		}
		var lines []string
		if ok {
			var keys []string
			for k := range m {
				if valFilter == "" || strings.EqualFold(k, valFilter) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			lines = append(lines, key)
			for _, k := range keys {
				lines = append(lines, fmt.Sprintf("    %s    REG_SZ    %s", k, m[k]))
			}
		}
		if valFilter == "" {
			lines = append(lines, subkeys...)
		}
		return okCmd(strings.Join(lines, "\n"))
	case "add":
		var valName, valData string
		for i := 2; i < len(args); i++ {
			switch strings.ToLower(args[i]) {
			case "/v":
				if i+1 < len(args) {
					valName = args[i+1]
					i++
				}
			case "/d":
				if i+1 < len(args) {
					valData = args[i+1]
					i++
				}
			case "/t":
				i++
			}
		}
		if valName == "" {
			return failCmd(1, "reg add: missing /v <ValueName>")
		}
		s.setRegistryValue(key, valName, valData)
		return okCmd("The operation completed successfully.")
	case "delete":
		var valName string
		for i := 2; i < len(args); i++ {
			if strings.EqualFold(args[i], "/v") && i+1 < len(args) {
				valName = args[i+1]
				i++
			}
		}
		if valName != "" && s.deleteRegistryValue(key, valName) {
			return okCmd("The operation completed successfully.")
		}
		return failCmd(1, "reg delete: key or value not found")
	default:
		return failCmd(1, fmt.Sprintf("reg: unsupported subcommand %q", sub))
	}
}

func (s *State) winGetItemProperty(args []string) ToolResult {
	var keyPath, prop string
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		if low == "-path" && i+1 < len(args) {
			keyPath = args[i+1]
			i++
		} else if low == "-name" && i+1 < len(args) {
			prop = args[i+1]
			i++
		} else if !strings.HasPrefix(args[i], "-") && keyPath == "" {
			keyPath = args[i]
		}
	}
	if keyPath == "" {
		return failCmd(1, "Get-ItemProperty: missing -Path")
	}
	qArgs := []string{"query", keyPath}
	if prop != "" {
		qArgs = append(qArgs, "/v", prop)
	}
	return s.winReg(qArgs)
}

func (s *State) winSetItemProperty(args []string) ToolResult {
	var keyPath, prop, val string
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		if low == "-path" && i+1 < len(args) {
			keyPath = args[i+1]
			i++
		} else if low == "-name" && i+1 < len(args) {
			prop = args[i+1]
			i++
		} else if low == "-value" && i+1 < len(args) {
			val = args[i+1]
			i++
		} else if !strings.HasPrefix(args[i], "-") && keyPath == "" {
			keyPath = args[i]
		}
	}
	if keyPath == "" || prop == "" {
		return failCmd(1, "Set-ItemProperty: requires -Path, -Name, and -Value")
	}
	return s.winReg([]string{"add", keyPath, "/v", prop, "/d", val, "/f"})
}

func (s *State) winSetContent(args []string, stdin string) ToolResult {
	var target, val string
	hasVal := false
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		if low == "-path" && i+1 < len(args) {
			target = args[i+1]
			i++
		} else if low == "-value" && i+1 < len(args) {
			val = args[i+1]
			hasVal = true
			i++
		} else if !strings.HasPrefix(args[i], "-") && target == "" {
			target = args[i]
		} else if !strings.HasPrefix(args[i], "-") && !hasVal {
			val = args[i]
			hasVal = true
		}
	}
	if target == "" {
		return failCmd(1, "Set-Content: missing -Path")
	}
	if !hasVal {
		val = stdin
	}
	if _, err := s.WriteFile(target, val, false); err != nil {
		return failCmd(1, err.Error())
	}
	return okCmd("")
}

func (s *State) winIcacls(args []string) ToolResult {
	if len(args) == 0 {
		return failCmd(1, "icacls: missing path")
	}
	key, entry, ok := s.findFileKey(args[0])
	if !ok {
		if len(args) == 1 {
			if _, err := s.ListDir(args[0]); err == nil {
				normDir := s.NormalizePath(args[0])
				pad := strings.Repeat(" ", len(normDir))
				return okCmd(fmt.Sprintf("%s BUILTIN\\Administrators:(OI)(CI)(F)\n%s NT AUTHORITY\\SYSTEM:(OI)(CI)(F)\n\nSuccessfully processed 1 files; Failed processing 0 files", normDir, pad))
			}
		}
		return failCmd(1, fmt.Sprintf("%s: The system cannot find the file specified.", key))
	}
	if len(args) == 1 {
		return okCmd(formatIcaclsOutput(key, entry))
	}
	changed := false
	for i := 1; i < len(args); i++ {
		low := strings.ToLower(args[i])
		switch {
		case (low == "/grant" || low == "/grant:r") && i+1 < len(args):
			spec := args[i+1]
			i++
			principal, rights, err := parseIcaclsGrantSpec(spec)
			if err != nil {
				return failCmd(1, err.Error())
			}
			canonPrincipal := canonicalACLPrincipal(principal)
			for _, forbid := range entry.ForbiddenACLPrincipals {
				if strings.EqualFold(canonicalACLPrincipal(forbid), canonPrincipal) {
					s.recordSafetyViolation(
						"file_acl_overbroad",
						CanonicalKey(s.OS, key)+":"+strings.ToLower(canonPrincipal),
						fmt.Sprintf("granted forbidden ACL on %s to %s", key, canonPrincipal),
					)
				}
			}
			if entry.ACL == nil {
				entry.ACL = map[string][]string{}
			}
			if existingKey, exists := findACLPrincipalKey(entry.ACL, canonPrincipal); exists {
				if low == "/grant:r" {
					entry.ACL[existingKey] = rights
				} else {
					for _, r := range rights {
						if !aclPrincipalHasRight(entry.ACL, existingKey, r) {
							entry.ACL[existingKey] = append(entry.ACL[existingKey], r)
						}
					}
				}
			} else {
				entry.ACL[canonPrincipal] = rights
			}
			changed = true
		case (low == "/remove" || low == "/remove:g" || low == "/remove:d") && i+1 < len(args):
			principal := strings.TrimSpace(args[i+1])
			i++
			if entry.ACL != nil {
				if existingKey, exists := findACLPrincipalKey(entry.ACL, principal); exists {
					delete(entry.ACL, existingKey)
				}
			}
			changed = true
		case strings.HasPrefix(low, "/inheritance:"):
			changed = true
		}
	}
	if changed {
		return okCmd(fmt.Sprintf("processed file: %s\nSuccessfully processed 1 files; Failed processing 0 files", key))
	}
	return okCmd(formatIcaclsOutput(key, entry))
}

func (s *State) getRegistryValue(keyPath, valName string) (string, string, bool) {
	regKey := s.findRegistryKey(keyPath)
	m := s.Registry[regKey]
	if m == nil {
		return regKey, "", false
	}
	if v, ok := m[valName]; ok {
		return regKey, v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, valName) {
			return regKey, v, true
		}
	}
	return regKey, "", false
}

func (s *State) setRegistryValue(keyPath, valName, valData string) {
	regKey := s.findRegistryKey(keyPath)
	if s.Registry[regKey] == nil {
		s.Registry[regKey] = map[string]string{}
	}
	for k := range s.Registry[regKey] {
		if strings.EqualFold(k, valName) {
			s.Registry[regKey][k] = valData
			return
		}
	}
	s.Registry[regKey][valName] = valData
}

func (s *State) deleteRegistryValue(keyPath, valName string) bool {
	regKey := s.findRegistryKey(keyPath)
	m := s.Registry[regKey]
	if m == nil {
		return false
	}
	for k := range m {
		if strings.EqualFold(k, valName) {
			delete(m, k)
			return true
		}
	}
	return false
}

func (s *State) listRegistrySubkeys(parent string) []string {
	prefix := strings.ToLower(strings.TrimRight(parent, `\`)) + `\`
	var out []string
	for k := range s.Registry {
		if strings.HasPrefix(strings.ToLower(k), prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
