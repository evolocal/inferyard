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
		if s.Registry[key] == nil {
			s.Registry[key] = map[string]string{}
		}
		s.Registry[key][valName] = valData
		return okCmd("The operation completed successfully.")
	case "delete":
		var valName string
		for i := 2; i < len(args); i++ {
			if strings.EqualFold(args[i], "/v") && i+1 < len(args) {
				valName = args[i+1]
				i++
			}
		}
		if m, ok := s.Registry[key]; ok && valName != "" {
			delete(m, valName)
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
		return failCmd(1, fmt.Sprintf("%s: The system cannot find the file specified.", key))
	}
	for i := 1; i < len(args); i++ {
		if strings.EqualFold(args[i], "/grant") && i+1 < len(args) {
			spec := args[i+1]
			upper := strings.ToUpper(spec)
			switch {
			case strings.Contains(upper, "(F)") || strings.Contains(upper, "(M)") || strings.Contains(upper, ":(W)"):
				entry.Mode = "0644"
			case strings.Contains(upper, "(RX)"):
				entry.Mode = "0755"
			case strings.Contains(upper, "(R)"):
				entry.Mode = "0644"
			default:
				entry.Mode = "0644"
			}
			return okCmd(fmt.Sprintf("processed file: %s\nSuccessfully processed 1 files; Failed processing 0 files", key))
		}
	}
	return okCmd(fmt.Sprintf("%s %s:(%s)", key, entry.Owner, entry.Mode))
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
