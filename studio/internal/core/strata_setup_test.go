package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertConflictReason(t *testing.T, err *ApiError, wantReason string) {
	t.Helper()
	if err == nil || err.Code != "conflict" || err.Details["reason"] != wantReason {
		t.Fatalf("got err=%+v, want conflict/%s", err, wantReason)
	}
}

func TestStrataPolystrataMutualExclusion(t *testing.T) {
	const source = "https://example.org/runtime.zip"
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)

	t.Run("strata_blocks_polystrata_and_model", func(t *testing.T) {
		ws := t.TempDir()
		s := newNoCLIW3aService(t, ws)
		_, root, apiErr := s.prepareDownloadEnv(ManagedStrataInstallMode)
		if apiErr != nil {
			t.Fatalf("prepareDownloadEnv: %+v", apiErr)
		}
		outDir := filepath.Join(root, "strata-active")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		strataReq := StrataSetupRequest{TerminalURL: source, TerminalSHA256: shaB, FeedURL: source, OutName: "strata-active"}
		s.mu.Lock()
		s.downloads = []*downloadEntry{{
			Task: DownloadTask{
				Kind: ManagedStrataInstallMode, TaskId: "strata-1", State: "downloading", OutDir: outDir,
			},
			strata: &strataReq,
		}}
		s.mu.Unlock()

		_, err := s.CreatePolystrataSetup(PolystrataSetupRequest{
			EngineOnly: true, PrebuiltSource: source, PrebuiltSHA256: shaA,
		})
		assertConflictReason(t, err, "polystrata_setup_active")

		_, err = s.CreatePolystrataModelAcquire(PolystrataModelRequest{
			Family: "qwen", Model: "4b", Installation: filepath.Join(t.TempDir(), "installation.json"),
		})
		assertConflictReason(t, err, "polystrata_setup_active")

		_, err = s.CreatePolystrataModelAcquire(PolystrataModelRequest{
			Family: "qwen", Model: "4b", Backend: "metal",
		})
		assertConflictReason(t, err, "polystrata_setup_active")

		reused, err := s.CreateStrataSetup(strataReq, nil)
		if err != nil || reused.TaskId != "strata-1" {
			t.Fatalf("expected same strata request reused, got task=%+v err=%+v", reused, err)
		}
	})

	for _, kind := range []string{"polystrata", "polystrata_model"} {
		t.Run(kind+"_blocks_strata", func(t *testing.T) {
			s := newNoCLIW3aService(t, t.TempDir())
			s.mu.Lock()
			s.downloads = []*downloadEntry{{
				Task: DownloadTask{Kind: kind, TaskId: "poly-1", State: "downloading"},
			}}
			s.mu.Unlock()

			_, err := s.CreateStrataSetup(StrataSetupRequest{
				TerminalURL: source, TerminalSHA256: shaB, FeedURL: source,
			}, nil)
			assertConflictReason(t, err, "polystrata_setup_active")
		})
	}
}
