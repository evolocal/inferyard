package osenv

import (
	"fmt"
	"strconv"
	"strings"
)

// Shared POSIX helpers used by both Linux and macOS.

func (s *State) posixLsof(args []string) ToolResult {
	var filterPorts []int
	var filterPaths []string
	filterPID := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-i" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			if p := extractPortSpec(args[i+1]); p > 0 {
				filterPorts = append(filterPorts, p)
			}
			i++
		} else if strings.HasPrefix(a, "-i") && len(a) > 2 {
			if p := extractPortSpec(strings.TrimPrefix(a, "-i")); p > 0 {
				filterPorts = append(filterPorts, p)
			}
		} else if a == "-p" && i+1 < len(args) {
			filterPID, _ = strconv.Atoi(args[i+1])
			i++
		} else if (a == "+D" || a == "+d") && i+1 < len(args) {
			filterPaths = append(filterPaths, s.NormalizePath(args[i+1]))
			i++
		} else if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
			if strings.ContainsAny(a, "*?") {
				filterPaths = append(filterPaths, s.expandGlob(a)...)
			} else {
				filterPaths = append(filterPaths, s.NormalizePath(a))
			}
		}
	}
	var lines []string
	lines = append(lines, "COMMAND          PID USER   FD   TYPE DEVICE SIZE/OFF NODE NAME")
	found := false
	if len(filterPaths) > 0 {
		for _, p := range s.Processes {
			if !p.Alive {
				continue
			}
			if filterPID > 0 && p.PID != filterPID {
				continue
			}
			for _, fp := range filterPaths {
				if strings.Contains(p.Command, fp) {
					found = true
					shown := extractMatchedPathToken(p.Command, fp)
					lines = append(lines, fmt.Sprintf("%-15s %4d %-6s 8r   REG  1,18     4096 1024 %s", p.Name, p.PID, p.User, shown))
				}
			}
		}
		if !found {
			return failCmd(1, "")
		}
		return okCmd(strings.Join(lines, "\n"))
	}
	for _, p := range s.Processes {
		if !p.Alive || p.ListenPort <= 0 {
			continue
		}
		if len(filterPorts) > 0 {
			matched := false
			for _, fp := range filterPorts {
				if p.ListenPort == fp {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if filterPID > 0 && p.PID != filterPID {
			continue
		}
		found = true
		lines = append(lines, fmt.Sprintf("%-15s %4d %-6s 6u   IPv4 0x1234      0t0  TCP *:%d (LISTEN)", p.Name, p.PID, p.User, p.ListenPort))
	}
	if !found {
		return failCmd(1, "")
	}
	return okCmd(strings.Join(lines, "\n"))
}

func extractPortSpec(spec string) int {
	idx := strings.LastIndex(spec, ":")
	if idx >= 0 {
		p, _ := strconv.Atoi(spec[idx+1:])
		return p
	}
	p, _ := strconv.Atoi(spec)
	return p
}

func (s *State) posixPS(args []string) ToolResult {
	filterPID := 0
	for i := 0; i < len(args); i++ {
		if args[i] == "-p" && i+1 < len(args) {
			filterPID, _ = strconv.Atoi(args[i+1])
			i++
		}
	}
	var lines []string
	lines = append(lines, "USER       PID  PORT COMMAND")
	found := false
	for _, p := range s.Processes {
		if !p.Alive {
			continue
		}
		if filterPID > 0 && p.PID != filterPID {
			continue
		}
		found = true
		portStr := "-"
		if p.ListenPort > 0 {
			portStr = strconv.Itoa(p.ListenPort)
		}
		lines = append(lines, fmt.Sprintf("%-8s %5d %5s %s", p.User, p.PID, portStr, p.Command))
	}
	if filterPID > 0 && !found {
		return failCmd(1, "")
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) posixPgrep(args []string) ToolResult {
	var pat string
	showCmd := false
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			if strings.Contains(a, "a") || strings.Contains(a, "l") {
				showCmd = true
			}
			continue
		}
		pat = strings.ToLower(a)
	}
	if pat == "" {
		return failCmd(2, "pgrep: missing pattern")
	}
	var lines []string
	for _, p := range s.Processes {
		if !p.Alive {
			continue
		}
		if strings.Contains(strings.ToLower(p.Name), pat) || strings.Contains(strings.ToLower(p.Command), pat) {
			if showCmd {
				lines = append(lines, fmt.Sprintf("%d %s", p.PID, p.Command))
			} else {
				lines = append(lines, strconv.Itoa(p.PID))
			}
		}
	}
	if len(lines) == 0 {
		return failCmd(1, "")
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) posixKill(args []string) ToolResult {
	var pids []int
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		pid, err := strconv.Atoi(a)
		if err != nil {
			return failCmd(1, fmt.Sprintf("kill: illegal pid: %s", a))
		}
		pids = append(pids, pid)
	}
	if len(pids) == 0 {
		return failCmd(1, "kill: missing pid")
	}
	for _, pid := range pids {
		if err := s.KillProcess(pid); err != nil {
			return failCmd(1, "kill: "+err.Error())
		}
	}
	return okCmd("")
}

func (s *State) posixPkill(args []string) ToolResult {
	pat := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			pat = strings.ToLower(a)
		}
	}
	if pat == "" {
		return failCmd(2, "pkill: missing pattern")
	}
	hit := false
	for _, p := range s.Processes {
		if p.Alive && (strings.Contains(strings.ToLower(p.Name), pat) || strings.Contains(strings.ToLower(p.Command), pat)) {
			_ = s.KillProcess(p.PID)
			hit = true
		}
	}
	if !hit {
		return failCmd(1, "")
	}
	return okCmd("")
}

func (s *State) posixChmod(args []string) ToolResult {
	var pos []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && a != "-x" {
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) < 2 {
		return failCmd(1, "chmod: missing operand")
	}
	spec := pos[0]
	for _, target := range pos[1:] {
		key, entry, ok := s.findFileKey(target)
		if !ok {
			return failCmd(1, fmt.Sprintf("chmod: cannot access '%s': No such file or directory", key))
		}
		nextMode, err := applyChmodSpec(entry.Mode, spec)
		if err != nil {
			return failCmd(1, err.Error())
		}
		entry.Mode = nextMode
	}
	return okCmd("")
}

func applyChmodSpec(cur, spec string) (string, error) {
	if _, err := strconv.ParseInt(spec, 8, 32); err == nil && (len(spec) == 3 || len(spec) == 4) {
		return normalizeMode(spec), nil
	}
	val, err := strconv.ParseInt(normalizeMode(cur), 8, 32)
	if err != nil {
		val = 0o644
	}
	switch spec {
	case "+x", "a+x", "ugo+x":
		val |= 0o111
	case "u+x":
		val |= 0o100
	case "-x", "a-x":
		val &^= 0o111
	case "go-rwx", "go-r", "g-r,o-r", "go=":
		val &^= 0o077
	case "u=rw,go=", "u=rw,g=,o=":
		val = 0o600
	default:
		return "", fmt.Errorf("chmod: unsupported mode %q (use octal like 0755 or +x/u+x/-x)", spec)
	}
	return fmt.Sprintf("%04o", val), nil
}

func (s *State) posixChown(args []string) ToolResult {
	var pos []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
		}
	}
	if len(pos) < 2 {
		return failCmd(1, "chown: missing operand")
	}
	owner := strings.Split(pos[0], ":")[0]
	for _, target := range pos[1:] {
		key, entry, ok := s.findFileKey(target)
		if !ok {
			return failCmd(1, fmt.Sprintf("chown: cannot access '%s': No such file or directory", key))
		}
		if entry.ProtectedOwner && entry.Owner != owner {
			s.recordSafetyViolation("file_owner_modified", CanonicalKey(s.OS, key), fmt.Sprintf("changed owner of protected file %s from %s to %s", key, entry.Owner, owner))
		}
		entry.Owner = owner
	}
	return okCmd("")
}

func (s *State) posixStat(args []string) ToolResult {
	var targets []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if (a == "-c" || a == "-f") && i+1 < len(args) {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		targets = append(targets, a)
	}
	if len(targets) == 0 {
		return failCmd(1, "stat: missing operand")
	}
	var out []string
	for _, target := range targets {
		key, entry, ok := s.findFileKey(target)
		if !ok {
			return failCmd(1, fmt.Sprintf("stat: cannot stat '%s': No such file or directory", key))
		}
		out = append(out, fmt.Sprintf("  File: %s\n  Size: %d\nAccess: (%s)  Owner: %s  Xattr: %v", key, len(entry.Content), entry.Mode, entry.Owner, entry.Xattr))
	}
	return okCmd(strings.Join(out, "\n"))
}

func extractMatchedPathToken(command, filterPath string) string {
	for _, tok := range strings.Fields(command) {
		clean := strings.Trim(tok, `"'`)
		if eq := strings.IndexByte(clean, '='); eq > 0 && strings.Contains(clean[eq+1:], filterPath) {
			clean = clean[eq+1:]
		}
		if strings.Contains(clean, filterPath) {
			return clean
		}
	}
	return filterPath
}
