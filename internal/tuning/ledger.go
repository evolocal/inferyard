package tuning

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// LedgerDefinition identifies the schema version for tuning-ledger.jsonl rows.
const LedgerDefinition = "tuning-ledger.v1"

// LedgerEntry records one cross-round tuning trial outcome in tuning-ledger.jsonl.
// Absent numeric measurements stay nil rather than defaulting to zero.
type LedgerEntry struct {
	Definition         string       `json:"definition"`
	RecordedAt         string       `json:"recorded_at"`
	Source             string       `json:"source,omitempty"`
	RunID              string       `json:"run_id,omitempty"`
	Engine             string       `json:"engine,omitempty"`
	Family             string       `json:"family,omitempty"`
	Model              string       `json:"model,omitempty"`
	ContextSize        *int64       `json:"context_size,omitempty"`
	Variant            string       `json:"variant,omitempty"`
	ExtraArgs          []string     `json:"extra_args,omitempty"`
	Lossy              bool         `json:"lossy"`
	LossyReasons       []string     `json:"lossy_reasons,omitempty"`
	ParamStatus        string       `json:"param_status,omitempty"`
	ParamMismatchCount *int64       `json:"param_mismatch_count,omitempty"`
	NoiseStatus        string       `json:"noise_status,omitempty"`
	NoiseReasons       []string     `json:"noise_reasons,omitempty"`
	SpeedMetric        string       `json:"speed_metric,omitempty"`
	SpeedTPS           *float64     `json:"speed_tps,omitempty"`
	SpeedDeltaPct      *float64     `json:"speed_delta_pct,omitempty"`
	Passed             *int64       `json:"passed,omitempty"`
	Total              *int64       `json:"total,omitempty"`
	PairedFlips        *PairedFlips `json:"paired_flips,omitempty"`
	PeakMemoryBytes    *int64       `json:"peak_memory_bytes,omitempty"`
	Verdict            string       `json:"verdict,omitempty"`
	VerdictReasons     []string     `json:"verdict_reasons,omitempty"`
}

// AppendLedger appends entries as single-line JSON records to path, filling
// default Definition and UTC RFC3339 RecordedAt and creating parent directories.
func AppendLedger(path string, entries []LedgerEntry) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("tuning ledger path is empty")
	}
	if len(entries) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var buf bytes.Buffer
	for i, entry := range entries {
		if strings.TrimSpace(entry.Definition) == "" {
			entry.Definition = LedgerDefinition
		}
		if entry.Definition != LedgerDefinition {
			return fmt.Errorf("tuning ledger entry %d: unsupported definition %q", i, entry.Definition)
		}
		if strings.TrimSpace(entry.RecordedAt) == "" {
			entry.RecordedAt = now
		}
		entry.LossyReasons = sortedUniqueStrings(entry.LossyReasons)
		entry.NoiseReasons = sortedUniqueStrings(entry.NoiseReasons)
		entry.VerdictReasons = sortedUniqueStrings(entry.VerdictReasons)
		if entry.PairedFlips != nil {
			pf := *entry.PairedFlips
			if len(pf.NewFailCases) > 0 {
				pf.NewFailCases = slices.Clone(pf.NewFailCases)
				sort.Strings(pf.NewFailCases)
			}
			entry.PairedFlips = &pf
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			return fmt.Errorf("tuning ledger entry %d: marshal: %w", i, err)
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("tuning ledger mkdir %q: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("tuning ledger open %q: %w", path, err)
	}
	_, writeErr := f.Write(buf.Bytes())
	closeErr := f.Close()
	if writeErr != nil {
		return fmt.Errorf("tuning ledger write %q: %w", path, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("tuning ledger close %q: %w", path, closeErr)
	}
	return nil
}

// ReadLedger reads all non-empty lines from a tuning-ledger.jsonl file and
// validates that every entry carries LedgerDefinition.
func ReadLedger(path string) ([]LedgerEntry, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("tuning ledger path is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("tuning ledger open %q: %w", path, err)
	}
	entries := make([]LedgerEntry, 0)
	for i, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var entry LedgerEntry
		if err := json.Unmarshal([]byte(trimmed), &entry); err != nil {
			return nil, fmt.Errorf("tuning ledger %q line %d: decode: %w", path, i+1, err)
		}
		if entry.Definition != LedgerDefinition {
			return nil, fmt.Errorf("tuning ledger %q line %d: unexpected definition %q (want %q)", path, i+1, entry.Definition, LedgerDefinition)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func sortedUniqueStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return slices.Compact(out)
}
