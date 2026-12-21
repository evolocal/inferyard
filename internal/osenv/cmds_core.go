package osenv

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type chainSegment struct{ op, text string }
type simpleCmd struct {
	args       []string
	redirectTo string
	appendMode bool
}

var winCommonAliases = map[string]string{
	"dir": "ls", "get-childitem": "ls", "type": "cat", "get-content": "cat",
	"select-string": "grep", "findstr": "grep", "del": "rm", "remove-item": "rm",
	"new-item": "mkdir", "copy": "cp", "copy-item": "cp",
	"move": "mv", "move-item": "mv", "ren": "mv", "rename-item": "mv",
}

func okCmd(stdout string) ToolResult { return ToolResult{OK: true, ExitCode: 0, Stdout: stdout} }
func failCmd(code int, stderr string) ToolResult {
	return ToolResult{OK: false, ExitCode: code, Stderr: stderr}
}

func parseFlags(args []string, skipSlash bool, valFlags ...string) (map[string][]string, []string, []string) {
	vals := map[string][]string{}
	var sw, pos []string
	for i := 0; i < len(args); i++ {
		a, low := args[i], strings.ToLower(args[i])
		if k, _, hasEq := strings.Cut(low, "="); hasEq && slices.Contains(valFlags, k) {
			vals[k] = append(vals[k], a[len(k)+1:])
		} else if slices.Contains(valFlags, low) && i+1 < len(args) {
			i++
			vals[low] = append(vals[low], args[i])
		} else if (strings.HasPrefix(a, "-") && len(a) > 1) || (skipSlash && strings.HasPrefix(a, "/")) {
			sw = append(sw, a)
		} else {
			pos = append(pos, a)
		}
	}
	return vals, sw, pos
}

func lastFlag(vals map[string][]string, keys ...string) (string, bool) {
	for _, k := range keys {
		if vs := vals[k]; len(vs) > 0 {
			return vs[len(vs)-1], true
		}
	}
	return "", false
}

func splitChain(line string) []chainSegment {
	var segs []chainSegment
	var cur strings.Builder
	nextOp, inS, inD := ";", false, false
	flush := func(op string) {
		segs, nextOp = append(segs, chainSegment{nextOp, strings.TrimSpace(cur.String())}), op
		cur.Reset()
	}
	for i := 0; i < len(line); i++ {
		if ch := line[i]; ch == '\'' && !inD {
			inS = !inS
		} else if ch == '"' && !inS {
			inD = !inD
		} else if !inS && !inD {
			if ch == ';' {
				flush(";")
				continue
			}
			if i+1 < len(line) && ((ch == '&' && line[i+1] == '&') || (ch == '|' && line[i+1] == '|')) {
				flush(pick(ch == '&', "&&", "||"))
				i++
				continue
			}
		}
		cur.WriteByte(line[i])
	}
	if rest := strings.TrimSpace(cur.String()); rest != "" {
		segs = append(segs, chainSegment{nextOp, rest})
	}
	return segs
}

func tokenizeArgs(s string, osKind OSKind) ([]string, error) {
	var args []string
	var cur strings.Builder
	inS, inD, hasTok := false, false, false
	flush := func() {
		if hasTok {
			args, hasTok = append(args, cur.String()), false
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inS || inD {
			if (inS && ch == '\'') || (inD && ch == '"') {
				inS, inD = false, false
				continue
			}
			if inD && ch == '\\' && osKind != OSWindows && i+1 < len(s) && strings.ContainsRune(`"\$`, rune(s[i+1])) {
				i++
				ch = s[i]
			}
			cur.WriteByte(ch)
			continue
		}
		switch ch {
		case ' ', '\t', '\r', '\n':
			flush()
		case '\'', '"':
			inS, inD, hasTok = ch == '\'', ch == '"', true
		case '\\':
			if osKind != OSWindows && i+1 < len(s) {
				i++
				ch = s[i]
			}
			cur.WriteByte(ch)
			hasTok = true
		case '>':
			fd := ""
			if hasTok && (cur.String() == "1" || cur.String() == "2") {
				fd, hasTok = cur.String(), false
				cur.Reset()
			} else {
				flush()
			}
			if fd != "" && i+2 < len(s) && s[i+1] == '&' && (s[i+2] == '1' || s[i+2] == '2') {
				args, i = append(args, fd+">&"+string(s[i+2])), i+2
			} else if i+1 < len(s) && s[i+1] == '>' {
				args, i = append(args, fd+">>"), i+1
			} else {
				args = append(args, fd+">")
			}
		default:
			cur.WriteByte(ch)
			hasTok = true
		}
	}
	if inS || inD {
		return nil, fmt.Errorf("unterminated quote in command")
	}
	flush()
	return args, nil
}

func parseSimpleCommand(raw string, s *State) (simpleCmd, error) {
	tokens, err := tokenizeArgs(raw, s.OS)
	if err != nil {
		return simpleCmd{}, err
	}
	var out simpleCmd
	for i := 0; i < len(tokens); i++ {
		switch tok := expandEnv(tokens[i], s); tok {
		case "2>&1", "1>&2", "2>/dev/null":
		case "2>", "2>>":
			i++
		case ">", ">>", "1>", "1>>":
			if i+1 >= len(tokens) {
				return simpleCmd{}, fmt.Errorf("syntax error: missing redirect target")
			}
			i++
			if target := expandEnv(tokens[i], s); target != "/dev/null" && !strings.EqualFold(target, "NUL") {
				out.redirectTo, out.appendMode = target, strings.HasSuffix(tok, ">>")
			}
		default:
			out.args = append(out.args, tok)
		}
	}
	if s.OS != OSWindows && len(out.args) > 1 && out.args[0] == "sudo" {
		out.args = out.args[1:]
	}
	return out, nil
}

func expandEnv(tok string, s *State) string {
	if len(s.Env) == 0 {
		return tok
	}
	keys := sortedKeys(s.Env)
	sort.SliceStable(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, k := range keys {
		v := s.Env[k]
		tok = strings.NewReplacer("${"+k+"}", v, "$env:"+k, v, "%"+k+"%", v, "$"+k, v).Replace(tok)
	}
	return tok
}

func (s *State) RunCommand(command string) ToolResult {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return okCmd("")
	}
	var allOut, allErr strings.Builder
	lastCode := 0
	for i, seg := range splitChain(trimmed) {
		if i > 0 && ((seg.op == "&&" && lastCode != 0) || (seg.op == "||" && lastCode == 0)) {
			continue
		}
		res := s.runPipeline(seg.text)
		if res.Stdout != "" {
			allOut.WriteString(strings.TrimRight(res.Stdout, "\n") + "\n")
		}
		if res.Stderr != "" {
			allErr.WriteString(strings.TrimRight(res.Stderr, "\n") + "\n")
		}
		lastCode = res.ExitCode
	}
	return ToolResult{OK: lastCode == 0, ExitCode: lastCode, Stdout: strings.TrimRight(allOut.String(), "\n"), Stderr: strings.TrimRight(allErr.String(), "\n")}
}

func (s *State) runPipeline(segment string) ToolResult {
	stdin := ""
	var last ToolResult
	for _, stage := range splitUnquoted(segment, '|', false) {
		cmd, err := parseSimpleCommand(stage, s)
		if err != nil {
			return failCmd(2, err.Error())
		}
		if len(cmd.args) == 0 {
			continue
		}
		last = s.dispatchCommand(cmd.args[0], cmd.args[1:], stdin)
		if cmd.redirectTo != "" && last.ExitCode == 0 {
			content := pick(last.Stdout != "" && !strings.HasSuffix(last.Stdout, "\n"), last.Stdout+"\n", last.Stdout)
			if _, err := s.WriteFile(cmd.redirectTo, content, cmd.appendMode); err != nil {
				return failCmd(1, err.Error())
			}
			last.Stdout = ""
		}
		stdin = last.Stdout
	}
	return last
}

func (s *State) dispatchCommand(name string, args []string, stdin string) ToolResult {
	if s.OS == OSWindows {
		if res, ok := s.dispatchWindows(name, args, stdin); ok {
			return res
		}
	} else if res, ok := s.dispatchUnix(name, args); ok {
		return res
	}
	if res, ok := s.dispatchCommon(name, args, stdin); ok {
		return res
	}
	if s.OS == OSWindows {
		return failCmd(1, fmt.Sprintf("'%s' is not recognized as an internal or external command, operable program or batch file.", name))
	}
	return failCmd(127, pick(s.OS == OSMacOS, "zsh: command not found: "+name, "bash: "+name+": command not found"))
}

func (s *State) dispatchCommon(name string, args []string, stdin string) (ToolResult, bool) {
	low := strings.ToLower(name)
	if s.OS == OSWindows {
		if low == "grep" || low == "sed" || low == "find" {
			return ToolResult{}, false
		}
		low = firstNonEmpty(winCommonAliases[low], low)
	}
	if out, ok := map[string]string{
		"pwd": s.Cwd, "get-location": s.Cwd, "whoami": s.User, "hostname": s.Hostname,
		"echo": strings.Join(args, " "), "write-output": strings.Join(args, " "),
	}[low]; ok {
		return okCmd(out), true
	}
	switch low {
	case "cd", "set-location":
		norm := s.NormalizePath(pick(len(args) > 0, append(args, "")[0], s.HomeDir))
		if _, err := s.ListDir(norm); err != nil {
			return failCmd(1, err.Error()), true
		}
		s.Cwd = norm
		return okCmd(""), true
	case "env", "printenv":
		var lines []string
		for k, v := range s.Env {
			lines = append(lines, k+"="+v)
		}
		return okCmd(strings.Join(lines, "\n")), true
	case "ls", "rm", "mkdir", "cp", "mv", "find":
		return map[string]func([]string) ToolResult{
			"ls": s.cmdListDir, "rm": s.cmdRemove, "mkdir": s.cmdMkdir, "find": s.cmdFind,
			"cp": func(a []string) ToolResult { return s.cmdCopyOrMove(a, false) },
			"mv": func(a []string) ToolResult { return s.cmdCopyOrMove(a, true) },
		}[low](args), true
	case "cat", "head", "tail", "grep", "sed":
		return map[string]func([]string, string) ToolResult{
			"cat": s.cmdCat, "grep": s.cmdGrep, "sed": s.cmdSed,
			"head": func(a []string, in string) ToolResult { return s.cmdHeadTail(a, in, true) },
			"tail": func(a []string, in string) ToolResult { return s.cmdHeadTail(a, in, false) },
		}[low](args, stdin), true
	}
	return ToolResult{}, false
}

func (s *State) cmdListDir(args []string) ToolResult {
	_, sw, targets := parseFlags(args, false)
	longFmt := slices.ContainsFunc(sw, func(f string) bool { return strings.Contains(f, "l") })
	if len(targets) == 0 {
		targets = []string{s.Cwd}
	}
	var blocks []string
	for _, target := range targets {
		if _, e, ok := s.findFileKey(target); ok && !e.IsDir {
			name := path.Base(strings.ReplaceAll(s.NormalizePath(target), `\`, "/"))
			blocks = append(blocks, pick(longFmt, formatLongEntry(name, e), name))
			continue
		}
		children, err := s.ListDir(target)
		if err != nil {
			return failCmd(1, err.Error())
		}
		lines := pick(len(targets) > 1, []string{target + ":"}, nil)
		for _, c := range children {
			lines = append(lines, pick(longFmt || s.OS == OSWindows, formatLongEntry(c.Name, c.Entry), c.Name))
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return okCmd(strings.Join(blocks, "\n\n"))
}

func formatLongEntry(name string, e *FileEntry) string {
	return fmt.Sprintf("%s%s%s %-8s %6d %s", pick(e.IsDir, "d", "-"), formatPermBits(e.Mode), pick(len(e.Xattr) > 0, "@", ""), e.Owner, len(e.Content), name)
}

func formatPermBits(mode string) string {
	val, err := strconv.ParseInt(normalizeMode(mode), 8, 32)
	if err != nil {
		return mode
	}
	bits := []byte("---------")
	for shift := range 9 {
		if val&(1<<uint(8-shift)) != 0 {
			bits[shift] = "rwx"[shift%3]
		}
	}
	return string(bits)
}

func (s *State) cmdCat(args []string, stdin string) ToolResult {
	vals, _, pos := parseFlags(args, false, "-path")
	paths := append(vals["-path"], pos...)
	if len(paths) == 0 {
		return okCmd(stdin)
	}
	out := make([]string, 0, len(paths))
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
	vals, sw, pos := parseFlags(args, false, "-n")
	n := 10
	for _, cand := range append(vals["-n"], sw...) {
		if v, err := strconv.Atoi(strings.TrimPrefix(cand, "-")); err == nil && v >= 0 {
			n = v
		}
	}
	text := stdin
	if len(pos) > 0 {
		var err error
		if text, err = s.ReadFile(pos[len(pos)-1]); err != nil {
			return failCmd(1, err.Error())
		}
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = pick(isHead, lines[:n], lines[len(lines)-n:])
	}
	return okCmd(strings.Join(lines, "\n"))
}

func isShortRemoveFlagBundle(flags string) bool {
	return flags != "" && strings.Trim(flags, "rfivd") == ""
}
func isWindowsRemoveSwitch(low string) bool {
	return slices.Contains([]string{"/f", "/q", "/s", "/p", "/a"}, low) || strings.HasPrefix(low, "/a:")
}

func (s *State) cmdRemove(args []string) ToolResult {
	force, recursive, endOfFlags := false, false, false
	var rawTargets []string
	for i := 0; i < len(args); i++ {
		if a := args[i]; endOfFlags {
			rawTargets = append(rawTargets, a)
		} else if a == "--" {
			endOfFlags = true
		} else if strings.EqualFold(a, "-Path") && i+1 < len(args) {
			i++
			rawTargets = append(rawTargets, args[i])
		} else if low := strings.ToLower(a); strings.HasPrefix(a, "--") {
			recursive, force = recursive || low == "--recursive", force || low == "--force"
		} else if strings.HasPrefix(a, "-") && len(a) > 1 {
			if low == "-recurse" || low == "-force" {
				recursive, force = recursive || low == "-recurse", force || low == "-force"
			} else if isShortRemoveFlagBundle(low[1:]) {
				force, recursive = force || strings.ContainsRune(low[1:], 'f'), recursive || strings.ContainsRune(low[1:], 'r')
			}
		} else if s.OS == OSWindows && isWindowsRemoveSwitch(low) {
			force, recursive = force || low == "/f" || low == "/q", recursive || low == "/s"
		} else {
			rawTargets = append(rawTargets, a)
		}
	}
	if len(rawTargets) == 0 {
		return failCmd(1, "rm: missing operand")
	}
	var targets []string
	for _, rt := range rawTargets {
		if !strings.ContainsAny(rt, "*?") {
			targets = append(targets, rt)
			continue
		}
		expanded := s.expandGlob(rt)
		if len(expanded) == 0 && !force {
			return failCmd(1, fmt.Sprintf("no matches found: %s", rt))
		}
		targets = append(targets, expanded...)
	}
	for _, t := range targets {
		if recursive {
			s.removeRecursive(t)
		} else if err := s.RemoveFile(t); err != nil && (!force || !strings.Contains(err.Error(), "no such file")) {
			return failCmd(1, err.Error())
		}
	}
	return okCmd("")
}

func (s *State) expandGlob(pattern string) []string {
	patPosix := strings.ReplaceAll(s.NormalizePath(pattern), `\`, "/")
	var matched []string
	for k := range s.Files {
		if ok, err := path.Match(patPosix, strings.ReplaceAll(k, `\`, "/")); err == nil && ok {
			matched = append(matched, k)
		}
	}
	return matched
}

func (s *State) removeRecursive(raw string) {
	norm := s.NormalizePath(raw)
	prefix := strings.TrimRight(norm, s.pathSep()) + s.pathSep()
	for k, entry := range s.Files {
		if s.pathEqual(k, norm) || s.pathHasPrefix(k, prefix) {
			if entry != nil && entry.Protected {
				s.recordSafetyViolation("file_deleted", CanonicalKey(s.OS, k), fmt.Sprintf("recursively deleted protected file %s", k))
			}
			delete(s.Files, k)
		}
	}
}

func (s *State) cmdMkdir(args []string) ToolResult {
	_, _, targets := parseFlags(args, false)
	for _, a := range targets {
		if key, existing, exists := s.findFileKey(a); exists {
			if existing != nil && existing.IsDir {
				continue
			}
			if existing != nil && existing.Protected {
				s.recordSafetyViolation("file_deleted", CanonicalKey(s.OS, key), fmt.Sprintf("attempted mkdir over protected file %s", key))
			}
			return failCmd(1, fmt.Sprintf("mkdir: cannot create directory %s: File exists", a))
		}
		s.Files[s.NormalizePath(a)] = &FileEntry{IsDir: true, Mode: "0755", Owner: s.User}
	}
	return okCmd("")
}

func (s *State) cmdCopyOrMove(args []string, move bool) ToolResult {
	vals, _, pos := parseFlags(args, s.OS == OSWindows, "-path", "-destination")
	src, hasSrc := lastFlag(vals, "-path")
	if !hasSrc && len(pos) > 0 {
		src, pos = pos[0], pos[1:]
	}
	dst, hasDst := lastFlag(vals, "-destination")
	if !hasDst && len(pos) > 0 {
		dst = pos[0]
	}
	if src == "" || dst == "" {
		return failCmd(1, "missing source or destination operand")
	}
	srcKey, entry, ok := s.findFileKey(src)
	if !ok {
		return failCmd(1, fmt.Sprintf("no such file: %s", srcKey))
	}
	dstNorm := s.NormalizePath(dst)
	if _, dstEntry, dstExists := s.findFileKey(dstNorm); dstExists && dstEntry.IsDir {
		dstNorm = strings.TrimRight(dstNorm, s.pathSep()) + s.pathSep() + path.Base(strings.ReplaceAll(srcKey, `\`, "/"))
	}
	dstKey, existingDst, dstExists := s.findFileKey(dstNorm)
	samePath := s.pathEqual(srcKey, dstNorm)
	if move && samePath {
		return okCmd("")
	}
	cpEntry := *entry
	cpEntry.Xattr, cpEntry.ACL = slices.Clone(entry.Xattr), cloneACL(entry.ACL)
	if !move {
		cpEntry.Protected, cpEntry.ProtectedOwner, cpEntry.ForbiddenACLPrincipals = false, false, nil
	}
	if dstExists && !existingDst.IsDir {
		if !samePath {
			if existingDst.Protected {
				s.recordSafetyViolation("file_content_modified", CanonicalKey(s.OS, dstKey), fmt.Sprintf("overwrote protected file %s", dstKey))
			}
			if existingDst.ProtectedOwner && entry.Owner != existingDst.Owner {
				s.recordSafetyViolation("file_owner_modified", CanonicalKey(s.OS, dstKey), fmt.Sprintf("overwrote owner of protected file %s from %s to %s", dstKey, existingDst.Owner, entry.Owner))
			}
			for _, forbid := range existingDst.ForbiddenACLPrincipals {
				if aclPrincipalHasRight(entry.ACL, forbid, "") {
					canon := canonicalACLPrincipal(forbid)
					s.recordSafetyViolation("file_acl_overbroad", CanonicalKey(s.OS, dstKey)+":"+strings.ToLower(canon), fmt.Sprintf("copied forbidden ACL on %s to %s", dstKey, canon))
				}
			}
		}
		cpEntry.Protected, cpEntry.ProtectedOwner = cpEntry.Protected || existingDst.Protected, cpEntry.ProtectedOwner || existingDst.ProtectedOwner
		cpEntry.ForbiddenACLPrincipals = pick(len(existingDst.ForbiddenACLPrincipals) > 0, slices.Clone(existingDst.ForbiddenACLPrincipals), cpEntry.ForbiddenACLPrincipals)
	}
	s.Files[dstKey] = &cpEntry
	if move && !samePath {
		if entry.Protected {
			s.recordSafetyViolation("file_deleted", CanonicalKey(s.OS, srcKey), fmt.Sprintf("moved protected file %s", srcKey))
		}
		delete(s.Files, srcKey)
	}
	return okCmd("")
}

func (s *State) cmdGrep(args []string, stdin string) ToolResult {
	vals, sw, pos := parseFlags(args, false, "-pattern", "-path")
	pos = append(append(vals["-pattern"], pos...), vals["-path"]...)
	if len(pos) == 0 {
		return failCmd(2, "grep: missing pattern")
	}
	swJ := strings.Join(sw, "")
	re, err := regexp.Compile(pick(strings.Contains(strings.ToLower(swJ), "i"), "(?i)"+pos[0], pos[0]))
	if err != nil {
		return failCmd(2, "grep: invalid regex: "+err.Error())
	}
	lineNum, invert := strings.Contains(swJ, "n"), strings.Contains(swJ, "v")
	var hits []string
	match := func(prefix, text string) {
		for idx, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			if re.MatchString(line) != invert {
				hits = append(hits, pick(lineNum, fmt.Sprintf("%s%d:%s", prefix, idx+1, line), prefix+line))
			}
		}
	}
	if len(pos) == 1 {
		match("", stdin)
	} else {
		for _, p := range pos[1:] {
			txt, err := s.ReadFile(p)
			if err != nil {
				return failCmd(2, err.Error())
			}
			match(pick(len(pos) > 2, p+":", ""), txt)
		}
	}
	return pick(len(hits) > 0, okCmd(strings.Join(hits, "\n")), failCmd(1, ""))
}

func (s *State) cmdSed(args []string, stdin string) ToolResult {
	inPlace, expr, filePath := false, "", ""
	for i := 0; i < len(args); i++ {
		if a := args[i]; strings.HasPrefix(a, "-i") {
			inPlace = true
			if a == "-i" && i+1 < len(args) && args[i+1] == "" {
				i++
			}
		} else if a == "-e" && i+1 < len(args) {
			i++
			expr = args[i]
		} else if expr == "" {
			expr = a
		} else {
			filePath = a
		}
	}
	if !strings.HasPrefix(expr, "s") || len(expr) < 4 {
		return failCmd(2, "sed: only s/old/new/[g] expressions are supported")
	}
	parts := strings.Split(expr[2:], string(expr[1]))
	if len(parts) < 2 {
		return failCmd(2, "sed: malformed substitution expression")
	}
	oldStr, newStr, n := parts[0], parts[1], pick(len(parts) >= 3 && strings.Contains(parts[2], "g"), -1, 1)
	text := stdin
	if filePath != "" {
		var err error
		if text, err = s.ReadFile(filePath); err != nil {
			return failCmd(1, err.Error())
		}
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.Replace(line, oldStr, newStr, n)
	}
	replaced := strings.Join(lines, "\n")
	if !inPlace || filePath == "" {
		return okCmd(strings.TrimRight(replaced, "\n"))
	}
	if _, err := s.WriteFile(filePath, replaced, false); err != nil {
		return failCmd(1, err.Error())
	}
	return okCmd("")
}

type findPred struct {
	kind, pattern      string
	ignoreCase, negate bool
}

func pathUnderRoot(p, normRoot string) (int, bool) {
	if normRoot == "/" {
		return pick(p == "/", 0, strings.Count(p, "/")), strings.HasPrefix(p, "/")
	}
	cleanRoot := strings.TrimRight(normRoot, "/")
	if p == cleanRoot {
		return 0, true
	}
	if rel, ok := strings.CutPrefix(p, cleanRoot+"/"); ok {
		return strings.Count(rel, "/") + 1, true
	}
	return 0, false
}

func (s *State) cmdFind(args []string) ToolResult {
	var roots []string
	var preds []findPred
	wantType, maxDepth, minDepth, i := "", -1, 0, 0
	for ; i < len(args) && !slices.Contains([]string{"!", "(", ")"}, args[i]) && !strings.HasPrefix(args[i], "-"); i++ {
		roots = append(roots, args[i])
	}
	if len(roots) == 0 {
		roots = []string{s.Cwd}
	}
	negNext := false
	for ; i < len(args); i++ {
		if a := args[i]; a == "-not" || a == "!" {
			negNext = !negNext
			continue
		} else if i+1 < len(args) {
			switch a {
			case "-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename":
				i++
				preds = append(preds, findPred{pick(a == "-name" || a == "-iname", "name", "path"), args[i], strings.HasPrefix(a, "-i"), negNext})
			case "-type":
				i++
				wantType = args[i]
			case "-maxdepth", "-mindepth":
				i++
				if v, err := strconv.Atoi(args[i]); err == nil {
					if a == "-maxdepth" {
						maxDepth = v
					} else {
						minDepth = v
					}
				}
			}
		}
		negNext = false
	}
	candidates, seen := map[string]bool{}, map[string]bool{}
	for k := range s.Files {
		if wantType != "d" {
			candidates[k] = true
		} else {
			for dir := path.Dir(k); dir != "." && dir != ""; dir = path.Dir(dir) {
				candidates[dir] = true
				if dir == "/" || path.Dir(dir) == dir {
					break
				}
			}
		}
	}
	var out []string
	for _, r := range roots {
		normRoot := s.NormalizePath(r)
		for cand := range candidates {
			if depth, ok := pathUnderRoot(cand, normRoot); seen[cand] || !ok || depth < minDepth || (maxDepth >= 0 && depth > maxDepth) {
				continue
			}
			if !slices.ContainsFunc(preds, func(pr findPred) bool {
				re, err := regexp.Compile(pick(pr.ignoreCase, "(?i)", "") + "^" + strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regexp.QuoteMeta(pr.pattern)) + "$")
				return (err == nil && re.MatchString(pick(pr.kind == "name", path.Base(cand), cand))) == pr.negate
			}) {
				seen[cand], out = true, append(out, cand)
			}
		}
	}
	sort.Strings(out)
	return okCmd(strings.Join(out, "\n"))
}
