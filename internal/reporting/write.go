package reporting

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
)

var defaultToolVersion = embedded.ToolVersion()

// ToolSourceSHA256 computes sha256("inferyard:" + toolVersion),
// matching cli/src/inferyard/provenance.py:tool_source_hash.
func ToolSourceSHA256(toolVersion string) string {
	return evidence.SHA256Bytes([]byte("inferyard:" + toolVersion))
}

// WriteFiles creates outDir (0o700, rejecting placement inside any input root or non-empty dir)
// and atomically writes every file in deterministic sorted order.
func WriteFiles(outDir string, inputRoots []string, files map[string][]byte) error {
	if err := evidence.NewOutput(outDir, inputRoots); err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		target, err := evidence.LocalFile(outDir, name)
		if err != nil {
			return err
		}
		if err := evidence.AtomicBytes(target, files[name]); err != nil {
			return err
		}
	}
	return nil
}

// RequireOnlyFiles verifies that root contains exactly the expected top-level entry names.
func RequireOnlyFiles(root string, expected []string) error {
	return RequireOnlyFilesWithReason(root, expected, "unexpected_artifact_files")
}

// RequireOnlyFilesWithReason verifies exact top-level file inventory with a custom EvidenceError code.
func RequireOnlyFilesWithReason(root string, expected []string, reason string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return evidence.NewEvidenceError(reason)
	}
	want := make(map[string]bool, len(expected))
	for _, name := range expected {
		want[name] = true
	}
	if len(entries) != len(want) {
		return evidence.NewEvidenceError(reason)
	}
	for _, entry := range entries {
		if !want[entry.Name()] {
			return evidence.NewEvidenceError(reason)
		}
	}
	return nil
}

func canonicalEqual(a, b any) bool {
	ab, errA := canonicaljson.MarshalCompact(a)
	bb, errB := canonicaljson.MarshalCompact(b)
	return errA == nil && errB == nil && bytes.Equal(ab, bb)
}

func canonicalDigest(v any) (string, error) {
	return canonicaljson.Digest(v, true)
}

func isEvidenceError(err error) bool {
	if err == nil {
		return false
	}
	var evErr *evidence.EvidenceError
	if errors.As(err, &evErr) {
		return true
	}
	var anErr *analysis.EvidenceError
	return errors.As(err, &anErr)
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asMapSlice(v any) []map[string]any {
	switch s := v.(type) {
	case []map[string]any:
		return s
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func strictInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		bi, ok := new(big.Int).SetString(s, 10)
		if !ok || !bi.IsInt64() {
			return 0, false
		}
		return bi.Int64(), true
	default:
		return 0, false
	}
}

func strictFiniteFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func deepCopyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return deepCopyMap(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCopyValue(item)
		}
		return out
	case []map[string]any:
		return deepCopyMapSlice(x)
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyValue(v)
	}
	return out
}

func deepCopyMapSlice(rows []map[string]any) []map[string]any {
	if rows == nil {
		return nil
	}
	out := make([]map[string]any, len(rows))
	for i, r := range rows {
		out[i] = deepCopyMap(r)
	}
	return out
}

func resolveAbsPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	return filepath.Clean(abs), nil
}

func hasExactKeySet(m map[string]any, want map[string]bool) bool {
	if len(m) != len(want) {
		return false
	}
	for k := range m {
		if !want[k] {
			return false
		}
	}
	return true
}

func toStringSlice(v any) ([]string, bool) {
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, len(s))
		for i, item := range s {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			out[i] = str
		}
		return out, true
	default:
		return nil, false
	}
}
