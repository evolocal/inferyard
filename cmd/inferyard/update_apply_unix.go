//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func applySelfUpdateBinary(targetPath string, payload []byte) error {
	cleanTarget := filepath.Clean(targetPath)
	if st, err := os.Stat(cleanTarget); err == nil && st.IsDir() {
		return fmt.Errorf("update target is a directory: %s", cleanTarget)
	}
	tmpPath, err := stageUpdateBinary(filepath.Dir(cleanTarget), ".inferyard-update-*", payload, 0o755)
	if err != nil {
		return err
	}
	if err := os.Rename(tmpPath, cleanTarget); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace binary %s: %w", cleanTarget, err)
	}
	return nil
}
