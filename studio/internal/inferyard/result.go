package inferyard

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

type CommandResult struct {
	Command      string          `json:"command"`
	Status       string          `json:"status"`
	Completeness string          `json:"completeness"`
	RunID        *string         `json:"run_id"`
	EvidenceDir  *string         `json:"evidence_dir"`
	Limitations  []string        `json:"limitations"`
	Details      json.RawMessage `json:"details"`
}

func Parse(stdout []byte) (CommandResult, error) {
	var result CommandResult
	data := bytes.TrimSpace(stdout)
	if !utf8.Valid(data) || len(data) == 0 || data[0] != '{' {
		return result, errors.New("stdout must be one UTF-8 JSON object")
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, err
	}
	if result.Command == "" || result.Status == "" || result.Completeness == "" {
		return result, errors.New("missing command result fields")
	}
	return result, nil
}
