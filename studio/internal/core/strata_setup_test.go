package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/provisioning"
)

func assertConflictReason(t *testing.T, err *ApiError, wantReason string) {
	t.Helper()
	if err == nil || err.Code != "conflict" || err.Details["reason"] != wantReason {
		t.Fatalf("got err=%+v, want conflict/%s", err, wantReason)
	}
}

// TestStrataPolystrataMutualExclusion verifies that same-engine setup locks
// remain mutually exclusive while Strata and PolyStrata setups run independently.
func TestStrataPolystrataMutualExclusion(t *testing.T) {
	const source = "https://example.org/runtime.zip"
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)
	shaC := strings.Repeat("c", 64)

	t.Run("strata_does_not_block_polystrata_but_blocks_different_strata", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		t.Cleanup(SetTestPreparePolystrata(func(ctx context.Context, _ provisioning.PolystrataPrepareOptions) (map[string]any, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, context.Canceled
		}))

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

		// Different Strata request still conflicts with active Strata setup.
		_, err := s.CreateStrataSetup(StrataSetupRequest{
			TerminalURL: source, TerminalSHA256: shaC, FeedURL: source, OutName: "strata-other",
		}, nil)
		assertConflictReason(t, err, "strata_setup_active")

		// Identical Strata request reuses existing task.
		reused, err := s.CreateStrataSetup(strataReq, nil)
		if err != nil || reused.TaskId != "strata-1" {
			t.Fatalf("expected same strata request reused, got task=%+v err=%+v", reused, err)
		}

		// Independent PolyStrata setup is NOT blocked by active Strata setup.
		polyTask, err := s.CreatePolystrataSetup(PolystrataSetupRequest{
			EngineOnly: true, PrebuiltSource: source, PrebuiltSHA256: shaA,
		})
		if err != nil {
			t.Fatalf("expected polystrata setup to proceed independently of strata, got err=%+v", err)
		}
		if polyTask.TaskId == "" || polyTask.Kind != "polystrata" {
			t.Fatalf("unexpected polystrata task: %+v", polyTask)
		}
	})

	for _, kind := range []string{"polystrata", "polystrata_model"} {
		t.Run(kind+"_does_not_block_strata", func(t *testing.T) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			t.Cleanup(SetTestPrepareStrata(func(ctx context.Context, _ provisioning.StrataPrepareOptions) (map[string]any, error) {
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil, context.Canceled
			}))

			s := newNoCLIW3aService(t, t.TempDir())
			s.mu.Lock()
			s.downloads = []*downloadEntry{{
				Task: DownloadTask{Kind: kind, TaskId: "poly-1", State: "downloading"},
			}}
			s.mu.Unlock()

			strataTask, err := s.CreateStrataSetup(StrataSetupRequest{
				TerminalURL: source, TerminalSHA256: shaB, FeedURL: source,
			}, nil)
			if err != nil {
				t.Fatalf("expected strata setup to proceed independently of %s, got err=%+v", kind, err)
			}
			if strataTask.TaskId == "" || strataTask.Kind != ManagedStrataInstallMode {
				t.Fatalf("unexpected strata task: %+v", strataTask)
			}
		})
	}
}
