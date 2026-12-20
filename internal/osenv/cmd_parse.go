package osenv

import (
	"fmt"
	"sort"
	"strings"
)

type chainOp string

const (
	chainSeq chainOp = ";"
	chainAnd chainOp = "&&"
	chainOr  chainOp = "||"
)

type chainSegment struct {
	Op   chainOp
	Text string
}

type simpleCmd struct {
	Args       []string
	RedirectTo string
	Append     bool
}

// splitChain splits a shell command line by top-level ;, &&, || outside quotes.
func splitChain(line string) []chainSegment {
	var segs []chainSegment
	var cur strings.Builder
	var nextOp chainOp = chainSeq
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if !inSingle && !inDouble {
			if ch == ';' {
				segs = append(segs, chainSegment{Op: nextOp, Text: strings.TrimSpace(cur.String())})
				cur.Reset()
				nextOp = chainSeq
				continue
			}
			if i+1 < len(line) && ch == '&' && line[i+1] == '&' {
				segs = append(segs, chainSegment{Op: nextOp, Text: strings.TrimSpace(cur.String())})
				cur.Reset()
				nextOp = chainAnd
				i++
				continue
			}
			if i+1 < len(line) && ch == '|' && line[i+1] == '|' {
				segs = append(segs, chainSegment{Op: nextOp, Text: strings.TrimSpace(cur.String())})
				cur.Reset()
				nextOp = chainOr
				i++
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if rest := strings.TrimSpace(cur.String()); rest != "" {
		segs = append(segs, chainSegment{Op: nextOp, Text: rest})
	}
	return segs
}

// splitPipeline splits a single segment by top-level | outside quotes.
func splitPipeline(segment string) []string {
	var parts []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	for i := 0; i < len(segment); i++ {
		ch := segment[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if ch == '|' && !inSingle && !inDouble {
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if rest := strings.TrimSpace(cur.String()); rest != "" {
		parts = append(parts, rest)
	}
	return parts
}

// tokenizeArgs parses shell arguments while preserving Windows backslashes in paths.
func tokenizeArgs(s string, osKind OSKind) ([]string, error) {
	var args []string
	var cur strings.Builder
	inSingle, inDouble, hasToken := false, false, false
	flush := func() {
		if hasToken {
			args = append(args, cur.String())
			cur.Reset()
			hasToken = false
		}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			} else if ch == '\\' && osKind != OSWindows && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\' || s[i+1] == '$') {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case ' ', '\t', '\r', '\n':
			flush()
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case '\\':
			if osKind != OSWindows && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				hasToken = true
			} else {
				cur.WriteByte(ch)
				hasToken = true
			}
		case '>':
			if hasToken && (cur.String() == "2" || cur.String() == "1") {
				fd := cur.String()
				cur.Reset()
				hasToken = false
				if i+1 < len(s) && s[i+1] == '&' && i+2 < len(s) && (s[i+2] == '1' || s[i+2] == '2') {
					args = append(args, fd+">&"+string(s[i+2]))
					i += 2
				} else if i+1 < len(s) && s[i+1] == '>' {
					args = append(args, fd+">>")
					i++
				} else {
					args = append(args, fd+">")
				}
				continue
			}
			flush()
			if i+1 < len(s) && s[i+1] == '>' {
				args = append(args, ">>")
				i++
			} else {
				args = append(args, ">")
			}
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if inSingle || inDouble {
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
		tok := expandEnv(tokens[i], s)
		if tok == "2>&1" || tok == "1>&2" || tok == "2>/dev/null" {
			continue
		}
		if tok == "2>" || tok == "2>>" {
			// Skip stderr redirect target (e.g. 2> /dev/null or 2>err.log).
			if i+1 < len(tokens) {
				i++
			}
			continue
		}
		if tok == ">" || tok == ">>" || tok == "1>" || tok == "1>>" {
			if i+1 >= len(tokens) {
				return simpleCmd{}, fmt.Errorf("syntax error: missing redirect target")
			}
			target := expandEnv(tokens[i+1], s)
			if target != "/dev/null" && !strings.EqualFold(target, "NUL") {
				out.RedirectTo = target
				out.Append = strings.HasSuffix(tok, ">>")
			}
			i++
			continue
		}
		out.Args = append(out.Args, tok)
	}
	if s.OS != OSWindows && len(out.Args) > 1 && out.Args[0] == "sudo" {
		out.Args = out.Args[1:]
	}
	return out, nil
}

func expandEnv(tok string, s *State) string {
	if len(s.Env) == 0 {
		return tok
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		v := s.Env[k]
		tok = strings.ReplaceAll(tok, "${"+k+"}", v)
		tok = strings.ReplaceAll(tok, "$env:"+k, v)
		tok = strings.ReplaceAll(tok, "%"+k+"%", v)
		tok = strings.ReplaceAll(tok, "$"+k, v)
	}
	return tok
}
