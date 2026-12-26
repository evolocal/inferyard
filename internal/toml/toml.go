package toml

import (
	"fmt"
	"os"
	"strings"
)

type Key []string

func (k Key) String() string {
	parts := make([]string, len(k))
	for i, seg := range k {
		parts[i] = formatKeySegment(seg)
	}
	return strings.Join(parts, ".")
}

type MetaData struct {
	keys    []Key
	defined map[string]struct{}
	decoded map[string]struct{}
}

func (md MetaData) Keys() []Key {
	out := make([]Key, len(md.keys))
	for i, k := range md.keys {
		cp := make(Key, len(k))
		copy(cp, k)
		out[i] = cp
	}
	return out
}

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

func DecodeFile(path string, v any) (MetaData, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return MetaData{}, err
	}
	return Decode(string(raw), v)
}
