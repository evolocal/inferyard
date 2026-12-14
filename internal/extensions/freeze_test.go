package extensions

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func TestFreezeExtensionRawPathNonOverwriteAndErrors(t *testing.T) {
	fx := writeTestConfigAndBundle(t, "http://127.0.0.1:18080", 1, "")
	bCases, _ := strictMapSlice(fx.Bundle["cases"])
	cid := asString(bCases[0]["case_id"])
	spec := map[string]any{
		"schema_version":          int64(evidence.SchemaVersion),
		"definition":              "closed_concurrency.v1",
		"case_ids":                []string{cid},
		"concurrency":             int64(1),
		"server_slots":            int64(1),
		"timeout_seconds":         5.0,
		"drain_timeout_seconds":   1.0,
		"max_wall_seconds":        30.0,
		"latency_limit_ms":        5000.0,
		"require_quality":         false,
		"max_dispatch_delay_ns":   int64(1_000_000_000),
		"max_client_cpu_fraction": 0.5,
	}
	// Preserve leading and internal whitespace in raw path without TrimSpace.
	spacedDir := filepath.Join(t.TempDir(), " spaced dir")
	specPath := filepath.Join(spacedDir, "spec.json")
	raw, _ := canonicaljson.MarshalCompact(spec)
	mustWriteFile(t, specPath, raw)
	outDir := filepath.Join(spacedDir, " out")
	res := FreezeExtension(context.Background(), FreezeOptions{
		SpecPath:   specPath,
		ConfigPath: fx.ConfigPath,
		OutDir:     outDir,
	})
	if res.ExitCode != 0 {
		t.Fatalf("spaced path freeze failed: %+v", res)
	}
	// Second freeze to existing outDir must fail without overwriting plan.json.
	resDup := FreezeExtension(context.Background(), FreezeOptions{
		SpecPath:   specPath,
		ConfigPath: fx.ConfigPath,
		OutDir:     outDir,
	})
	if resDup.ExitCode != 4 || resDup.Status != "error" {
		t.Fatalf("expected non-overwrite failure, got %+v", resDup)
	}
	// Symlink output directory rejected.
	if goruntime.GOOS != "windows" {
		realTarget := filepath.Join(t.TempDir(), "real-out")
		linkOut := filepath.Join(t.TempDir(), "link-out")
		if err := os.Symlink(realTarget, linkOut); err != nil {
			t.Fatal(err)
		}
		resLink := FreezeExtension(context.Background(), FreezeOptions{
			SpecPath: specPath, ConfigPath: fx.ConfigPath, OutDir: linkOut,
		})
		if resLink.ExitCode != 4 || resLink.Status != "error" {
			t.Fatalf("expected symlink out rejection, got %+v", resLink)
		}
	}
	// Cancelled context returns 130/interrupted.
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	resCancel := FreezeExtension(cCtx, FreezeOptions{SpecPath: specPath, ConfigPath: fx.ConfigPath, OutDir: filepath.Join(t.TempDir(), "c")})
	if resCancel.ExitCode != 130 || resCancel.Status != "interrupted" {
		t.Fatalf("expected cancelled 130, got %+v", resCancel)
	}
	// Unknown case absent from bundle rejected.
	badSpec := deepCopyMap(spec)
	badSpec["case_ids"] = []string{"nonexistent-case"}
	badPath := filepath.Join(t.TempDir(), "bad.json")
	badRaw, _ := canonicaljson.MarshalCompact(badSpec)
	mustWriteFile(t, badPath, badRaw)
	resBad := FreezeExtension(context.Background(), FreezeOptions{SpecPath: badPath, ConfigPath: fx.ConfigPath, OutDir: filepath.Join(t.TempDir(), "b")})
	if resBad.ExitCode != 4 || len(resBad.Limitations) == 0 || resBad.Limitations[0] != "extension_case_absent_from_reviewed_bundle" {
		t.Fatalf("expected absent case error, got %+v", resBad)
	}
}
