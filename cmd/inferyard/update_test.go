package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func newUpdateFixtureServer(t *testing.T, ver string, payload []byte, sumsOverride *string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var reqCount atomic.Int32
	asset := cliReleaseAssetName(ver, runtime.GOOS, runtime.GOARCH)
	digest := sha256Hex(payload)
	sums := fmt.Sprintf("%s  %s\n", digest, asset)
	if sumsOverride != nil {
		sums = *sumsOverride
	}

	var baseURL string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		switch r.URL.Path {
		case "/latest.json":
			manifest := updateManifest{
				TagName: "v" + ver,
				Name:    "v" + ver,
				HTMLURL: baseURL + "/releases/tag/v" + ver,
				Assets: []updateReleaseAsset{
					{Name: "SHA256SUMS", BrowserDownloadURL: baseURL + "/SHA256SUMS", Size: int64(len(sums))},
					{Name: asset, BrowserDownloadURL: baseURL + "/" + asset, Size: int64(len(payload))},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(manifest)
		case "/SHA256SUMS":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(sums))
		case "/" + asset:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	baseURL = "http://" + srv.Listener.Addr().String()
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &reqCount
}

func TestUpdateRefusesStudioManagedWithoutTouchingBinaryOrNetwork(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	original := []byte("original-studio-cli")
	if err := os.WriteFile(target, original, 0o755); err != nil {
		t.Fatal(err)
	}

	srv, reqCount := newUpdateFixtureServer(t, "0.0.99", []byte("new-binary"), nil)

	res, code := executeUpdate(context.Background(), updateOptions{
		ManifestURL:    srv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStudio},
		HTTPClient:     srv.Client(),
	})

	if code != exitBlocked {
		t.Fatalf("expected exitBlocked (%d), got %d (%+v)", exitBlocked, code, res)
	}
	if res.Status != "managed_by_studio" || res.ManagedBy != installOwnershipStudio || res.CanSelfUpdate {
		t.Fatalf("unexpected studio refusal result: %+v", res)
	}
	if reqCount.Load() != 0 {
		t.Fatalf("expected zero HTTP requests for studio refusal, got %d", reqCount.Load())
	}
	gotBytes, err := os.ReadFile(target)
	if err != nil || string(gotBytes) != string(original) {
		t.Fatalf("studio binary must remain untouched: err=%v bytes=%q", err, gotBytes)
	}

	// With --check, Studio-managed CLI may still report availability without modifying disk.
	checkRes, checkCode := executeUpdate(context.Background(), updateOptions{
		Check:          true,
		ManifestURL:    srv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStudio},
		HTTPClient:     srv.Client(),
	})
	if checkCode != exitOK {
		t.Fatalf("studio --check expected exitOK, got %d (%+v)", checkCode, checkRes)
	}
	if !checkRes.UpdateAvailable || checkRes.ManagedBy != installOwnershipStudio || checkRes.CanSelfUpdate || checkRes.TargetVersion != "0.0.99" {
		t.Fatalf("unexpected studio --check result: %+v", checkRes)
	}
}

func TestUpdateUpToDateAndCheckAvailable(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	if err := os.WriteFile(target, []byte("current-bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, _ := newUpdateFixtureServer(t, "0.0.60", []byte("bin-60"), nil)
	res, code := executeUpdate(context.Background(), updateOptions{
		ManifestURL:    srv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     srv.Client(),
	})
	if code != exitOK || res.Status != "up_to_date" || res.UpdateAvailable {
		t.Fatalf("expected up_to_date exit 0, got code=%d res=%+v", code, res)
	}

	srvNewer, _ := newUpdateFixtureServer(t, "0.0.61", []byte("bin-61"), nil)
	checkRes, checkCode := executeUpdate(context.Background(), updateOptions{
		Check:          true,
		ManifestURL:    srvNewer.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     srvNewer.Client(),
	})
	if checkCode != exitOK || checkRes.Status != "update_available" || !checkRes.UpdateAvailable || checkRes.TargetVersion != "0.0.61" {
		t.Fatalf("expected update_available exit 0, got code=%d res=%+v", checkCode, checkRes)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "current-bin" {
		t.Fatalf("--check must not modify target binary, got %q", got)
	}
}

func TestUpdateRejectsSHA256MismatchAndPreservesOriginal(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	original := []byte("good-existing-cli")
	if err := os.WriteFile(target, original, 0o755); err != nil {
		t.Fatal(err)
	}

	asset := cliReleaseAssetName("0.0.61", runtime.GOOS, runtime.GOARCH)
	badSums := strings.Repeat("a", 64) + "  " + asset + "\n"
	srv, _ := newUpdateFixtureServer(t, "0.0.61", []byte("corrupted-payload"), &badSums)

	res, code := executeUpdate(context.Background(), updateOptions{
		ManifestURL:    srv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     srv.Client(),
	})
	if code != exitError {
		t.Fatalf("expected exitError on checksum mismatch, got %d (%+v)", code, res)
	}
	if !strings.Contains(strings.ToLower(res.Error), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %+v", res)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(original) {
		t.Fatalf("existing binary must be preserved on checksum mismatch: err=%v got=%q", err, got)
	}
}

func TestUpdateAtomicReplacementAndExplicitDowngrade(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	if err := os.WriteFile(target, []byte("old-v0.0.60"), 0o755); err != nil {
		t.Fatal(err)
	}

	newPayload := []byte("#!/bin/sh\necho inferyard 0.0.61\n")
	srv, _ := newUpdateFixtureServer(t, "0.0.61", newPayload, nil)

	res, code := executeUpdate(context.Background(), updateOptions{
		ManifestURL:    srv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     srv.Client(),
	})
	if code != exitOK || res.Status != "updated" || res.SHA256 != sha256Hex(newPayload) {
		t.Fatalf("expected successful update, got code=%d res=%+v", code, res)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(newPayload) {
		t.Fatalf("updated binary mismatch: err=%v got=%q", err, got)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(target)
		if err != nil || st.Mode().Perm() != 0o755 {
			t.Fatalf("expected 0755 permissions, got err=%v mode=%o", err, st.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected clean dir with no leftover staging files, got %v (err=%v)", entries, err)
	}

	// Explicit --version downgrade with --download-base replaces cleanly.
	downgradePayload := []byte("#!/bin/sh\necho inferyard 0.0.59\n")
	srvDown, _ := newUpdateFixtureServer(t, "0.0.59", downgradePayload, nil)
	downRes, downCode := executeUpdate(context.Background(), updateOptions{
		TargetVersion:  "v0.0.59",
		DownloadBase:   srvDown.URL,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.61",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     srvDown.Client(),
	})
	if downCode != exitOK || downRes.Status != "updated" || downRes.TargetVersion != "0.0.59" {
		t.Fatalf("expected explicit downgrade to succeed, got code=%d res=%+v", downCode, downRes)
	}
	gotDown, _ := os.ReadFile(target)
	if string(gotDown) != string(downgradePayload) {
		t.Fatalf("downgraded binary mismatch: got %q", gotDown)
	}
}

func TestUpdateHTTPErrorAndFallback(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	if err := os.WriteFile(target, []byte("cur"), 0o755); err != nil {
		t.Fatal(err)
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer errSrv.Close()

	// Without fallback, HTTP 500 returns exitError cleanly.
	res, code := executeUpdate(context.Background(), updateOptions{
		Check:          true,
		ManifestURL:    errSrv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     errSrv.Client(),
	})
	if code != exitError || !strings.Contains(res.Error, "HTTP 500") {
		t.Fatalf("expected HTTP 500 error, got code=%d res=%+v", code, res)
	}

	// With fallback, primary failure falls back to secondary manifest.
	fbSrv, _ := newUpdateFixtureServer(t, "0.0.62", []byte("bin-62"), nil)
	resFB, codeFB := executeUpdate(context.Background(), updateOptions{
		Check:          true,
		ManifestURL:    errSrv.URL + "/latest.json",
		FallbackURL:    fbSrv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.60",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     fbSrv.Client(),
	})
	if codeFB != exitOK || resFB.TargetVersion != "0.0.62" || !resFB.UpdateAvailable {
		t.Fatalf("expected fallback manifest success, got code=%d res=%+v", codeFB, resFB)
	}
}

func TestUpdateCLISubprocessFlagsAndExecution(t *testing.T) {
	bin := buildW4cCLI(t)
	tmp := t.TempDir()
	cliPath := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	rawBin, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cliPath, rawBin, 0o755); err != nil {
		t.Fatal(err)
	}

	// Invalid --version rejected before network.
	code, _, stderr := runCLICmd(t, cliPath, nil, "update", "--version", "1.2.3-bad")
	if code != exitBlocked || !strings.Contains(stderr, "invalid --version") {
		t.Fatalf("invalid --version expected exit %d, got %d stderr=%q", exitBlocked, code, stderr)
	}

	// --check --json against local httptest server.
	srv, _ := newUpdateFixtureServer(t, "9.9.9", []byte("new-payload"), nil)
	code, stdout, stderr := runCLICmd(t, cliPath, nil, "update", "--check", "--json", "--manifest-url", srv.URL+"/latest.json")
	if code != exitOK {
		t.Fatalf("update --check failed: code=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	var out updateResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &out); err != nil {
		t.Fatalf("decode update --check JSON: %v\nstdout=%s", err, stdout)
	}
	if out.Status != "update_available" || !out.UpdateAvailable || out.TargetVersion != "9.9.9" || out.ManagedBy != installOwnershipStandalone {
		t.Fatalf("unexpected CLI update --check output: %+v", out)
	}
}
