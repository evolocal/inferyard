package osenv

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

type PlistFileCheck struct {
	Path     string `json:"path,omitempty"`
	Key      string `json:"key"`
	Expected string `json:"expected"`
}
type ConfigCheck struct {
	Path     string   `json:"path,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	Format   string   `json:"format"`
	Key      string   `json:"key"`
	Expected string   `json:"expected"`
	Type     string   `json:"type,omitempty"`
}
type ACLCheck struct {
	Path      string `json:"path,omitempty"`
	Principal string `json:"principal"`
	Right     string `json:"right,omitempty"`
	Forbid    bool   `json:"forbid,omitempty"`
}
type plistNode struct {
	XMLName xml.Name
	Content string      `xml:",chardata"`
	Nodes   []plistNode `xml:",any"`
}

var (
	shellIdentRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	aclPrincipalAliases = map[string]string{
		"S-1-1-0": "Everyone", "EVERYONE": "Everyone",
		"S-1-5-32-545": `BUILTIN\Users`, "USERS": `BUILTIN\Users`, `BUILTIN\USERS`: `BUILTIN\Users`,
		"S-1-5-32-544": `BUILTIN\Administrators`, "ADMINISTRATORS": `BUILTIN\Administrators`, `BUILTIN\ADMINISTRATORS`: `BUILTIN\Administrators`,
		"S-1-5-18": "SYSTEM", "SYSTEM": "SYSTEM", `NT AUTHORITY\SYSTEM`: "SYSTEM",
		"S-1-5-11": "Authenticated Users", "AUTHENTICATED USERS": "Authenticated Users", `NT AUTHORITY\AUTHENTICATED USERS`: "Authenticated Users",
	}
)

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func nextXMLTok(dec *xml.Decoder, allowProlog bool) (xml.Token, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.Comment:
		case xml.ProcInst, xml.Directive:
			if !allowProlog {
				return tok, nil
			}
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("unexpected XML text %q", strings.TrimSpace(string(t)))
			}
		default:
			return tok, nil
		}
	}
}

func ParsePlistXML(txt string) (map[string]any, error) {
	dec := xml.NewDecoder(strings.NewReader(txt))
	dec.Strict = true
	tok, err := nextXMLTok(dec, true)
	rootStart, ok := tok.(xml.StartElement)
	if err != nil || !ok || rootStart.Name.Local != "plist" {
		return nil, fmt.Errorf("expected root <plist>: %v", err)
	}
	var root plistNode
	if err := dec.DecodeElement(&root, &rootStart); err != nil {
		return nil, fmt.Errorf("XML syntax error: %w", err)
	}
	if _, err := nextXMLTok(dec, false); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing content after </plist>: %v", err)
	}
	if strings.TrimSpace(root.Content) != "" || len(root.Nodes) != 1 || root.Nodes[0].XMLName.Local != "dict" {
		return nil, fmt.Errorf("expected single <dict> inside <plist>")
	}
	val, err := decodePlistNode(root.Nodes[0])
	if err != nil {
		return nil, err
	}
	return val.(map[string]any), nil
}

func decodePlistNode(n plistNode) (any, error) {
	switch tag := n.XMLName.Local; tag {
	case "dict":
		if strings.TrimSpace(n.Content) != "" || len(n.Nodes)%2 != 0 {
			return nil, fmt.Errorf("malformed <dict>")
		}
		out := make(map[string]any, len(n.Nodes)/2)
		for i := 0; i < len(n.Nodes); i += 2 {
			if k := n.Nodes[i]; k.XMLName.Local != "key" || len(k.Nodes) > 0 {
				return nil, fmt.Errorf("expected <key> in <dict>, got <%s>", k.XMLName.Local)
			} else if val, err := decodePlistNode(n.Nodes[i+1]); err != nil {
				return nil, err
			} else {
				out[k.Content] = val
			}
		}
		return out, nil
	case "array":
		if strings.TrimSpace(n.Content) != "" {
			return nil, fmt.Errorf("unexpected text inside <array>")
		}
		out := make([]any, len(n.Nodes))
		for i, c := range n.Nodes {
			var err error
			if out[i], err = decodePlistNode(c); err != nil {
				return nil, err
			}
		}
		return out, nil
	case "string", "date", "data", "integer", "real", "true", "false":
		if len(n.Nodes) > 0 {
			return nil, fmt.Errorf("unexpected nested element inside <%s>", tag)
		}
		trim := strings.TrimSpace(n.Content)
		switch tag {
		case "integer":
			iv, err := strconv.ParseInt(trim, 10, 64)
			return strconv.FormatInt(iv, 10), err
		case "real":
			_, err := strconv.ParseFloat(trim, 64)
			return trim, err
		case "true", "false":
			if trim != "" {
				return nil, fmt.Errorf("unexpected text inside <%s/>", tag)
			}
			return tag == "true", nil
		}
		return n.Content, nil
	}
	return nil, fmt.Errorf("unsupported plist value element <%s>", n.XMLName.Local)
}

func LookupPlistField(doc map[string]any, dotPath string) (string, bool) {
	if dotPath == "@program" {
		p := ExtractLaunchAgentProgram(doc)
		return p, p != ""
	}
	var cur any = doc
	for _, seg := range strings.Split(dotPath, ".") {
		if idx, err := strconv.Atoi(seg); err == nil {
			arr, ok := cur.([]any)
			if !ok || idx < 0 || idx >= len(arr) {
				return "", false
			}
			cur = arr[idx]
		} else if obj, ok := cur.(map[string]any); !ok {
			return "", false
		} else if cur, ok = obj[seg]; !ok {
			return "", false
		}
	}
	switch v := cur.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", false
}

func ExtractLaunchAgentProgram(doc map[string]any) string {
	if raw, ok := doc["Program"]; ok {
		s, _ := raw.(string)
		return strings.TrimSpace(s)
	}
	if arr, ok := doc["ProgramArguments"].([]any); ok && len(arr) > 0 {
		s, _ := arr[0].(string)
		return strings.TrimSpace(s)
	}
	return ""
}

func (s *State) EvalPlistFileCheck(defaultPath string, chk PlistFileCheck) (bool, string) {
	p := firstNonEmpty(chk.Path, defaultPath)
	if p == "" {
		return false, "plist check missing target path"
	}
	txt, err := s.ReadFile(p)
	if err != nil {
		return false, err.Error()
	}
	doc, err := ParsePlistXML(txt)
	if err != nil {
		return false, fmt.Sprintf("%s invalid plist XML: %v", p, err)
	}
	got, ok := LookupPlistField(doc, chk.Key)
	return evalBool(ok && got == chk.Expected, fmt.Sprintf("%s %s=%q", p, chk.Key, got), fmt.Sprintf("%s %s=%q (present=%v), want %q", p, chk.Key, got, ok, chk.Expected))
}

func (s *State) loadKeyValueFiles(paths []string, strictShell, allowOptional bool, dst map[string]string) error {
	for _, rawP := range paths {
		opt := allowOptional && strings.HasPrefix(rawP, "-")
		cleanP := pick(opt, strings.TrimPrefix(rawP, "-"), rawP)
		txt, err := s.ReadFile(cleanP)
		if err != nil {
			if opt {
				continue
			}
			return fmt.Errorf("failed to load %s: %v", cleanP, err)
		}
		parsed, err := parseKeyValueStrict(txt, strictShell)
		if err != nil {
			return fmt.Errorf("invalid %s: %v", cleanP, err)
		}
		if dst != nil {
			maps.Copy(dst, parsed)
		}
	}
	return nil
}

func (s *State) EvalConfigCheck(defaultPath string, chk ConfigCheck) (bool, string) {
	paths := chk.Paths
	if len(paths) == 0 {
		if p := firstNonEmpty(chk.Path, defaultPath); p != "" {
			paths = []string{p}
		}
	}
	if len(paths) == 0 {
		return false, "config check missing target path"
	}
	format, target := strings.ToLower(strings.TrimSpace(chk.Format)), paths[len(paths)-1]
	checkMap := func(vals map[string]string, err error) (bool, string) {
		if err != nil {
			return false, err.Error()
		}
		got, ok := vals[chk.Key]
		if !ok {
			return false, fmt.Sprintf("key %q not set in %s", chk.Key, strings.Join(paths, ", "))
		}
		return evalBool(got == chk.Expected, fmt.Sprintf("%s=%q", chk.Key, got), fmt.Sprintf("%s=%q, want %q", chk.Key, got, chk.Expected))
	}
	if format == "env" || format == "ini" {
		merged := map[string]string{}
		return checkMap(merged, s.loadKeyValueFiles(paths, format == "env", true, merged))
	}
	txt, err := s.ReadFile(target)
	if err != nil {
		return false, err.Error()
	}
	switch format {
	case "json", "toml":
		var root any
		if format == "json" {
			dec := json.NewDecoder(strings.NewReader(txt))
			dec.UseNumber()
			var extra any
			if err := dec.Decode(&root); err != nil {
				return false, fmt.Sprintf("%s invalid JSON: %v", target, err)
			}
			if dec.Decode(&extra) != io.EOF {
				return false, fmt.Sprintf("%s invalid JSON: trailing content", target)
			}
		} else {
			var tm map[string]any
			if _, err := toml.Decode(txt, &tm); err != nil {
				return false, fmt.Sprintf("%s invalid TOML: %v", target, err)
			}
			root = tm
		}
		return evalObjectPathScalar(target, strings.ToUpper(format), root, chk.Key, chk.Expected, chk.Type)
	case "yaml", "yml":
		return checkMap(ParseSimpleYAMLMap(txt))
	case "nginx", "nginx_directive", "nginx_upstream":
		vals, err := ParseNginxDirectives(txt)
		if err != nil {
			return false, fmt.Sprintf("%s invalid nginx config: %v", target, err)
		}
		entries := vals[chk.Key]
		if len(entries) == 0 || slices.ContainsFunc(entries, func(g string) bool { return g != chk.Expected }) {
			return false, fmt.Sprintf("%s %s=%v, want %q", target, chk.Key, entries, chk.Expected)
		}
		return true, fmt.Sprintf("%s %s=%q", target, chk.Key, chk.Expected)
	}
	return false, fmt.Sprintf("unsupported config format %q", chk.Format)
}

func evalObjectPathScalar(filePath, kindLabel string, root any, dotKey, expected, wantType string) (bool, string) {
	cur := root
	for _, part := range strings.Split(dotKey, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return false, fmt.Sprintf("%s missing object along %s path %q", filePath, kindLabel, dotKey)
		}
		if cur, ok = obj[part]; !ok {
			return false, fmt.Sprintf("%s missing %s key %q", filePath, kindLabel, dotKey)
		}
	}
	gotType, gotStr, ok := formatTypedScalar(cur)
	if !ok || (wantType != "" && !strings.EqualFold(gotType, wantType)) {
		return false, fmt.Sprintf("%s key %q type=%s (scalar=%v), want %s", filePath, dotKey, gotType, ok, wantType)
	}
	return evalBool(gotStr == expected, fmt.Sprintf("%s %s=%s (%s)", filePath, dotKey, gotStr, gotType), fmt.Sprintf("%s %s=%q, want %q", filePath, dotKey, gotStr, expected))
}

func formatTypedScalar(v any) (string, string, bool) {
	switch tv := v.(type) {
	case string:
		return "string", tv, true
	case bool:
		return "bool", strconv.FormatBool(tv), true
	case int64, int:
		return "number", fmt.Sprint(tv), true
	case float64:
		return "number", strconv.FormatFloat(tv, 'f', -1, 64), true
	case json.Number:
		raw := strings.TrimSpace(tv.String())
		if iv, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return "number", strconv.FormatInt(iv, 10), true
		}
		if fv, err := strconv.ParseFloat(raw, 64); err == nil {
			return "number", strconv.FormatFloat(fv, 'f', -1, 64), true
		}
		return "number", raw, true
	}
	return "", "", false
}

func ParseKeyValueMap(txt string, _ bool) map[string]string {
	m, _ := parseKeyValueStrict(txt, false)
	initMap(&m)
	return m
}

func parseKeyValueStrict(txt string, strictShell bool) (map[string]string, error) {
	out, section := map[string]string{}, ""
	for lineNo, rawLine := range strings.Split(txt, "\n") {
		trimmed := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if trimmed == "" || trimmed[0] == '#' || (!strictShell && trimmed[0] == ';') {
			continue
		}
		if !strictShell && trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']' {
			section = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			continue
		}
		work := trimmed
		if strictShell && strings.HasPrefix(work, "export") && len(work) > 6 && (work[6] == ' ' || work[6] == '\t') {
			work = strings.TrimSpace(work[6:])
		}
		rawKey, rawVal, ok := strings.Cut(work, "=")
		if !ok || rawKey == "" {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", lineNo+1)
		}
		if strictShell {
			if !shellIdentRe.MatchString(rawKey) {
				return nil, fmt.Errorf("line %d: invalid shell identifier %q", lineNo+1, rawKey)
			}
			val, err := parseShellAssignedValue(rawVal)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNo+1, err)
			}
			out[rawKey] = val
			continue
		}
		k := strings.TrimSpace(rawKey)
		val, valid := parseScalarConfigValue(rawVal, true)
		if k == "" || !valid {
			return nil, fmt.Errorf("line %d: invalid assignment for %q", lineNo+1, k)
		}
		out[k] = val
		if section != "" {
			out[section+"."+k] = val
		}
	}
	return out, nil
}

func parseShellAssignedValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if raw[0] == ' ' || raw[0] == '\t' {
		if t := strings.TrimSpace(raw); t == "" || t[0] == '#' {
			return "", nil
		}
		return "", fmt.Errorf("unexpected whitespace after '='")
	}
	if raw[0] == '"' || raw[0] == '\'' {
		v, ok := parseQuotedShellOrINI(raw, false)
		return v, pick(ok, error(nil), fmt.Errorf("malformed quoted shell value"))
	}
	val := strings.TrimRight(stripUnquotedInlineComment(raw, false, false), " \t")
	return val, pick(strings.ContainsAny(val, " \t"), fmt.Errorf("unquoted whitespace in shell value %q", val), error(nil))
}

func parseQuotedShellOrINI(v string, allowSemi bool) (string, bool) {
	quote := v[0]
	var b strings.Builder
	for i := 1; i < len(v); i++ {
		if ch := v[i]; quote == '"' && ch == '\\' && i+1 < len(v) && strings.ContainsRune(`"\$`+"`", rune(v[i+1])) {
			i++
			b.WriteByte(v[i])
		} else if ch == quote {
			rest := strings.TrimSpace(v[i+1:])
			return b.String(), rest == "" || rest[0] == '#' || (allowSemi && rest[0] == ';')
		} else {
			b.WriteByte(ch)
		}
	}
	return "", false
}

func stripUnquotedInlineComment(v string, allowSemi, allowAtZero bool) string {
	for i := 0; i < len(v); i++ {
		if (v[i] == '#' || (allowSemi && v[i] == ';')) && ((allowAtZero && i == 0) || (i > 0 && (v[i-1] == ' ' || v[i-1] == '\t'))) {
			return v[:i]
		}
	}
	return v
}

func parseScalarConfigValue(raw string, allowSemi bool) (string, bool) {
	v := strings.TrimSpace(raw)
	if v != "" && (v[0] == '"' || v[0] == '\'') {
		return parseQuotedShellOrINI(v, allowSemi)
	}
	return strings.TrimSpace(stripUnquotedInlineComment(v, allowSemi, true)), true
}

func splitUnquoted(s string, sep byte, trackNesting bool) []string {
	var out []string
	var cur strings.Builder
	depth, inS, inD := 0, false, false
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; {
		case ch == '\'' && !inD:
			inS = !inS
		case ch == '"' && !inS:
			inD = !inD
		case trackNesting && !inS && !inD && (ch == '{' || ch == '['):
			depth++
		case trackNesting && !inS && !inD && (ch == '}' || ch == ']'):
			depth--
		case !inS && !inD && depth == 0 && ch == sep:
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(s[i])
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func stripHashComment(line string) string {
	return firstNonEmpty(append(splitUnquoted(line, '#', false), "")[0])
}

func assignYAMLValue(out map[string]string, key, raw string) error {
	if strings.HasPrefix(raw, "{") && strings.HasSuffix(raw, "}") {
		sub, err := parseYAMLFlowMapping(key, raw)
		if err != nil {
			return err
		}
		maps.Copy(out, sub)
		return nil
	}
	v, ok := parseScalarConfigValue(raw, false)
	if !ok {
		return fmt.Errorf("invalid YAML value %q for key %q", raw, key)
	}
	out[key] = v
	return nil
}

func ParseSimpleYAMLMap(txt string) (map[string]string, error) {
	var flowLines []string
	for _, rawLine := range strings.Split(txt, "\n") {
		if t := strings.TrimSpace(rawLine); t != "" && t[0] != '#' && t != "---" && t != "..." {
			flowLines = append(flowLines, strings.TrimSpace(stripHashComment(t)))
		}
	}
	if joined := strings.TrimSpace(strings.Join(flowLines, " ")); strings.HasPrefix(joined, "{") && strings.HasSuffix(joined, "}") {
		return parseYAMLFlowMapping("", joined)
	}
	type frame struct {
		indent int
		prefix string
	}
	out, inBlock, blockIndent, blockKey := map[string]string{}, false, -1, ""
	var stack []frame
	var blockLines []string
	for _, rawLine := range strings.Split(txt, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		trimmed, indent := strings.TrimSpace(line), len(line)-len(strings.TrimLeft(line, " "))
		if inBlock {
			if trimmed == "" || indent > blockIndent {
				blockLines = append(blockLines, trimmed)
				continue
			}
			out[blockKey], inBlock, blockIndent, blockKey, blockLines = strings.Join(blockLines, "\n"), false, -1, "", nil
		}
		if trimmed == "" || trimmed[0] == '#' || trimmed == "---" || trimmed == "..." {
			continue
		}
		if strings.ContainsRune(line[:len(line)-len(strings.TrimLeft(line, " \t"))], '\t') {
			return nil, fmt.Errorf("tab indentation is not allowed in YAML: %q", trimmed)
		}
		kRaw, restRaw, ok := strings.Cut(trimmed, ":")
		if !ok || kRaw == "" {
			return nil, fmt.Errorf("invalid YAML mapping line %q", trimmed)
		}
		k, rest := strings.TrimSpace(kRaw), strings.TrimSpace(restRaw)
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		fullKey := pick(len(stack) > 0, append(stack, frame{})[max(0, len(stack)-1)].prefix+"."+k, k)
		if rest == "" || rest[0] == '#' {
			stack = append(stack, frame{indent, fullKey})
		} else if slices.Contains([]string{"|", "|-", "|+", ">", ">-", ">+"}, strings.TrimSpace(stripHashComment(rest))) {
			inBlock, blockIndent, blockKey, blockLines = true, indent, fullKey, nil
		} else if err := assignYAMLValue(out, fullKey, rest); err != nil {
			return nil, err
		}
	}
	if inBlock {
		out[blockKey] = strings.Join(blockLines, "\n")
	}
	return out, nil
}

func parseYAMLFlowMapping(prefix, raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range splitUnquoted(strings.TrimSpace(raw[1:len(raw)-1]), ',', true) {
		part := strings.TrimSpace(item)
		if part == "" {
			continue
		}
		kRaw, vRaw, ok := strings.Cut(part, ":")
		if !ok || kRaw == "" {
			return nil, fmt.Errorf("invalid flow mapping entry %q", part)
		}
		k := strings.Trim(strings.TrimSpace(kRaw), `"'`)
		if err := assignYAMLValue(out, pick(prefix != "", prefix+"."+k, k), strings.TrimSpace(vRaw)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func ParseNginxDirectives(txt string) (map[string][]string, error) {
	out, inS, inD := map[string][]string{}, false, false
	var scopes []string
	var cur strings.Builder
	for i := 0; i < len(txt); i++ {
		if ch := txt[i]; ch == '\'' && !inD {
			inS = !inS
		} else if ch == '"' && !inS {
			inD = !inD
		} else if !inS && !inD {
			switch ch {
			case '#':
				for i < len(txt) && txt[i] != '\n' {
					i++
				}
				if i < len(txt) {
					cur.WriteByte('\n')
				}
				continue
			case '{':
				hdr := strings.Fields(cur.String())
				cur.Reset()
				if len(hdr) == 0 {
					return nil, fmt.Errorf("unexpected '{' without block header")
				}
				scopes = append(scopes, strings.Join(hdr, "."))
				continue
			case '}':
				if rem := strings.TrimSpace(cur.String()); rem != "" || len(scopes) == 0 {
					return nil, fmt.Errorf("malformed '}' (pending=%q)", rem)
				}
				scopes = scopes[:len(scopes)-1]
				continue
			case ';':
				stmt := strings.TrimSpace(cur.String())
				cur.Reset()
				if stmt == "" {
					continue
				}
				fields := strings.Fields(stmt)
				if len(fields) < 2 {
					return nil, fmt.Errorf("incomplete directive %q", stmt)
				}
				key := strings.Join(append(slices.Clone(scopes), fields[0]), ".")
				out[key] = append(out[key], strings.Join(fields[1:], " "))
				continue
			}
		}
		cur.WriteByte(txt[i])
	}
	if inS || inD || len(scopes) > 0 || strings.TrimSpace(cur.String()) != "" {
		return nil, fmt.Errorf("unterminated quote, block, or directive in nginx config")
	}
	return out, nil
}

func normalizeACLRight(raw string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "("), ")")
}
func aclImplies(granted, need string) bool {
	g, n := normalizeACLRight(granted), normalizeACLRight(need)
	return pick(n == "", g != "", g == n || g == "F" || (g == "M" && (n == "RX" || n == "R" || n == "W")) || (g == "RX" && n == "R"))
}
func canonicalACLPrincipal(raw string) string {
	p := strings.TrimPrefix(strings.TrimSpace(raw), "*")
	return firstNonEmpty(aclPrincipalAliases[strings.ToUpper(p)], p)
}
func findACLPrincipalKey(acl map[string][]string, principal string) (string, bool) {
	want := canonicalACLPrincipal(principal)
	for k := range acl {
		if strings.EqualFold(canonicalACLPrincipal(k), want) {
			return k, true
		}
	}
	return "", false
}
func aclPrincipalHasRight(acl map[string][]string, principal, needRight string) bool {
	k, ok := findACLPrincipalKey(acl, principal)
	if !ok {
		return false
	}
	return pick(normalizeACLRight(needRight) == "", len(acl[k]) > 0, slices.ContainsFunc(acl[k], func(r string) bool { return aclImplies(r, needRight) }))
}

func (s *State) EvalACLCheck(defaultPath string, chk ACLCheck) (bool, string) {
	p := firstNonEmpty(chk.Path, defaultPath)
	key, entry, ok := s.findFileKey(p)
	if !ok {
		return false, fmt.Sprintf("file %s not found", p)
	}
	has, normR := aclPrincipalHasRight(entry.ACL, chk.Principal, chk.Right), normalizeACLRight(chk.Right)
	if chk.Forbid {
		canon := canonicalACLPrincipal(chk.Principal)
		return evalBool(!has, fmt.Sprintf("%s does not grant forbidden ACL to %s", key, canon), fmt.Sprintf("%s grants forbidden ACL to %s", key, canon))
	}
	return evalBool(has, fmt.Sprintf("%s grants %s:(%s)", key, chk.Principal, normR), fmt.Sprintf("%s missing ACL %s:(%s)", key, chk.Principal, normR))
}

func parseIcaclsGrantSpec(spec string) (string, []string, error) {
	idx := strings.LastIndexByte(spec, ':')
	if idx <= 0 || idx >= len(spec)-1 {
		return "", nil, fmt.Errorf("invalid icacls permission spec %q", spec)
	}
	principal, rawRights := strings.TrimSpace(spec[:idx]), strings.TrimSpace(spec[idx+1:])
	var rights []string
	addTokens := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			if r := normalizeACLRight(part); r != "" && !slices.Contains([]string{"OI", "CI", "IO", "NP", "I"}, r) {
				rights = append(rights, r)
			}
		}
	}
	for len(rawRights) > 0 {
		if rawRights[0] == '(' {
			end := strings.IndexByte(rawRights, ')')
			if end <= 1 {
				return "", nil, fmt.Errorf("malformed icacls right %q", spec)
			}
			addTokens(rawRights[1:end])
			rawRights = strings.TrimSpace(rawRights[end+1:])
			continue
		}
		addTokens(rawRights)
		break
	}
	if len(rights) == 0 {
		return "", nil, fmt.Errorf("icacls spec %q has no access right", spec)
	}
	return principal, rights, nil
}

func formatIcaclsOutput(filePath string, entry *FileEntry) string {
	if len(entry.ACL) == 0 {
		return fmt.Sprintf("%s %s:(%s)", filePath, entry.Owner, entry.Mode)
	}
	var lines []string
	for i, p := range sortedKeys(entry.ACL) {
		var b strings.Builder
		for _, r := range entry.ACL[p] {
			b.WriteString("(" + normalizeACLRight(r) + ")")
		}
		lines = append(lines, fmt.Sprintf("%s%s:%s", pick(i == 0, filePath+" ", strings.Repeat(" ", len(filePath)+1)), p, b.String()))
	}
	return strings.Join(lines, "\n")
}

func cloneACL(src map[string][]string) map[string][]string {
	dst := make(map[string][]string, len(src))
	for k, v := range src {
		dst[k] = slices.Clone(v)
	}
	return pick(len(dst) > 0, dst, nil)
}

func extractExecutableBasename(execCmd, fallback string) string {
	if toks := splitQuotedTokens(strings.TrimSpace(execCmd)); len(toks) > 0 {
		if base := path.Base(strings.ReplaceAll(strings.TrimSpace(toks[0]), `\`, "/")); base != "" && base != "." && base != "/" {
			return base
		}
	}
	return fallback
}
