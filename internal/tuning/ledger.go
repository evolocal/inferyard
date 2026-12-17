package tuning

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	for i, orig := range entries {
		entry := normalizeLedgerEntry(orig, now)
		if entry.Definition != LedgerDefinition {
			return fmt.Errorf("tuning ledger entry %d: unsupported definition %q", i, entry.Definition)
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
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("tuning ledger open %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	reader := bufio.NewReader(f)
	entries := make([]LedgerEntry, 0)
	lineNo := 0
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("tuning ledger read %q line %d: %w", path, lineNo+1, readErr)
		}
		if len(line) > 0 {
			lineNo++
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				var entry LedgerEntry
				if err := json.Unmarshal([]byte(trimmed), &entry); err != nil {
					return nil, fmt.Errorf("tuning ledger %q line %d: decode: %w", path, lineNo, err)
				}
				if entry.Definition != LedgerDefinition {
					return nil, fmt.Errorf("tuning ledger %q line %d: unexpected definition %q (want %q)", path, lineNo, entry.Definition, LedgerDefinition)
				}
				entries = append(entries, entry)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	return entries, nil
}

func normalizeLedgerEntry(entry LedgerEntry, defaultRecordedAt string) LedgerEntry {
	if strings.TrimSpace(entry.Definition) == "" {
		entry.Definition = LedgerDefinition
	}
	if strings.TrimSpace(entry.RecordedAt) == "" {
		entry.RecordedAt = defaultRecordedAt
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
	return entry
}

func sortedUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, exists := seen[s]; exists {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}
