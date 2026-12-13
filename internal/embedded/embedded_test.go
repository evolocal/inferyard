package embedded

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestEmbeddedAssetsMatchSourceDataByteForByte(t *testing.T) {
	root := repoRoot(t)
	pairs := [][2]string{
		{"engine_fit/mlx_backend.py", "internal/embedded/data/engine_fit/mlx_backend.py"},
		{"engine_fit/mlx_server.py", "internal/embedded/data/engine_fit/mlx_server.py"},
		{"local_engine/mlx_server.py", "internal/embedded/data/local_engine/mlx_server.py"},
		{"methods.json", "internal/embedded/data/methods.json"},
		{"metrics.json", "internal/embedded/data/metrics.json"},
		{"community/README.md", "internal/embedded/data/community/README.md"},
		{"community/configs/linux.example.toml", "internal/embedded/data/community/configs/linux.example.toml"},
		{"community/configs/macos.example.toml", "internal/embedded/data/community/configs/macos.example.toml"},
		{"community/configs/windows.example.toml", "internal/embedded/data/community/configs/windows.example.toml"},
	}
	for _, pair := range pairs {
		got, err := fs.ReadFile(DataFS(), pair[0])
		if err != nil {
			t.Fatalf("read embedded %s: %v", pair[0], err)
		}
		want, err := os.ReadFile(filepath.Join(root, pair[1]))
		if err != nil {
			t.Fatalf("read source %s: %v", pair[1], err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("embedded %s differs from %s", pair[0], pair[1])
		}
	}
}

func TestMaterializeMLXLayoutAndLegacyRemap(t *testing.T) {
	mat, err := MaterializeMLX(t.TempDir())
	if err != nil {
		t.Fatalf("MaterializeMLX: %v", err)
	}
	if len(mat.BackendSHA256) != 64 || len(mat.DiagnosticSHA256) != 64 || len(mat.FormalSHA256) != 64 || len(mat.BundleSHA256) != 64 {
		t.Fatalf("invalid materialized sha256 digests: %+v", mat)
	}
	// Verify relative path load by executing materialized formal script --help with Python.
	if py, err := exec.LookPath("python3"); err == nil {
		cmd := exec.Command(py, "-B", mat.FormalPath, "--help")
		out, runErr := cmd.CombinedOutput()
		if runErr != nil {
			t.Fatalf("materialized formal mlx_server.py --help failed: %v\n%s", runErr, out)
		}
		cmdDiag := exec.Command(py, "-B", mat.DiagnosticPath, "--help")
		outDiag, runDiagErr := cmdDiag.CombinedOutput()
		if runDiagErr != nil {
			t.Fatalf("materialized diagnostic mlx_server.py --help failed: %v\n%s", runDiagErr, outDiag)
		}
	}

	legacyFormal := "/Users/example/.local/share/uv/tools/inferyard/lib/python3.15/site-packages/inferyard/data/local_engine/mlx_server.py"
	if got, ok := RemapManagedMLXScript(legacyFormal, mat); !ok || got != mat.FormalPath {
		t.Errorf("legacy formal remap = (%q, %v), want (%q, true)", got, ok, mat.FormalPath)
	}
	legacyDiag := `C:\Users\dev\venv\Lib\site-packages\inferyard\data\engine_fit\mlx_server.py`
	if got, ok := RemapManagedMLXScript(legacyDiag, mat); !ok || got != mat.DiagnosticPath {
		t.Errorf("legacy diag remap = (%q, %v), want (%q, true)", got, ok, mat.DiagnosticPath)
	}
	prevGo := "/tmp/state/runtime-scripts/mlx/" + strings.Repeat("a", 64) + "/local_engine/mlx_server.py"
	if got, ok := RemapManagedMLXScript(prevGo, mat); !ok || got != mat.FormalPath {
		t.Errorf("prev Go formal remap = (%q, %v), want (%q, true)", got, ok, mat.FormalPath)
	}
	custom := "/opt/custom/my_mlx_server.py"
	if got, ok := RemapManagedMLXScript(custom, mat); ok || got != custom {
		t.Errorf("custom script must not remap: got (%q, %v)", got, ok)
	}
}

func TestToolVersionMatchesStudioVersionAndRespectsOverride(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "studio", "VERSION"))
	if err != nil {
		t.Fatalf("read studio/VERSION: %v", err)
	}
	want := strings.TrimPrefix(strings.TrimSpace(string(raw)), "v")
	if want == "" {
		t.Fatal("studio/VERSION must not be empty")
	}

	orig := VersionOverride
	t.Cleanup(func() { VersionOverride = orig })

	VersionOverride = ""
	if got := ToolVersion(); got != want {
		t.Fatalf("ToolVersion() = %q, want %q", got, want)
	}

	VersionOverride = " v9.8.7\n"
	if got := ToolVersion(); got != "9.8.7" {
		t.Fatalf("ToolVersion() with v-prefixed override = %q, want %q", got, "9.8.7")
	}

	VersionOverride = " 1.2.3 "
	if got := ToolVersion(); got != "1.2.3" {
		t.Fatalf("ToolVersion() with trimmed override = %q, want %q", got, "1.2.3")
	}
}
