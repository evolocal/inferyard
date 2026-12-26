package agentbench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
)

// ErrorResult constructs a schema-compliant error projection (read_state = "error").
func ErrorResult(code string, sourcePath *string) *Result {
	c := strings.TrimSpace(code)
	if c == "" {
		c = "unknown_error"
	}
	var src *string
	if sourcePath != nil && strings.TrimSpace(*sourcePath) != "" {
		s := strings.TrimSpace(*sourcePath)
		src = &s
	}
	return &Result{
		SchemaVersion: SchemaVersion,
		Kind:          ResultKind,
		ReadState:     ReadStateError,
		Error: &ResultError{
			Code:       c,
			SourcePath: src,
		},
	}
}

// AnalyzeRun performs pure offline, read-only verification and projection of a sealed run directory.
// It fails closed if manifest.json is missing, unsealed, or any listed evidence file was tampered with.
func AnalyzeRun(runDir string) (*Result, error) {
	if strings.TrimSpace(runDir) == "" {
		return nil, fmt.Errorf("run directory is required")
	}

	manifest, manifestSHA, err := verifySealedManifest(runDir)
	if err != nil {
		return nil, err
	}

	runMeta, err := readRunMetadata(runDir)
	if err != nil {
		return nil, err
	}
	if runMeta.RunID != manifest.RunID {
		return nil, fmt.Errorf("manifest run_id %q does not match run.json run_id %q", manifest.RunID, runMeta.RunID)
	}

	turns, err := readTurnsLog(runDir)
	if err != nil {
		return nil, err
	}
	verif, err := readVerification(runDir)
	if err != nil {
		return nil, err
	}
	resources, err := readTelemetrySummary(runDir)
	if err != nil {
		return nil, err
	}

	metrics, summary, dominantMode, observedModes := computeMetricsAndSummary(runMeta, turns, verif)

	agentInfo := runMeta.Agent
	agentInfo.Version = normalizeVersion(agentInfo.Version)
	agentInfo.ProtocolMode = dominantMode
	agentInfo.ProtocolModesObserved = observedModes

	scenarioInfo := runMeta.Scenario
	calCopy := runMeta.Calibration
	execCopy := runMeta.Execution
	modelCopy := runMeta.Model
	engineCopy := runMeta.Engine

	return &Result{
		SchemaVersion:  SchemaVersion,
		Kind:           ResultKind,
		ReadState:      ReadStateReadable,
		Profile:        ProfileID,
		Suite:          SuiteID,
		RunID:          runMeta.RunID,
		StartedAt:      runMeta.StartedAt,
		FinishedAt:     runMeta.FinishedAt,
		ManifestSHA256: &manifestSHA,
		Sealed:         manifest.Sealed,
		Model:          &modelCopy,
		Engine:         &engineCopy,
		Agent:          &agentInfo,
		Scenario:       &scenarioInfo,
		Calibration:    &calCopy,
		Metrics:        &metrics,
		TurnsSummary:   &summary,
		Verification:   &verif,
		Resources:      &resources,
		Execution:      &execCopy,
	}, nil
}

func verifySealedManifest(runDir string) (runManifestDoc, string, error) {
	manifestPath, err := evidence.LocalFile(runDir, "manifest.json")
	if err != nil {
		return runManifestDoc{}, "", fmt.Errorf("unsafe manifest.json path: %w", err)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return runManifestDoc{}, "", fmt.Errorf("read manifest.json: %w", err)
	}
	var doc runManifestDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return runManifestDoc{}, "", fmt.Errorf("parse manifest.json: %w", err)
	}
	if doc.SchemaVersion != SchemaVersion {
		return runManifestDoc{}, "", fmt.Errorf("unsupported manifest schema_version %d", doc.SchemaVersion)
	}
	if !doc.Sealed {
		return runManifestDoc{}, "", fmt.Errorf("manifest is not sealed")
	}
	if strings.TrimSpace(doc.RunID) == "" || len(doc.Files) == 0 {
		return runManifestDoc{}, "", fmt.Errorf("manifest missing run_id or files")
	}
	for _, required := range []string{"run.json", "turns.jsonl", "verification.json"} {
		if _, ok := doc.Files[required]; !ok {
			return runManifestDoc{}, "", fmt.Errorf("manifest missing required evidence entry %q", required)
		}
	}
	for relPath, entry := range doc.Files {
		absPath, pathErr := evidence.LocalFile(runDir, relPath)
		if pathErr != nil {
			return runManifestDoc{}, "", fmt.Errorf("manifest entry %q rejected: %w", relPath, pathErr)
		}
		gotSHA, gotBytes, hashErr := evidence.SHA256File(absPath)
		if hashErr != nil {
			return runManifestDoc{}, "", fmt.Errorf("verify manifest file %q: %w", relPath, hashErr)
		}
		if gotBytes != entry.Bytes || gotSHA != entry.SHA256 {
			return runManifestDoc{}, "", fmt.Errorf("manifest integrity mismatch for %q", relPath)
		}
	}
	return doc, evidence.SHA256Bytes(raw), nil
}

func readRunMetadata(runDir string) (runMetadataDoc, error) {
	p, err := evidence.LocalFile(runDir, "run.json")
	if err != nil {
		return runMetadataDoc{}, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return runMetadataDoc{}, fmt.Errorf("read run.json: %w", err)
	}
	var doc runMetadataDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return runMetadataDoc{}, fmt.Errorf("parse run.json: %w", err)
	}
	return doc, nil
}

func readTurnsLog(runDir string) ([]proxy.TurnRecord, error) {
	p, err := evidence.LocalFile(runDir, "turns.jsonl")
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("open turns.jsonl: %w", err)
	}
	defer f.Close()

	var turns []proxy.TurnRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec proxy.TurnRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("parse turns.jsonl line %d: %w", lineNo, err)
		}
		turns = append(turns, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan turns.jsonl: %w", err)
	}
	return turns, nil
}

func readVerification(runDir string) (VerificationResult, error) {
	p, err := evidence.LocalFile(runDir, "verification.json")
	if err != nil {
		return VerificationResult{}, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return VerificationResult{}, fmt.Errorf("read verification.json: %w", err)
	}
	var doc VerificationResult
	if err := json.Unmarshal(raw, &doc); err != nil {
		return VerificationResult{}, fmt.Errorf("parse verification.json: %w", err)
	}
	if doc.Assertions == nil {
		doc.Assertions = []AssertionResult{}
	}
	return doc, nil
}

func readTelemetrySummary(runDir string) (ResourceSummary, error) {
	var out ResourceSummary
	p, err := evidence.LocalFile(runDir, "telemetry.jsonl")
	if err != nil {
		return out, err
	}
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("open telemetry.jsonl: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 32*1024), 2*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return ResourceSummary{}, fmt.Errorf("parse telemetry.jsonl line %d: %w", lineNo, err)
		}
		if row == nil {
			return ResourceSummary{}, fmt.Errorf("parse telemetry.jsonl line %d: expected JSON object", lineNo)
		}
		rawVal, hasVal := row["value"]
		if !hasVal || rawVal == nil {
			continue
		}
		val, ok := jsonNumberAsInt64(rawVal)
		if !ok || val < 0 {
			return ResourceSummary{}, fmt.Errorf("parse telemetry.jsonl line %d: invalid telemetry value %v", lineNo, rawVal)
		}
		out.SamplesCount++
		metric, _ := row["metric_name"].(string)
		switch metric {
		case "service_rss":
			if out.PeakRSSBytes == nil || val > *out.PeakRSSBytes {
				out.PeakRSSBytes = int64Ptr(val)
			}
		case "service_gpu_memory":
			if out.PeakVRAMBytes == nil || val > *out.PeakVRAMBytes {
				out.PeakVRAMBytes = int64Ptr(val)
			}
		case "system_mem_available":
			if out.MinMemAvailableBytes == nil || val < *out.MinMemAvailableBytes {
				out.MinMemAvailableBytes = int64Ptr(val)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return ResourceSummary{}, fmt.Errorf("scan telemetry.jsonl: %w", err)
	}
	return out, nil
}
