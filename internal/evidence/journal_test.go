package evidence

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type testRedactor struct {
	mu      sync.Mutex
	secrets []string
	changed bool
}

func newTestRedactor(secrets ...string) *testRedactor {
	return &testRedactor{secrets: secrets}
}

func (r *testRedactor) Text(s string) string {
	out := s
	for _, sec := range r.secrets {
		if sec != "" && strings.Contains(out, sec) {
			r.mu.Lock()
			r.changed = true
			r.mu.Unlock()
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	return out
}

func (r *testRedactor) Clean(v any) any {
	switch val := v.(type) {
	case string:
		return r.Text(val)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[r.Text(k)] = r.Clean(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = r.Clean(item)
		}
		return out
	case []string:
		out := make([]string, len(val))
		for i, item := range val {
			out[i] = r.Text(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(val))
		for i, item := range val {
			out[i] = r.Clean(item).(map[string]any)
		}
		return out
	default:
		return v
	}
}

func (r *testRedactor) ContainsSecret(v any) bool {
	if len(r.secrets) == 0 {
		return false
	}
	probe := &testRedactor{secrets: r.secrets}
	_ = probe.Clean(v)
	return probe.changed
}

func (r *testRedactor) Changed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changed
}

func minimalJournalOpts(root, runID string) TrialJournalOptions {
	zeroHash := strings.Repeat("a", 64)
	return TrialJournalOptions{
		OutputRoot: root,
		RunID:      runID,
		RunMeta: map[string]any{
			"schema_version": SchemaVersion, "run_id": runID, "experiment_id": "exp-unit",
			"trial_id": "trial-unit", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan: map[string]any{
			"schema_version": SchemaVersion, "plan_sha256": zeroHash,
			"experiment": map[string]any{"experiment_id": "exp-unit"},
		},
		Selection: map[string]any{
			"schema_version": SchemaVersion, "run_id": runID, "trial_id": "trial-unit",
			"case_ids": []string{"case-0"}, "scorer_sha256": zeroHash,
		},
		Config: map[string]any{
			"schema_version": SchemaVersion,
			"engine":         map[string]any{"adapter": "prism_llama_server_v1"},
			"model":          map[string]any{"display_name": "unit-model"},
			"generation":     map[string]any{"max_tokens": 16, "temperature": 0.0},
		},
		Bundle: map[string]any{
			"schema_version": SchemaVersion,
			"cases":          []any{map[string]any{"case_id": "case-0"}},
		},
	}
}

func sampleRequestBody(prompt string) map[string]any {
	return map[string]any{
		"model":      "unit-model",
		"messages":   []any{map[string]any{"role": "user", "content": prompt}},
		"stream":     true,
		"generation": map[string]any{"max_tokens": 16, "temperature": 0.0},
	}
}

func TestTrialJournalOpenAndPathSafety(t *testing.T) {
	tmp := t.TempDir()
	opts := minimalJournalOpts(tmp, "run-open-1")
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer j.Close()

	for _, name := range append([]string{"inputs.json"}, layout2CoreLogs...) {
		if _, err := os.Lstat(filepath.Join(j.Dir(), name)); err != nil {
			t.Fatalf("expected core file %s: %v", name, err)
		}
	}
	for _, absent := range []string{"external-cpu.jsonl", "request-environment.jsonl", "safety-checks.jsonl", "run.json", "summary.json", "records.jsonl"} {
		if _, err := os.Lstat(filepath.Join(j.Dir(), absent)); !os.IsNotExist(err) {
			t.Fatalf("unexpected file %s present before use", absent)
		}
	}

	// Reject existing directory (never overwrite).
	if _, err := OpenTrialJournal(opts); err == nil || !errors.Is(err, os.ErrExist) {
		t.Fatalf("reopening existing run dir got %v, want os.ErrExist", err)
	}

	// Reject symlink run dir.
	linkPath := filepath.Join(tmp, "run-symlink")
	if err := os.Symlink(filepath.Join(tmp, "nonexistent-target"), linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	symOpts := minimalJournalOpts("", "run-symlink")
	symOpts.RunDir = linkPath
	if _, err := OpenTrialJournal(symOpts); !IsEvidenceCode(err, "unsafe_evidence_symlink") {
		t.Fatalf("symlink RunDir got %v, want unsafe_evidence_symlink", err)
	}

	// Preserve symlink/.. traversal order (link -> real/nested => link/.. == real, not anchor).
	realNested := filepath.Join(tmp, "real", "nested")
	anchorDir := filepath.Join(tmp, "anchor")
	if err := os.MkdirAll(realNested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(anchorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	anchorLink := filepath.Join(anchorDir, "link")
	if err := os.Symlink(realNested, anchorLink); err != nil {
		t.Fatal(err)
	}
	j2, err := OpenTrialJournal(minimalJournalOpts(anchorLink+"/../out", "run-dotdot"))
	if err != nil {
		t.Fatalf("OpenTrialJournal(symlink/..): %v", err)
	}
	defer j2.Close()
	wantReal, _ := ResolvePath(filepath.Join(tmp, "real", "out", "run-dotdot"))
	if j2.Dir() != wantReal {
		t.Fatalf("symlink/.. resolved to %q, want %q", j2.Dir(), wantReal)
	}
	if _, err := os.Lstat(filepath.Join(anchorDir, "out")); !os.IsNotExist(err) {
		t.Fatalf("lexical collapse occurred: %s should not exist", filepath.Join(anchorDir, "out"))
	}

	// Reject invalid RunID and auto-generate when omitted.
	if _, err := OpenTrialJournal(minimalJournalOpts(tmp, "../escape")); !IsEvidenceCode(err, "invalid_run_id") {
		t.Fatalf("invalid run_id got %v, want invalid_run_id", err)
	}
	autoOpts := minimalJournalOpts(tmp, "")
	delete(autoOpts.RunMeta, "run_id")
	delete(autoOpts.Selection, "run_id")
	jAuto, err := OpenTrialJournal(autoOpts)
	if err != nil {
		t.Fatalf("auto RunID OpenTrialJournal: %v", err)
	}
	defer jAuto.Close()
	if !isValidRunID(jAuto.RunID()) {
		t.Fatalf("generated invalid RunID: %q", jAuto.RunID())
	}
}
