package inferyard

import (
	"errors"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

var (
	errStdoutNotObject     = errors.New("stdout must be one JSON object")
	errInvalidUTF8         = errors.New("invalid UTF-8")
	errTrailingJSON        = errors.New("trailing JSON")
	errDuplicateJSONKey    = errors.New("duplicate JSON key")
	errInvalidStudioReport = errors.New("invalid studio report")
)

type studioJSONScanner struct {
	data      []byte
	pos       int
	scratch   []byte
	keyBuf    []byte
	intSlab   []int64
	floatSlab []float64
}

func (s *studioJSONScanner) skipWS() {
	data := s.data
	i := s.pos
	for i < len(data) {
		c := data[i]
		if c != ' ' && c != '\n' && c != '\r' && c != '\t' {
			break
		}
		i++
	}
	s.pos = i
}

func (s *studioJSONScanner) openObject() (bool, error) {
	s.skipWS()
	if s.pos >= len(s.data) || s.data[s.pos] != '{' {
		return false, errInvalidStudioReport
	}
	s.pos++
	s.skipWS()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return true, nil
	}
	return false, nil
}

func (s *studioJSONScanner) afterObjectValue() (bool, error) {
	s.skipWS()
	if s.pos >= len(s.data) {
		return false, errInvalidStudioReport
	}
	switch s.data[s.pos] {
	case ',':
		s.pos++
		return true, nil
	case '}':
		s.pos++
		return false, nil
	default:
		return false, errInvalidStudioReport
	}
}

func (s *studioJSONScanner) openArray() (bool, error) {
	s.skipWS()
	if s.pos >= len(s.data) || s.data[s.pos] != '[' {
		return false, errInvalidStudioReport
	}
	s.pos++
	s.skipWS()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		return true, nil
	}
	return false, nil
}

func (s *studioJSONScanner) afterArrayElem() (bool, error) {
	s.skipWS()
	if s.pos >= len(s.data) {
		return false, errInvalidStudioReport
	}
	switch s.data[s.pos] {
	case ',':
		s.pos++
		return true, nil
	case ']':
		s.pos++
		return false, nil
	default:
		return false, errInvalidStudioReport
	}
}

func (s *studioJSONScanner) consumeNull() bool {
	if s.pos+4 <= len(s.data) &&
		s.data[s.pos] == 'n' &&
		s.data[s.pos+1] == 'u' &&
		s.data[s.pos+2] == 'l' &&
		s.data[s.pos+3] == 'l' {
		s.pos += 4
		return true
	}
	return false
}

// readKey parses a JSON object key followed by ':' and returns the unescaped key bytes.
// Callers must finish matching the returned slice before invoking nested parse methods.
func (s *studioJSONScanner) readKey() ([]byte, error) {
	s.skipWS()
	data := s.data
	if s.pos >= len(data) || data[s.pos] != '"' {
		return nil, errInvalidStudioReport
	}
	start := s.pos + 1
	i := start
	for i < len(data) {
		c := data[i]
		if c == '"' {
			key := data[start:i]
			s.pos = i + 1
			s.skipWS()
			if s.pos >= len(data) || data[s.pos] != ':' {
				return nil, errInvalidStudioReport
			}
			s.pos++
			return key, nil
		}
		if c == '\\' {
			key, err := s.readEscapedBytes(start, i, true)
			if err != nil {
				return nil, err
			}
			s.skipWS()
			if s.pos >= len(data) || data[s.pos] != ':' {
				return nil, errInvalidStudioReport
			}
			s.pos++
			return key, nil
		}
		if c < 0x20 {
			return nil, errInvalidStudioReport
		}
		i++
	}
	return nil, errInvalidStudioReport
}

func (s *studioJSONScanner) readStringRaw() (string, error) {
	s.skipWS()
	data := s.data
	if s.pos >= len(data) || data[s.pos] != '"' {
		return "", errInvalidStudioReport
	}
	start := s.pos + 1
	i := start
	for i < len(data) {
		c := data[i]
		if c == '"' {
			raw := data[start:i]
			s.pos = i + 1
			if len(raw) == 0 {
				return "", nil
			}
			if interned, ok := internKnownStudioString(raw); ok {
				return interned, nil
			}
			return string(raw), nil
		}
		if c == '\\' {
			buf, err := s.readEscapedBytes(start, i, false)
			if err != nil {
				return "", err
			}
			if len(buf) == 0 {
				return "", nil
			}
			if interned, ok := internKnownStudioString(buf); ok {
				return interned, nil
			}
			return string(buf), nil
		}
		if c < 0x20 {
			return "", errInvalidStudioReport
		}
		i++
	}
	return "", errInvalidStudioReport
}

func (s *studioJSONScanner) readEscapedBytes(start, escIdx int, isKey bool) ([]byte, error) {
	data := s.data
	var buf []byte
	if isKey {
		buf = s.keyBuf[:0]
	} else {
		buf = s.scratch[:0]
	}
	buf = append(buf, data[start:escIdx]...)
	i := escIdx
	for i < len(data) {
		c := data[i]
		if c == '"' {
			s.pos = i + 1
			if isKey {
				s.keyBuf = buf
			} else {
				s.scratch = buf
			}
			return buf, nil
		}
		if c == '\\' {
			i++
			if i >= len(data) {
				return nil, errInvalidStudioReport
			}
			switch data[i] {
			case '"', '\\', '/':
				buf = append(buf, data[i])
				i++
			case 'b':
				buf = append(buf, '\b')
				i++
			case 'f':
				buf = append(buf, '\f')
				i++
			case 'n':
				buf = append(buf, '\n')
				i++
			case 'r':
				buf = append(buf, '\r')
				i++
			case 't':
				buf = append(buf, '\t')
				i++
			case 'u':
				r1, ok := parseHex4(data, i+1)
				if !ok {
					return nil, errInvalidStudioReport
				}
				i += 5
				if r1 < utf8.RuneSelf {
					buf = append(buf, byte(r1))
				} else {
					if utf16.IsSurrogate(r1) {
						if i+6 <= len(data) && data[i] == '\\' && data[i+1] == 'u' {
							if r2, ok2 := parseHex4(data, i+2); ok2 {
								if dec := utf16.DecodeRune(r1, r2); dec != unicode.ReplacementChar {
									i += 6
									buf = utf8.AppendRune(buf, dec)
									continue
								}
							}
						}
						r1 = unicode.ReplacementChar
					}
					buf = utf8.AppendRune(buf, r1)
				}
			default:
				return nil, errInvalidStudioReport
			}
			continue
		}
		if c < 0x20 {
			return nil, errInvalidStudioReport
		}
		chunkStart := i
		i++
		for i < len(data) {
			b := data[i]
			if b == '"' || b == '\\' || b < 0x20 {
				break
			}
			i++
		}
		buf = append(buf, data[chunkStart:i]...)
	}
	return nil, errInvalidStudioReport
}

func parseHex4(data []byte, pos int) (rune, bool) {
	if pos+4 > len(data) {
		return 0, false
	}
	var r rune
	for j := range 4 {
		c := data[pos+j]
		var v rune
		switch {
		case c >= '0' && c <= '9':
			v = rune(c - '0')
		case c >= 'a' && c <= 'f':
			v = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v = rune(c-'A') + 10
		default:
			return 0, false
		}
		r = (r << 4) | v
	}
	return r, true
}

func (s *studioJSONScanner) readString(allowEmpty bool) (string, error) {
	v, err := s.readStringRaw()
	if err != nil {
		return "", err
	}
	if !allowEmpty && v == "" {
		return "", errInvalidStudioReport
	}
	return v, nil
}

func (s *studioJSONScanner) readStringPtr(allowEmpty bool) (*string, error) {
	v, err := s.readString(allowEmpty)
	if err != nil {
		return nil, err
	}
	p := new(string)
	*p = v
	return p, nil
}

func (s *studioJSONScanner) readNullableString(allowEmpty bool) (*string, error) {
	s.skipWS()
	if s.consumeNull() {
		return nil, nil
	}
	return s.readStringPtr(allowEmpty)
}

func (s *studioJSONScanner) readBool() (bool, error) {
	s.skipWS()
	data := s.data
	if s.pos+4 <= len(data) &&
		data[s.pos] == 't' && data[s.pos+1] == 'r' && data[s.pos+2] == 'u' && data[s.pos+3] == 'e' {
		s.pos += 4
		return true, nil
	}
	if s.pos+5 <= len(data) &&
		data[s.pos] == 'f' && data[s.pos+1] == 'a' && data[s.pos+2] == 'l' && data[s.pos+3] == 's' && data[s.pos+4] == 'e' {
		s.pos += 5
		return false, nil
	}
	return false, errInvalidStudioReport
}
