package pages

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func TestCompactDisplayPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		t.Fatalf("resolve home dir: %v", err)
	}
	home = strings.TrimRight(filepath.ToSlash(home), "/")

	cases := []struct {
		name string
		raw  string
		tail int
		want string
	}{
		{
			name: "empty",
			raw:  "   ",
			tail: 2,
			want: "",
		},
		{
			name: "short_tmp_preserved",
			raw:  "/tmp/run-001",
			tail: 2,
			want: "/tmp/run-001",
		},
		{
			name: "short_tilde_config_preserved",
			raw:  "~/.codex/config.toml",
			tail: 2,
			want: "~/.codex/config.toml",
		},
		{
			name: "short_homebrew_bin_preserved",
			raw:  "/opt/homebrew/bin/mlx_lm.server",
			tail: 2,
			want: "/opt/homebrew/bin/mlx_lm.server",
		},
		{
			name: "short_local_cli_preserved",
			raw:  "/Users/dev/.local/bin/inferyard",
			tail: 2,
			want: "/Users/dev/.local/bin/inferyard",
		},
		{
			name: "home_deep_run_with_uuid_leaf",
			raw:  home + "/.lody/repos/project-evolocal-lab-48732c2d/worktrees/be731e5d/inferyard-2/.e2e/results/20261226T110353Z-2a702a0acf2d52f7c58e166cdcabefdf",
			tail: 2,
			want: "~/…/results/20261226T110353Z-2a70…abefdf",
		},
		{
			name: "deep_var_folders_report_path",
			raw:  "/var/folders/g_/abcd123456789/T/studio-ui-test-987654321/workspace/results/run-20261226-abc123",
			tail: 2,
			want: "/var/…/results/run-20261226-abc123",
		},
		{
			name: "deep_homebrew_cellar_binary",
			raw:  "/opt/homebrew/Cellar/llama.cpp/b5123/bin/llama-server",
			tail: 2,
			want: "/opt/…/bin/llama-server",
		},
		{
			name: "windows_deep_path",
			raw:  `C:\Users\alice\AppData\Local\InferYard\workspace\results\run-001`,
			tail: 2,
			want: `C:\…\results\run-001`,
		},
		{
			name: "long_gguf_leaf_preserves_extension",
			raw:  home + "/models/huggingface/Qwen3-30B-A3B-Instruct-2507-Q4_K_M.gguf",
			tail: 2,
			want: "~/…/huggingface/Qwen3-30B-A3B-Inst…_K_M.gguf",
		},
		{
			name: "short_middle_not_elided_when_savings_tiny",
			raw:  "/a/b/c/d",
			tail: 2,
			want: "/a/b/c/d",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := compactDisplayPath(tc.raw, tc.tail)
			if got != tc.want {
				t.Fatalf("compactDisplayPath(%q, %d) = %q, want %q", tc.raw, tc.tail, got, tc.want)
			}
		})
	}
}

func TestRenderCompactPathChipDisplaysShortAndCopiesFull(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("resolve home dir: %v", err)
	}
	full := filepath.ToSlash(home) + "/.lody/repos/project-evolocal-lab/worktrees/demo/results/run-20261226"
	copied := ""
	tt := ui.NewTester(func() {
		renderCompactPathChip("test-path-chip", "Run Directory", full, 2, func() {
			copied = full
		})
	}, 800, 120)
	defer tt.Close()

	wantDisp := compactDisplayPath(full, 2)
	if !hasTextContaining(tt, wantDisp) {
		t.Fatalf("expected compacted path %q to be rendered", wantDisp)
	}
	if hasTextContaining(tt, full) {
		t.Fatalf("expected raw full path %q to be shortened in visible chip", full)
	}
	click(t, tt, tr("common.copy")+" Run Directory")
	if copied != full {
		t.Fatalf("copy callback copied %q, want full path %q", copied, full)
	}
}

func TestCompactedPathsExposeFullPathMetadata(t *testing.T) {
	t.Run("cli_conflict_row", func(t *testing.T) {
		raw := "/Users/dev/custom/very-deep/toolchain/bin/inferyard"
		s := readyState("settings")
		s.service = &core.Service{}
		s.cliLink.loaded = true
		s.cliLink.status = core.CLILinkStatus{
			State:      core.CLILinkConflict,
			ActivePath: raw,
			Conflicts:  []core.CLIConflictEntry{{Path: raw, CanTakeover: true}},
		}
		tt := renderThemed(func() { s.cliSettingRow() }, 900, 180)
		defer tt.Close()

		wantDisp := compactDisplayPath(raw, 2)
		if !hasTextContaining(tt, wantDisp) {
			t.Fatalf("expected compacted conflict path %q", wantDisp)
		}
		wantLabel := trf("settings.cli.status.conflict", "path", raw)
		if _, ok := tt.Find(wantLabel); !ok {
			t.Fatalf("expected full conflict path label %q", wantLabel)
		}
		if err := tt.Hover(wantLabel); err != nil {
			t.Fatalf("hover conflict path: %v", err)
		}
		settleFrames(tt)
		if !hasTextContaining(tt, raw) {
			t.Fatalf("expected full conflict path %q on hover", raw)
		}
	})

	t.Run("remote_engine_subtitle", func(t *testing.T) {
		raw := "/opt/homebrew/Cellar/llama.cpp/b5123/bin/llama-server"
		eng := core.EngineAsset{Name: "llama-server", Family: "llama-cpp", Version: "b5123", Path: raw}
		s := readyState("engines")
		st := enginesTabState{
			isRemote:       true,
			node:           core.NodeSnapshot{Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Remote A"}},
			reg:            core.Registry{Engines: []core.EngineAsset{eng}},
			pending:        &pendingAssetDelete{},
			cleanupPending: &pendingEngineCleanup{},
			expandedGroups: map[string]bool{},
		}
		tt := renderThemed(func() { s.renderInstalledEngineGroupsList(st) }, 960, 400)
		defer tt.Close()

		wantDisp := compactDisplayPath(raw, 2)
		if !hasTextContaining(tt, wantDisp) {
			t.Fatalf("expected compacted remote engine path %q", wantDisp)
		}
		wantLabel := strings.Replace(joinParts(s.engSubParts(eng, true, false, false)), wantDisp, raw, 1)
		if _, ok := tt.Find(wantLabel); !ok {
			t.Fatalf("expected full remote engine label %q", wantLabel)
		}
		if err := tt.Hover(wantLabel); err != nil {
			t.Fatalf("hover remote engine path: %v", err)
		}
		settleFrames(tt)
		if !hasTextContaining(tt, raw) {
			t.Fatalf("expected full remote engine path %q on hover", raw)
		}
	})
}
