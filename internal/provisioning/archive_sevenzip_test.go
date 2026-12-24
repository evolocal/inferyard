package provisioning

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

const (
	// Valid 7z containing:
	//   ninfer-windows-x64/ninfer-serve.exe
	//   ninfer-windows-x64/BUILD-INFO.json ({"version":"2026-12-24.4","cuda":"12.9"})
	//   ninfer-windows-x64/backends/cuda12/ninfer-runtime.dll
	testValidNInferSevenZipB64 = "N3q8ryccAATl46cACQEAAAAAAAAWAAAAAAAAAN0OkngBAEBNWi1GQUtFLU5JTkZFUnsidmVyc2lvbiI6IjIwMjYtMTItMjQuNCIsImN1ZGEiOiIxMi45In1ETEwtUEFZTE9BRADgAV8AvF0AAIEzB64P0jOAPUC7lGQcfutiY/a5l5Iq2joRdzMw0MU1WUuG6nZDtMHsEjN6DtOLC71HWpwNnxDxRTVi7sotSJZP1b1W95BIUs1tKbTS0viL3ug1XBs3dVGFHRIeNIxIuZEEtQysCMpYZPUFLvQkHendIybFU0/L4KVH8QJClIsKxHjT8YB9KlxfWXrVtfMUZ3BPl8u+/XK5kVdro01GV32VYdDMI1ai8guGtj0U04wH+lkw8mzAcdQAAAAAFwZFAQmAxAAHCwEAASEhARgMgWAAAA=="
	// 7z containing ninfer-serve.exe plus reserved engine-prepare.json.
	testReservedSevenZipB64 = "N3q8ryccAASTvd8xkwAAAAAAAAAWAAAAAAAAAJzkOlIBAAhNWi1GQUtFe30A4ACiAH5dAACBMweuD86xsaEJCpAPXnG54Cm1ZB28oOI/wxj5f8WOmS+QzParXwrCaNJJG1rP2GZbKLmG7BBwUpp/XfS0wuI4a2n2+fhYNViSqtQD7zYrjhpKP1MEmgOkkW+nBzCUBUf10sMq5kWvICyMyxeOammRvOoZgsIgov1kVHCaAAAXBg0BCYCGAAcLAQABISEBGAyAowAA"
)

func decodeTest7z(t *testing.T, b64 string) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode test 7z fixture: %v", err)
	}
	return raw
}

func TestPrepareEngineSevenZipSingleVolumeAndBuildInfoVersion(t *testing.T) {
	payload := decodeTest7z(t, testValidNInferSevenZipB64)
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		return httpResp(r, http.StatusOK, string(payload), map[string]string{"Content-Length": fmt.Sprint(len(payload))}), nil
	})

	outDir := filepath.Join(t.TempDir(), "ninfer-out")
	res, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source:         "https://dl.example/ninfer-windows-x64-cuda12.9-testfixture.7z.001",
		OutDir:         outDir,
		ExpectedSHA256: sha256Hex(payload),
		Client:         hc,
	})
	if err != nil {
		t.Fatalf("PrepareEngine(.7z.001) failed: %v", err)
	}
	outReal, err := filepath.EvalSymlinks(outDir)
	if err != nil {
		t.Fatalf("eval symlinks: %v", err)
	}
	wantEngine := filepath.Join(outReal, "ninfer-windows-x64", "ninfer-serve.exe")
	if got := strVal(res, "engine"); got != wantEngine {
		t.Fatalf("engine = %q, want %q", got, wantEngine)
	}
	if _, err := os.Stat(filepath.Join(outDir, "ninfer-windows-x64", "backends", "cuda12", "ninfer-runtime.dll")); err != nil {
		t.Fatalf("expected bundled runtime DLL: %v", err)
	}
	inst := ReadManagedEngineReceipt(outDir)
	if inst == nil || trimVal(inst, "family") != "ninfer" || trimVal(inst, "version") != "2026-12-24.4" {
		t.Fatalf("unexpected managed engine receipt: %#v", inst)
	}
	if _, err := os.Stat(filepath.Join(outDir, "installation.json")); err != nil {
		t.Fatalf("expected installation.json: %v", err)
	}
}

func TestExtractSevenZipRejectsReservedAndCorruptArchives(t *testing.T) {
	tmp := t.TempDir()
	reservedPath := filepath.Join(tmp, "reserved.7z")
	if err := os.WriteFile(reservedPath, decodeTest7z(t, testReservedSevenZipB64), 0o600); err != nil {
		t.Fatalf("write reserved.7z: %v", err)
	}
	err := extractArchive(context.Background(), reservedPath, filepath.Join(tmp, "out-reserved"), "sevenzip", archiveExtractOpts{
		isReserved: func(s string) bool { return engineReservedBasenames[foldCase(filepath.Base(s))] },
	})
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Reason != "unsafe_archive_entry" {
		t.Fatalf("reserved 7z error = %v, want unsafe_archive_entry", err)
	}

	corruptPath := filepath.Join(tmp, "corrupt.7z.001")
	if err := os.WriteFile(corruptPath, []byte("not-a-valid-7z-archive"), 0o600); err != nil {
		t.Fatalf("write corrupt.7z.001: %v", err)
	}
	err = extractArchive(context.Background(), corruptPath, filepath.Join(tmp, "out-corrupt"), "sevenzip", archiveExtractOpts{})
	if !errors.As(err, &prep) || prep.Reason != "engine_unpack_failed" {
		t.Fatalf("corrupt 7z error = %v, want engine_unpack_failed", err)
	}
}

func TestPrepareEngineSevenZipRejectsMemberCRCMismatch(t *testing.T) {
	raw := decodeTest7z(t, testValidNInferSevenZipB64)
	off := bytes.Index(raw, []byte("MZ-FAKE-NINFER"))
	if off < 0 {
		t.Fatal("missing fixture payload")
	}
	raw[off] ^= 1
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		return httpResp(r, http.StatusOK, string(raw), map[string]string{"Content-Length": fmt.Sprint(len(raw))}), nil
	})
	outDir := filepath.Join(t.TempDir(), "ninfer-corrupt")
	_, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source: "https://dl.example/ninfer-windows-x64-cuda12.9-corrupt.7z.001",
		OutDir: outDir,
		Client: hc,
	})
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Reason != "engine_unpack_failed" {
		t.Fatalf("PrepareEngine(corrupt member CRC) error = %v, want engine_unpack_failed", err)
	}
	if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected corrupt 7z not to be published, statErr=%v", statErr)
	}
}
