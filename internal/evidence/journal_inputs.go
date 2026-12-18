package evidence

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

func resolveAndCreateRunDir(opts TrialJournalOptions, runID string) (string, error) {
	if opts.RunDir != "" && opts.OutputRoot != "" {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	var rawParent, leaf, rawTarget string
	if opts.RunDir != "" {
		trimmed := trimTrailingSeparators(opts.RunDir)
		if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
			return "", NewEvidenceError("unsafe_evidence_path")
		}
		rawTarget = trimmed
		rawParent, leaf = splitRawParentLeaf(trimmed)
		if leaf == "" || leaf == "." || leaf == ".." {
			return "", NewEvidenceError("unsafe_evidence_path")
		}
	} else {
		if opts.OutputRoot == "" || strings.ContainsRune(opts.OutputRoot, '\x00') {
			return "", NewEvidenceError("unsafe_evidence_path")
		}
		rawParent = trimTrailingSeparators(opts.OutputRoot)
		leaf = runID
		rawTarget = JoinRaw(rawParent, leaf)
	}
	if err := rejectExistingOrSymlink(rawTarget); err != nil {
		return "", err
	}
	resolvedParent, err := ResolvePath(rawParent)
	if err != nil {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	resolvedTarget := filepath.Join(resolvedParent, leaf)
	if err := rejectExistingOrSymlink(resolvedTarget); err != nil {
		return "", err
	}
	if err := os.MkdirAll(resolvedParent, 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(resolvedTarget, 0o700); err != nil {
		return "", err
	}
	if err := syncDir(resolvedParent); err != nil {
		return "", err
	}
	if finalResolved, err := ResolvePathStrict(resolvedTarget); err == nil {
		return finalResolved, nil
	}
	return resolvedTarget, nil
}

func rejectExistingOrSymlink(target string) error {
	info, err := os.Lstat(target)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return NewEvidenceError("unsafe_evidence_symlink")
		}
		return &os.PathError{Op: "mkdir", Path: target, Err: os.ErrExist}
	}
	if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func trimTrailingSeparators(p string) string {
	vol := windowsVolume(p)
	rest := p[len(vol):]
	for len(rest) > 1 && (rest[len(rest)-1] == '/' || (runtime.GOOS == "windows" && rest[len(rest)-1] == '\\')) {
		rest = rest[:len(rest)-1]
	}
	return vol + rest
}

func splitRawParentLeaf(p string) (string, string) {
	vol := windowsVolume(p)
	rest := p[len(vol):]
	idx := strings.LastIndexByte(rest, '/')
	if runtime.GOOS == "windows" {
		if bidx := strings.LastIndexByte(rest, '\\'); bidx > idx {
			idx = bidx
		}
	}
	if idx < 0 {
		if vol != "" {
			return vol, rest
		}
		return ".", rest
	}
	if idx == 0 {
		return vol + rest[:1], rest[1:]
	}
	return vol + rest[:idx], rest[idx+1:]
}

func buildFrozenInputs(
	runID string, opts TrialJournalOptions,
) (map[string]any, map[string]any, map[string]any, error) {
	if opts.RunMeta == nil || opts.Plan == nil || opts.Selection == nil || opts.Config == nil || opts.Bundle == nil {
		return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
	}
	runDoc, planDoc, selDoc := deepCopyMap(opts.RunMeta), deepCopyMap(opts.Plan), deepCopyMap(opts.Selection)
	cfgDoc, bundleDoc := deepCopyMap(opts.Config), deepCopyMap(opts.Bundle)
	if opts.Redactor != nil && (opts.Redactor.ContainsSecret(cfgDoc) || opts.Redactor.ContainsSecret(bundleDoc)) {
		return nil, nil, nil, NewEvidenceError("sensitive_frozen_input")
	}
	if _, has := runDoc["run_id"]; !has {
		runDoc["run_id"] = runID
	}
	if _, has := selDoc["run_id"]; !has {
		selDoc["run_id"] = runID
	}
	if _, has := selDoc["trial_id"]; !has {
		if tid, ok := runDoc["trial_id"]; ok {
			selDoc["trial_id"] = tid
		}
	}
	cfgSHA, err := canonicaljson.Digest(cfgDoc, true)
	if err != nil {
		return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
	}
	bundleSHA, err := canonicaljson.Digest(bundleDoc, true)
	if err != nil {
		return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
	}
	if _, has := selDoc["config_sha256"]; !has {
		selDoc["config_sha256"] = cfgSHA
	}
	if _, has := selDoc["bundle_sha256"]; !has {
		selDoc["bundle_sha256"] = bundleSHA
	}
	rawDocs := map[string]map[string]any{
		"run": runDoc, "plan": planDoc, "selection": selDoc, "config": cfgDoc, "bundle": bundleDoc,
	}
	preHashed := map[string]string{"config": cfgSHA, "bundle": bundleSHA}
	docs := make(map[string]any, len(InputKinds))
	for _, kind := range InputKinds {
		sha, ok := preHashed[kind]
		if !ok {
			if sha, err = canonicaljson.Digest(rawDocs[kind], true); err != nil {
				return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
			}
		}
		docs[kind] = map[string]any{"payload": rawDocs[kind], "sha256": sha}
	}
	encodedSrc, missReason, err := encodeConfigSource(opts)
	if err != nil {
		return nil, nil, nil, err
	}
	inputs := map[string]any{
		"schema_version":                      SchemaVersion,
		"evidence_layout_version":             LayoutVersionV2,
		"run_id":                              runID,
		"documents":                           docs,
		"configuration_source":                encodedSrc,
		"configuration_source_missing_reason": missReason,
	}
	if err := ValidateInputsContainer(inputs); err != nil {
		return nil, nil, nil, err
	}
	return inputs, runDoc, cfgDoc, nil
}

func encodeConfigSource(opts TrialJournalOptions) (any, any, error) {
	if opts.ConfigSourceBytes == nil {
		if opts.ConfigSourceMediaType != "" {
			return nil, nil, NewEvidenceError("invalid_inputs_container")
		}
		reason := opts.ConfigSourceMissingReason
		if reason == "" {
			reason = "not_persisted"
		}
		return nil, reason, nil
	}
	if opts.ConfigSourceMissingReason != "" || !utf8.Valid(opts.ConfigSourceBytes) {
		return nil, nil, NewEvidenceError("invalid_inputs_container")
	}
	rawSrc := append([]byte(nil), opts.ConfigSourceBytes...)
	if opts.Redactor != nil {
		rawSrc = []byte(opts.Redactor.Text(string(rawSrc)))
	}
	mediaType := opts.ConfigSourceMediaType
	if mediaType == "" {
		if strings.HasPrefix(strings.TrimSpace(string(rawSrc)), "{") {
			mediaType = "application/json"
		} else {
			mediaType = "application/toml"
		}
	}
	if mediaType != "application/json" && mediaType != "application/toml" {
		return nil, nil, NewEvidenceError("invalid_inputs_container")
	}
	return map[string]any{
		"media_type": mediaType,
		"encoding":   "base64",
		"content":    base64.StdEncoding.EncodeToString(rawSrc),
		"sha256":     SHA256Bytes(rawSrc),
		"bytes":      len(rawSrc),
	}, nil, nil
}

var validSampleMetrics = map[string]string{
	"system_mem_available": "bytes", "service_rss": "bytes", "service_gpu_memory": "bytes",
	"service_cpu_ticks": "ticks", "system_swap_in": "pages", "system_swap_out": "pages",
	"temperature": "celsius", "frequency": "Hz",
}

func validateMemorySample(sample map[string]any) error {
	return validateMemorySampleWithTrustedIDs(sample, false)
}

func validateMemorySampleWithTrustedIDs(sample map[string]any, trustedIDs bool) error {
	if sample == nil {
		return NewEvidenceError("invalid_sample")
	}
	sv, svOk := asInt64(sample["schema_version"])
	seq, seqOk := asPosInt(sample["seq"])
	phase, _ := sample["phase"].(string)
	metric, _ := sample["metric_name"].(string)
	wantUnit, validMetric := validSampleMetrics[metric]
	unit, _ := sample["unit"].(string)
	startNS, sOk := asNonNegInt(sample["read_started_ns"])
	endNS, eOk := asNonNegInt(sample["read_finished_ns"])
	idsOK := trustedIDs || (isIdentifier(sample["run_id"]) && isIdentifier(sample["experiment_id"]) &&
		isIdentifier(sample["trial_id"]) && isIdentifier(sample["clock_id"]))
	if !svOk || sv != SchemaVersion || !seqOk || seq < 1 || !idsOK ||
		!isLabel(sample["utc"]) || !slices.Contains(validPhases, phase) ||
		!validMetric || unit != wantUnit || !isLabel(sample["source"]) ||
		!sOk || !eOk || endNS < startNS {
		return NewEvidenceError("invalid_sample")
	}
	if reqID := sample["request_id"]; reqID != nil && !isIdentifier(reqID) {
		return NewEvidenceError("invalid_sample")
	}
	val, hasVal := sample["value"]
	miss, hasMiss := sample["missing_reason"]
	if !hasVal || !hasMiss || (val == nil) != (miss != nil) || (miss != nil && !isLabel(miss)) {
		return NewEvidenceError("invalid_sample")
	}
	if val != nil {
		if metric == "temperature" || metric == "frequency" {
			if !isFiniteNumber(val) {
				return NewEvidenceError("invalid_sample")
			}
		} else if _, ok := asNonNegInt(val); !ok {
			return NewEvidenceError("invalid_sample")
		}
	}
	pid, hasPID := sample["server_pid"]
	ticks, hasTicks := sample["process_start_ticks"]
	if !hasPID || !hasTicks {
		return NewEvidenceError("invalid_sample")
	}
	if pid != nil {
		if _, ok := asPosInt(pid); !ok {
			return NewEvidenceError("invalid_sample")
		}
	}
	if ticks != nil {
		if _, ok := asPosInt(ticks); !ok {
			return NewEvidenceError("invalid_sample")
		}
	}
	if ((metric == "service_rss" && val != nil) || metric == "service_gpu_memory") && (pid == nil || ticks == nil) {
		return NewEvidenceError("invalid_sample")
	}
	return nil
}
