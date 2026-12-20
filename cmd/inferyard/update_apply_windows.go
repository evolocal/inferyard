//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func cleanupStaleWindowsOldBinaries(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".inferyard-old-") && strings.HasSuffix(strings.ToLower(name), ".exe") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func applySelfUpdateBinary(targetPath string, payload []byte) error {
	cleanTarget := filepath.Clean(targetPath)
	dir := filepath.Dir(cleanTarget)
	if st, err := os.Stat(cleanTarget); err == nil {
		if st.IsDir() {
			return fmt.Errorf("update target is a directory: %s", cleanTarget)
		}
		cleanupStaleWindowsOldBinaries(dir)
	}

	tmpFile, err := os.CreateTemp(dir, ".inferyard-update-*.exe")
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
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close staged binary: %w", err)
	}

	oldPath := filepath.Join(dir, fmt.Sprintf(".inferyard-old-%d.exe", os.Getpid()))
	if _, statErr := os.Stat(oldPath); statErr == nil {
		_ = os.Remove(oldPath)
	}
	targetExists := false
	if _, statErr := os.Stat(cleanTarget); statErr == nil {
		targetExists = true
		if err := os.Rename(cleanTarget, oldPath); err != nil {
			return fmt.Errorf("move active binary aside: %w", err)
		}
	}

	if err := os.Rename(tmpPath, cleanTarget); err != nil {
		if targetExists {
			if rbErr := os.Rename(oldPath, cleanTarget); rbErr != nil {
				return fmt.Errorf("promote staged binary %s: %w (rollback %s -> %s failed: %v; backup retained at %s)", cleanTarget, err, oldPath, cleanTarget, rbErr, oldPath)
			}
		}
		return fmt.Errorf("promote staged binary %s: %w", cleanTarget, err)
	}
	cleanupTmp = false
	if targetExists {
		_ = os.Remove(oldPath)
	}
	return nil
}
