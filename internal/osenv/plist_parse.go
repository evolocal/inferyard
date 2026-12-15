package osenv

import (
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// PlistFileCheck asserts a structured field inside an Apple XML plist file.
type PlistFileCheck struct {
	Path     string `json:"path,omitempty"`
	Key      string `json:"key"` // e.g. "Label", "ProgramArguments.0", "EnvironmentVariables.INDEX_MODE", "RunAtLoad"
	Expected string `json:"expected"`
}

// ParsePlistXML strictly parses an Apple XML plist document whose root element is <plist><dict>...</dict></plist>.
func ParsePlistXML(txt string) (map[string]any, error) {
	dec := xml.NewDecoder(strings.NewReader(txt))
	dec.Strict = true

	var rootStart *xml.StartElement
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil, fmt.Errorf("empty plist document")
		}
		if err != nil {
			return nil, fmt.Errorf("XML syntax error: %w", err)
		}
		switch t := tok.(type) {
		case xml.ProcInst, xml.Directive, xml.Comment:
			continue
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("unexpected text outside root element")
			}
		case xml.StartElement:
			if t.Name.Local != "plist" {
				return nil, fmt.Errorf("expected root <plist>, got <%s>", t.Name.Local)
			}
			cp := t
			rootStart = &cp
		}
		if rootStart != nil {
			break
		}
	}

	var dict map[string]any
	var foundDict bool
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("XML syntax error inside <plist>: %w", err)
		}
		switch t := tok.(type) {
		case xml.Comment:
			continue
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("unexpected character data inside <plist>")
			}
		case xml.StartElement:
			if foundDict {
				return nil, fmt.Errorf("multiple top-level elements inside <plist>")
			}
			if t.Name.Local != "dict" {
				return nil, fmt.Errorf("expected top-level <dict> inside <plist>, got <%s>", t.Name.Local)
			}
			d, err := decodePlistDict(dec)
			if err != nil {
				return nil, err
			}
			dict = d
			foundDict = true
		case xml.EndElement:
			if t.Name.Local != "plist" {
				return nil, fmt.Errorf("mismatched closing tag </%s>", t.Name.Local)
			}
			if !foundDict {
				return nil, fmt.Errorf("missing <dict> inside <plist>")
			}
			// Verify no trailing invalid tokens after </plist>.
			for {
				trail, tErr := dec.Token()
				if tErr == io.EOF {
					return dict, nil
				}
				if tErr != nil {
					return nil, fmt.Errorf("trailing XML error: %w", tErr)
				}
				switch tr := trail.(type) {
				case xml.Comment:
					continue
				case xml.CharData:
					if strings.TrimSpace(string(tr)) != "" {
						return nil, fmt.Errorf("unexpected trailing content after </plist>")
					}
				default:
					return nil, fmt.Errorf("unexpected trailing XML element after </plist>")
				}
			}
		}
	}
}

func decodePlistDict(dec *xml.Decoder) (map[string]any, error) {
	out := map[string]any{}
	expectKey := true
	curKey := ""
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("XML syntax error inside <dict>: %w", err)
		}
		switch t := tok.(type) {
		case xml.Comment:
			continue
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("unexpected text inside <dict>")
			}
		case xml.EndElement:
			if t.Name.Local != "dict" {
				return nil, fmt.Errorf("mismatched closing tag </%s> inside <dict>", t.Name.Local)
			}
			if !expectKey {
				return nil, fmt.Errorf("missing value for key %q in <dict>", curKey)
			}
			return out, nil
		case xml.StartElement:
			if expectKey {
				if t.Name.Local != "key" {
					return nil, fmt.Errorf("expected <key> in <dict>, got <%s>", t.Name.Local)
				}
				k, err := decodeTextElement(dec, "key")
				if err != nil {
					return nil, err
				}
				curKey = k
				expectKey = false
			} else {
				val, err := decodePlistValue(dec, t)
				if err != nil {
					return nil, err
				}
				out[curKey] = val
				expectKey = true
			}
		}
	}
}

func decodePlistArray(dec *xml.Decoder) ([]any, error) {
	var out []any
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("XML syntax error inside <array>: %w", err)
		}
		switch t := tok.(type) {
		case xml.Comment:
			continue
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("unexpected text inside <array>")
			}
		case xml.EndElement:
			if t.Name.Local != "array" {
				return nil, fmt.Errorf("mismatched closing tag </%s> inside <array>", t.Name.Local)
			}
			return out, nil
		case xml.StartElement:
			val, err := decodePlistValue(dec, t)
			if err != nil {
				return nil, err
			}
			out = append(out, val)
		}
	}
}

func decodePlistValue(dec *xml.Decoder, start xml.StartElement) (any, error) {
	switch start.Name.Local {
	case "dict":
		return decodePlistDict(dec)
	case "array":
		return decodePlistArray(dec)
	case "string", "date", "data":
		return decodeTextElement(dec, start.Name.Local)
	case "integer":
		raw, err := decodeTextElement(dec, "integer")
		if err != nil {
			return nil, err
		}
		iv, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid <integer> %q", raw)
		}
		return strconv.FormatInt(iv, 10), nil
	case "real":
		raw, err := decodeTextElement(dec, "real")
		if err != nil {
			return nil, err
		}
		if _, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err != nil {
			return nil, fmt.Errorf("invalid <real> %q", raw)
		}
		return strings.TrimSpace(raw), nil
	case "true":
		if err := consumeEmptyElement(dec, "true"); err != nil {
			return nil, err
		}
		return true, nil
	case "false":
		if err := consumeEmptyElement(dec, "false"); err != nil {
			return nil, err
		}
		return false, nil
	default:
		return nil, fmt.Errorf("unsupported plist value element <%s>", start.Name.Local)
	}
}

func decodeTextElement(dec *xml.Decoder, name string) (string, error) {
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("unclosed <%s>: %w", name, err)
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.Write(t)
		case xml.EndElement:
			if t.Name.Local != name {
				return "", fmt.Errorf("mismatched </%s> for <%s>", t.Name.Local, name)
			}
			return b.String(), nil
		case xml.StartElement:
			return "", fmt.Errorf("unexpected nested <%s> inside <%s>", t.Name.Local, name)
		}
	}
}

func consumeEmptyElement(dec *xml.Decoder, name string) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("unclosed <%s/>: %w", name, err)
		}
		switch t := tok.(type) {
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return fmt.Errorf("unexpected text inside <%s/>", name)
			}
		case xml.EndElement:
			if t.Name.Local != name {
				return fmt.Errorf("mismatched </%s> for <%s/>", t.Name.Local, name)
			}
			return nil
		default:
			return fmt.Errorf("unexpected token inside <%s/>", name)
		}
	}
}

// LookupPlistField resolves dot-separated paths inside a parsed plist dict (supporting array indices like ProgramArguments.0).
func LookupPlistField(doc map[string]any, dotPath string) (string, bool) {
	var cur any = doc
	for _, seg := range strings.Split(dotPath, ".") {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[seg]
			if !ok {
				return "", false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return "", false
			}
			cur = node[idx]
		default:
			return "", false
		}
	}
	switch v := cur.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	default:
		return "", false
	}
}

// ExtractLaunchAgentProgram returns ProgramArguments[0] (or Program) from a parsed LaunchAgent plist.
func ExtractLaunchAgentProgram(doc map[string]any) string {
	if p, ok := LookupPlistField(doc, "ProgramArguments.0"); ok && strings.TrimSpace(p) != "" {
		return strings.TrimSpace(p)
	}
	if p, ok := LookupPlistField(doc, "Program"); ok && strings.TrimSpace(p) != "" {
		return strings.TrimSpace(p)
	}
	return ""
}

// EvalPlistFileCheck parses an XML plist file and verifies Key == Expected.
func (s *State) EvalPlistFileCheck(defaultPath string, chk PlistFileCheck) (bool, string) {
	p := chk.Path
	if p == "" {
		p = defaultPath
	}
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
	if !ok {
		return false, fmt.Sprintf("%s missing plist field %q", p, chk.Key)
	}
	if got == chk.Expected {
		return true, fmt.Sprintf("%s %s=%q", p, chk.Key, got)
	}
	return false, fmt.Sprintf("%s %s=%q, want %q", p, chk.Key, got, chk.Expected)
}
