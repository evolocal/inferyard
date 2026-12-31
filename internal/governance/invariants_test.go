package governance

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/contracts/schemas"
)

const maxSourceFileLines = 500

func countLines(raw []byte) int {
	if len(raw) == 0 {
		return 0
	}
	n := bytes.Count(raw, []byte("\n"))
	if raw[len(raw)-1] != '\n' {
		n++
	}
	return n
}

func TestSourceFileLineBudgetRatchet(t *testing.T) {
	root := repoRoot(t)
	baselinePath := filepath.Join(root, "internal", "governance", "file_size_baseline.json")
	rawBaseline, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("read file_size_baseline.json: %v", err)
	}
	var baseline map[string]int
	if err := json.Unmarshal(rawBaseline, &baseline); err != nil {
		t.Fatalf("parse file_size_baseline.json: %v", err)
	}

	seen := make(map[string]int)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			name := d.Name()
			if relSlash == "studio/build" || relSlash == "studio/dist" || name == ".git" || name == "__pycache__" || name == ".venv" || name == "node_modules" || name == ".inferyard-dev" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(relSlash, ".go") && !strings.HasSuffix(relSlash, ".py") && !strings.HasSuffix(relSlash, ".swift") {
			return nil
		}
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		seen[relSlash] = countLines(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}

	for rel, lines := range seen {
		limit, inBaseline := baseline[rel]
		if inBaseline {
			if lines > limit {
				t.Errorf("ratchet regression: %s has %d lines, exceeds baseline %d", rel, lines, limit)
			}
			if lines <= maxSourceFileLines {
				t.Errorf("ratchet ready to tighten: %s is now %d lines (<= %d); remove it from file_size_baseline.json", rel, lines, maxSourceFileLines)
			}
		} else if lines > maxSourceFileLines {
			t.Errorf("file size cap exceeded: %s has %d lines (> %d)", rel, lines, maxSourceFileLines)
		}
	}

	for rel := range baseline {
		if _, exists := seen[rel]; !exists {
			t.Errorf("stale entry in file_size_baseline.json: %s does not exist", rel)
		}
	}
}

func TestSchemaParityAndNoHardcodedCountDrift(t *testing.T) {
	root := repoRoot(t)
	schemasDir := filepath.Join(root, "schemas")
	issues, err := schemas.CheckParity(schemasDir)
	if err != nil {
		t.Fatalf("schemas.CheckParity failed: %v", err)
	}
	if len(issues) > 0 {
		t.Fatalf("schema parity issues: %v", issues)
	}

	entries, err := os.ReadDir(schemasDir)
	if err != nil {
		t.Fatalf("read schemas dir: %v", err)
	}
	var diskNames []string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".schema.json") {
			diskNames = append(diskNames, strings.TrimSuffix(ent.Name(), ".schema.json"))
		}
	}
	slices.Sort(diskNames)
	exported := slices.Clone(schemas.ExportedSchemas)
	slices.Sort(exported)
	if !slices.Equal(diskNames, exported) {
		t.Fatalf("schema inventory mismatch:\n  disk:     %v\n  exported: %v", diskNames, exported)
	}
}

func TestCLIOfflineMetadataInvariant(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	binName := "inferyard"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmp, binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/inferyard")
	buildCmd.Dir = root
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build ./cmd/inferyard failed: %v\n%s", err, out)
	}

	offlineEnv := append(os.Environ(),
		"HOME="+tmp,
		"HTTP_PROXY=http://127.0.0.1:1",
		"HTTPS_PROXY=http://127.0.0.1:1",
		"ALL_PROXY=http://127.0.0.1:1",
		"NO_PROXY=",
		"INFERYARD_SUPABASE_URL=http://127.0.0.1:1",
		"INFERYARD_CATALOG_URL=http://127.0.0.1:1",
	)

	runCLI := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Dir = tmp
		cmd.Env = offlineEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inferyard %v failed offline: %v\n%s", args, err, out)
		}
		return string(out)
	}

	if helpOut := runCLI("--help"); !strings.Contains(helpOut, "inferyard") {
		t.Errorf("--help output missing CLI name: %q", helpOut)
	}
	if verOut := runCLI("--version"); !strings.Contains(strings.ToLower(verOut), "inferyard") {
		t.Errorf("--version output missing CLI name: %q", verOut)
	}
	var versionsDoc map[string]any
	if err := json.Unmarshal([]byte(runCLI("--versions")), &versionsDoc); err != nil || versionsDoc["tool_version"] == nil {
		t.Errorf("--versions returned invalid JSON payload: err=%v doc=%v", err, versionsDoc)
	}
	var schemaDoc map[string]any
	if err := json.Unmarshal([]byte(runCLI("--schema", "studio_report")), &schemaDoc); err != nil || schemaDoc["$schema"] == nil {
		t.Errorf("--schema studio_report returned invalid JSON Schema: err=%v", err)
	}
}


func TestRepositoryHygieneNoTrackedBinariesOrOversizedFiles(t *testing.T) {
	root := repoRoot(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		py, err = exec.LookPath("python")
	}
	if err != nil {
		t.Skip("python interpreter not found in PATH")
	}
	cmd := exec.Command(py, filepath.Join(root, "tools", "check_repo_hygiene.py"), "--tracked", "--repo-root", root)
	cmd.Dir = root
	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		t.Fatalf("repository hygiene check failed: %v\n%s", runErr, out)
	}
}
