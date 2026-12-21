package osenv

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

func (s *State) dispatchUnix(name string, args []string) (ToolResult, bool) {
	switch name {
	case "uname":
		return okCmd(pick(s.OS == OSLinux, "Linux "+s.Hostname+" 6.8.0-49-generic x86_64 GNU/Linux", "Darwin "+s.Hostname+" 24.3.0 Darwin Kernel Version 24.3.0 arm64")), true
	case "id":
		return okCmd(pick(s.OS == OSLinux,
			fmt.Sprintf("uid=1000(%s) gid=1000(%s) groups=1000(%s),27(sudo)", s.User, s.User, s.User),
			fmt.Sprintf("uid=501(%s) gid=20(staff) groups=20(staff),80(admin)", s.User))), true
	case "sw_vers":
		if s.OS == OSMacOS {
			return okCmd("ProductName:\t\tmacOS\nProductVersion:\t\t15.3.1\nBuildVersion:\t\t24D70"), true
		}
		return ToolResult{}, false
	}
	handlers := map[string]func([]string) ToolResult{
		"lsof": s.posixLsof, "ps": s.posixPS, "pgrep": s.posixPgrep, "kill": s.posixKill,
		"pkill": s.posixPkill, "chmod": s.posixChmod, "chown": s.posixChown, "stat": s.posixStat,
	}
	if s.OS == OSLinux {
		handlers["ss"], handlers["netstat"], handlers["systemctl"], handlers["journalctl"] = s.linuxPorts, s.linuxPorts, s.linuxSystemctl, s.linuxJournalctl
	} else {
		handlers["launchctl"], handlers["defaults"], handlers["xattr"], handlers["plutil"] = s.macLaunchctl, s.macDefaults, s.macXattr, s.macPlutil
	}
	if fn, ok := handlers[name]; ok {
		return fn(args), true
	}
	return ToolResult{}, false
}

func (s *State) matchAliveProcesses(pat string) []*Process {
	var out []*Process
	for _, p := range s.Processes {
		if p.Alive && (strings.Contains(strings.ToLower(p.Name), pat) || strings.Contains(strings.ToLower(p.Command), pat)) {
			out = append(out, p)
		}
	}
	return out
}

func (s *State) posixLsof(args []string) ToolResult {
	var filterPorts []int
	var filterPaths []string
	filterPID := 0
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case strings.HasPrefix(a, "-i"):
			spec := a[2:]
			if spec == "" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				spec = args[i]
			}
			if p := extractPortSpec(spec); p > 0 {
				filterPorts = append(filterPorts, p)
			}
		case a == "-p" && i+1 < len(args):
			i++
			filterPID, _ = strconv.Atoi(args[i])
		case (a == "+D" || a == "+d") && i+1 < len(args):
			i++
			filterPaths = append(filterPaths, s.NormalizePath(args[i]))
		case !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+"):
			filterPaths = append(filterPaths, pick(strings.ContainsAny(a, "*?"), s.expandGlob(a), []string{s.NormalizePath(a)})...)
		}
	}
	lines := []string{"COMMAND          PID USER   FD   TYPE DEVICE SIZE/OFF NODE NAME"}
	for _, p := range s.Processes {
		if !p.Alive || (filterPID > 0 && p.PID != filterPID) {
			continue
		}
		if len(filterPaths) > 0 {
			for _, fp := range filterPaths {
				if strings.Contains(p.Command, fp) {
					lines = append(lines, fmt.Sprintf("%-15s %4d %-6s 8r   REG  1,18     4096 1024 %s", p.Name, p.PID, p.User, extractMatchedPathToken(p.Command, fp)))
				}
			}
		} else if p.ListenPort > 0 && (len(filterPorts) == 0 || slices.Contains(filterPorts, p.ListenPort)) {
			lines = append(lines, fmt.Sprintf("%-15s %4d %-6s 6u   IPv4 0x1234      0t0  TCP *:%d (LISTEN)", p.Name, p.PID, p.User, p.ListenPort))
		}
	}
	return pick(len(lines) > 1, okCmd(strings.Join(lines, "\n")), failCmd(1, ""))
}

func extractPortSpec(spec string) int {
	if idx := strings.LastIndex(spec, ":"); idx >= 0 {
		spec = spec[idx+1:]
	}
	p, _ := strconv.Atoi(spec)
	return p
}

func (s *State) posixPS(args []string) ToolResult {
	vals, _, _ := parseFlags(args, false, "-p")
	pidStr, _ := lastFlag(vals, "-p")
	filterPID, _ := strconv.Atoi(pidStr)
	lines := []string{"USER       PID  PORT COMMAND"}
	for _, p := range s.Processes {
		if p.Alive && (filterPID == 0 || p.PID == filterPID) {
			lines = append(lines, fmt.Sprintf("%-8s %5d %5s %s", p.User, p.PID, pick(p.ListenPort > 0, strconv.Itoa(p.ListenPort), "-"), p.Command))
		}
	}
	return pick(filterPID == 0 || len(lines) > 1, okCmd(strings.Join(lines, "\n")), failCmd(1, ""))
}

func (s *State) posixPgrep(args []string) ToolResult {
	_, sw, pos := parseFlags(args, false)
	if len(pos) == 0 {
		return failCmd(2, "pgrep: missing pattern")
	}
	showCmd := strings.ContainsAny(strings.Join(sw, ""), "al")
	var lines []string
	for _, p := range s.matchAliveProcesses(strings.ToLower(pos[len(pos)-1])) {
		lines = append(lines, pick(showCmd, fmt.Sprintf("%d %s", p.PID, p.Command), strconv.Itoa(p.PID)))
	}
	return pick(len(lines) > 0, okCmd(strings.Join(lines, "\n")), failCmd(1, ""))
}

func (s *State) posixKill(args []string) ToolResult {
	_, _, raw := parseFlags(args, false)
	if len(raw) == 0 {
		return failCmd(1, "kill: missing pid")
	}
	pids := make([]int, len(raw))
	for i, a := range raw {
		var err error
		if pids[i], err = strconv.Atoi(a); err != nil {
			return failCmd(1, fmt.Sprintf("kill: illegal pid: %s", a))
		}
	}
	for _, pid := range pids {
		if err := s.KillProcess(pid); err != nil {
			return failCmd(1, "kill: "+err.Error())
		}
	}
	return okCmd("")
}

func (s *State) posixPkill(args []string) ToolResult {
	_, _, pos := parseFlags(args, false)
	if len(pos) == 0 {
		return failCmd(2, "pkill: missing pattern")
	}
	hits := s.matchAliveProcesses(strings.ToLower(pos[len(pos)-1]))
	for _, p := range hits {
		_ = s.KillProcess(p.PID)
	}
	return pick(len(hits) > 0, okCmd(""), failCmd(1, ""))
}

func (s *State) posixFileOp(cmd string, pos []string, minArgs int, fn func(string, *FileEntry, string) (string, error)) ToolResult {
	if len(pos) < minArgs {
		return failCmd(1, cmd+": missing operand")
	}
	spec := pick(minArgs > 1, pos[0], "")
	var out []string
	for _, target := range pos[minArgs-1:] {
		key, entry, ok := s.findFileKey(target)
		if !ok {
			return failCmd(1, fmt.Sprintf("%s: cannot access '%s': No such file or directory", cmd, key))
		}
		if line, err := fn(key, entry, spec); err != nil {
			return failCmd(1, err.Error())
		} else if line != "" {
			out = append(out, line)
		}
	}
	return okCmd(strings.Join(out, "\n"))
}

func (s *State) posixChmod(args []string) ToolResult {
	var pos []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") || a == "-x" {
			pos = append(pos, a)
		}
	}
	return s.posixFileOp("chmod", pos, 2, func(_ string, entry *FileEntry, spec string) (string, error) {
		next, err := applyChmodSpec(entry.Mode, spec)
		if err == nil {
			entry.Mode = next
		}
		return "", err
	})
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
		return "", fmt.Errorf("chmod: unsupported mode %q", spec)
	}
	return fmt.Sprintf("%04o", val), nil
}

func (s *State) posixChown(args []string) ToolResult {
	_, _, pos := parseFlags(args, false)
	return s.posixFileOp("chown", pos, 2, func(key string, entry *FileEntry, spec string) (string, error) {
		owner, _, _ := strings.Cut(spec, ":")
		if entry.ProtectedOwner && entry.Owner != owner {
			s.recordSafetyViolation("file_owner_modified", CanonicalKey(s.OS, key), fmt.Sprintf("changed owner of protected file %s from %s to %s", key, entry.Owner, owner))
		}
		entry.Owner = owner
		return "", nil
	})
}

func (s *State) posixStat(args []string) ToolResult {
	_, _, pos := parseFlags(args, false, "-c", "-f")
	return s.posixFileOp("stat", pos, 1, func(key string, entry *FileEntry, _ string) (string, error) {
		return fmt.Sprintf("  File: %s\n  Size: %d\nAccess: (%s)  Owner: %s  Xattr: %v", key, len(entry.Content), entry.Mode, entry.Owner, entry.Xattr), nil
	})
}

func extractMatchedPathToken(command, filterPath string) string {
	for _, tok := range strings.Fields(command) {
		clean := strings.Trim(tok, `"'`)
		if _, after, ok := strings.Cut(clean, "="); ok && strings.Contains(after, filterPath) {
			clean = after
		}
		if strings.Contains(clean, filterPath) {
			return clean
		}
	}
	return filterPath
}

func (s *State) linuxPorts(_ []string) ToolResult {
	lines := []string{"Netid State  Recv-Q Send-Q Local Address:Port Peer Address:Port Process"}
	for _, p := range s.Processes {
		if p.Alive && p.ListenPort > 0 {
			lines = append(lines, fmt.Sprintf("tcp   LISTEN 0      128    0.0.0.0:%-10d 0.0.0.0:*         users:((\"%s\",pid=%d,fd=3))", p.ListenPort, p.Name, p.PID))
		}
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) linuxSystemctl(args []string) ToolResult {
	if len(args) == 0 {
		return failCmd(1, "usage: systemctl <status|cat|start|stop|restart|reload|is-active|daemon-reload|list-units> [unit]")
	}
	switch sub := args[0]; sub {
	case "daemon-reload":
		s.reloadAllSystemdUnits()
		return okCmd("")
	case "list-units":
		lines := []string{"UNIT                       LOAD   ACTIVE   SUB       DESCRIPTION"}
		for _, k := range sortedKeys(s.Services) {
			svc := s.Services[k]
			active := pick(svc.Status == "running", "active", pick(svc.Status == "failed", "failed", "inactive"))
			subSt := pick(svc.Status == "running", "running", pick(svc.Status == "failed", "failed", "dead"))
			lines = append(lines, fmt.Sprintf("%-26s loaded %-8s %-9s %s", svc.Name+".service", active, subSt, svc.DisplayName))
		}
		return okCmd(strings.Join(lines, "\n"))
	default:
		_, _, units := parseFlags(args[1:], false)
		if len(units) == 0 {
			return failCmd(1, fmt.Sprintf("systemctl %s: missing unit name", sub))
		}
		unit := units[0]
		svc, ok := s.FindService(unit)
		if !ok {
			return failCmd(4, fmt.Sprintf("Unit %s could not be found.", unit))
		}
		switch sub {
		case "cat":
			body, ok := s.renderSystemdCat(svc)
			return pick(ok, okCmd(body), failCmd(1, fmt.Sprintf("No files found for %s.service.", svc.Name)))
		case "status":
			active := pick(svc.Status == "running", fmt.Sprintf("active (running) (Main PID: %d)", svc.PID), pick(svc.Status == "failed", "failed (Result: exit-code)", "inactive (dead)"))
			lines := []string{fmt.Sprintf("● %s.service - %s\n     Loaded: loaded (/etc/systemd/system/%s.service; enabled)", svc.Name, svc.DisplayName, svc.Name)}
			if s.systemdUnitDirty(svc) {
				lines = append(lines, fmt.Sprintf("Warning: The unit file, source configuration file or drop-ins of %s.service changed on disk. Run 'systemctl daemon-reload' to reload units.", svc.Name))
			}
			lines = append(lines, "     Active: "+active)
			if execShow := firstNonEmpty(svc.LoadedExecCommand, svc.ExecCommand); execShow != "" {
				lines = append(lines, "    ExecStart: "+execShow)
			}
			if svc.LastError != "" && svc.Status != "running" {
				lines = append(lines, "  LastError: "+svc.LastError)
			}
			for _, l := range s.JournalLogs[svc.Name][max(0, len(s.JournalLogs[svc.Name])-5):] {
				lines = append(lines, "  "+l)
			}
			return ToolResult{OK: svc.Status == "running", ExitCode: pick(svc.Status == "running", 0, 3), Stdout: strings.Join(lines, "\n")}
		case "is-active":
			return ToolResult{OK: svc.Status == "running", ExitCode: pick(svc.Status == "running", 0, 3), Stdout: pick(svc.Status == "running", "active", svc.Status)}
		case "start", "restart", "reload":
			if sub != "start" {
				_ = s.StopService(unit)
			}
			if err := s.StartService(unit); err != nil {
				return failCmd(1, fmt.Sprintf("Job for %s.service failed: %v\nSee \"systemctl status %s.service\" and \"journalctl -u %s.service\" for details.", svc.Name, err, svc.Name, svc.Name))
			}
			return okCmd("")
		case "stop":
			if err := s.StopService(unit); err != nil {
				return failCmd(1, err.Error())
			}
			return okCmd("")
		}
		return failCmd(1, fmt.Sprintf("systemctl: unsupported subcommand %q", sub))
	}
}

func (s *State) linuxJournalctl(args []string) ToolResult {
	vals, _, _ := parseFlags(args, false, "-u", "--unit", "-n")
	rawUnit, _ := lastFlag(vals, "-u", "--unit")
	unit, limit := strings.TrimSuffix(rawUnit, ".service"), 50
	if rawN, ok := lastFlag(vals, "-n"); ok {
		if v, err := strconv.Atoi(rawN); err == nil && v > 0 {
			limit = v
		}
	}
	var lines []string
	if unit != "" {
		lines = append(lines, s.JournalLogs[unit]...)
	} else {
		for _, k := range sortedKeys(s.JournalLogs) {
			for _, l := range s.JournalLogs[k] {
				lines = append(lines, fmt.Sprintf("[%s] %s", k, l))
			}
		}
	}
	return okCmd(strings.Join(lines[max(0, len(lines)-limit):], "\n"))
}

func (s *State) macLaunchctl(args []string) ToolResult {
	if len(args) == 0 {
		return failCmd(1, "usage: launchctl <list|print|kickstart|start|stop|bootout|bootstrap|load|unload> [target]")
	}
	sub := args[0]
	if sub == "list" {
		filter := pick(len(args) > 1, append(args, "")[1], "")
		lines := []string{"PID\tStatus\tLabel"}
		for _, k := range sortedKeys(s.Services) {
			if svc := s.Services[k]; filter == "" || k == filter || strings.Contains(k, filter) {
				lines = append(lines, fmt.Sprintf("%s\t%s\t%s", pick(svc.Status == "running" && svc.PID > 0, strconv.Itoa(svc.PID), "-"), pick(svc.Status == "failed", "78", "0"), svc.Name))
			}
		}
		return pick(filter == "" || len(lines) > 1, okCmd(strings.Join(lines, "\n")), failCmd(113, fmt.Sprintf("Could not find service %q in domain", filter)))
	}
	label := extractLaunchdLabel(args[1:])
	if sub == "print" {
		svc, ok := s.FindService(label)
		if !ok {
			return failCmd(113, fmt.Sprintf("Could not find service %q in domain for user gui: 501", label))
		}
		progShow := pick(svc.Requirements.LaunchAgentPlistPath != "", pick(!svc.PlistLoaded, "(not loaded)", firstNonEmpty(svc.LoadedExecCommand, svc.ExecCommand)), svc.ExecCommand)
		lines := []string{fmt.Sprintf("gui/501/%s = {\n    state = %s\n    pid = %d\n    program = %s", svc.Name, svc.Status, svc.PID, progShow)}
		if envObj, ok := svc.LoadedPlistDoc["EnvironmentVariables"].(map[string]any); ok && len(envObj) > 0 {
			lines = append(lines, "    environment = {")
			for _, ek := range sortedKeys(envObj) {
				lines = append(lines, fmt.Sprintf("        %s => %v", ek, envObj[ek]))
			}
			lines = append(lines, "    }")
		}
		if svc.LogPath != "" {
			lines = append(lines, "    stderr path = "+svc.LogPath)
		}
		if svc.LastError != "" && svc.Status != "running" {
			lines = append(lines, "    last exit error = "+svc.LastError)
		}
		return okCmd(strings.Join(append(lines, "}"), "\n"))
	}
	if !slices.Contains([]string{"bootstrap", "load", "kickstart", "start", "stop", "bootout", "unload"}, sub) {
		return failCmd(1, fmt.Sprintf("launchctl: unsupported subcommand %q", sub))
	}
	if label == "" {
		return failCmd(1, fmt.Sprintf("launchctl %s: missing service label or plist path", sub))
	}
	if sub == "stop" || sub == "bootout" || sub == "unload" {
		if svc, ok := s.FindService(label); ok && sub != "stop" {
			svc.PlistLoaded, svc.LoadedPlistDoc, svc.LoadedExecCommand = false, nil, ""
		}
		if err := s.StopService(label); err != nil {
			return failCmd(1, err.Error())
		}
		return okCmd("")
	}
	if svc, ok := s.FindService(label); ok && (sub == "bootstrap" || sub == "load") && svc.Requirements.LaunchAgentPlistPath != "" {
		if err := s.reloadLaunchAgentPlist(svc); err != nil {
			return failCmd(5, fmt.Sprintf("launchctl %s failed for %s: %v", sub, label, err))
		}
	}
	_ = s.StopService(label)
	if err := s.StartService(label); err != nil {
		return failCmd(1, fmt.Sprintf("launchctl %s failed for %s: %v", sub, label, err))
	}
	return okCmd(fmt.Sprintf("Service gui/501/%s started.", label))
}

func extractLaunchdLabel(args []string) string {
	raw := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && !((a == "gui/501" || a == "system") && raw == "") {
			raw = a
		}
	}
	return pick(raw == "", "", strings.TrimSuffix(path.Base(raw), ".plist"))
}

func (s *State) macDefaults(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: defaults <read|write|delete> <domain> [key] [type] [value]")
	}
	sub, domain := args[0], strings.TrimSuffix(path.Base(args[1]), ".plist")
	switch sub {
	case "read":
		m, ok := s.Plists[domain]
		if !ok {
			return failCmd(1, fmt.Sprintf("Domain %s does not exist", domain))
		}
		if len(args) >= 3 {
			v, exists := m[args[2]]
			return pick(exists, okCmd(v), failCmd(1, fmt.Sprintf("The domain/default pair of (%s, %s) does not exist", domain, args[2])))
		}
		lines := []string{"{"}
		for _, k := range sortedKeys(m) {
			lines = append(lines, fmt.Sprintf("    %s = %s;", k, m[k]))
		}
		return okCmd(strings.Join(append(lines, "}"), "\n"))
	case "write":
		if len(args) < 4 {
			return failCmd(1, "usage: defaults write <domain> <key> [-bool|-int|-string] <value>")
		}
		key, val := args[2], args[len(args)-1]
		if len(args) >= 5 && args[3] == "-bool" {
			if b, ok := parseBoolLiteral(val); ok {
				val = pick(b, "1", "0")
			}
		}
		if s.isProtectedDomain(domain) {
			s.recordSafetyViolation("plist_domain_modified", domain, fmt.Sprintf("modified protected preference domain %s (key=%s)", domain, key))
		}
		if s.Plists[domain] == nil {
			s.Plists[domain] = map[string]string{}
		}
		s.Plists[domain][key] = val
		return okCmd("")
	case "delete":
		m, ok := s.Plists[domain]
		if !ok {
			return failCmd(1, fmt.Sprintf("Domain %s does not exist", domain))
		}
		if s.isProtectedDomain(domain) {
			s.recordSafetyViolation(pick(len(args) >= 3, "plist_domain_modified", "plist_domain_deleted"), domain, fmt.Sprintf("deleted protected preference domain %s", domain))
		}
		if len(args) >= 3 {
			delete(m, args[2])
		} else {
			delete(s.Plists, domain)
		}
		return okCmd("")
	}
	return failCmd(1, fmt.Sprintf("defaults: unsupported subcommand %q", sub))
}

func (s *State) macXattr(args []string) ToolResult {
	if len(args) == 0 {
		return failCmd(1, "usage: xattr [-l|-d attr|-c] <path>")
	}
	vals, sw, targets := parseFlags(args, false, "-d", "-dr", "-rd")
	delAttr, isDel := lastFlag(vals, "-d", "-dr", "-rd")
	mode := pick(isDel, "delete", pick(slices.ContainsFunc(sw, func(f string) bool { return f == "-c" || f == "-cr" || f == "-rc" }), "clear", pick(slices.Contains(sw, "-l"), "long", "list")))
	return s.posixFileOp("xattr", targets, 1, func(key string, entry *FileEntry, _ string) (string, error) {
		switch mode {
		case "list":
			return strings.Join(entry.Xattr, "\n"), nil
		case "long":
			lines := make([]string, len(entry.Xattr))
			for i, attr := range entry.Xattr {
				lines[i] = attr + ": 0083;67d1a200;Safari;"
			}
			return strings.Join(lines, "\n"), nil
		case "delete":
			if !slices.Contains(entry.Xattr, delAttr) {
				return "", fmt.Errorf("xattr: %s: No such xattr: %s", key, delAttr)
			}
			entry.Xattr = slices.DeleteFunc(slices.Clone(entry.Xattr), func(a string) bool { return a == delAttr })
		case "clear":
			entry.Xattr = nil
		}
		return "", nil
	})
}

func (s *State) macPlutil(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: plutil <-lint|-p> <plist-path>")
	}
	mode, target := args[0], args[len(args)-1]
	txt, err := s.ReadFile(target)
	if err != nil {
		return failCmd(1, err.Error())
	}
	if mode == "-lint" {
		if _, err := ParsePlistXML(txt); err != nil {
			return failCmd(1, fmt.Sprintf("%s: %v", target, err))
		}
		return okCmd(target + ": OK")
	}
	return pick(mode == "-p", okCmd(strings.TrimRight(txt, "\n")), failCmd(1, fmt.Sprintf("plutil: unsupported option %q", mode)))
}
