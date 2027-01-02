package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"inferyard/internal/contracts/canonicaljson"
)

func canonicalPromptPrefix(isResponsesNative bool, payload map[string]any) ([]byte, string) {
	var seq []any
	if isResponsesNative {
		seq = []any{payload["tools"], payload["instructions"], payload["input"]}
	} else {
		seq = []any{payload["tools"], payload["messages"]}
	}
	raw, err := canonicaljson.Marshal(seq, canonicaljson.Options{})
	if err != nil {
		raw, _ = json.Marshal(seq)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func commonPrefixRatio(prev, cur []byte) *float64 {
	if len(prev) == 0 {
		return nil
	}
	limit := min(len(prev), len(cur))
	matched := 0
	for matched < limit && prev[matched] == cur[matched] {
		matched++
	}
	ratio := float64(matched) / float64(len(prev))
	return &ratio
}

func appendTurnJSONL(path string, rec TurnRecord) error {
	if path == "" {
		return nil
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
