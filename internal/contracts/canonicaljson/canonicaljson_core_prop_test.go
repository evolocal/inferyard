package canonicaljson

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

type propTextKey struct {
	ID  int
	Out string
}

func (k propTextKey) MarshalText() ([]byte, error) { return []byte(k.Out), nil }

type propCycleNode struct {
	ID   int            `json:"id"`
	Next *propCycleNode `json:"next,omitempty"`
	Alt  *propCycleNode `json:"alt,omitempty"`
}

func drawInvalidUTF8(t *rapid.T, label string) string {
	prefix := rapid.StringN(0, 4, -1).Draw(t, label+"_pre")
	badSeq := rapid.SampledFrom([]string{
		"\x80", "\xff", "\xfe", "\xc0\xaf", "\xe2\x82", "\xf0\x9f\x98", "\xed\xa0\x80",
	}).Draw(t, label+"_bad")
	suffix := rapid.StringN(0, 4, -1).Draw(t, label+"_suf")
	return prefix + badSeq + suffix
}

func TestPropCanonicalJSONRejectsInvalidUTF8AndDuplicateKeys(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 5).Draw(rt, "n")
		injectBadUTF8 := rapid.Bool().Draw(rt, "inject_bad_utf8")
		injectCollision := rapid.Bool().Draw(rt, "inject_collision")

		keys := make([]string, n)
		for i := 0; i < n; i++ {
			keys[i] = rapid.StringN(0, 12, -1).Draw(rt, "k")
		}
		badIdx := rapid.IntRange(0, n-1).Draw(rt, "bad_idx")
		if injectBadUTF8 {
			keys[badIdx] = drawInvalidUTF8(rt, "invalid_key")
		}

		anyMap := make(map[string]any, n)
		strMap := make(map[string]string, n)
		fltMap := make(map[string]float64, n)
		anyInvalid := false
		for i, k := range keys {
			if !utf8.ValidString(k) {
				anyInvalid = true
			}
			anyMap[k] = i
			strMap[k] = "v"
			fltMap[k] = float64(i)
		}

		for name, container := range map[string]any{
			"map[string]any":     anyMap,
			"map[string]string":  strMap,
			"map[string]float64": fltMap,
		} {
			out, err := Marshal(container, Options{})
			if anyInvalid {
				if err == nil {
					rt.Fatalf("%s: expected invalid UTF-8 key error, got %s", name, string(out))
				}
			} else {
				if err != nil {
					rt.Fatalf("%s: unexpected error for valid UTF-8 keys: %v", name, err)
				}
				if _, pErr := ParseStrict(out); pErr != nil {
					rt.Fatalf("%s: ParseStrict failed on %s: %v", name, string(out), pErr)
				}
			}
		}

		tm := make(map[propTextKey]int, n+1)
		seenText := make(map[string]bool, n+1)
		hasDupText := false
		hasInvalidText := false
		for i, k := range keys {
			if !utf8.ValidString(k) {
				hasInvalidText = true
			}
			if seenText[k] {
				hasDupText = true
			}
			seenText[k] = true
			tm[propTextKey{ID: i, Out: k}] = i
		}
		if injectCollision {
			dupKey := keys[0]
			tm[propTextKey{ID: n + 100, Out: dupKey}] = n + 100
			hasDupText = true
		}
		out, err := Marshal(tm, Options{})
		if hasInvalidText || hasDupText {
			if err == nil {
				rt.Fatalf("TextMarshaler map: expected error (invalidUTF8=%v dup=%v), got %s", hasInvalidText, hasDupText, string(out))
			}
		} else {
			if err != nil {
				rt.Fatalf("TextMarshaler map: unexpected error: %v", err)
			}
			if _, pErr := ParseStrict(out); pErr != nil {
				rt.Fatalf("TextMarshaler map: ParseStrict failed: %v", pErr)
			}
		}

		badTagName := drawInvalidUTF8(rt, "bad_tag")
		badTagName = strings.ReplaceAll(badTagName, ",", "")
		if !utf8.ValidString(badTagName) {
			st := reflect.StructOf([]reflect.StructField{
				{Name: "F", Type: reflect.TypeOf(0), Tag: reflect.StructTag("json:" + strconv.Quote(badTagName))},
			})
			res := computeStructFields(st)
			if res.err == nil {
				rt.Fatalf("computeStructFields accepted invalid UTF-8 tag %q", badTagName)
			}
		}
	})
}

func TestPropCanonicalJSONDetectsCyclesAndAllowsSharedDAGs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		containerKind := rapid.IntRange(0, 2).Draw(rt, "kind")
		makeCycle := rapid.Bool().Draw(rt, "make_cycle")
		maxDepth := 80
		if containerKind == 0 && !makeCycle {
			maxDepth = 60
		}
		depth := rapid.IntRange(1, maxDepth).Draw(rt, "depth")
		var root any
		switch containerKind {
		case 0:
			nodes := make([]*propCycleNode, depth)
			for i := 0; i < depth; i++ {
				nodes[i] = &propCycleNode{ID: i}
				if i > 0 {
					nodes[i-1].Next = nodes[i]
				}
			}
			if makeCycle {
				nodes[depth-1].Next = nodes[rapid.IntRange(0, depth-1).Draw(rt, "cycle_target")]
			} else {
				sharedLeaf := &propCycleNode{ID: 999}
				nodes[depth-1].Next, nodes[depth-1].Alt = sharedLeaf, sharedLeaf
				if depth >= 2 {
					nodes[0].Alt = sharedLeaf
				}
			}
			root = nodes[0]
		case 1:
			s := make([][]any, depth)
			for i := 0; i < depth; i++ {
				s[i] = make([]any, 1)
			}
			for i := 0; i < depth-1; i++ {
				s[i][0] = s[i+1]
			}
			if makeCycle {
				s[depth-1][0] = s[rapid.IntRange(0, depth-1).Draw(rt, "cycle_target")]
			} else {
				sharedLeaf := []any{"leaf", 1}
				s[depth-1][0] = sharedLeaf
				s[depth-1] = append(s[depth-1], sharedLeaf)
			}
			root = s[0]
		default:
			m := make([]map[string]any, depth)
			for i := 0; i < depth; i++ {
				m[i] = map[string]any{}
			}
			for i := 0; i < depth-1; i++ {
				m[i]["next"] = m[i+1]
			}
			if makeCycle {
				m[depth-1]["next"] = m[rapid.IntRange(0, depth-1).Draw(rt, "cycle_target")]
			} else {
				sharedLeaf := map[string]any{"k": "v"}
				m[depth-1]["a"], m[depth-1]["b"] = sharedLeaf, sharedLeaf
			}
			root = m[0]
		}
		out, err := Marshal(root, Options{})
		if makeCycle {
			if err == nil {
				rt.Fatalf("cyclic kind=%d depth=%d succeeded: %s", containerKind, depth, string(out))
			}
			return
		}
		if err != nil {
			rt.Fatalf("acyclic DAG kind=%d depth=%d failed: %v", containerKind, depth, err)
		}
		if _, pErr := ParseStrict(out); pErr != nil {
			rt.Fatalf("ParseStrict acyclic DAG kind=%d depth=%d failed: %v", containerKind, depth, pErr)
		}
	})
}
