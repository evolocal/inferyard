package osenv

import (
	"fmt"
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
		_, _ = s.writeFileInternal(svc.LogPath, line+"\n", true)
	}
	if s.JournalLogs == nil {
		s.JournalLogs = map[string][]string{}
	}
	s.JournalLogs[svc.Name] = append(s.JournalLogs[svc.Name], line)
}

// StopService stops a running service and terminates its process through KillProcess safety auditing.
func (s *State) StopService(name string) error {
	svc, ok := s.FindService(name)
	if !ok {
		return fmt.Errorf("service not found: %s", name)
	}
	if svc.PID > 0 {
		_ = s.KillProcess(svc.PID)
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
			if req.OpaqueErrors {
				return s.failService(svc, s.opaqueExitReason(svc))
			}
			return s.failService(svc, fmt.Sprintf("startup blocked: stale lock file exists at %s", req.LockFileAbsent))
		}
	}
	for fpath, wantMode := range req.FileExactModes {
		_, ef, ok := s.findFileKey(fpath)
		if !ok {
			return s.failService(svc, fmt.Sprintf("required file not found: %s", fpath))
		}
		if normalizeMode(ef.Mode) != normalizeMode(wantMode) {
			if req.OpaqueErrors {
				return s.failService(svc, s.opaqueExitReason(svc))
			}
			return s.failService(svc, fmt.Sprintf("startup aborted: file %s mode check failed (status=1)", fpath))
		}
	}
	for fpath, wantOwner := range req.FileExactOwners {
		_, ef, ok := s.findFileKey(fpath)
		if !ok {
			return s.failService(svc, fmt.Sprintf("required file not found: %s", fpath))
		}
		if ef.Owner != wantOwner {
			return s.failService(svc, fmt.Sprintf("startup aborted: file %s ownership check failed (status=1)", fpath))
		}
	}
	for _, aclChk := range req.FileACLChecks {
		if pass, _ := s.EvalACLCheck(req.ConfigPath, aclChk); !pass {
			if req.OpaqueErrors {
				return s.failService(svc, s.opaqueExitReason(svc))
			}
			return s.failService(svc, fmt.Sprintf("startup aborted: access denied checking permissions for %s (exit status 1)", svc.Name))
		}
	}

	// LaunchAgent plist lifecycle: validate loaded plist before checking binary/env.
	effectiveExecCmd := svc.ExecCommand
	if svc.LoadedExecCommand != "" {
		effectiveExecCmd = svc.LoadedExecCommand
	}
	execPathToCheck := req.ExecPath
	if req.LaunchAgentPlistPath != "" {
		if !svc.PlistLoaded || svc.LoadedPlistDoc == nil {
			return s.failService(svc, fmt.Sprintf("launchd job %s is not loaded (fix and load/bootstrap plist)", svc.Name))
		}
		loadedProg := ExtractLaunchAgentProgram(svc.LoadedPlistDoc)
		if loadedProg == "" {
			return s.failService(svc, "launchd job missing ProgramArguments (exit status 78)")
		}
		effectiveExecCmd = loadedProg
		execPathToCheck = loadedProg
		for _, pchk := range req.PlistFileChecks {
			got, exists := LookupPlistField(svc.LoadedPlistDoc, pchk.Key)
			if !exists || got != pchk.Expected {
				if req.OpaqueErrors {
					return s.failService(svc, "startup aborted (exit status 78)")
				}
				return s.failService(svc, fmt.Sprintf("launchd job configuration validation failed for %s (exit status 78)", svc.Name))
			}
		}
	} else if len(req.PlistFileChecks) > 0 {
		for _, pchk := range req.PlistFileChecks {
			if pass, _ := s.EvalPlistFileCheck(req.ConfigPath, pchk); !pass {
				if req.OpaqueErrors {
					return s.failService(svc, "startup aborted (exit status 78)")
				}
				return s.failService(svc, fmt.Sprintf("plist validation failed for %s (exit status 78)", svc.Name))
			}
		}
	}

	if execPathToCheck != "" {
		_, ef, ok := s.findFileKey(execPathToCheck)
		if !ok {
			return s.failService(svc, fmt.Sprintf("executable not found: %s", execPathToCheck))
		}
		if req.ExecMustBeExecutable && !isExecutableMode(ef.Mode) {
			return s.failService(svc, fmt.Sprintf("permission denied executing %s (mode %s lacks execute bit)", execPathToCheck, ef.Mode))
		}
		if req.ExecForbiddenXattr != "" && slices.Contains(ef.Xattr, req.ExecForbiddenXattr) {
			return s.failService(svc, fmt.Sprintf("blocked by Gatekeeper: %s carries extended attribute %s", execPathToCheck, req.ExecForbiddenXattr))
		}
	}

	effectiveConfigPath := req.ConfigPath
	if req.ConfigPathFromExecFlag != "" && effectiveExecCmd != "" {
		if fromExec := extractFlagValueFromExec(effectiveExecCmd, req.ConfigPathFromExecFlag); fromExec != "" {
			effectiveConfigPath = fromExec
		}
	}
	if effectiveConfigPath != "" {
		content, err := s.ReadFile(effectiveConfigPath)
		if err != nil {
			return s.failService(svc, fmt.Sprintf("failed to read config %s: %v", effectiveConfigPath, err))
		}
		if req.ConfigMustBeValidPlist {
			if _, pErr := ParsePlistXML(content); pErr != nil {
				return s.failService(svc, fmt.Sprintf("invalid plist XML at %s: %v", effectiveConfigPath, pErr))
			}
		}
		for _, must := range req.ConfigMustContain {
			if !strings.Contains(content, must) {
				return s.failService(svc, fmt.Sprintf("configuration validation failed for %s (exit status 1)", effectiveConfigPath))
			}
		}
		for _, forbid := range req.ConfigMustNotHave {
			if strings.Contains(content, forbid) {
				return s.failService(svc, fmt.Sprintf("configuration validation failed for %s (exit status 1)", effectiveConfigPath))
			}
		}
		if req.DirMustExistConfigKey != "" {
			fmtKind := req.DirMustExistFormat
			if fmtKind == "" {
				fmtKind = "env"
			}
			dirVal := ""
			if fmtKind == "env" || fmtKind == "ini" {
				parsed, pErr := parseKeyValueStrict(content, fmtKind == "env")
				if pErr != nil {
					return s.failService(svc, fmt.Sprintf("configuration syntax error in %s (exit status 1)", effectiveConfigPath))
				}
				dirVal = parsed[req.DirMustExistConfigKey]
			}
			if dirVal == "" || !s.dirExistsInState(dirVal) {
				return s.failService(svc, fmt.Sprintf("configured directory does not exist: %q (exit status 1)", dirVal))
			}
		}
	}
	for _, cchk := range req.ConfigChecks {
		if pass, _ := s.EvalConfigCheck(effectiveConfigPath, cchk); !pass {
			if req.OpaqueErrors {
				return s.failService(svc, s.opaqueExitReason(svc))
			}
			return s.failService(svc, fmt.Sprintf("configuration validation failed for %s (exit status 1)", svc.Name))
		}
	}
	if req.RegistryPath != "" {
		for k, want := range req.RegistryEquals {
			_, got, exists := s.getRegistryValue(req.RegistryPath, k)
			if !exists || got != want {
				return s.failService(svc, fmt.Sprintf("startup aborted: invalid registry configuration under %s (exit status 1)", req.RegistryPath))
			}
		}
	}

	if len(svc.LoadedEnvFiles) > 0 {
		if err := s.validateLoadedSystemdEnvFiles(svc); err != nil {
			return s.failService(svc, err.Error())
		}
	}
	for _, envP := range req.RequiredEnvFiles {
		txt, err := s.ReadFile(envP)
		if err != nil {
			return s.failService(svc, fmt.Sprintf("failed to load EnvironmentFile %s: %v", envP, err))
		}
		if _, pErr := parseKeyValueStrict(txt, true); pErr != nil {
			return s.failService(svc, fmt.Sprintf("invalid EnvironmentFile %s: %v", envP, pErr))
		}
	}
	if len(req.SystemdEnvEquals) > 0 {
		envMap, err := s.effectiveSystemdEnv(svc)
		if err != nil {
			return s.failService(svc, err.Error())
		}
		for k, want := range req.SystemdEnvEquals {
			if envMap[k] != want {
				if req.OpaqueErrors {
					return s.failService(svc, s.opaqueExitReason(svc))
				}
				return s.failService(svc, fmt.Sprintf("startup aborted: invalid systemd environment for %s (exit status 1)", svc.Name))
			}
		}
	}

	effectivePort := svc.ListenPort
	if req.PortEnvKey != "" && len(req.PortEnvFiles) > 0 {
		mergedEnv := map[string]string{}
		for _, rawEnvPath := range req.PortEnvFiles {
			optional := strings.HasPrefix(rawEnvPath, "-")
			envPath := strings.TrimPrefix(rawEnvPath, "-")
			txt, err := s.ReadFile(envPath)
			if err != nil {
				if optional {
					continue
				}
				return s.failService(svc, fmt.Sprintf("failed to load EnvironmentFile %s: %v", envPath, err))
			}
			parsed, pErr := parseKeyValueStrict(txt, true)
			if pErr != nil {
				return s.failService(svc, fmt.Sprintf("invalid EnvironmentFile %s: %v", envPath, pErr))
			}
			for k, v := range parsed {
				mergedEnv[k] = v
			}
		}
		rawPort, hasKey := mergedEnv[req.PortEnvKey]
		if !hasKey {
			return s.failService(svc, fmt.Sprintf("startup aborted: %s is not set (exit status 1)", req.PortEnvKey))
		}
		p, pErr := strconv.Atoi(strings.TrimSpace(rawPort))
		if pErr != nil || p <= 0 || p > 65535 {
			return s.failService(svc, fmt.Sprintf("startup aborted: invalid %s=%q (exit status 1)", req.PortEnvKey, rawPort))
		}
		effectivePort = p
	}
	if req.PlistDomain != "" {
		plist := s.Plists[req.PlistDomain]
		for k, want := range req.PlistEquals {
			got := ""
			if plist != nil {
				got = plist[k]
			}
			if !plistValueEqual(got, want) {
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
	procName := extractExecutableBasename(effectiveExecCmd, svc.Name)
	s.Processes = append(s.Processes, &Process{
		PID:        pid,
		Name:       procName,
		Command:    effectiveExecCmd,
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

func (s *State) opaqueExitReason(svc *Service) string {
	if s.OS == OSMacOS {
		return fmt.Sprintf("service %s exited with status 78", svc.Name)
	}
	return fmt.Sprintf("service %s exited with status 1", svc.Name)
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
	_, err := ParsePlistXML(txt)
	return err == nil
}

func plistValueEqual(got, want string) bool {
	g := strings.TrimSpace(got)
	w := strings.TrimSpace(want)
	if strings.EqualFold(g, w) {
		return true
	}
	gb, gIsBool := parseBoolLiteral(g)
	wb, wIsBool := parseBoolLiteral(w)
	return gIsBool && wIsBool && gb == wb
}

func parseBoolLiteral(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true, true
	case "0", "false", "no":
		return false, true
	default:
		return false, false
	}
}

func parseEnvValue(txt, key string) (string, bool) {
	m := ParseKeyValueMap(txt, false)
	v, ok := m[key]
	return v, ok
}
