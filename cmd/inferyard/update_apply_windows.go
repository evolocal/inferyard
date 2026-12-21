//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func applySelfUpdateBinary(targetPath string, payload []byte) error {
	cleanTarget := filepath.Clean(targetPath)
	dir := filepath.Dir(cleanTarget)
	st, statErr := os.Stat(cleanTarget)
	exists := statErr == nil
	if exists {
		if st.IsDir() {
			return fmt.Errorf("update target is a directory: %s", cleanTarget)
		}
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if n := e.Name(); !e.IsDir() && strings.HasPrefix(n, ".inferyard-old-") && strings.HasSuffix(strings.ToLower(n), ".exe") {
					_ = os.Remove(filepath.Join(dir, n))
				}
			}
		}
	}
	tmpPath, err := stageUpdateBinary(dir, ".inferyard-update-*.exe", payload, 0)
	if err != nil {
		return err
	}
	oldPath := filepath.Join(dir, fmt.Sprintf(".inferyard-old-%d.exe", os.Getpid()))
	_ = os.Remove(oldPath)
	if exists {
		if err := os.Rename(cleanTarget, oldPath); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("move active binary aside: %w", err)
		}
	}
	if err := os.Rename(tmpPath, cleanTarget); err != nil {
		_ = os.Remove(tmpPath)
		if exists {
			if rbErr := os.Rename(oldPath, cleanTarget); rbErr != nil {
				return fmt.Errorf("promote staged binary %s: %w (rollback %s -> %s failed: %v; backup retained at %s)", cleanTarget, err, oldPath, cleanTarget, rbErr, oldPath)
			}
		}
		return fmt.Errorf("promote staged binary %s: %w", cleanTarget, err)
	}
	if exists {
		_ = os.Remove(oldPath)
	}
	return nil
}
