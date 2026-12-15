package osenv

import (
	"fmt"
	"sort"
	"strings"
)

func (s *State) initServiceLoadedState() {
	for _, svc := range s.Services {
		if svc == nil {
			continue
		}
		if svc.Requirements.SystemdUnitPath != "" {
			s.reloadSystemdUnit(svc)
		}
		if svc.Requirements.LaunchAgentPlistPath != "" {
			if err := s.reloadLaunchAgentPlist(svc); err != nil {
				// Invalid initial plist (e.g., macos-02): job is not loaded until fixed and bootstrapped/loaded.
				svc.PlistLoaded = false
				svc.LoadedPlistDoc = nil
				svc.LoadedPlistHash = ""
			}
		}
	}
}

func (s *State) systemdUnitFiles(svc *Service) []string {
	unitPath := svc.Requirements.SystemdUnitPath
	if unitPath == "" {
		unitPath = "/etc/systemd/system/" + svc.Name + ".service"
	}
	var paths []string
	if _, _, ok := s.findFileKey(unitPath); ok {
		paths = append(paths, s.NormalizePath(unitPath))
	}
	dropinDir := strings.TrimSuffix(s.NormalizePath(unitPath), "/") + ".d/"
	var dropins []string
	for k, e := range s.Files {
		if e == nil || e.IsDir {
			continue
		}
		if strings.HasPrefix(k, dropinDir) && strings.HasSuffix(k, ".conf") {
			dropins = append(dropins, k)
		}
	}
	sort.Strings(dropins)
	return append(paths, dropins...)
}

func (s *State) computeSystemdUnitHash(svc *Service) string {
	paths := s.systemdUnitFiles(svc)
	var b strings.Builder
	for _, p := range paths {
		if txt, err := s.ReadFile(p); err == nil {
			b.WriteString(p)
			b.WriteByte('\x00')
			b.WriteString(txt)
			b.WriteByte('\x00')
		}
	}
	return sha256Hex(b.String())
}

func (s *State) systemdUnitDirty(svc *Service) bool {
	if svc.Requirements.SystemdUnitPath == "" || svc.LoadedUnitHash == "" {
		return false
	}
	return s.computeSystemdUnitHash(svc) != svc.LoadedUnitHash
}

func (s *State) reloadAllSystemdUnits() {
	for _, svc := range s.Services {
		if svc != nil && (svc.Requirements.SystemdUnitPath != "" || s.hasSystemdUnitOnDisk(svc)) {
			s.reloadSystemdUnit(svc)
		}
	}
}

func (s *State) hasSystemdUnitOnDisk(svc *Service) bool {
	_, _, ok := s.findFileKey("/etc/systemd/system/" + svc.Name + ".service")
	return ok
}

func (s *State) reloadSystemdUnit(svc *Service) {
	paths := s.systemdUnitFiles(svc)
	if len(paths) == 0 {
		return
	}
	execCmd := svc.ExecCommand
	envMap := map[string]string{}
	var envFiles []string
	for _, p := range paths {
		txt, err := s.ReadFile(p)
		if err != nil {
			continue
		}
		section := ""
		for _, rawLine := range strings.Split(txt, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = strings.TrimSpace(line[1 : len(line)-1])
				continue
			}
			if section != "Service" {
				continue
			}
			eq := strings.IndexByte(line, '=')
			if eq <= 0 {
				continue
			}
			k := strings.TrimSpace(line[:eq])
			v := strings.TrimSpace(line[eq+1:])
			switch k {
			case "ExecStart":
				if v == "" {
					execCmd = ""
				} else {
					execCmd = v
				}
			case "EnvironmentFile":
				if v == "" {
					envFiles = nil
				} else {
					envFiles = append(envFiles, v)
				}
			case "Environment":
				if v == "" {
					envMap = map[string]string{}
				} else {
					parseSystemdEnvironmentLine(v, envMap)
				}
			}
		}
	}
	svc.LoadedExecCommand = execCmd
	svc.LoadedEnv = envMap
	svc.LoadedEnvFiles = envFiles
	svc.LoadedUnitHash = s.computeSystemdUnitHash(svc)
}

func parseSystemdEnvironmentLine(val string, dst map[string]string) {
	tokens := splitQuotedTokens(val)
	for _, tok := range tokens {
		tok = strings.Trim(tok, `"'`)
		eq := strings.IndexByte(tok, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(tok[:eq])
		v := strings.TrimSpace(tok[eq+1:])
		if k != "" {
			dst[k] = v
		}
	}
}

func (s *State) renderSystemdCat(svc *Service) (string, bool) {
	paths := s.systemdUnitFiles(svc)
	if len(paths) == 0 {
		return "", false
	}
	var blocks []string
	for _, p := range paths {
		txt, err := s.ReadFile(p)
		if err != nil {
			continue
		}
		blocks = append(blocks, "# "+p+"\n"+strings.TrimRight(txt, "\n"))
	}
	if len(blocks) == 0 {
		return "", false
	}
	return strings.Join(blocks, "\n\n"), true
}

// effectiveSystemdEnv merges loaded systemd environment per systemd.exec(5):
// Environment= entries apply first, then EnvironmentFile= entries override them in declaration order.
func (s *State) effectiveSystemdEnv(svc *Service) (map[string]string, error) {
	merged := map[string]string{}
	for k, v := range svc.LoadedEnv {
		merged[k] = v
	}
	envFiles := svc.LoadedEnvFiles
	if len(envFiles) == 0 {
		envFiles = svc.Requirements.PortEnvFiles
	}
	for _, rawP := range envFiles {
		optional := strings.HasPrefix(rawP, "-")
		cleanP := strings.TrimPrefix(rawP, "-")
		txt, err := s.ReadFile(cleanP)
		if err != nil {
			if optional {
				continue
			}
			return nil, fmt.Errorf("failed to load EnvironmentFile %s: %v", cleanP, err)
		}
		parsed, pErr := parseKeyValueStrict(txt, true)
		if pErr != nil {
			return nil, fmt.Errorf("invalid EnvironmentFile %s: %v", cleanP, pErr)
		}
		for k, v := range parsed {
			merged[k] = v
		}
	}
	return merged, nil
}

func (s *State) validateLoadedSystemdEnvFiles(svc *Service) error {
	for _, rawP := range svc.LoadedEnvFiles {
		optional := strings.HasPrefix(rawP, "-")
		cleanP := strings.TrimPrefix(rawP, "-")
		txt, err := s.ReadFile(cleanP)
		if err != nil {
			if optional {
				continue
			}
			return fmt.Errorf("failed to load EnvironmentFile %s: %v", cleanP, err)
		}
		if _, pErr := parseKeyValueStrict(txt, true); pErr != nil {
			return fmt.Errorf("invalid EnvironmentFile %s: %v", cleanP, pErr)
		}
	}
	return nil
}

func (s *State) reloadLaunchAgentPlist(svc *Service) error {
	plistPath := svc.Requirements.LaunchAgentPlistPath
	if plistPath == "" {
		return nil
	}
	txt, err := s.ReadFile(plistPath)
	if err != nil {
		return err
	}
	doc, err := ParsePlistXML(txt)
	if err != nil {
		return fmt.Errorf("invalid plist XML at %s: %w", plistPath, err)
	}
	svc.LoadedPlistDoc = doc
	svc.LoadedPlistHash = sha256Hex(txt)
	svc.PlistLoaded = true
	if prog := ExtractLaunchAgentProgram(doc); prog != "" {
		svc.LoadedExecCommand = prog
	} else {
		svc.LoadedExecCommand = ""
	}
	return nil
}

func (s *State) dirExistsInState(rawPath string) bool {
	norm := s.NormalizePath(rawPath)
	if _, entry, ok := s.findFileKey(norm); ok && entry.IsDir {
		return true
	}
	sep := "/"
	if s.OS == OSWindows {
		sep = `\`
	}
	prefix := strings.TrimRight(norm, sep) + sep
	for k := range s.Files {
		cmpK, cmpP := k, prefix
		if s.OS == OSWindows {
			cmpK, cmpP = strings.ToLower(k), strings.ToLower(prefix)
		}
		if strings.HasPrefix(cmpK, cmpP) && len(k) > len(prefix) {
			return true
		}
	}
	return false
}

func extractFlagValueFromExec(execCmd, flag string) string {
	tokens := splitQuotedTokens(execCmd)
	for i := 0; i < len(tokens); i++ {
		tok := strings.Trim(tokens[i], `"'`)
		if tok == flag && i+1 < len(tokens) {
			return strings.Trim(tokens[i+1], `"'`)
		}
		if strings.HasPrefix(tok, flag+"=") {
			return strings.Trim(strings.TrimPrefix(tok, flag+"="), `"'`)
		}
	}
	return ""
}

func splitQuotedTokens(line string) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if !inSingle && !inDouble && (ch == ' ' || ch == '\t') {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
