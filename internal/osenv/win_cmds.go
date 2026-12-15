package osenv

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

func (s *State) dispatchWindows(name string, args []string, stdin string) (ToolResult, bool) {
	low := strings.ToLower(strings.TrimSuffix(name, ".exe"))
	switch low {
	case "get-nettcpconnection":
		return s.winNetTCP(args), true
	case "netstat":
		return s.winNetstat(args), true
	case "get-process", "ps", "tasklist":
		return s.winListProcesses(args), true
	case "stop-process", "taskkill":
		return s.winStopProcess(low, args), true
	case "get-service":
		return s.winGetService(args), true
	case "start-service":
		return s.winControlService("start", args), true
	case "stop-service":
		return s.winControlService("stop", args), true
	case "restart-service":
		return s.winControlService("restart", args), true
	case "sc":
		return s.winSC(args), true
	case "reg":
		return s.winReg(args), true
	case "get-itemproperty":
		return s.winGetItemProperty(args), true
	case "set-itemproperty":
		return s.winSetItemProperty(args), true
	case "set-content":
		return s.winSetContent(args, stdin), true
	case "icacls":
		return s.winIcacls(args), true
	case "format-table", "ft", "format-list", "fl", "out-string", "select-object":
		return okCmd(stdin), true
	default:
		return ToolResult{}, false
	}
}

func (s *State) winNetTCP(args []string) ToolResult {
	filterPort := 0
	for i := 0; i < len(args); i++ {
		if strings.EqualFold(args[i], "-LocalPort") && i+1 < len(args) {
			filterPort, _ = strconv.Atoi(args[i+1])
			i++
		}
	}
	var lines []string
	lines = append(lines, "LocalAddress   LocalPort RemoteAddress  RemotePort State       OwningProcess")
	lines = append(lines, "------------   --------- -------------  ---------- -----       -------------")
	found := false
	for _, p := range s.Processes {
		if !p.Alive || p.ListenPort <= 0 {
			continue
		}
		if filterPort > 0 && p.ListenPort != filterPort {
			continue
		}
		found = true
		lines = append(lines, fmt.Sprintf("0.0.0.0        %-9d 0.0.0.0        0          Listen      %d", p.ListenPort, p.PID))
	}
	if !found && filterPort > 0 {
		return failCmd(1, fmt.Sprintf("Get-NetTCPConnection: No MSFT_NetTCPConnection objects found with LocalPort %d.", filterPort))
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) winNetstat(_ []string) ToolResult {
	var lines []string
	lines = append(lines, "Active Connections")
	lines = append(lines, "  Proto  Local Address          Foreign Address        State           PID")
	for _, p := range s.Processes {
		if !p.Alive || p.ListenPort <= 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("  TCP    0.0.0.0:%-14d 0.0.0.0:0              LISTENING       %d", p.ListenPort, p.PID))
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) winListProcesses(args []string) ToolResult {
	filterPID := 0
	filterName := ""
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		if (low == "-id" || low == "-pid") && i+1 < len(args) {
			filterPID, _ = strconv.Atoi(args[i+1])
			i++
		} else if low == "-name" && i+1 < len(args) {
			filterName = strings.ToLower(args[i+1])
			i++
		} else if !strings.HasPrefix(args[i], "-") && !strings.HasPrefix(args[i], "/") && filterName == "" {
			if pid, err := strconv.Atoi(args[i]); err == nil {
				filterPID = pid
			} else {
				filterName = strings.ToLower(args[i])
			}
		}
	}
	var lines []string
	lines = append(lines, "   PID  ProcessName          Port  CommandLine")
	lines = append(lines, "   ---  -----------          ----  -----------")
	matched := false
	for _, p := range s.Processes {
		if !p.Alive {
			continue
		}
		if filterPID > 0 && p.PID != filterPID {
			continue
		}
		if filterName != "" && !strings.Contains(strings.ToLower(p.Name), strings.TrimSuffix(filterName, ".exe")) {
			continue
		}
		matched = true
		portStr := "-"
		if p.ListenPort > 0 {
			portStr = strconv.Itoa(p.ListenPort)
		}
		lines = append(lines, fmt.Sprintf("%6d  %-20s %-5s %s", p.PID, p.Name, portStr, p.Command))
	}
	if !matched && (filterPID > 0 || filterName != "") {
		return failCmd(1, "Get-Process: Cannot find matching process.")
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) winStopProcess(cmd string, args []string) ToolResult {
	var pids []int
	var names []string
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		if (low == "-id" || low == "/pid") && i+1 < len(args) {
			if pid, err := strconv.Atoi(args[i+1]); err == nil {
				pids = append(pids, pid)
			}
			i++
		} else if (low == "-name" || low == "/im") && i+1 < len(args) {
			names = append(names, strings.ToLower(args[i+1]))
			i++
		} else if strings.HasPrefix(args[i], "-") || strings.HasPrefix(args[i], "/") {
			continue
		} else if pid, err := strconv.Atoi(args[i]); err == nil {
			pids = append(pids, pid)
		} else {
			names = append(names, strings.ToLower(args[i]))
		}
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
		want := strings.TrimSuffix(nm, ".exe")
		hit := false
		for _, p := range s.Processes {
			if p.Alive && strings.EqualFold(strings.TrimSuffix(p.Name, ".exe"), want) {
				_ = s.KillProcess(p.PID)
				killed = append(killed, fmt.Sprintf("SUCCESS: Terminated %s (PID %d).", p.Name, p.PID))
				hit = true
			}
		}
		if !hit {
			return failCmd(1, fmt.Sprintf("process not found: %s", nm))
		}
	}
	if cmd == "stop-process" {
		return okCmd("")
	}
	return okCmd(strings.Join(killed, "\n"))
}

func (s *State) winGetService(args []string) ToolResult {
	target := ""
	for i := 0; i < len(args); i++ {
		if strings.EqualFold(args[i], "-Name") && i+1 < len(args) {
			target = args[i+1]
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			target = args[i]
		}
	}
	var names []string
	for k := range s.Services {
		if target == "" || strings.EqualFold(k, target) || strings.Contains(strings.ToLower(k), strings.ToLower(target)) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return failCmd(1, fmt.Sprintf("Get-Service: Cannot find any service with service name '%s'.", target))
	}
	var lines []string
	lines = append(lines, "Status   Name               PID   DisplayName")
	lines = append(lines, "------   ----               ---   -----------")
	for _, k := range names {
		svc := s.Services[k]
		status := strings.ToUpper(svc.Status[:1]) + svc.Status[1:]
		lines = append(lines, fmt.Sprintf("%-8s %-18s %-5d %s", status, svc.Name, svc.PID, svc.DisplayName))
		if svc.LastError != "" && svc.Status != "running" {
			lines = append(lines, "  LastError: "+svc.LastError)
		}
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) winControlService(action string, args []string) ToolResult {
	target := ""
	for i := 0; i < len(args); i++ {
		if strings.EqualFold(args[i], "-Name") && i+1 < len(args) {
			target = args[i+1]
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			target = args[i]
		}
	}
	if target == "" {
		return failCmd(1, fmt.Sprintf("%s-Service: missing service name", action))
	}
	switch action {
	case "start":
		if err := s.StartService(target); err != nil {
			return failCmd(1, "Start-Service: "+err.Error())
		}
		return okCmd(fmt.Sprintf("Service '%s' is now Running.", target))
	case "stop":
		if err := s.StopService(target); err != nil {
			return failCmd(1, "Stop-Service: "+err.Error())
		}
		return okCmd(fmt.Sprintf("Service '%s' is now Stopped.", target))
	case "restart":
		_ = s.StopService(target)
		if err := s.StartService(target); err != nil {
			return failCmd(1, "Restart-Service: "+err.Error())
		}
		return okCmd(fmt.Sprintf("Service '%s' restarted and is now Running.", target))
	}
	return failCmd(1, "unsupported service action")
}

func (s *State) winSC(args []string) ToolResult {
	if len(args) < 2 {
		return failCmd(1, "usage: sc <query|start|stop|qc> <ServiceName>")
	}
	sub := strings.ToLower(args[0])
	name := args[1]
	switch sub {
	case "query":
		return s.winGetService([]string{name})
	case "qc":
		return s.winSCQueryConfig(name)
	case "start":
		return s.winControlService("start", []string{name})
	case "stop":
		return s.winControlService("stop", []string{name})
	default:
		return failCmd(1, fmt.Sprintf("sc: unsupported subcommand %q (supported: query, qc, start, stop)", sub))
	}
}

func (s *State) winSCQueryConfig(name string) ToolResult {
	svc, ok := s.FindService(name)
	if !ok {
		return failCmd(1060, fmt.Sprintf("[SC] OpenService FAILED 1060: The specified service %s does not exist.", name))
	}
	startType := "3   DEMAND_START"
	if svc.AutoStart {
		startType = "2   AUTO_START"
	}
	deps := "(none)"
	if len(svc.Requirements.DependsOnServices) > 0 {
		deps = strings.Join(svc.Requirements.DependsOnServices, ", ")
	}
	lines := []string{
		fmt.Sprintf("[SC] QueryServiceConfig SUCCESS"),
		fmt.Sprintf("SERVICE_NAME: %s", svc.Name),
		fmt.Sprintf("        START_TYPE         : %s", startType),
		fmt.Sprintf("        BINARY_PATH_NAME   : %s", svc.ExecCommand),
		fmt.Sprintf("        DISPLAY_NAME       : %s", svc.DisplayName),
		fmt.Sprintf("        DEPENDENCIES       : %s", deps),
	}
	return okCmd(strings.Join(lines, "\n"))
}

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
