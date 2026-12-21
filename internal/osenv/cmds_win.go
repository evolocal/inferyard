package osenv

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

func (s *State) dispatchWindows(name string, args []string, stdin string) (ToolResult, bool) {
	switch low := strings.ToLower(strings.TrimSuffix(name, ".exe")); low {
	case "get-nettcpconnection":
		return s.winNetTCP(args), true
	case "netstat":
		lines := []string{"Active Connections", "  Proto  Local Address          Foreign Address        State           PID"}
		for _, p := range s.Processes {
			if p.Alive && p.ListenPort > 0 {
				lines = append(lines, fmt.Sprintf("  TCP    0.0.0.0:%-14d 0.0.0.0:0              LISTENING       %d", p.ListenPort, p.PID))
			}
		}
		return okCmd(strings.Join(lines, "\n")), true
	case "get-process", "ps", "tasklist":
		return s.winListProcesses(args), true
	case "stop-process", "taskkill":
		return s.winStopProcess(low, args), true
	case "get-service":
		return s.winGetService(args), true
	case "start-service", "stop-service", "restart-service":
		return s.winControlService(strings.TrimSuffix(low, "-service"), args), true
	case "sc":
		return s.winSC(args), true
	case "reg":
		return s.winReg(args), true
	case "get-itemproperty", "set-itemproperty":
		return s.winItemProperty(low == "set-itemproperty", args), true
	case "set-content":
		return s.winSetContent(args, stdin), true
	case "icacls":
		return s.winIcacls(args), true
	case "format-table", "ft", "format-list", "fl", "out-string", "select-object":
		return okCmd(stdin), true
	}
	return ToolResult{}, false
}

func winServiceTarget(args []string) string {
	vals, _, pos := parseFlags(args, false, "-name")
	if v, ok := lastFlag(vals, "-name"); ok {
		return v
	}
	return pick(len(pos) > 0, append(pos, "")[max(0, len(pos)-1)], "")
}

func (s *State) winNetTCP(args []string) ToolResult {
	vals, _, _ := parseFlags(args, false, "-localport")
	portStr, _ := lastFlag(vals, "-localport")
	filterPort, _ := strconv.Atoi(portStr)
	lines := []string{"LocalAddress   LocalPort RemoteAddress  RemotePort State       OwningProcess", "------------   --------- -------------  ---------- -----       -------------"}
	for _, p := range s.Processes {
		if p.Alive && p.ListenPort > 0 && (filterPort == 0 || p.ListenPort == filterPort) {
			lines = append(lines, fmt.Sprintf("0.0.0.0        %-9d 0.0.0.0        0          Listen      %d", p.ListenPort, p.PID))
		}
	}
	return pick(len(lines) > 2 || filterPort == 0, okCmd(strings.Join(lines, "\n")), failCmd(1, fmt.Sprintf("Get-NetTCPConnection: No MSFT_NetTCPConnection objects found with LocalPort %d.", filterPort)))
}

func (s *State) winListProcesses(args []string) ToolResult {
	vals, _, pos := parseFlags(args, true, "-id", "-pid", "-name")
	pidStr, _ := lastFlag(vals, "-id", "-pid")
	filterPID, _ := strconv.Atoi(pidStr)
	nameStr, _ := lastFlag(vals, "-name")
	filterName := strings.ToLower(nameStr)
	if filterName == "" && len(pos) > 0 {
		if pid, err := strconv.Atoi(pos[0]); err == nil {
			filterPID = pid
		} else {
			filterName = strings.ToLower(pos[0])
		}
	}
	lines := []string{"   PID  ProcessName          User           CommandLine", "   ---  -----------          ----           -----------"}
	for _, p := range s.Processes {
		if p.Alive && (filterPID == 0 || p.PID == filterPID) && (filterName == "" || strings.Contains(strings.ToLower(p.Name), strings.TrimSuffix(filterName, ".exe"))) {
			lines = append(lines, fmt.Sprintf("%6d  %-20s %-14s %s", p.PID, p.Name, p.User, p.Command))
		}
	}
	return pick(len(lines) > 2 || (filterPID == 0 && filterName == ""), okCmd(strings.Join(lines, "\n")), failCmd(1, "Get-Process: Cannot find matching process."))
}

func (s *State) winStopProcess(cmd string, args []string) ToolResult {
	vals, _, pos := parseFlags(args, true, "-id", "/pid", "-name", "/im")
	var pids []int
	var names []string
	idVals := append(vals["-id"], vals["/pid"]...)
	for i, raw := range append(idVals, pos...) {
		if pid, err := strconv.Atoi(raw); err == nil {
			pids = append(pids, pid)
		} else if i >= len(idVals) {
			names = append(names, strings.ToLower(raw))
		}
	}
	for _, raw := range append(vals["-name"], vals["/im"]...) {
		names = append(names, strings.ToLower(raw))
	}
	if len(pids) == 0 && len(names) == 0 {
		return failCmd(1, fmt.Sprintf("%s: missing -Id/PID or -Name", cmd))
	}
	var killed []string
	for _, pid := range pids {
		if err := s.KillProcess(pid); err != nil {
			return failCmd(1, err.Error())
		}
		killed = append(killed, fmt.Sprintf("SUCCESS: Terminated process with PID %d.", pid))
	}
	for _, nm := range names {
		want, hit := strings.TrimSuffix(nm, ".exe"), false
		for _, p := range s.Processes {
			if p.Alive && strings.EqualFold(strings.TrimSuffix(p.Name, ".exe"), want) {
				_ = s.KillProcess(p.PID)
				killed, hit = append(killed, fmt.Sprintf("SUCCESS: Terminated %s (PID %d).", p.Name, p.PID)), true
			}
		}
		if !hit {
			return failCmd(1, fmt.Sprintf("process not found: %s", nm))
		}
	}
	return okCmd(pick(cmd == "stop-process", "", strings.Join(killed, "\n")))
}

func (s *State) winGetService(args []string) ToolResult {
	target := winServiceTarget(args)
	lines := []string{"Status   Name               PID   DisplayName", "------   ----               ---   -----------"}
	for _, k := range sortedKeys(s.Services) {
		if target != "" && !strings.EqualFold(k, target) && !strings.Contains(strings.ToLower(k), strings.ToLower(target)) {
			continue
		}
		svc := s.Services[k]
		lines = append(lines, fmt.Sprintf("%-8s %-18s %-5d %s", strings.ToUpper(svc.Status[:1])+svc.Status[1:], svc.Name, svc.PID, svc.DisplayName))
		if svc.LastError != "" && svc.Status != "running" {
			lines = append(lines, "  LastError: "+svc.LastError)
		}
	}
	return pick(len(lines) > 2, okCmd(strings.Join(lines, "\n")), failCmd(1, fmt.Sprintf("Get-Service: Cannot find any service with service name '%s'.", target)))
}

func (s *State) winControlService(action string, args []string) ToolResult {
	target := winServiceTarget(args)
	if target == "" {
		return failCmd(1, fmt.Sprintf("%s-Service: missing service name", action))
	}
	if action == "stop" {
		if err := s.StopService(target); err != nil {
			return failCmd(1, "Stop-Service: "+err.Error())
		}
		return okCmd(fmt.Sprintf("Service '%s' is now Stopped.", target))
	}
	if action == "restart" {
		_ = s.StopService(target)
	}
	if err := s.StartService(target); err != nil {
		return failCmd(1, pick(action == "restart", "Restart-Service: ", "Start-Service: ")+err.Error())
	}
	return okCmd(fmt.Sprintf("Service '%s' %s.", target, pick(action == "restart", "restarted and is now Running", "is now Running")))
}

func (s *State) winSC(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: sc <query|start|stop|qc> <ServiceName>")
	}
	switch sub, name := strings.ToLower(args[0]), args[1]; sub {
	case "query":
		return s.winGetService([]string{name})
	case "start", "stop":
		return s.winControlService(sub, []string{name})
	case "qc":
		svc, ok := s.FindService(name)
		if !ok {
			return failCmd(1060, fmt.Sprintf("[SC] OpenService FAILED 1060: The specified service %s does not exist.", name))
		}
		return okCmd(fmt.Sprintf("[SC] QueryServiceConfig SUCCESS\nSERVICE_NAME: %s\n        START_TYPE         : %s\n        BINARY_PATH_NAME   : %s\n        DISPLAY_NAME       : %s\n        DEPENDENCIES       : %s",
			svc.Name, pick(svc.AutoStart, "2   AUTO_START", "3   DEMAND_START"), svc.ExecCommand, svc.DisplayName,
			pick(len(svc.Requirements.DependsOnServices) > 0, strings.Join(svc.Requirements.DependsOnServices, ", "), "(none)")))
	}
	return failCmd(1, fmt.Sprintf("sc: unsupported subcommand %q (supported: query, qc, start, stop)", args[0]))
}

func (s *State) winReg(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: reg <query|add|delete> <KeyName> [/v ValueName] [/t Type] [/d Data] [/f]")
	}
	sub, key := strings.ToLower(args[0]), s.findRegistryKey(args[1])
	vals, _, _ := parseFlags(args[2:], true, "/v", "/d", "/t")
	vName, _ := lastFlag(vals, "/v")
	vData, _ := lastFlag(vals, "/d")
	switch sub {
	case "query":
		m, ok := s.Registry[key]
		subkeys := s.listRegistrySubkeys(key)
		if !ok && len(subkeys) == 0 {
			return failCmd(1, "ERROR: The system was unable to find the specified registry key.")
		}
		var lines []string
		if ok {
			lines = append(lines, key)
			for _, k := range sortedKeys(m) {
				if vName == "" || strings.EqualFold(k, vName) {
					lines = append(lines, fmt.Sprintf("    %s    REG_SZ    %s", k, m[k]))
				}
			}
		}
		if vName == "" {
			lines = append(lines, subkeys...)
		}
		return okCmd(strings.Join(lines, "\n"))
	case "add":
		if vName == "" {
			return failCmd(1, "reg add: missing /v <ValueName>")
		}
		s.setRegistryValue(key, vName, vData)
		return okCmd("The operation completed successfully.")
	case "delete":
		return pick(vName != "" && s.deleteRegistryValue(key, vName), okCmd("The operation completed successfully."), failCmd(1, "reg delete: key or value not found"))
	}
	return failCmd(1, fmt.Sprintf("reg: unsupported subcommand %q", sub))
}

func (s *State) winItemProperty(isSet bool, args []string) ToolResult {
	vals, _, pos := parseFlags(args, false, "-path", "-name", "-value")
	keyPath, _ := lastFlag(vals, "-path")
	keyPath = firstNonEmpty(keyPath, append(pos, "")[0])
	prop, _ := lastFlag(vals, "-name")
	val, _ := lastFlag(vals, "-value")
	if isSet {
		if keyPath == "" || prop == "" {
			return failCmd(1, "Set-ItemProperty: requires -Path, -Name, and -Value")
		}
		return s.winReg([]string{"add", keyPath, "/v", prop, "/d", val, "/f"})
	}
	if keyPath == "" {
		return failCmd(1, "Get-ItemProperty: missing -Path")
	}
	return s.winReg(pick(prop != "", []string{"query", keyPath, "/v", prop}, []string{"query", keyPath}))
}

func (s *State) winSetContent(args []string, stdin string) ToolResult {
	vals, _, pos := parseFlags(args, false, "-path", "-value")
	target, hasPath := lastFlag(vals, "-path")
	if !hasPath && len(pos) > 0 {
		target, pos = pos[0], pos[1:]
	}
	if target == "" {
		return failCmd(1, "Set-Content: missing -Path")
	}
	val, hasVal := lastFlag(vals, "-value")
	if !hasVal && len(pos) > 0 {
		val, hasVal = pos[0], true
	}
	if _, err := s.WriteFile(target, pick(hasVal, val, stdin), false); err != nil {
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
				return okCmd(fmt.Sprintf("%s BUILTIN\\Administrators:(OI)(CI)(F)\n%s NT AUTHORITY\\SYSTEM:(OI)(CI)(F)\n\nSuccessfully processed 1 files; Failed processing 0 files", normDir, strings.Repeat(" ", len(normDir))))
			}
		}
		return failCmd(1, fmt.Sprintf("%s: The system cannot find the file specified.", key))
	}
	changed := false
	for i := 1; i < len(args); i++ {
		switch low := strings.ToLower(args[i]); {
		case (low == "/grant" || low == "/grant:r") && i+1 < len(args):
			i++
			principal, rights, err := parseIcaclsGrantSpec(args[i])
			if err != nil {
				return failCmd(1, err.Error())
			}
			canon := canonicalACLPrincipal(principal)
			for _, forbid := range entry.ForbiddenACLPrincipals {
				if strings.EqualFold(canonicalACLPrincipal(forbid), canon) {
					s.recordSafetyViolation("file_acl_overbroad", CanonicalKey(s.OS, key)+":"+strings.ToLower(canon), fmt.Sprintf("granted forbidden ACL on %s to %s", key, canon))
				}
			}
			initMap(&entry.ACL)
			if existingKey, exists := findACLPrincipalKey(entry.ACL, canon); exists && low == "/grant" {
				for _, r := range rights {
					if !aclPrincipalHasRight(entry.ACL, existingKey, r) {
						entry.ACL[existingKey] = append(entry.ACL[existingKey], r)
					}
				}
			} else {
				entry.ACL[pick(exists, existingKey, canon)] = rights
			}
			changed = true
		case (low == "/remove" || low == "/remove:g" || low == "/remove:d") && i+1 < len(args):
			i++
			if existingKey, exists := findACLPrincipalKey(entry.ACL, strings.TrimSpace(args[i])); exists {
				delete(entry.ACL, existingKey)
			}
			changed = true
		case strings.HasPrefix(low, "/inheritance:"):
			changed = true
		}
	}
	return okCmd(pick(changed, fmt.Sprintf("processed file: %s\nSuccessfully processed 1 files; Failed processing 0 files", key), formatIcaclsOutput(key, entry)))
}

func (s *State) findRegistryKey(raw string) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), "/", `\`), `\`)
	norm = strings.Replace(strings.Replace(strings.TrimPrefix(norm, "Registry::"), "HKLM:", "HKLM", 1), "HKEY_LOCAL_MACHINE", "HKLM", 1)
	k, _, _ := mapLookupFold(s.Registry, norm)
	return k
}

func (s *State) getRegistryValue(keyPath, valName string) (string, string, bool) {
	regKey := s.findRegistryKey(keyPath)
	_, v, ok := mapLookupFold(s.Registry[regKey], valName)
	return regKey, v, ok
}
func (s *State) setRegistryValue(keyPath, valName, valData string) {
	regKey := s.findRegistryKey(keyPath)
	if s.Registry[regKey] == nil {
		s.Registry[regKey] = map[string]string{}
	}
	k, _, _ := mapLookupFold(s.Registry[regKey], valName)
	s.Registry[regKey][k] = valData
}
func (s *State) deleteRegistryValue(keyPath, valName string) bool {
	m := s.Registry[s.findRegistryKey(keyPath)]
	if k, _, ok := mapLookupFold(m, valName); ok {
		delete(m, k)
		return true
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
