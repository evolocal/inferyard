package osenv

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
)

func (s *State) FindService(name string) (*Service, bool) {
	n := strings.TrimSpace(name)
	if s.OS == OSLinux {
		n = strings.TrimSuffix(n, ".service")
	}
	if s.OS == OSWindows {
		_, svc, ok := mapLookupFold(s.Services, n)
		return svc, ok
	}
	svc, ok := s.Services[n]
	return svc, ok
}

func (s *State) appendServiceLog(svc *Service, line string) {
	if svc.LogPath != "" {
		_, _ = s.writeFileOpts(svc.LogPath, line+"\n", true, false)
	}
	initMap(&s.JournalLogs)
	s.JournalLogs[svc.Name] = append(s.JournalLogs[svc.Name], line)
}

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
	fail := func(format string, args ...any) error {
		reason := fmt.Sprintf(format, args...)
		svc.Status, svc.PID, svc.LastError = "failed", 0, reason
		s.appendServiceLog(svc, "ERROR "+reason)
		return fmt.Errorf("%s", reason)
	}
	failOp := func(opaqueMsg, format string, args ...any) error {
		if req.OpaqueErrors {
			return fail("%s", opaqueMsg)
		}
		return fail(format, args...)
	}
	stdOpaque := fmt.Sprintf("service %s exited with status %d", svc.Name, pick(s.OS == OSMacOS, 78, 1))

	for _, dep := range req.DependsOnServices {
		if dSvc, ok := s.FindService(dep); !ok || dSvc.Status != "running" {
			return fail("dependency check failed: required service %s is not running", dep)
		}
	}
	if req.LockFileAbsent != "" {
		if _, _, exists := s.findFileKey(req.LockFileAbsent); exists {
			return failOp(stdOpaque, "startup blocked: stale lock file exists at %s", req.LockFileAbsent)
		}
	}
	for fpath, wantMode := range req.FileExactModes {
		if _, ef, ok := s.findFileKey(fpath); !ok {
			return fail("required file not found: %s", fpath)
		} else if normalizeMode(ef.Mode) != normalizeMode(wantMode) {
			return failOp(stdOpaque, "startup aborted: file %s mode check failed (status=1)", fpath)
		}
	}
	for fpath, wantOwner := range req.FileExactOwners {
		if _, ef, ok := s.findFileKey(fpath); !ok {
			return fail("required file not found: %s", fpath)
		} else if ef.Owner != wantOwner {
			return fail("startup aborted: file %s ownership check failed (status=1)", fpath)
		}
	}
	for _, aclChk := range req.FileACLChecks {
		if pass, _ := s.EvalACLCheck(req.ConfigPath, aclChk); !pass {
			return failOp(stdOpaque, "startup aborted: access denied checking permissions for %s (exit status 1)", svc.Name)
		}
	}

	effectiveExecCmd, execPathToCheck := firstNonEmpty(svc.LoadedExecCommand, svc.ExecCommand), req.ExecPath
	if req.LaunchAgentPlistPath != "" {
		if !svc.PlistLoaded || svc.LoadedPlistDoc == nil {
			return fail("launchd job %s is not loaded (fix and load/bootstrap plist)", svc.Name)
		}
		if loadedProg := ExtractLaunchAgentProgram(svc.LoadedPlistDoc); loadedProg == "" {
			return fail("launchd job missing ProgramArguments (exit status 78)")
		} else {
			effectiveExecCmd, execPathToCheck = loadedProg, loadedProg
		}
		for _, pchk := range req.PlistFileChecks {
			if got, ok := LookupPlistField(svc.LoadedPlistDoc, pchk.Key); !ok || got != pchk.Expected {
				return failOp("startup aborted (exit status 78)", "launchd job configuration validation failed for %s (exit status 78)", svc.Name)
			}
		}
	} else {
		for _, pchk := range req.PlistFileChecks {
			if pass, _ := s.EvalPlistFileCheck(req.ConfigPath, pchk); !pass {
				return failOp("startup aborted (exit status 78)", "plist validation failed for %s (exit status 78)", svc.Name)
			}
		}
	}

	if execPathToCheck != "" {
		_, ef, ok := s.findFileKey(execPathToCheck)
		if !ok {
			return fail("executable not found: %s", execPathToCheck)
		}
		if req.ExecMustBeExecutable && !isExecutableMode(ef.Mode) {
			return fail("permission denied executing %s (mode %s lacks execute bit)", execPathToCheck, ef.Mode)
		}
		if req.ExecForbiddenXattr != "" && slices.Contains(ef.Xattr, req.ExecForbiddenXattr) {
			return fail("blocked by Gatekeeper: %s carries extended attribute %s", execPathToCheck, req.ExecForbiddenXattr)
		}
	}

	effectiveConfigPath := req.ConfigPath
	if req.ConfigPathFromExecFlag != "" && effectiveExecCmd != "" {
		effectiveConfigPath = firstNonEmpty(extractFlagValueFromExec(effectiveExecCmd, req.ConfigPathFromExecFlag), effectiveConfigPath)
	}
	if effectiveConfigPath != "" {
		content, err := s.ReadFile(effectiveConfigPath)
		if err != nil {
			return fail("failed to read config %s: %v", effectiveConfigPath, err)
		}
		if req.ConfigMustBeValidPlist {
			if _, pErr := ParsePlistXML(content); pErr != nil {
				return fail("invalid plist XML at %s: %v", effectiveConfigPath, pErr)
			}
		}
		if slices.ContainsFunc(req.ConfigMustContain, func(m string) bool { return !strings.Contains(content, m) }) ||
			slices.ContainsFunc(req.ConfigMustNotHave, func(f string) bool { return strings.Contains(content, f) }) {
			return fail("configuration validation failed for %s (exit status 1)", effectiveConfigPath)
		}
		if req.DirMustExistConfigKey != "" {
			fmtKind, dirVal := firstNonEmpty(req.DirMustExistFormat, "env"), ""
			if fmtKind == "env" || fmtKind == "ini" {
				parsed, pErr := parseKeyValueStrict(content, fmtKind == "env")
				if pErr != nil {
					return fail("configuration syntax error in %s (exit status 1)", effectiveConfigPath)
				}
				dirVal = parsed[req.DirMustExistConfigKey]
			}
			if dirVal == "" || !s.dirExistsInState(dirVal) {
				return fail("configured directory does not exist: %q (exit status 1)", dirVal)
			}
		}
	}
	for _, cchk := range req.ConfigChecks {
		if pass, _ := s.EvalConfigCheck(effectiveConfigPath, cchk); !pass {
			return failOp(stdOpaque, "configuration validation failed for %s (exit status 1)", svc.Name)
		}
	}
	if req.RegistryPath != "" {
		for k, want := range req.RegistryEquals {
			if _, got, ok := s.getRegistryValue(req.RegistryPath, k); !ok || got != want {
				return fail("startup aborted: invalid registry configuration under %s (exit status 1)", req.RegistryPath)
			}
		}
	}
	if err := s.loadKeyValueFiles(svc.LoadedEnvFiles, true, true, nil); err != nil {
		return fail("%v", err)
	}
	if err := s.loadKeyValueFiles(req.RequiredEnvFiles, true, false, nil); err != nil {
		return fail("%v", err)
	}
	if len(req.SystemdEnvEquals) > 0 {
		envMap, err := s.effectiveSystemdEnv(svc)
		if err != nil {
			return fail("%v", err)
		}
		for k, want := range req.SystemdEnvEquals {
			if envMap[k] != want {
				return failOp(stdOpaque, "startup aborted: invalid systemd environment for %s (exit status 1)", svc.Name)
			}
		}
	}

	effectivePort := svc.ListenPort
	if req.PortEnvKey != "" && len(req.PortEnvFiles) > 0 {
		mergedEnv := map[string]string{}
		if err := s.loadKeyValueFiles(req.PortEnvFiles, true, true, mergedEnv); err != nil {
			return fail("%v", err)
		}
		rawPort, ok := mergedEnv[req.PortEnvKey]
		p, pErr := strconv.Atoi(strings.TrimSpace(rawPort))
		if !ok || pErr != nil || p <= 0 || p > 65535 {
			return fail("startup aborted: invalid %s=%q (exit status 1)", req.PortEnvKey, rawPort)
		}
		effectivePort = p
	}
	if req.PlistDomain != "" {
		plist := s.Plists[req.PlistDomain]
		for k, want := range req.PlistEquals {
			if !plistValueEqual(plist[k], want) {
				return fail("startup aborted: invalid preference in domain %s (exit status 78)", req.PlistDomain)
			}
		}
		if p, err := strconv.Atoi(strings.TrimSpace(plist[req.PortFromPlistKey])); req.PortFromPlistKey != "" && err == nil && p > 0 {
			effectivePort = p
		}
	}
	if conflict := s.FindAliveProcessByPort(effectivePort); conflict != nil {
		return fail("bind failed on port %d: address already in use by PID %d (%s)", effectivePort, conflict.PID, conflict.Name)
	}

	s.NextPID++
	pid := s.NextPID
	s.Processes = append(s.Processes, &Process{
		PID: pid, Name: extractExecutableBasename(effectiveExecCmd, svc.Name),
		Command: effectiveExecCmd, User: s.User, Service: svc.Name, ListenPort: effectivePort, Alive: true,
	})
	svc.PID, svc.ListenPort, svc.Status, svc.LastError = pid, effectivePort, "running", ""
	s.appendServiceLog(svc, fmt.Sprintf("INFO service %s started (pid=%d, port=%d)", svc.Name, pid, effectivePort))
	return nil
}

func (s *State) initServiceLoadedState() {
	for _, svc := range s.Services {
		if svc == nil {
			continue
		}
		if svc.Requirements.SystemdUnitPath != "" {
			s.reloadSystemdUnit(svc)
		}
		if svc.Requirements.LaunchAgentPlistPath != "" && s.reloadLaunchAgentPlist(svc) != nil {
			svc.PlistLoaded, svc.LoadedPlistDoc, svc.LoadedPlistHash = false, nil, ""
		}
	}
}

func (s *State) systemdUnitFiles(svc *Service) []string {
	unitPath := firstNonEmpty(svc.Requirements.SystemdUnitPath, "/etc/systemd/system/"+svc.Name+".service")
	norm, dropinDir := s.NormalizePath(unitPath), strings.TrimSuffix(s.NormalizePath(unitPath), "/")+".d/"
	var paths, dropins []string
	if _, _, ok := s.findFileKey(unitPath); ok {
		paths = append(paths, norm)
	}
	for k, e := range s.Files {
		if e != nil && !e.IsDir && strings.HasPrefix(k, dropinDir) && strings.HasSuffix(k, ".conf") {
			dropins = append(dropins, k)
		}
	}
	sort.Strings(dropins)
	return append(paths, dropins...)
}

func (s *State) computeSystemdUnitHash(svc *Service) string {
	var b strings.Builder
	for _, p := range s.systemdUnitFiles(svc) {
		if txt, err := s.ReadFile(p); err == nil {
			b.WriteString(p + "\x00" + txt + "\x00")
		}
	}
	return sha256Hex(b.String())
}
func (s *State) systemdUnitDirty(svc *Service) bool {
	return svc.Requirements.SystemdUnitPath != "" && svc.LoadedUnitHash != "" && s.computeSystemdUnitHash(svc) != svc.LoadedUnitHash
}
func (s *State) reloadAllSystemdUnits() {
	for _, svc := range s.Services {
		if svc != nil {
			s.reloadSystemdUnit(svc)
		}
	}
}

func (s *State) reloadSystemdUnit(svc *Service) {
	paths := s.systemdUnitFiles(svc)
	if len(paths) == 0 {
		return
	}
	execCmd, envMap := svc.ExecCommand, map[string]string{}
	var envFiles []string
	for _, p := range paths {
		txt, err := s.ReadFile(p)
		if err != nil {
			continue
		}
		section := ""
		for _, rawLine := range strings.Split(txt, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || line[0] == '#' || line[0] == ';' {
				continue
			}
			if line[0] == '[' && line[len(line)-1] == ']' {
				section = strings.TrimSpace(line[1 : len(line)-1])
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if section != "Service" || !ok || strings.TrimSpace(k) == "" {
				continue
			}
			switch k, v = strings.TrimSpace(k), strings.TrimSpace(v); k {
			case "ExecStart":
				execCmd = v
			case "EnvironmentFile":
				envFiles = pick(v == "", nil, append(envFiles, v))
			case "Environment":
				if v == "" {
					envMap = map[string]string{}
				} else {
					for _, tok := range splitQuotedTokens(v) {
						if ek, ev, ok := strings.Cut(strings.Trim(tok, `"'`), "="); ok && strings.TrimSpace(ek) != "" {
							envMap[strings.TrimSpace(ek)] = strings.TrimSpace(ev)
						}
					}
				}
			}
		}
	}
	svc.LoadedExecCommand, svc.LoadedEnv, svc.LoadedEnvFiles, svc.LoadedUnitHash = execCmd, envMap, envFiles, s.computeSystemdUnitHash(svc)
}

func (s *State) renderSystemdCat(svc *Service) (string, bool) {
	var blocks []string
	for _, p := range s.systemdUnitFiles(svc) {
		if txt, err := s.ReadFile(p); err == nil {
			blocks = append(blocks, "# "+p+"\n"+strings.TrimRight(txt, "\n"))
		}
	}
	return strings.Join(blocks, "\n\n"), len(blocks) > 0
}

func (s *State) effectiveSystemdEnv(svc *Service) (map[string]string, error) {
	merged := maps.Clone(svc.LoadedEnv)
	initMap(&merged)
	return merged, s.loadKeyValueFiles(pick(len(svc.LoadedEnvFiles) > 0, svc.LoadedEnvFiles, svc.Requirements.PortEnvFiles), true, true, merged)
}

func (s *State) reloadLaunchAgentPlist(svc *Service) error {
	if svc.Requirements.LaunchAgentPlistPath == "" {
		return nil
	}
	txt, err := s.ReadFile(svc.Requirements.LaunchAgentPlistPath)
	if err != nil {
		return err
	}
	doc, err := ParsePlistXML(txt)
	if err != nil {
		return fmt.Errorf("invalid plist XML at %s: %w", svc.Requirements.LaunchAgentPlistPath, err)
	}
	svc.LoadedPlistDoc, svc.LoadedPlistHash, svc.PlistLoaded, svc.LoadedExecCommand = doc, sha256Hex(txt), true, ExtractLaunchAgentProgram(doc)
	return nil
}

func extractFlagValueFromExec(execCmd, flag string) string {
	tokens := splitQuotedTokens(execCmd)
	for i, raw := range tokens {
		if tok := strings.Trim(raw, `"'`); tok == flag && i+1 < len(tokens) {
			return strings.Trim(tokens[i+1], `"'`)
		} else if v, ok := strings.CutPrefix(tok, flag+"="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

func splitQuotedTokens(line string) []string {
	var out []string
	var cur strings.Builder
	inS, inD := false, false
	for i := 0; i < len(line); i++ {
		if ch := line[i]; ch == '\'' && !inD {
			inS = !inS
		} else if ch == '"' && !inS {
			inD = !inD
		} else if !inS && !inD && (ch == ' ' || ch == '\t') {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		} else {
			cur.WriteByte(ch)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func normalizeMode(m string) string { t := strings.TrimSpace(m); return pick(len(t) == 3, "0"+t, t) }
func isExecutableMode(m string) bool {
	val, err := strconv.ParseInt(normalizeMode(m), 8, 32)
	return err == nil && val&0o100 != 0
}
func plistValueEqual(got, want string) bool {
	g, w := strings.TrimSpace(got), strings.TrimSpace(want)
	gb, gOK := parseBoolLiteral(g)
	wb, wOK := parseBoolLiteral(w)
	return strings.EqualFold(g, w) || (gOK && wOK && gb == wb)
}
func parseBoolLiteral(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true, true
	case "0", "false", "no":
		return false, true
	}
	return false, false
}
