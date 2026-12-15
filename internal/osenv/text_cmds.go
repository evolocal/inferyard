package osenv

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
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

type findPred struct {
	kind       string // "name", "path"
	pattern    string
	ignoreCase bool
	negate     bool
}

func matchFindGlob(pattern, target string, ignoreCase bool) bool {
	var b strings.Builder
	if ignoreCase {
		b.WriteString("(?i)")
	}
	b.WriteString("^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return false
	}
	return re.MatchString(target)
}

func pathUnderRoot(p, normRoot string) (int, bool) {
	if normRoot == "/" {
		if !strings.HasPrefix(p, "/") {
			return 0, false
		}
		trimmed := strings.TrimPrefix(p, "/")
		if trimmed == "" {
			return 0, true
		}
		return len(strings.Split(trimmed, "/")), true
	}
	cleanRoot := strings.TrimRight(normRoot, "/")
	if p == cleanRoot {
		return 0, true
	}
	if strings.HasPrefix(p, cleanRoot+"/") {
		rel := strings.TrimPrefix(p, cleanRoot+"/")
		return len(strings.Split(rel, "/")), true
	}
	return 0, false
}

func (s *State) cmdFind(args []string) ToolResult {
	var roots []string
	var preds []findPred
	wantType := ""
	maxDepth := -1
	minDepth := 0

	i := 0
	for i < len(args) {
		a := args[i]
		if a == "!" || a == "(" || a == ")" || strings.HasPrefix(a, "-") {
			break
		}
		roots = append(roots, a)
		i++
	}
	if len(roots) == 0 {
		roots = []string{s.Cwd}
	}

	negNext := false
	for ; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-not", "!":
			negNext = !negNext
		case "-name", "-iname":
			if i+1 < len(args) {
				i++
				preds = append(preds, findPred{
					kind:       "name",
					pattern:    args[i],
					ignoreCase: a == "-iname",
					negate:     negNext,
				})
			}
			negNext = false
		case "-path", "-ipath", "-wholename", "-iwholename":
			if i+1 < len(args) {
				i++
				preds = append(preds, findPred{
					kind:       "path",
					pattern:    args[i],
					ignoreCase: a == "-ipath" || a == "-iwholename",
					negate:     negNext,
				})
			}
			negNext = false
		case "-type":
			if i+1 < len(args) {
				i++
				wantType = args[i]
			}
			negNext = false
		case "-maxdepth":
			if i+1 < len(args) {
				i++
				if v, err := strconv.Atoi(args[i]); err == nil {
					maxDepth = v
				}
			}
			negNext = false
		case "-mindepth":
			if i+1 < len(args) {
				i++
				if v, err := strconv.Atoi(args[i]); err == nil {
					minDepth = v
				}
			}
			negNext = false
		case "-a", "-and", "-o", "-or", "-print", "-prune", "(", ")":
			negNext = false
		default:
			negNext = false
		}
	}

	candidates := make(map[string]bool)
	for k := range s.Files {
		if wantType == "" || wantType == "f" {
			candidates[k] = true
		}
		if wantType == "d" {
			dir := path.Dir(k)
			for dir != "." && dir != "" {
				candidates[dir] = true
				if dir == "/" {
					break
				}
				next := path.Dir(dir)
				if next == dir {
					break
				}
				dir = next
			}
		}
	}

	seen := make(map[string]bool)
	var out []string
	for _, r := range roots {
		normRoot := s.NormalizePath(r)
		for cand := range candidates {
			if seen[cand] {
				continue
			}
			depth, ok := pathUnderRoot(cand, normRoot)
			if !ok {
				continue
			}
			if depth < minDepth || (maxDepth >= 0 && depth > maxDepth) {
				continue
			}
			matched := true
			for _, pr := range preds {
				target := cand
				if pr.kind == "name" {
					target = path.Base(cand)
				}
				m := matchFindGlob(pr.pattern, target, pr.ignoreCase)
				if pr.negate {
					m = !m
				}
				if !m {
					matched = false
					break
				}
			}
			if matched {
				seen[cand] = true
				out = append(out, cand)
			}
		}
	}
	sort.Strings(out)
	return okCmd(strings.Join(out, "\n"))
}
