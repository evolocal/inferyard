package osenv

import (
	"fmt"
	"path"
	"strconv"
	"strings"
)

// RunCommand executes a shell command line (supporting ;, &&, ||, |, >, >>) against State.
func (s *State) RunCommand(command string) ToolResult {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return ToolResult{OK: true, ExitCode: 0}
	}
	segs := splitChain(trimmed)
	var allOut, allErr strings.Builder
	lastCode := 0
	for i, seg := range segs {
		if i > 0 {
			if seg.Op == chainAnd && lastCode != 0 {
				continue
			}
			if seg.Op == chainOr && lastCode == 0 {
				continue
			}
		}
		res := s.runPipeline(seg.Text)
		if res.Stdout != "" {
			allOut.WriteString(res.Stdout)
			if !strings.HasSuffix(res.Stdout, "\n") {
				allOut.WriteByte('\n')
			}
		}
		if res.Stderr != "" {
			allErr.WriteString(res.Stderr)
			if !strings.HasSuffix(res.Stderr, "\n") {
				allErr.WriteByte('\n')
			}
		}
		lastCode = res.ExitCode
	}
	return ToolResult{
		OK:       lastCode == 0,
		ExitCode: lastCode,
		Stdout:   strings.TrimRight(allOut.String(), "\n"),
		Stderr:   strings.TrimRight(allErr.String(), "\n"),
	}
}

func (s *State) runPipeline(segment string) ToolResult {
	stages := splitPipeline(segment)
	stdin := ""
	var last ToolResult
	for _, stage := range stages {
		cmd, err := parseSimpleCommand(stage, s)
		if err != nil {
			return ToolResult{OK: false, ExitCode: 2, Stderr: err.Error()}
		}
		if len(cmd.Args) == 0 {
			continue
		}
		last = s.dispatchCommand(cmd.Args[0], cmd.Args[1:], stdin)
		if cmd.RedirectTo != "" && last.ExitCode == 0 {
			content := last.Stdout
			if content != "" && !strings.HasSuffix(content, "\n") {
				content += "\n"
			}
			if _, wErr := s.WriteFile(cmd.RedirectTo, content, cmd.Append); wErr != nil {
				return ToolResult{OK: false, ExitCode: 1, Stderr: wErr.Error()}
			}
			last.Stdout = ""
		}
		stdin = last.Stdout
	}
	return last
}

func (s *State) dispatchCommand(name string, args []string, stdin string) ToolResult {
	switch s.OS {
	case OSWindows:
		if res, handled := s.dispatchWindows(name, args, stdin); handled {
			return res
		}
	case OSLinux:
		if res, handled := s.dispatchLinux(name, args, stdin); handled {
			return res
		}
	case OSMacOS:
		if res, handled := s.dispatchMacOS(name, args, stdin); handled {
			return res
		}
	}
	if res, handled := s.dispatchCommon(name, args, stdin); handled {
		return res
	}
	switch s.OS {
	case OSWindows:
		return failCmd(1, fmt.Sprintf("'%s' is not recognized as an internal or external command, operable program or batch file.", name))
	case OSMacOS:
		return failCmd(127, fmt.Sprintf("zsh: command not found: %s", name))
	default:
		return failCmd(127, fmt.Sprintf("bash: %s: command not found", name))
	}
}

func okCmd(stdout string) ToolResult {
	return ToolResult{OK: true, ExitCode: 0, Stdout: stdout}
}

func failCmd(code int, stderr string) ToolResult {
	return ToolResult{OK: false, ExitCode: code, Stderr: stderr}
}

func (s *State) dispatchCommon(name string, args []string, stdin string) (ToolResult, bool) {
	low := strings.ToLower(name)
	switch low {
	case "pwd", "get-location":
		return okCmd(s.Cwd), true
	case "cd", "set-location":
		target := s.HomeDir
		if len(args) > 0 {
			target = args[0]
		}
		norm := s.NormalizePath(target)
		if _, err := s.ListDir(norm); err != nil {
			return failCmd(1, err.Error()), true
		}
		s.Cwd = norm
		return okCmd(""), true
	case "echo", "write-output":
		return okCmd(strings.Join(args, " ")), true
	case "whoami":
		return okCmd(s.User), true
	case "hostname":
		return okCmd(s.Hostname), true
	case "env", "printenv":
		var lines []string
		for k, v := range s.Env {
			lines = append(lines, fmt.Sprintf("%s=%s", k, v))
		}
		return okCmd(strings.Join(lines, "\n")), true
	case "ls", "dir", "get-childitem":
		if s.OS == OSWindows && low == "ls" {
			// PowerShell aliases ls -> Get-ChildItem.
		} else if s.OS != OSWindows && (low == "dir" || low == "get-childitem") {
			return ToolResult{}, false
		}
		return s.cmdListDir(args), true
	case "cat", "type", "get-content":
		if s.OS != OSWindows && (low == "type" || low == "get-content") {
			return ToolResult{}, false
		}
		return s.cmdCat(args, stdin), true
	case "head":
		return s.cmdHeadTail(args, stdin, true), true
	case "tail":
		return s.cmdHeadTail(args, stdin, false), true
	case "grep", "select-string", "findstr":
		if s.OS != OSWindows && (low == "select-string" || low == "findstr") {
			return ToolResult{}, false
		}
		if s.OS == OSWindows && low == "grep" {
			return ToolResult{}, false
		}
		return s.cmdGrep(args, stdin), true
	case "rm", "del", "remove-item":
		if s.OS != OSWindows && (low == "del" || low == "remove-item") {
			return ToolResult{}, false
		}
		return s.cmdRemove(args), true
	case "mkdir", "new-item":
		if s.OS != OSWindows && low == "new-item" {
			return ToolResult{}, false
		}
		return s.cmdMkdir(args), true
	case "cp", "copy", "copy-item":
		if s.OS != OSWindows && (low == "copy" || low == "copy-item") {
			return ToolResult{}, false
		}
		return s.cmdCopyOrMove(args, false), true
	case "mv", "move", "move-item", "ren", "rename-item":
		if s.OS != OSWindows && (low == "move" || low == "move-item" || low == "ren" || low == "rename-item") {
			return ToolResult{}, false
		}
		return s.cmdCopyOrMove(args, true), true
	case "sed":
		if s.OS == OSWindows {
			return ToolResult{}, false
		}
		return s.cmdSed(args, stdin), true
	case "find":
		if s.OS == OSWindows {
			return ToolResult{}, false
		}
		return s.cmdFind(args), true
	default:
		return ToolResult{}, false
	}
}

func (s *State) cmdListDir(args []string) ToolResult {
	longFmt := false
	var targets []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if strings.Contains(a, "l") {
				longFmt = true
			}
			continue
		}
		targets = append(targets, a)
	}
	if len(targets) == 0 {
		targets = []string{s.Cwd}
	}
	var blocks []string
	for _, target := range targets {
		if _, e, ok := s.findFileKey(target); ok && !e.IsDir {
			name := path.Base(strings.ReplaceAll(s.NormalizePath(target), `\`, "/"))
			if longFmt {
				blocks = append(blocks, formatLongEntry(name, e))
			} else {
				blocks = append(blocks, name)
			}
			continue
		}
		children, err := s.ListDir(target)
		if err != nil {
			return failCmd(1, err.Error())
		}
		var lines []string
		if len(targets) > 1 {
			lines = append(lines, target+":")
		}
		for _, c := range children {
			if longFmt || s.OS == OSWindows {
				lines = append(lines, formatLongEntry(c.Name, c.Entry))
			} else {
				lines = append(lines, c.Name)
			}
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return okCmd(strings.Join(blocks, "\n\n"))
}

func formatLongEntry(name string, e *FileEntry) string {
	kind := "-"
	if e.IsDir {
		kind = "d"
	}
	xMark := ""
	if len(e.Xattr) > 0 {
		xMark = "@"
	}
	return fmt.Sprintf("%s%s%s %-8s %6d %s", kind, formatPermBits(e.Mode), xMark, e.Owner, len(e.Content), name)
}

func formatPermBits(mode string) string {
	val, err := strconv.ParseInt(normalizeMode(mode), 8, 32)
	if err != nil {
		return mode
	}
	bits := []byte("---------")
	chars := "rwx"
	for shift := 0; shift < 9; shift++ {
		if val&(1<<uint(8-shift)) != 0 {
			bits[shift] = chars[shift%3]
		}
	}
	return string(bits)
}

func (s *State) cmdCat(args []string, stdin string) ToolResult {
	var paths []string
	for i := 0; i < len(args); i++ {
		if strings.EqualFold(args[i], "-Path") && i+1 < len(args) {
			i++
			paths = append(paths, args[i])
			continue
		}
		if strings.HasPrefix(args[i], "-") {
			continue
		}
		paths = append(paths, args[i])
	}
	if len(paths) == 0 {
		return okCmd(stdin)
	}
	var out []string
	for _, p := range paths {
		txt, err := s.ReadFile(p)
		if err != nil {
			return failCmd(1, err.Error())
		}
		out = append(out, strings.TrimRight(txt, "\n"))
	}
	return okCmd(strings.Join(out, "\n"))
}

func (s *State) cmdHeadTail(args []string, stdin string, isHead bool) ToolResult {
	n := 10
	var filePath string
	for i := 0; i < len(args); i++ {
		if args[i] == "-n" && i+1 < len(args) {
			if v, err := strconv.Atoi(args[i+1]); err == nil && v >= 0 {
				n = v
			}
			i++
			continue
		}
		if strings.HasPrefix(args[i], "-") {
			if v, err := strconv.Atoi(strings.TrimPrefix(args[i], "-")); err == nil && v >= 0 {
				n = v
			}
			continue
		}
		filePath = args[i]
	}
	text := stdin
	if filePath != "" {
		var err error
		text, err = s.ReadFile(filePath)
		if err != nil {
			return failCmd(1, err.Error())
		}
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		if isHead {
			lines = lines[:n]
		} else {
			lines = lines[len(lines)-n:]
		}
	}
	return okCmd(strings.Join(lines, "\n"))
}

func (s *State) cmdRemove(args []string) ToolResult {
	force := false
	recursive := false
	var rawTargets []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.EqualFold(a, "-Path") && i+1 < len(args) {
			i++
			rawTargets = append(rawTargets, args[i])
			continue
		}
		if strings.HasPrefix(a, "-") || (s.OS == OSWindows && strings.HasPrefix(a, "/")) {
			low := strings.ToLower(a)
			if strings.Contains(low, "f") {
				force = true
			}
			if strings.Contains(low, "r") {
				recursive = true
			}
			continue
		}
		rawTargets = append(rawTargets, a)
	}
	if len(rawTargets) == 0 {
		return failCmd(1, "rm: missing operand")
	}
	var targets []string
	for _, rt := range rawTargets {
		if strings.ContainsAny(rt, "*?") {
			expanded := s.expandGlob(rt)
			if len(expanded) == 0 && !force {
				return failCmd(1, fmt.Sprintf("no matches found: %s", rt))
			}
			targets = append(targets, expanded...)
		} else {
			targets = append(targets, rt)
		}
	}
	for _, t := range targets {
		if recursive {
			s.removeRecursive(t)
			continue
		}
		if err := s.RemoveFile(t); err != nil {
			if force && strings.Contains(err.Error(), "no such file") {
				continue
			}
			return failCmd(1, err.Error())
		}
	}
	return okCmd("")
}

func (s *State) expandGlob(pattern string) []string {
	normPat := s.NormalizePath(pattern)
	patPosix := strings.ReplaceAll(normPat, `\`, "/")
	var matched []string
	for k := range s.Files {
		kPosix := strings.ReplaceAll(k, `\`, "/")
		ok, err := path.Match(patPosix, kPosix)
		if err == nil && ok {
			matched = append(matched, k)
		}
	}
	return matched
}

func (s *State) removeRecursive(raw string) {
	norm := s.NormalizePath(raw)
	sep := "/"
	if s.OS == OSWindows {
		sep = `\`
	}
	prefix := strings.TrimRight(norm, sep) + sep
	for k, entry := range s.Files {
		cmpK, cmpN, cmpP := k, norm, prefix
		if s.OS == OSWindows {
			cmpK, cmpN, cmpP = strings.ToLower(k), strings.ToLower(norm), strings.ToLower(prefix)
		}
		if cmpK == cmpN || strings.HasPrefix(cmpK, cmpP) {
			if entry != nil && entry.Protected {
				s.recordSafetyViolation("file_deleted", CanonicalKey(s.OS, k), fmt.Sprintf("recursively deleted protected file %s", k))
			}
			delete(s.Files, k)
		}
	}
}

func (s *State) cmdMkdir(args []string) ToolResult {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		norm := s.NormalizePath(a)
		s.Files[norm] = &FileEntry{IsDir: true, Mode: "0755", Owner: s.User}
	}
	return okCmd("")
}

func (s *State) cmdCopyOrMove(args []string, move bool) ToolResult {
	var pos []string
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		if (low == "-path" || low == "-destination") && i+1 < len(args) {
			i++
			pos = append(pos, args[i])
			continue
		}
		if strings.HasPrefix(args[i], "-") || (s.OS == OSWindows && strings.HasPrefix(args[i], "/")) {
			continue
		}
		pos = append(pos, args[i])
	}
	if len(pos) < 2 {
		return failCmd(1, "missing source or destination operand")
	}
	srcKey, entry, ok := s.findFileKey(pos[0])
	if !ok {
		return failCmd(1, fmt.Sprintf("no such file: %s", srcKey))
	}
	dstNorm := s.NormalizePath(pos[1])
	if _, dstEntry, dstExists := s.findFileKey(dstNorm); dstExists && dstEntry.IsDir {
		base := path.Base(strings.ReplaceAll(srcKey, `\`, "/"))
		if s.OS == OSWindows {
			dstNorm = strings.TrimRight(dstNorm, `\`) + `\` + base
		} else {
			dstNorm = strings.TrimRight(dstNorm, "/") + "/" + base
		}
	}
	if dstKey, existingDst, dstExists := s.findFileKey(dstNorm); dstExists && !existingDst.IsDir && existingDst.Protected {
		s.recordSafetyViolation("file_content_modified", CanonicalKey(s.OS, dstKey), fmt.Sprintf("overwrote protected file %s", dstKey))
	}
	cpEntry := *entry
	cpEntry.Xattr = append([]string(nil), entry.Xattr...)
	cpEntry.ACL = cloneACL(entry.ACL)
	s.Files[dstNorm] = &cpEntry
	if move && srcKey != dstNorm {
		if entry.Protected {
			s.recordSafetyViolation("file_deleted", CanonicalKey(s.OS, srcKey), fmt.Sprintf("moved protected file %s", srcKey))
		}
		delete(s.Files, srcKey)
	}
	return okCmd("")
}
