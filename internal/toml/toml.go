// Package toml implements a pure standard-library TOML v1.0.0 decoder and encoder.
package toml

import (
	"fmt"
	"os"
	"strings"
)

// Key represents a dotted TOML key path.
type Key []string

// String formats the key path as a valid dotted TOML key.
func (k Key) String() string {
	parts := make([]string, len(k))
	for i, seg := range k {
		parts[i] = formatKeySegment(seg)
	}
	return strings.Join(parts, ".")
}

// MetaData reports keys observed during Decode.
type MetaData struct {
	keys    []Key
	defined map[string]struct{}
	decoded map[string]struct{}
}

// Keys returns all keys present in the decoded TOML document.
func (md MetaData) Keys() []Key {
	out := make([]Key, len(md.keys))
	for i, k := range md.keys {
		cp := make(Key, len(k))
		copy(cp, k)
		out[i] = cp
	}
	return out
}

// Undecoded returns keys from the TOML document that were not matched by the target.
func (md MetaData) Undecoded() []Key {
	var out []Key
	for _, k := range md.keys {
		if _, ok := md.decoded[keyID(k)]; !ok {
			cp := make(Key, len(k))
			copy(cp, k)
			out = append(out, cp)
		}
	}
	return out
}

// IsDefined reports whether the given key path was defined in the TOML document.
func (md MetaData) IsDefined(key ...string) bool {
	if len(key) == 0 || md.defined == nil {
		return false
	}
	_, ok := md.defined[keyID(key)]
	return ok
}

func keyID(parts []string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte(0)
		}
		fmt.Fprintf(&b, "%d:%s", len(p), p)
	}
	return b.String()
}

// Decode parses a TOML v1.0.0 document and decodes it into v (which must be a non-nil pointer).
func Decode(data string, v any) (MetaData, error) {
	root, err := parseTOML(data)
	if err != nil {
		return MetaData{}, err
	}
	md := buildMetaData(root)
	if err := decodeDocument(root, v, &md); err != nil {
		return md, err
	}
	return md, nil
}

// DecodeFile reads a TOML v1.0.0 file and decodes it into v.
func DecodeFile(path string, v any) (MetaData, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return MetaData{}, err
	}
	return Decode(string(raw), v)
}
