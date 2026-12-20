package scoring

import (
	"bytes"
	"encoding/xml"
	"io"
)

const (
	xmlNamespaceURI   = "http://www.w3.org/XML/1998/namespace"
	xmlnsNamespaceURI = "http://www.w3.org/2000/xmlns/"
	svgNamespaceURI   = "http://www.w3.org/2000/svg"
)

type svgNSFrame struct {
	name      xml.Name
	defaultNS string
	prefixes  map[string]string
}

func validSVGXML(raw string) bool {
	dec := xml.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.Strict = true
	rootCount := 0
	nsStack := []svgNSFrame{{
		prefixes: map[string]string{
			"xml": xmlNamespaceURI,
		},
	}}
	for {
		tok, err := dec.RawToken()
		if err == io.EOF {
			return rootCount == 1 && len(nsStack) == 1
		}
		if err != nil {
			return false
		}
		switch t := tok.(type) {
		case xml.Directive:
			if svgForbiddenDeclRe.MatchString("<!" + string(t)) {
				return false
			}
		case xml.CharData:
			if len(nsStack) == 1 && len(bytes.TrimSpace(t)) > 0 {
				return false
			}
		case xml.StartElement:
			frame := cloneNSFrame(nsStack[len(nsStack)-1], t.Name)
			elemURI, ok := registerAndCheckNamespaces(t, &frame)
			if !ok {
				return false
			}
			if len(nsStack) == 1 {
				rootCount++
				if rootCount > 1 {
					return false
				}
				if t.Name.Local != "svg" || (elemURI != "" && elemURI != svgNamespaceURI) {
					return false
				}
			}
			nsStack = append(nsStack, frame)
		case xml.EndElement:
			if len(nsStack) <= 1 || t.Name != nsStack[len(nsStack)-1].name {
				return false
			}
			nsStack = nsStack[:len(nsStack)-1]
		}
	}
}

func cloneNSFrame(prev svgNSFrame, name xml.Name) svgNSFrame {
	prefixes := make(map[string]string, len(prev.prefixes)+2)
	for k, v := range prev.prefixes {
		prefixes[k] = v
	}
	return svgNSFrame{
		name:      name,
		defaultNS: prev.defaultNS,
		prefixes:  prefixes,
	}
}

func registerAndCheckNamespaces(el xml.StartElement, frame *svgNSFrame) (string, bool) {
	seenRaw := make(map[xml.Name]struct{}, len(el.Attr))
	for _, attr := range el.Attr {
		if _, dup := seenRaw[attr.Name]; dup {
			return "", false
		}
		seenRaw[attr.Name] = struct{}{}
		if attr.Name.Space == "" && attr.Name.Local == "xmlns" {
			if attr.Value == xmlNamespaceURI || attr.Value == xmlnsNamespaceURI {
				return "", false
			}
			frame.defaultNS = attr.Value
		} else if attr.Name.Space == "xmlns" {
			if attr.Name.Local == "" || attr.Value == "" || attr.Name.Local == "xmlns" {
				return "", false
			}
			if attr.Name.Local == "xml" && attr.Value != xmlNamespaceURI {
				return "", false
			}
			if attr.Name.Local != "xml" && (attr.Value == xmlNamespaceURI || attr.Value == xmlnsNamespaceURI) {
				return "", false
			}
			frame.prefixes[attr.Name.Local] = attr.Value
		}
	}
	elemURI := frame.defaultNS
	if el.Name.Space != "" {
		uri, ok := frame.prefixes[el.Name.Space]
		if !ok {
			return "", false
		}
		elemURI = uri
	}
	seenExpanded := make(map[xml.Name]struct{}, len(el.Attr))
	for _, attr := range el.Attr {
		if (attr.Name.Space == "" && attr.Name.Local == "xmlns") || attr.Name.Space == "xmlns" {
			continue
		}
		expanded := xml.Name{Local: attr.Name.Local}
		if attr.Name.Space != "" {
			uri, ok := frame.prefixes[attr.Name.Space]
			if !ok {
				return "", false
			}
			expanded.Space = uri
		}
		if _, dup := seenExpanded[expanded]; dup {
			return "", false
		}
		seenExpanded[expanded] = struct{}{}
	}
	return elemURI, true
}
