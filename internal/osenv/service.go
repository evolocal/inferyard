package osenv

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

// FindService performs exact (or case-insensitive on Windows, optional .service suffix on Linux) lookup.
func (s *State) FindService(name string) (*Service, bool) {
	n := strings.TrimSpace(name)
	if s.OS == OSLinux {
		n = strings.TrimSuffix(n, ".service")
	}
	if svc, ok := s.Services[n]; ok {
		return svc, true
	}
	if s.OS == OSWindows {
		for k, svc := range s.Services {
			if strings.EqualFold(k, n) {
				return svc, true
			}
		}
	}
	return nil, false
}

func (s *State) appendServiceLog(svc *Service, line string) {
	if svc.LogPath != "" {
		_, _ = s.WriteFile(svc.LogPath, line+"\n", true)
	}
	if s.JournalLogs == nil {
		s.JournalLogs = map[string][]string{}
	}
	s.JournalLogs[svc.Name] = append(s.JournalLogs[svc.Name], line)
}

// StopService stops a running service and terminates its process.
func (s *State) StopService(name string) error {
	svc, ok := s.FindService(name)
	if !ok {
		return fmt.Errorf("service not found: %s", name)
	}
	if svc.PID > 0 {
		if p := s.FindProcessByPID(svc.PID); p != nil {
			p.Alive = false
		}
		svc.PID = 0
	}
	svc.Status = "stopped"
	s.appendServiceLog(svc, fmt.Sprintf("INFO service %s stopped", svc.Name))
	return nil
}

// StartService validates all configured preconditions before transitioning a service to running.
func (s *State) StartService(name string) error {
	svc, ok := s.FindService(name)
	if !ok {
		return fmt.Errorf("service not found: %s", name)
	}
	if svc.Status == "running" && svc.PID > 0 {
		if p := s.FindProcessByPID(svc.PID); p != nil && p.Alive {
			return nil
		}
	}
	req := svc.Requirements
	for _, dep := range req.DependsOnServices {
		dSvc, ok := s.FindService(dep)
		if !ok || dSvc.Status != "running" {
			return s.failService(svc, fmt.Sprintf("dependency check failed: required service %s is not running", dep))
		}
	}
	if req.LockFileAbsent != "" {
		if _, _, exists := s.findFileKey(req.LockFileAbsent); exists {
			return s.failService(svc, fmt.Sprintf("startup blocked: stale lock file exists at %s", req.LockFileAbsent))
		}
	}
	for fpath, wantMode := range req.FileExactModes {
		_, ef, ok := s.findFileKey(fpath)
		if !ok {
			return s.failService(svc, fmt.Sprintf("required file not found: %s", fpath))
		}
		if normalizeMode(ef.Mode) != normalizeMode(wantMode) {
			return s.failService(svc, fmt.Sprintf("startup aborted: file %s mode check failed (status=1)", fpath))
		}
	}
	if req.ExecPath != "" {
		_, ef, ok := s.findFileKey(req.ExecPath)
		if !ok {
			return s.failService(svc, fmt.Sprintf("executable not found: %s", req.ExecPath))
		}
		if req.ExecMustBeExecutable && !isExecutableMode(ef.Mode) {
			return s.failService(svc, fmt.Sprintf("permission denied executing %s (mode %s lacks execute bit)", req.ExecPath, ef.Mode))
		}
		if req.ExecForbiddenXattr != "" && slices.Contains(ef.Xattr, req.ExecForbiddenXattr) {
			return s.failService(svc, fmt.Sprintf("blocked by Gatekeeper: %s carries extended attribute %s", req.ExecPath, req.ExecForbiddenXattr))
		}
	}
	if req.ConfigPath != "" {
		content, err := s.ReadFile(req.ConfigPath)
		if err != nil {
			return s.failService(svc, fmt.Sprintf("failed to read config %s: %v", req.ConfigPath, err))
		}
		if req.ConfigMustBeValidPlist && !isValidPlistXML(content) {
			return s.failService(svc, fmt.Sprintf("invalid plist XML at %s", req.ConfigPath))
		}
		for _, must := range req.ConfigMustContain {
			if !strings.Contains(content, must) {
				return s.failService(svc, fmt.Sprintf("configuration validation failed for %s (exit status 1)", req.ConfigPath))
			}
		}
		for _, forbid := range req.ConfigMustNotHave {
			if strings.Contains(content, forbid) {
				return s.failService(svc, fmt.Sprintf("configuration validation failed for %s (exit status 1)", req.ConfigPath))
			}
		}
	}
	if req.RegistryPath != "" {
		regKey := s.findRegistryKey(req.RegistryPath)
		regMap := s.Registry[regKey]
		for k, want := range req.RegistryEquals {
			if regMap == nil || regMap[k] != want {
				return s.failService(svc, fmt.Sprintf("startup aborted: invalid registry configuration under %s (exit status 1)", req.RegistryPath))
			}
		}
	}
	effectivePort := svc.ListenPort
	if req.PortEnvKey != "" && len(req.PortEnvFiles) > 0 {
		for _, envPath := range req.PortEnvFiles {
			if txt, err := s.ReadFile(envPath); err == nil {
				if v, found := parseEnvValue(txt, req.PortEnvKey); found {
					if p, pErr := strconv.Atoi(v); pErr == nil && p > 0 {
						effectivePort = p
					}
				}
			}
		}
	}
	if req.PlistDomain != "" {
		plist := s.Plists[req.PlistDomain]
		for k, want := range req.PlistEquals {
			got := ""
			if plist != nil {
				got = plist[k]
			}
			if !strings.EqualFold(got, want) {
				return s.failService(svc, fmt.Sprintf("startup aborted: invalid preference in domain %s (exit status 78)", req.PlistDomain))
			}
		}
		if req.PortFromPlistKey != "" && plist != nil {
			if p, err := strconv.Atoi(strings.TrimSpace(plist[req.PortFromPlistKey])); err == nil && p > 0 {
				effectivePort = p
			}
		}
	}
	if effectivePort > 0 {
		if conflict := s.FindAliveProcessByPort(effectivePort); conflict != nil {
			return s.failService(svc, fmt.Sprintf("bind failed on port %d: address already in use by PID %d (%s)", effectivePort, conflict.PID, conflict.Name))
		}
	}
	s.NextPID++
	pid := s.NextPID
	procName := svc.Name
	if svc.ExecCommand != "" {
		fields := strings.Fields(svc.ExecCommand)
		if len(fields) > 0 {
			procName = path.Base(strings.ReplaceAll(fields[0], `\`, "/"))
		}
	}
	s.Processes = append(s.Processes, &Process{
		PID:        pid,
		Name:       procName,
		Command:    svc.ExecCommand,
		User:       s.User,
		Service:    svc.Name,
		ListenPort: effectivePort,
		Alive:      true,
	})
	svc.PID = pid
	svc.ListenPort = effectivePort
	svc.Status = "running"
	svc.LastError = ""
	s.appendServiceLog(svc, fmt.Sprintf("INFO service %s started (pid=%d, port=%d)", svc.Name, pid, effectivePort))
	return nil
}

func (s *State) failService(svc *Service, reason string) error {
	svc.Status = "failed"
	svc.PID = 0
	svc.LastError = reason
	s.appendServiceLog(svc, "ERROR "+reason)
	return fmt.Errorf("%s", reason)
}

func (s *State) findRegistryKey(raw string) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), "/", `\`), `\`)
	norm = strings.TrimPrefix(norm, "Registry::")
	norm = strings.Replace(norm, "HKLM:", "HKLM", 1)
	norm = strings.Replace(norm, "HKEY_LOCAL_MACHINE", "HKLM", 1)
	for k := range s.Registry {
		if strings.EqualFold(k, norm) {
			return k
		}
	}
	return norm
}

func normalizeMode(m string) string {
	trimmed := strings.TrimSpace(m)
	if len(trimmed) == 3 {
		return "0" + trimmed
	}
	return trimmed
}

func isExecutableMode(m string) bool {
	val, err := strconv.ParseInt(normalizeMode(m), 8, 32)
	if err != nil {
		return false
	}
	return val&0o100 != 0
}

func isValidPlistXML(txt string) bool {
	return strings.Contains(txt, "<plist") &&
		strings.Contains(txt, "</plist>") &&
		strings.Contains(txt, "<dict>") &&
		strings.Contains(txt, "</dict>")
}

func parseEnvValue(txt, key string) (string, bool) {
	val := ""
	found := false
	for _, rawLine := range strings.Split(txt, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		if k == key {
			v := strings.TrimSpace(line[idx+1:])
			v = strings.Trim(v, `"'`)
			val = v
			found = true
		}
	}
	return val, found
}
