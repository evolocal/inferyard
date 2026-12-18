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

	"inferyard/internal/embedded/zipfs"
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
		helpText := string(out)
		for _, flag := range []string{"--kv-bits", "--kv-group-size", "--quantized-kv-start", "--prefill-step-size", "--max-kv-size"} {
			if !strings.Contains(helpText, flag) {
				t.Fatalf("formal mlx_server.py --help missing %s:\n%s", flag, helpText)
			}
		}
		pyCheck := `
import importlib.util, sys
spec = importlib.util.spec_from_file_location("mb", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
t = mod.validate_tuning(kv_bits=4, kv_group_size=64, quantized_kv_start=0, prefill_step_size=1024)
assert t["kv_bits"] == 4 and t["prefill_step_size"] == 1024
t2 = mod.validate_tuning(prefill_step_size=2048, max_kv_size=4096)
assert t2["max_kv_size"] == 4096
for bad_kw, want in (
    ({"kv_bits": 3}, "invalid_kv_bits"),
    ({"kv_group_size": 64}, "kv_bits_required_for_kv_quantization_params"),
    ({"quantized_kv_start": 0}, "kv_bits_required_for_kv_quantization_params"),
    ({"kv_bits": 4, "max_kv_size": 4096}, "kv_bits_incompatible_with_max_kv_size"),
):
    try:
        mod.validate_tuning(**bad_kw)
        raise AssertionError(f"expected {want}")
    except ValueError as e:
        assert str(e) == want, f"got {e}, want {want}"

class PlainModel: pass
class CustomCacheModel:
    def make_cache(self): return []

def strict_gen(model, tokenizer, *, prompt, max_tokens, kv_bits=None): pass
active, verified = mod._resolve_tuning_support(strict_gen, PlainModel(), {"kv_bits": 4, "prefill_step_size": None})
assert active == {"kv_bits": 4} and verified == {"kv_bits": 4}
try:
    mod._resolve_tuning_support(strict_gen, PlainModel(), {"kv_bits": 4, "prefill_step_size": 1024})
    raise AssertionError("expected unsupported_mlx_tuning_param")
except ValueError as e:
    assert str(e) == "unsupported_mlx_tuning_param:prefill_step_size"

def kwargs_gen(model, tokenizer, prompt, **kwargs): pass
def explicit_step(prompt, model, *, kv_bits=None, max_kv_size=None, prefill_step_size=2048): pass
active, verified = mod._resolve_tuning_support(kwargs_gen, PlainModel(), {"kv_bits": 4})
assert active == {"kv_bits": 4} and verified == {}, f"kwargs-only must stay unverified: {verified}"
active, verified = mod._resolve_tuning_support(kwargs_gen, PlainModel(), {"kv_bits": 4, "prefill_step_size": 1024}, generate_step_fn=explicit_step)
assert active == {"kv_bits": 4, "prefill_step_size": 1024} and verified == active
try:
    mod._resolve_tuning_support(kwargs_gen, CustomCacheModel(), {"max_kv_size": 4096}, generate_step_fn=explicit_step)
    raise AssertionError("expected custom make_cache rejection for max_kv_size")
except ValueError as e:
    assert str(e) == "unsupported_mlx_tuning_param:max_kv_size"

class FakeKVCache:
    def to_quantized(self, group_size=64, bits=4): return ("quant", group_size, bits)
class FakeRotatingKVCache:
    def to_quantized(self, group_size=64, bits=4): raise NotImplementedError("RotatingKVCache Quantization NYI")
class FakeArraysCache: pass
class RotatingModel:
    def make_cache(self): return [FakeRotatingKVCache(), FakeKVCache()]
class HybridModel:
    def make_cache(self): return [FakeArraysCache(), FakeKVCache()]
class PureNonKVModel:
    def make_cache(self): return [FakeArraysCache()]
class ParamMakeCacheModel:
    def make_cache(self, batch_size): return [FakeKVCache()]

try:
    mod._resolve_tuning_support(kwargs_gen, RotatingModel(), {"kv_bits": 4, "quantized_kv_start": 0}, generate_step_fn=explicit_step)
    raise AssertionError("expected RotatingKVCache rejection for kv_bits")
except ValueError as e:
    assert str(e) == "unsupported_mlx_tuning_param:kv_bits"

active, verified = mod._resolve_tuning_support(kwargs_gen, HybridModel(), {"kv_bits": 4, "prefill_step_size": 1024}, generate_step_fn=explicit_step)
assert verified == {"kv_bits": 4, "prefill_step_size": 1024}
active, verified = mod._resolve_tuning_support(kwargs_gen, PureNonKVModel(), {"kv_bits": 4, "prefill_step_size": 1024}, generate_step_fn=explicit_step)
assert active == {"kv_bits": 4, "prefill_step_size": 1024} and verified == {"prefill_step_size": 1024}
active, verified = mod._resolve_tuning_support(kwargs_gen, ParamMakeCacheModel(), {"kv_bits": 4, "prefill_step_size": 1024}, generate_step_fn=explicit_step)
assert active == {"kv_bits": 4, "prefill_step_size": 1024} and verified == {"prefill_step_size": 1024}
`
		if outCheck, checkErr := exec.Command(py, "-B", "-c", pyCheck, mat.BackendPath).CombinedOutput(); checkErr != nil {
			t.Fatalf("mlx_backend.py tuning validation check failed: %v\n%s", checkErr, outCheck)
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

func TestAllDomainZipArchivesMatchDiskAndDeterminism(t *testing.T) {
	root := repoRoot(t)
	domainFS := map[string]fs.FS{
		"benchmarks": BenchmarksFS(),
		"models":     ModelsFS(),
		"schemas":    SchemasFS(),
		"data":       DataFS(),
	}
	specs := zipfs.DefaultArchives()
	if len(specs) != len(domainFS) {
		t.Fatalf("expected %d domain archive specs, got %d", len(domainFS), len(specs))
	}

	for _, spec := range specs {
		t.Run(spec.Name, func(t *testing.T) {
			srcRoot := spec.RootDir(root)
			relPaths, err := zipfs.ResolvePatterns(srcRoot, spec.Patterns)
			if err != nil {
				t.Fatalf("ResolvePatterns(%s): %v", spec.Name, err)
			}
			zipPath := filepath.Join(root, filepath.FromSlash(spec.OutputRel))
			rawZip, err := os.ReadFile(zipPath)
			if err != nil {
				t.Fatalf("read %s: %v", spec.OutputRel, err)
			}
			if err := zipfs.VerifyZipMatchesDisk(rawZip, srcRoot, relPaths); err != nil {
				t.Fatalf("VerifyZipMatchesDisk(%s): %v (run `go generate ./internal/embedded`)", spec.Name, err)
			}
			repacked, err := zipfs.PackFiles(srcRoot, relPaths)
			if err != nil {
				t.Fatalf("PackFiles(%s): %v", spec.Name, err)
			}
			if !bytes.Equal(rawZip, repacked) {
				t.Fatalf("%s differs from deterministic PackFiles output (run `go generate ./internal/embedded`)", spec.OutputRel)
			}
			fsys, ok := domainFS[spec.Name]
			if !ok {
				t.Fatalf("missing domain fs for %s", spec.Name)
			}
			for _, rel := range relPaths {
				got, err := fs.ReadFile(fsys, rel)
				if err != nil {
					t.Fatalf("fs.ReadFile(%s, %q): %v", spec.Name, rel, err)
				}
				want, err := os.ReadFile(filepath.Join(srcRoot, filepath.FromSlash(rel)))
				if err != nil {
					t.Fatalf("os.ReadFile(%q): %v", rel, err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s embedded %s differs from disk source", spec.Name, rel)
				}
			}
		})
	}
}
