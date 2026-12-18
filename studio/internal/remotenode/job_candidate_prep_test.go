package remotenode

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExeFromRuntimeReceiptResolvesEmbeddedCommunityProfile(t *testing.T) {
	root := t.TempDir()
	engineBin := filepath.Join(root, "engine", "llama-server.exe")
	if err := os.MkdirAll(filepath.Dir(engineBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(engineBin, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(root, "runtime-receipt.json")
	if err := os.WriteFile(receiptPath, []byte(`{"profile":"prism-b10743-adfffbe-win-cpu-x64"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := exeFromRuntimeReceipt(receiptPath)
	if err != nil {
		t.Fatalf("exeFromRuntimeReceipt returned error: %v", err)
	}
	want, err := filepath.EvalSymlinks(engineBin)
	if err != nil {
		want = engineBin
	}
	if got != want {
		t.Fatalf("exeFromRuntimeReceipt = %q, want %q", got, want)
	}

	// Unknown or traversal profile names must fail cleanly.
	badReceipt := filepath.Join(root, "bad-receipt.json")
	if err := os.WriteFile(badReceipt, []byte(`{"profile":"../methods"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := exeFromRuntimeReceipt(badReceipt); err == nil {
		t.Fatal("expected error for traversal profile name")
	}
}
