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
	dir := filepath.Dir(cleanTarget)
	tmpFile, err := os.CreateTemp(dir, ".inferyard-update-*")
	if err != nil {
		return fmt.Errorf("create staged binary: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write staged binary: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync staged binary: %w", err)
	}
	if err := tmpFile.Chmod(0o755); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("chmod staged binary: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close staged binary: %w", err)
	}
	if err := os.Rename(tmpPath, cleanTarget); err != nil {
		return fmt.Errorf("replace binary %s: %w", cleanTarget, err)
	}
	cleanupTmp = false
	return nil
}
