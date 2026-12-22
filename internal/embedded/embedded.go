//go:generate go run ../../cmd/pack-embedded

package embedded

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	rootassets "inferyard"
	embeddedbenchmarks "inferyard/internal/embedded/benchmarks"
	embeddeddata "inferyard/internal/embedded/data"
	embeddedmodels "inferyard/internal/embedded/models"
	embeddedschemas "inferyard/internal/embedded/schemas"
)

const (
	mlxBackendRel    = "engine_fit/mlx_backend.py"
	mlxDiagnosticRel = "engine_fit/mlx_server.py"
	mlxFormalRel     = "local_engine/mlx_server.py"
)

// VersionOverride optionally overrides the embedded studio/VERSION at link time via:
// -ldflags "-X inferyard/internal/embedded.VersionOverride=${VERSION}".
var VersionOverride string

// ToolVersion returns the active InferYard release version (without a leading "v"),
// preferring VersionOverride when set and falling back to the embedded studio/VERSION.
func ToolVersion() string {
	if v := strings.TrimPrefix(strings.TrimSpace(VersionOverride), "v"); v != "" {
		return v
	}
	return strings.TrimPrefix(strings.TrimSpace(rootassets.StudioVersionRaw), "v")
}

// MLXMaterialized describes the extracted MLX adapter script layout on disk.
type MLXMaterialized struct {
	RootDir          string
	BackendPath      string
	DiagnosticPath   string
	FormalPath       string
	BackendSHA256    string
	DiagnosticSHA256 string
	FormalSHA256     string
	BundleSHA256     string
}

func BenchmarksFS() fs.FS       { return embeddedbenchmarks.FS() }
func ModelsFS() fs.FS           { return embeddedmodels.FS() }
func SchemasFS() fs.FS          { return embeddedschemas.FS() }
func VerifiedEnginesJSON() []byte { return rootassets.VerifiedEnginesRaw }

// DataFS returns a view rooted at the runtime data assets directory
// (engine_fit/, local_engine/, methods.json, metrics.json, community/).
func DataFS() fs.FS {
	return embeddeddata.FS()
}

// MLXScriptBytes returns the embedded bytes for both MLX adapter scripts.
func MLXScriptBytes() (diagnostic, formal []byte, err error) {
	data := DataFS()
	diagnostic, err = fs.ReadFile(data, mlxDiagnosticRel)
	if err != nil {
		return nil, nil, fmt.Errorf("read embedded diagnostic mlx script: %w", err)
	}
	formal, err = fs.ReadFile(data, mlxFormalRel)
	if err != nil {
		return nil, nil, fmt.Errorf("read embedded formal mlx script: %w", err)
	}
	return diagnostic, formal, nil
}

// MaterializeMLX atomically writes all MLX scripts under a content-addressed directory
// preserving the relative layout required by local_engine/mlx_server.py and engine_fit/mlx_server.py.
func MaterializeMLX(stateDir string) (MLXMaterialized, error) {
	if strings.TrimSpace(stateDir) == "" {
		return MLXMaterialized{}, fmt.Errorf("state directory is required")
	}
	backendBytes, err := fs.ReadFile(DataFS(), mlxBackendRel)
	if err != nil {
		return MLXMaterialized{}, fmt.Errorf("read embedded mlx backend script: %w", err)
	}
	diagBytes, formalBytes, err := MLXScriptBytes()
	if err != nil {
		return MLXMaterialized{}, err
	}
	backendSum := sha256Hex(backendBytes)
	diagSum := sha256Hex(diagBytes)
	formalSum := sha256Hex(formalBytes)
	bundleSum := sha256Hex([]byte(backendSum + ":" + diagSum + ":" + formalSum))

	rootDir := filepath.Join(stateDir, "runtime-scripts", "mlx", bundleSum)
	backendPath := filepath.Join(rootDir, "engine_fit", "mlx_backend.py")
	diagPath := filepath.Join(rootDir, "engine_fit", "mlx_server.py")
	formalPath := filepath.Join(rootDir, "local_engine", "mlx_server.py")

	if err := writeFileIfChanged(backendPath, backendBytes); err != nil {
		return MLXMaterialized{}, err
	}
	if err := writeFileIfChanged(diagPath, diagBytes); err != nil {
		return MLXMaterialized{}, err
	}
	if err := writeFileIfChanged(formalPath, formalBytes); err != nil {
		return MLXMaterialized{}, err
	}
	return MLXMaterialized{
		RootDir:          rootDir,
		BackendPath:      backendPath,
		DiagnosticPath:   diagPath,
		FormalPath:       formalPath,
		BackendSHA256:    backendSum,
		DiagnosticSHA256: diagSum,
		FormalSHA256:     formalSum,
		BundleSHA256:     bundleSum,
	}, nil
}

// RemapManagedMLXScript maps known legacy Python-package or previous Go-materialized
// MLX script paths to the current materialized paths so pre-existing candidate.toml
// files remain usable across upgrades.
func RemapManagedMLXScript(rawPath string, materialized MLXMaterialized) (string, bool) {
	norm := strings.ReplaceAll(strings.TrimSpace(rawPath), "\\", "/")
	switch {
	case strings.HasSuffix(norm, "/inferyard/data/local_engine/mlx_server.py"),
		isManagedRuntimeMLXPath(norm, "local_engine/mlx_server.py"):
		return materialized.FormalPath, true
	case strings.HasSuffix(norm, "/inferyard/data/engine_fit/mlx_server.py"),
		isManagedRuntimeMLXPath(norm, "engine_fit/mlx_server.py"):
		return materialized.DiagnosticPath, true
	default:
		return rawPath, false
	}
}

func isManagedRuntimeMLXPath(norm, suffix string) bool {
	const marker = "/runtime-scripts/mlx/"
	idx := strings.LastIndex(norm, marker)
	if idx < 0 {
		return false
	}
	rest := norm[idx+len(marker):]
	if !strings.HasSuffix(rest, "/"+suffix) {
		return false
	}
	hash := strings.TrimSuffix(rest, "/"+suffix)
	if len(hash) != 64 {
		return false
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeFileIfChanged(dst string, data []byte) error {
	if existing, err := os.ReadFile(dst); err == nil && sha256Hex(existing) == sha256Hex(data) {
		return nil
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".mlx-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
