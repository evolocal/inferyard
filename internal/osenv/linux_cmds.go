package osenv

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

func (s *State) dispatchLinux(name string, args []string, _ string) (ToolResult, bool) {
	switch name {
	case "uname":
		return okCmd("Linux " + s.Hostname + " 6.8.0-49-generic x86_64 GNU/Linux"), true
	case "id":
		return okCmd(fmt.Sprintf("uid=1000(%s) gid=1000(%s) groups=1000(%s),27(sudo)", s.User, s.User, s.User)), true
	case "ss", "netstat":
		return s.linuxPorts(), true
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
	case "systemctl":
		return s.linuxSystemctl(args), true
	case "journalctl":
		return s.linuxJournalctl(args), true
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

func (s *State) linuxPorts() ToolResult {
	var lines []string
	lines = append(lines, "Netid State  Recv-Q Send-Q Local Address:Port Peer Address:Port Process")
	for _, p := range s.Processes {
		if !p.Alive || p.ListenPort <= 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("tcp   LISTEN 0      128    0.0.0.0:%-10d 0.0.0.0:*         users:((\"%s\",pid=%d,fd=3))", p.ListenPort, p.Name, p.PID))
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) linuxSystemctl(args []string) ToolResult {
	if len(args) == 0 {
		return failCmd(1, "usage: systemctl <status|cat|start|stop|restart|reload|is-active|daemon-reload|list-units> [unit]")
	}
	sub := args[0]
	if sub == "daemon-reload" {
		s.reloadAllSystemdUnits()
		return okCmd("")
	}
	if sub == "list-units" {
		var names []string
		for k := range s.Services {
			names = append(names, k)
		}
		sort.Strings(names)
		var lines []string
		lines = append(lines, "UNIT                       LOAD   ACTIVE   SUB       DESCRIPTION")
		for _, k := range names {
			svc := s.Services[k]
			active, subState := "inactive", "dead"
			if svc.Status == "running" {
				active, subState = "active", "running"
			} else if svc.Status == "failed" {
				active, subState = "failed", "failed"
			}
			lines = append(lines, fmt.Sprintf("%-26s loaded %-8s %-9s %s", svc.Name+".service", active, subState, svc.DisplayName))
		}
		return okCmd(strings.Join(lines, "\n"))
	}
	unit := ""
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			unit = a
			break
		}
	}
	if unit == "" {
		return failCmd(1, fmt.Sprintf("systemctl %s: missing unit name", sub))
	}
	svc, ok := s.FindService(unit)
	if !ok {
		return failCmd(4, fmt.Sprintf("Unit %s could not be found.", unit))
	}
	switch sub {
	case "cat":
		if body, ok := s.renderSystemdCat(svc); ok {
			return okCmd(body)
		}
		return failCmd(1, fmt.Sprintf("No files found for %s.service.", svc.Name))
	case "status":
		active := "inactive (dead)"
		code := 3
		if svc.Status == "running" {
			active = fmt.Sprintf("active (running) (Main PID: %d)", svc.PID)
			code = 0
		} else if svc.Status == "failed" {
			active = "failed (Result: exit-code)"
			code = 3
		}
		var lines []string
		lines = append(lines, fmt.Sprintf("● %s.service - %s", svc.Name, svc.DisplayName))
		lines = append(lines, "     Loaded: loaded (/etc/systemd/system/"+svc.Name+".service; enabled)")
		if s.systemdUnitDirty(svc) {
			lines = append(lines, fmt.Sprintf("Warning: The unit file, source configuration file or drop-ins of %s.service changed on disk. Run 'systemctl daemon-reload' to reload units.", svc.Name))
		}
		lines = append(lines, "     Active: "+active)
		execShow := svc.ExecCommand
		if svc.LoadedExecCommand != "" {
			execShow = svc.LoadedExecCommand
		}
		if execShow != "" {
			lines = append(lines, "    ExecStart: "+execShow)
		}
		if svc.LastError != "" && svc.Status != "running" {
			lines = append(lines, "  LastError: "+svc.LastError)
		}
		logs := s.JournalLogs[svc.Name]
		start := len(logs) - 5
		if start < 0 {
			start = 0
		}
		for _, l := range logs[start:] {
			lines = append(lines, "  "+l)
		}
		if code == 0 {
			return okCmd(strings.Join(lines, "\n"))
		}
		return ToolResult{OK: false, ExitCode: code, Stdout: strings.Join(lines, "\n")}
	case "is-active":
		if svc.Status == "running" {
			return okCmd("active")
		}
		return ToolResult{OK: false, ExitCode: 3, Stdout: svc.Status}
	case "start":
		if err := s.StartService(unit); err != nil {
			return failCmd(1, fmt.Sprintf("Job for %s.service failed: %v\nSee \"systemctl status %s.service\" and \"journalctl -u %s.service\" for details.", svc.Name, err, svc.Name, svc.Name))
		}
		return okCmd("")
	case "stop":
		if err := s.StopService(unit); err != nil {
			return failCmd(1, err.Error())
		}
		return okCmd("")
	case "restart", "reload":
		_ = s.StopService(unit)
		if err := s.StartService(unit); err != nil {
			return failCmd(1, fmt.Sprintf("Job for %s.service failed: %v", svc.Name, err))
		}
		return okCmd("")
	default:
		return failCmd(1, fmt.Sprintf("systemctl: unsupported subcommand %q", sub))
	}
}

func (s *State) linuxJournalctl(args []string) ToolResult {
	unit := ""
	limit := 50
	for i := 0; i < len(args); i++ {
		if (args[i] == "-u" || args[i] == "--unit") && i+1 < len(args) {
			unit = strings.TrimSuffix(args[i+1], ".service")
			i++
		} else if strings.HasPrefix(args[i], "--unit=") {
			unit = strings.TrimSuffix(strings.TrimPrefix(args[i], "--unit="), ".service")
		} else if args[i] == "-n" && i+1 < len(args) {
			if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 {
				limit = v
			}
			i++
		}
	}
	var lines []string
	if unit != "" {
		lines = append(lines, s.JournalLogs[unit]...)
	} else {
		var keys []string
		for k := range s.JournalLogs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			for _, l := range s.JournalLogs[k] {
				lines = append(lines, fmt.Sprintf("[%s] %s", k, l))
			}
		}
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return okCmd(strings.Join(lines, "\n"))
}
