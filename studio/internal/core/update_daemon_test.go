package core

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestApplyLinuxExtractedReplacesAndRollsBackDaemon(t *testing.T) {
	t.Run("replaces_studio_cli_and_daemon", func(t *testing.T) {
		root := t.TempDir()
		extDir := filepath.Join(root, "extracted")
		dstDir := filepath.Join(root, "install")
		if err := os.MkdirAll(extDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, oldData := range map[string][]byte{
			"inferyard-studio": []byte("old-studio"),
			"inferyard":        []byte("old-cli"),
			"inferyardd":       []byte("old-daemon"),
		} {
			if err := os.WriteFile(filepath.Join(dstDir, name), oldData, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for name, newData := range map[string][]byte{
			"inferyard-studio": []byte("new-studio"),
			"inferyard":        []byte("new-cli"),
			"inferyardd":       []byte("new-daemon"),
		} {
			if err := os.WriteFile(filepath.Join(extDir, name), newData, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := applyLinuxExtracted(extDir, filepath.Join(dstDir, "inferyard-studio")); err != nil {
			t.Fatalf("applyLinuxExtracted: %v", err)
		}
		for name, want := range map[string][]byte{
			"inferyard-studio": []byte("new-studio"),
			"inferyard":        []byte("new-cli"),
			"inferyardd":       []byte("new-daemon"),
		} {
			got, err := os.ReadFile(filepath.Join(dstDir, name))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%s = (%q, %v), want %q", name, got, err, want)
			}
		}
	})

	t.Run("rolls_back_all_when_daemon_rename_fails", func(t *testing.T) {
		root := t.TempDir()
		extDir := filepath.Join(root, "extracted")
		dstDir := filepath.Join(root, "install")
		daemonBlocker := filepath.Join(dstDir, "inferyardd")
		if err := os.MkdirAll(extDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(daemonBlocker, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(daemonBlocker, "keep"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, "inferyard-studio"), []byte("old-studio"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, "inferyard"), []byte("old-cli"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"inferyard-studio", "inferyard", "inferyardd"} {
			if err := os.WriteFile(filepath.Join(extDir, name), []byte("new-"+name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := applyLinuxExtracted(extDir, filepath.Join(dstDir, "inferyard-studio")); err == nil {
			t.Fatalf("expected applyLinuxExtracted failure when inferyardd destination is a non-empty directory")
		}
		for name, want := range map[string][]byte{
			"inferyard-studio": []byte("old-studio"),
			"inferyard":        []byte("old-cli"),
		} {
			got, err := os.ReadFile(filepath.Join(dstDir, name))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("rollback failed for %s: got (%q, %v), want %q", name, got, err, want)
			}
		}
	})
}
