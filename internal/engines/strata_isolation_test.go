package engines

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPolystrataDefaultDataDirDoesNotStealStrataData(t *testing.T) {
	tmp := t.TempDir()
	strataData := filepath.Join(tmp, "Strata-data")
	strataRoot := filepath.Join(tmp, "strata-v0.2.46")
	polyRoot := filepath.Join(tmp, "PolyStrata")
	for _, dir := range []string{strataData, strataRoot, polyRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	wantStrataData, _ := safeResolve(strataData)
	if got := strataFlavorOfficial.defaultDataDir(strataRoot); got != wantStrataData {
		t.Fatalf("strata defaultDataDir = %q, want %q", got, wantStrataData)
	}
	if got := strataFlavorPoly.defaultDataDir(polyRoot); got != "" {
		t.Fatalf("polystrata defaultDataDir stole official Strata data dir: got %q, want empty", got)
	}
	polyData := filepath.Join(tmp, "PolyStrata-data")
	if err := os.MkdirAll(polyData, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", polyData, err)
	}
	wantPolyData, _ := safeResolve(polyData)
	if got := strataFlavorPoly.defaultDataDir(polyRoot); got != wantPolyData {
		t.Fatalf("polystrata defaultDataDir with PolyStrata-data = %q, want %q", got, wantPolyData)
	}
}
