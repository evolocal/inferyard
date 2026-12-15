package osenv

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

func (s *State) cmdGrep(args []string, stdin string) ToolResult {
	ignoreCase := false
	lineNum := false
	invert := false
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.EqualFold(a, "-Pattern") && i+1 < len(args) {
			i++
			pos = append([]string{args[i]}, pos...)
			continue
		}
		if strings.EqualFold(a, "-Path") && i+1 < len(args) {
			i++
			pos = append(pos, args[i])
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			lowFlag := strings.ToLower(a)
			if strings.Contains(lowFlag, "i") {
				ignoreCase = true
			}
			if strings.Contains(a, "n") {
				lineNum = true
			}
			if strings.Contains(a, "v") {
				invert = true
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) == 0 {
		return failCmd(2, "grep: missing pattern")
	}
	pat := pos[0]
	if ignoreCase {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return failCmd(2, "grep: invalid regex: "+err.Error())
	}
	matchText := func(prefix, text string) []string {
		var out []string
		for idx, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			matched := re.MatchString(line)
			if invert {
				matched = !matched
			}
			if matched {
				if lineNum {
					out = append(out, fmt.Sprintf("%s%d:%s", prefix, idx+1, line))
				} else {
					out = append(out, prefix+line)
				}
			}
		}
		return out
	}
	if len(pos) == 1 {
		hits := matchText("", stdin)
		if len(hits) == 0 {
			return failCmd(1, "")
		}
		return okCmd(strings.Join(hits, "\n"))
	}
	var all []string
	for _, p := range pos[1:] {
		txt, rErr := s.ReadFile(p)
		if rErr != nil {
			return failCmd(2, rErr.Error())
		}
		pref := ""
		if len(pos) > 2 {
			pref = p + ":"
		}
		all = append(all, matchText(pref, txt)...)
	}
	if len(all) == 0 {
		return failCmd(1, "")
	}
	return okCmd(strings.Join(all, "\n"))
}

func (s *State) cmdSed(args []string, stdin string) ToolResult {
	inPlace := false
	var expr, filePath string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-i" || strings.HasPrefix(a, "-i") {
			inPlace = true
			if a == "-i" && i+1 < len(args) && args[i+1] == "" {
				i++ // macOS sed -i ''
			}
			continue
		}
		if a == "-e" && i+1 < len(args) {
			i++
			expr = args[i]
			continue
		}
		if expr == "" {
			expr = a
		} else {
			filePath = a
		}
	}
	if !strings.HasPrefix(expr, "s") || len(expr) < 4 {
		return failCmd(2, "sed: only s/old/new/[g] expressions are supported")
	}
	delim := string(expr[1])
	parts := strings.Split(expr[2:], delim)
	if len(parts) < 2 {
		return failCmd(2, "sed: malformed substitution expression")
	}
	oldStr, newStr := parts[0], parts[1]
	global := len(parts) >= 3 && strings.Contains(parts[2], "g")
	text := stdin
	if filePath != "" {
		var err error
		text, err = s.ReadFile(filePath)
		if err != nil {
			return failCmd(1, err.Error())
		}
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if global {
			lines[i] = strings.ReplaceAll(line, oldStr, newStr)
		} else {
			lines[i] = strings.Replace(line, oldStr, newStr, 1)
		}
	}
	replaced := strings.Join(lines, "\n")
	if inPlace && filePath != "" {
		if _, err := s.WriteFile(filePath, replaced, false); err != nil {
			return failCmd(1, err.Error())
		}
		return okCmd("")
	}
	return okCmd(strings.TrimRight(replaced, "\n"))
}

func (s *State) cmdFind(args []string) ToolResult {
	root := s.Cwd
	nameGlob := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "-name" && i+1 < len(args) {
			nameGlob = args[i+1]
			i++
			continue
		}
		if !strings.HasPrefix(args[i], "-") {
			root = args[i]
		}
	}
	normRoot := s.NormalizePath(root)
	var out []string
	for k := range s.Files {
		if !strings.HasPrefix(k, normRoot) {
			continue
		}
		if nameGlob != "" {
			matched, _ := path.Match(nameGlob, path.Base(k))
			if !matched {
				continue
			}
		}
		out = append(out, k)
	}
	return okCmd(strings.Join(out, "\n"))
}
