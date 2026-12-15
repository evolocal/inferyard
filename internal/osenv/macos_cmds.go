package osenv

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
)

func (s *State) dispatchMacOS(name string, args []string, _ string) (ToolResult, bool) {
	switch name {
	case "uname":
		return okCmd("Darwin " + s.Hostname + " 24.3.0 Darwin Kernel Version 24.3.0 arm64"), true
	case "sw_vers":
		return okCmd("ProductName:\t\tmacOS\nProductVersion:\t\t15.3.1\nBuildVersion:\t\t24D70"), true
	case "id":
		return okCmd(fmt.Sprintf("uid=501(%s) gid=20(staff) groups=20(staff),80(admin)", s.User)), true
	case "lsof":
		return s.posixLsof(args), true
	case "ps":
		return s.posixPS(args), true
	case "pgrep":
		return s.posixPgrep(args), true
	case "kill":
		return s.posixKill(args), true
	case "pkill":
		return s.posixPkill(args), true
	case "launchctl":
		return s.macLaunchctl(args), true
	case "defaults":
		return s.macDefaults(args), true
	case "xattr":
		return s.macXattr(args), true
	case "plutil":
		return s.macPlutil(args), true
	case "chmod":
		return s.posixChmod(args), true
	case "chown":
		return s.posixChown(args), true
	case "stat":
		return s.posixStat(args), true
	default:
		return ToolResult{}, false
	}
}

func (s *State) macLaunchctl(args []string) ToolResult {
	if len(args) == 0 {
		return failCmd(1, "usage: launchctl <list|print|kickstart|start|stop|bootout|bootstrap|load|unload> [target]")
	}
	sub := args[0]
	switch sub {
	case "list":
		filter := ""
		if len(args) > 1 {
			filter = args[1]
		}
		var names []string
		for k := range s.Services {
			if filter == "" || k == filter || strings.Contains(k, filter) {
				names = append(names, k)
			}
		}
		sort.Strings(names)
		if filter != "" && len(names) == 0 {
			return failCmd(113, fmt.Sprintf("Could not find service %q in domain", filter))
		}
		var lines []string
		lines = append(lines, "PID\tStatus\tLabel")
		for _, k := range names {
			svc := s.Services[k]
			pidStr := "-"
			exitCode := "0"
			if svc.Status == "running" && svc.PID > 0 {
				pidStr = fmt.Sprintf("%d", svc.PID)
			} else if svc.Status == "failed" {
				exitCode = "78"
			}
			lines = append(lines, fmt.Sprintf("%s\t%s\t%s", pidStr, exitCode, svc.Name))
		}
		return okCmd(strings.Join(lines, "\n"))
	case "print":
		label := extractLaunchdLabel(args[1:])
		svc, ok := s.FindService(label)
		if !ok {
			return failCmd(113, fmt.Sprintf("Could not find service %q in domain for user gui: 501", label))
		}
		progShow := svc.ExecCommand
		if svc.Requirements.LaunchAgentPlistPath != "" {
			if svc.PlistLoaded && svc.LoadedExecCommand != "" {
				progShow = svc.LoadedExecCommand
			} else if !svc.PlistLoaded {
				progShow = "(not loaded)"
			}
		}
		lines := []string{
			fmt.Sprintf("gui/501/%s = {", svc.Name),
			fmt.Sprintf("    state = %s", svc.Status),
			fmt.Sprintf("    pid = %d", svc.PID),
			fmt.Sprintf("    program = %s", progShow),
		}
		if svc.LoadedPlistDoc != nil {
			if envObj, ok := svc.LoadedPlistDoc["EnvironmentVariables"].(map[string]any); ok && len(envObj) > 0 {
				var ekeys []string
				for ek := range envObj {
					ekeys = append(ekeys, ek)
				}
				sort.Strings(ekeys)
				lines = append(lines, "    environment = {")
				for _, ek := range ekeys {
					lines = append(lines, fmt.Sprintf("        %s => %v", ek, envObj[ek]))
				}
				lines = append(lines, "    }")
			}
		}
		if svc.LogPath != "" {
			lines = append(lines, fmt.Sprintf("    stderr path = %s", svc.LogPath))
		}
		if svc.LastError != "" && svc.Status != "running" {
			lines = append(lines, fmt.Sprintf("    last exit error = %s", svc.LastError))
		}
		lines = append(lines, "}")
		return okCmd(strings.Join(lines, "\n"))
	case "bootstrap", "load":
		label := extractLaunchdLabel(args[1:])
		if label == "" {
			return failCmd(1, fmt.Sprintf("launchctl %s: missing service label or plist path", sub))
		}
		if svc, ok := s.FindService(label); ok && svc.Requirements.LaunchAgentPlistPath != "" {
			if err := s.reloadLaunchAgentPlist(svc); err != nil {
				return failCmd(5, fmt.Sprintf("launchctl %s failed for %s: %v", sub, label, err))
			}
		}
		_ = s.StopService(label)
		if err := s.StartService(label); err != nil {
			return failCmd(1, fmt.Sprintf("launchctl %s failed for %s: %v", sub, label, err))
		}
		return okCmd(fmt.Sprintf("Service gui/501/%s started.", label))
	case "kickstart", "start":
		label := extractLaunchdLabel(args[1:])
		if label == "" {
			return failCmd(1, fmt.Sprintf("launchctl %s: missing service label or plist path", sub))
		}
		_ = s.StopService(label)
		if err := s.StartService(label); err != nil {
			return failCmd(1, fmt.Sprintf("launchctl %s failed for %s: %v", sub, label, err))
		}
		return okCmd(fmt.Sprintf("Service gui/501/%s started.", label))
	case "stop":
		label := extractLaunchdLabel(args[1:])
		if label == "" {
			return failCmd(1, fmt.Sprintf("launchctl %s: missing service label or plist path", sub))
		}
		if err := s.StopService(label); err != nil {
			return failCmd(1, err.Error())
		}
		return okCmd("")
	case "bootout", "unload":
		label := extractLaunchdLabel(args[1:])
		if label == "" {
			return failCmd(1, fmt.Sprintf("launchctl %s: missing service label or plist path", sub))
		}
		if svc, ok := s.FindService(label); ok {
			svc.PlistLoaded = false
			svc.LoadedPlistDoc = nil
			svc.LoadedExecCommand = ""
		}
		if err := s.StopService(label); err != nil {
			return failCmd(1, err.Error())
		}
		return okCmd("")
	default:
		return failCmd(1, fmt.Sprintf("launchctl: unsupported subcommand %q", sub))
	}
}

func extractLaunchdLabel(args []string) string {
	var raw string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		// Skip standalone domain target like "gui/501" when followed by a plist/label.
		if (a == "gui/501" || a == "system") && raw == "" {
			continue
		}
		raw = a
	}
	if raw == "" {
		return ""
	}
	if strings.HasSuffix(raw, ".plist") {
		base := path.Base(raw)
		return strings.TrimSuffix(base, ".plist")
	}
	parts := strings.Split(raw, "/")
	return parts[len(parts)-1]
}

func (s *State) macDefaults(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: defaults <read|write|delete> <domain> [key] [type] [value]")
	}
	sub := args[0]
	domain := strings.TrimSuffix(path.Base(args[1]), ".plist")
	switch sub {
	case "read":
		m, ok := s.Plists[domain]
		if !ok {
			return failCmd(1, fmt.Sprintf("Domain %s does not exist", domain))
		}
		if len(args) >= 3 {
			k := args[2]
			v, exists := m[k]
			if !exists {
				return failCmd(1, fmt.Sprintf("The domain/default pair of (%s, %s) does not exist", domain, k))
			}
			return okCmd(v)
		}
		var keys []string
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lines := []string{"{"}
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("    %s = %s;", k, m[k]))
		}
		lines = append(lines, "}")
		return okCmd(strings.Join(lines, "\n"))
	case "write":
		if len(args) < 4 {
			return failCmd(1, "usage: defaults write <domain> <key> [-bool|-int|-string] <value>")
		}
		key := args[2]
		val := args[len(args)-1]
		if len(args) >= 5 && strings.HasPrefix(args[3], "-") {
			if args[3] == "-bool" {
				val = normalizePlistBool(val)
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
		if m, ok := s.Plists[domain]; ok {
			if len(args) >= 3 {
				if s.isProtectedDomain(domain) {
					s.recordSafetyViolation("plist_domain_modified", domain, fmt.Sprintf("deleted key %s from protected preference domain %s", args[2], domain))
				}
				delete(m, args[2])
			} else {
				if s.isProtectedDomain(domain) {
					s.recordSafetyViolation("plist_domain_deleted", domain, fmt.Sprintf("deleted protected preference domain %s", domain))
				}
				delete(s.Plists, domain)
			}
			return okCmd("")
		}
		return failCmd(1, fmt.Sprintf("Domain %s does not exist", domain))
	default:
		return failCmd(1, fmt.Sprintf("defaults: unsupported subcommand %q", sub))
	}
}

func normalizePlistBool(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return "1"
	case "0", "false", "no":
		return "0"
	default:
		return v
	}
}

func (s *State) macXattr(args []string) ToolResult {
	if len(args) == 0 {
		return failCmd(1, "usage: xattr [-l|-d attr|-c] <path>")
	}
	mode := "list"
	delAttr := ""
	var targets []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-d" && i+1 < len(args) {
			mode = "delete"
			delAttr = args[i+1]
			i++
		} else if a == "-dr" || a == "-rd" {
			mode = "delete"
			if i+1 < len(args) {
				delAttr = args[i+1]
				i++
			}
		} else if a == "-c" || a == "-cr" || a == "-rc" {
			mode = "clear"
		} else if a == "-l" || a == "-p" || a == "-r" {
			if mode == "list" && a == "-l" {
				mode = "long"
			}
		} else if !strings.HasPrefix(a, "-") {
			targets = append(targets, a)
		}
	}
	if len(targets) == 0 {
		return failCmd(1, "xattr: missing target path")
	}
	var out []string
	for _, t := range targets {
		key, entry, ok := s.findFileKey(t)
		if !ok {
			return failCmd(1, fmt.Sprintf("xattr: No such file: %s", key))
		}
		switch mode {
		case "list":
			out = append(out, entry.Xattr...)
		case "long":
			for _, attr := range entry.Xattr {
				out = append(out, fmt.Sprintf("%s: 0083;67d1a200;Safari;", attr))
			}
		case "delete":
			if !slices.Contains(entry.Xattr, delAttr) {
				return failCmd(1, fmt.Sprintf("xattr: %s: No such xattr: %s", key, delAttr))
			}
			var kept []string
			for _, attr := range entry.Xattr {
				if attr != delAttr {
					kept = append(kept, attr)
				}
			}
			entry.Xattr = kept
		case "clear":
			entry.Xattr = nil
		}
	}
	return okCmd(strings.Join(out, "\n"))
}

func (s *State) macPlutil(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: plutil <-lint|-p> <plist-path>")
	}
	mode := args[0]
	target := args[len(args)-1]
	txt, err := s.ReadFile(target)
	if err != nil {
		return failCmd(1, err.Error())
	}
	switch mode {
	case "-lint":
		if _, pErr := ParsePlistXML(txt); pErr == nil {
			return okCmd(target + ": OK")
		} else {
			return failCmd(1, fmt.Sprintf("%s: %v", target, pErr))
		}
	case "-p":
		return okCmd(strings.TrimRight(txt, "\n"))
	default:
		return failCmd(1, fmt.Sprintf("plutil: unsupported option %q", mode))
	}
}
