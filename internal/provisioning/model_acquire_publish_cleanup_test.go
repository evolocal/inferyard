package provisioning

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireSingleFileCleansPublishedFileOnPostRenameError(t *testing.T) {
	rev := strings.Repeat("c", 40)
	body := bytes.Repeat([]byte("S"), 256)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", itoa(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}))
	defer srv.Close()
	client := newMockClientForServer(t, srv)

	for _, resume := range []bool{false, true} {
		name := "restart"
		if resume {
			name = "resume"
		}
		t.Run(name, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "single")
			sabotage := false
			_, err := AcquireModel(context.Background(), ModelAcquireOptions{
				Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
				OutDir:        outDir,
				Resume:        resume,
				RequirePinned: true,
				Client:        client,
				OnProgress: func(ev TransferProgress) {
					if ev.Stage == "preparing" && !sabotage {
						sabotage = true
						_ = os.Mkdir(filepath.Join(outDir, "source.json.part"), 0o755)
					}
				},
			})
			if err == nil {
				t.Fatal("expected error when source.json.part cannot be written")
			}
			if _, statErr := os.Lstat(filepath.Join(outDir, "model.gguf")); !os.IsNotExist(statErr) {
				t.Fatalf("expected newly published model.gguf to be removed on error, statErr=%v", statErr)
			}
			if _, statErr := os.Lstat(filepath.Join(outDir, "source.json.part")); !os.IsNotExist(statErr) {
				t.Fatalf("expected source.json.part to be removed by cleanup, statErr=%v", statErr)
			}
			res, err := AcquireModel(context.Background(), ModelAcquireOptions{
				Source:         "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
				OutDir:         outDir,
				Resume:         resume,
				RestartInPlace: !resume,
				RequirePinned:  true,
				Client:         client,
			})
			if err != nil {
				t.Fatalf("retry after publish rollback should succeed, got %v", err)
			}
			if res["sha256"] != sha256Hex(body) {
				t.Fatalf("retry sha256 mismatch: %+v", res)
			}
		})
	}
}

func TestFinalizeBundleCleansPublishedFilesAndCreatedDirsWithoutTouchingPreexisting(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := []byte("payload-" + r.URL.Path)
		w.Header().Set("Content-Length", itoa(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}))
	defer srv.Close()
	client := newMockClientForServer(t, srv)

	outDir := t.TempDir()
	preexisting := filepath.Join(outDir, "keep.txt")
	if err := os.WriteFile(preexisting, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	items := []stagedBundleItem{
		{relPath: "nested/dir/first.safetensors", url: "https://huggingface.co/first", partName: "part_0.part"},
		// Publishing "conflict" as a regular file makes the next item's ensureSafeSubdirs("conflict") fail.
		{relPath: "conflict", url: "https://huggingface.co/conflict", partName: "part_1.part"},
		{relPath: "conflict/second.safetensors", url: "https://huggingface.co/second", partName: "part_2.part"},
	}
	allowedParts := map[string]bool{
		"part_0.part": true, "part_1.part": true, "part_2.part": true, "source.json.part": true,
	}
	_, _, _, err := finalizeBundleDownload(
		context.Background(), client, outDir, items, allowedParts,
		ModelAcquireOptions{Resume: true}, "", nil, NewProgressEmitter(nil, nil),
		map[string]any{"kind": "directory"}, false,
	)
	if err == nil {
		t.Fatal("expected publish error when directory collides with renamed file")
	}
	for _, removed := range []string{"nested/dir/first.safetensors", "nested/dir", "nested", "conflict"} {
		if _, statErr := os.Lstat(filepath.Join(outDir, removed)); !os.IsNotExist(statErr) {
			t.Fatalf("expected %q created/published in failed attempt to be removed, statErr=%v", removed, statErr)
		}
	}
	if _, statErr := os.Stat(preexisting); statErr != nil {
		t.Fatalf("pre-existing keep.txt must not be deleted: %v", statErr)
	}
}
