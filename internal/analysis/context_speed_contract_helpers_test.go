package analysis

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

type goldenCSCase struct {
	name     string
	valid    bool
	exitCode int
	response map[string]any
}

func loadGoldenCSCases(t *testing.T) map[string]goldenCSCase {
	t.Helper()
	out := map[string]goldenCSCase{}
	for _, c := range loadGoldenCSCaseList(t) {
		out[c.name] = c
	}
	return out
}

func loadGoldenCSCaseList(t *testing.T) []goldenCSCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "studio", "internal", "inferyard", "testdata", "context_speed_contract.json"))
	if err != nil {
		t.Fatalf("read golden contract json: %v", err)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatalf("parse golden contract json: %v", err)
	}
	resolved := map[string]map[string]any{}
	var out []goldenCSCase
	for _, rc := range asMapSlice(parsed) {
		name := asString(rc["name"])
		code, _ := strictInt(rc["exit_code"])
		var resp map[string]any
		if r := asMap(rc["response"]); r != nil {
			resp = cloneAny(r).(map[string]any)
		} else {
			resp = cloneAny(resolved[asString(rc["base"])]).(map[string]any)
			for _, op := range asMapSlice(rc["ops"]) {
				applyGoldenOp(t, resp, op, resolved)
			}
		}
		resolved[name] = resp
		out = append(out, goldenCSCase{name: name, valid: asBool(rc["valid"]), exitCode: int(code), response: resp})
	}
	return out
}

func applyGoldenOp(t *testing.T, doc, op map[string]any, resolved map[string]map[string]any) {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(asString(op["path"]), "/"), "/")
	kind := asString(op["op"])
	if kind == "merge" {
		for _, target := range resolveGoldenTargets(doc, parts) {
			tm := target.(map[string]any)
			for k, v := range asMap(op["value"]) {
				tm[k] = cloneAny(v)
			}
		}
		return
	}
	leaf := parts[len(parts)-1]
	for _, parent := range resolveGoldenTargets(doc, parts[:len(parts)-1]) {
		switch kind {
		case "set":
			setGoldenChild(parent, leaf, cloneAny(op["value"]))
		case "del":
			delete(parent.(map[string]any), leaf)
		case "copy":
			srcPath := asString(op["from"])
			if srcPath == "" {
				srcPath = asString(op["path"])
			}
			setGoldenChild(parent, leaf, cloneAny(getGoldenPath(resolved[asString(op["from_case"])], srcPath)))
		default:
			t.Fatalf("unsupported patch op %q", kind)
		}
	}
}

func resolveGoldenTargets(node any, parts []string) []any {
	if len(parts) == 0 {
		return []any{node}
	}
	head, rest := parts[0], parts[1:]
	if head == "*" {
		var out []any
		for _, item := range node.([]any) {
			out = append(out, resolveGoldenTargets(item, rest)...)
		}
		return out
	}
	if list, ok := node.([]any); ok {
		idx, _ := strconv.Atoi(head)
		return resolveGoldenTargets(list[idx], rest)
	}
	return resolveGoldenTargets(node.(map[string]any)[head], rest)
}

func getGoldenPath(node any, path string) any {
	cur := node
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if list, ok := cur.([]any); ok {
			idx, _ := strconv.Atoi(part)
			cur = list[idx]
		} else {
			cur = cur.(map[string]any)[part]
		}
	}
	return cur
}

func setGoldenChild(parent any, key string, val any) {
	if list, ok := parent.([]any); ok {
		idx, _ := strconv.Atoi(key)
		list[idx] = val
		return
	}
	parent.(map[string]any)[key] = val
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneAny(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneAny(val)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneAny(val)
		}
		return out
	default:
		return v
	}
}
