package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(payload), asset)
	if sumsOverride != nil {
		sums = *sumsOverride
	}
	var baseURL string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		switch r.URL.Path {
		case "/latest.json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(updateManifest{
				TagName: "v" + ver, Name: "v" + ver, HTMLURL: baseURL + "/releases/tag/v" + ver,
				Assets: []updateReleaseAsset{
					{Name: "SHA256SUMS", BrowserDownloadURL: baseURL + "/SHA256SUMS", Size: int64(len(sums))},
					{Name: asset, BrowserDownloadURL: baseURL + "/" + asset, Size: int64(len(payload))},
				},
			})
		case "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/" + asset:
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

func TestUpdateOwnershipRefusalAndCheck(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	_ = os.WriteFile(target, []byte("original-studio-cli"), 0o755)
	srv, reqCount := newUpdateFixtureServer(t, "0.0.99", []byte("new-binary"), nil)

	for _, tc := range []struct {
		owner, wantStatus string
	}{
		{installOwnershipStudio, "managed_by_studio"},
		{installOwnershipDev, "managed_by_dev"},
	} {
		res, code := executeUpdate(context.Background(), updateOptions{
			ManifestURL: srv.URL + "/latest.json", CurrentVersion: "0.0.60", HTTPClient: srv.Client(),
			Info: installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: tc.owner},
		})
		if code != exitBlocked || res.Status != tc.wantStatus || res.CanSelfUpdate || reqCount.Load() != 0 {
			t.Fatalf("owner=%s expected blocked/%s with 0 requests, got code=%d res=%+v reqs=%d", tc.owner, tc.wantStatus, code, res, reqCount.Load())
		}
	}
	if raw, _ := os.ReadFile(target); string(raw) != "original-studio-cli" {
		t.Fatalf("binary modified on refusal: %q", raw)
	}
	checkRes, checkCode := executeUpdate(context.Background(), updateOptions{
		Check: true, ManifestURL: srv.URL + "/latest.json", CurrentVersion: "0.0.60", HTTPClient: srv.Client(),
		Info: installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStudio},
	})
	if checkCode != exitOK || !checkRes.UpdateAvailable || checkRes.TargetVersion != "0.0.99" || checkRes.CanSelfUpdate {
		t.Fatalf("studio --check unexpected: code=%d res=%+v", checkCode, checkRes)
	}
}

func TestUpdateAtomicReplaceDowngradeUpToDateAndSHA256Mismatch(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	_ = os.WriteFile(target, []byte("old-v0.0.60"), 0o755)
	info := installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone}

	// Up-to-date check (and prerelease newer check).
	srvSame, _ := newUpdateFixtureServer(t, "0.0.60", []byte("bin-60"), nil)
	if res, code := executeUpdate(context.Background(), updateOptions{ManifestURL: srvSame.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: srvSame.Client()}); code != exitOK || res.Status != "up_to_date" {
		t.Fatalf("expected up_to_date, got code=%d res=%+v", code, res)
	}
	if res, code := executeUpdate(context.Background(), updateOptions{Check: true, ManifestURL: srvSame.URL + "/latest.json", CurrentVersion: "0.0.60-rc.1", Info: info, HTTPClient: srvSame.Client()}); code != exitOK || !res.UpdateAvailable {
		t.Fatalf("expected prerelease to see stable 0.0.60 available, got code=%d res=%+v", code, res)
	}

	// SHA-256 mismatch preserves existing binary.
	asset := cliReleaseAssetName("0.0.61", runtime.GOOS, runtime.GOARCH)
	badSums := strings.Repeat("a", 64) + "  " + asset + "\n"
	srvBad, _ := newUpdateFixtureServer(t, "0.0.61", []byte("corrupted"), &badSums)
	if res, code := executeUpdate(context.Background(), updateOptions{ManifestURL: srvBad.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: srvBad.Client()}); code != exitError || !strings.Contains(strings.ToLower(res.Error), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got code=%d res=%+v", code, res)
	}
	if got, _ := os.ReadFile(target); string(got) != "old-v0.0.60" {
		t.Fatalf("original binary modified after SHA mismatch: %q", got)
	}

	// Atomic update + explicit --version downgrade.
	newPayload := []byte("#!/bin/sh\necho inferyard 0.0.61\n")
	srvNew, _ := newUpdateFixtureServer(t, "0.0.61", newPayload, nil)
	res, code := executeUpdate(context.Background(), updateOptions{ManifestURL: srvNew.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: srvNew.Client()})
	if code != exitOK || res.Status != "updated" || res.SHA256 != sha256Hex(newPayload) {
		t.Fatalf("expected updated, got code=%d res=%+v", code, res)
	}
	if got, _ := os.ReadFile(target); string(got) != string(newPayload) {
		t.Fatalf("updated payload mismatch: %q", got)
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 1 {
		t.Fatalf("expected no leftover staging files, got %v (err=%v)", entries, err)
	}

	downPayload := []byte("#!/bin/sh\necho inferyard 0.0.59\n")
	srvDown, _ := newUpdateFixtureServer(t, "0.0.59", downPayload, nil)
	downRes, downCode := executeUpdate(context.Background(), updateOptions{
		TargetVersion: "v0.0.59", DownloadBase: srvDown.URL, CurrentVersion: "0.0.61", Info: info, HTTPClient: srvDown.Client(),
	})
	if downCode != exitOK || downRes.Status != "updated" || downRes.TargetVersion != "0.0.59" {
		t.Fatalf("explicit downgrade failed: code=%d res=%+v", downCode, downRes)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpdateManifestAndArtifactFallbackAndRedirectSecurity(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	_ = os.WriteFile(target, []byte("cur"), 0o755)
	info := installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone}

	// Manifest fallback on HTTP 500 or draft/prerelease primary.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer errSrv.Close()
	fbSrv, _ := newUpdateFixtureServer(t, "0.0.62", []byte("bin-62"), nil)
	if res, code := executeUpdate(context.Background(), updateOptions{
		Check: true, ManifestURL: errSrv.URL + "/latest.json", FallbackURL: fbSrv.URL + "/latest.json",
		CurrentVersion: "0.0.60", Info: info, HTTPClient: fbSrv.Client(),
	}); code != exitOK || res.TargetVersion != "0.0.62" {
		t.Fatalf("manifest fallback failed: code=%d res=%+v", code, res)
	}

	// Primary asset 503 falls back cleanly to GitHub fallback asset + verifies SHA256SUMS.
	const ver = "0.0.70"
	asset := cliReleaseAssetName(ver, "linux", "amd64")
	payload := []byte("fallback-linux-bin")
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(payload), asset)
	var applied []byte
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mk := func(code int, body string) *http.Response {
			return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewBufferString(body)), Header: make(http.Header), Request: r}
		}
		switch r.URL.String() {
		case defaultUpdateManifestURL:
			b, _ := json.Marshal(updateManifest{TagName: "v" + ver, Assets: []updateReleaseAsset{
				{Name: "SHA256SUMS", BrowserDownloadURL: defaultUpdateR2DownloadBase + "/v" + ver + "/SHA256SUMS"},
				{Name: asset, BrowserDownloadURL: defaultUpdateR2DownloadBase + "/v" + ver + "/" + asset},
			}})
			return mk(200, string(b)), nil
		case defaultUpdateR2DownloadBase + "/v" + ver + "/SHA256SUMS":
			return mk(200, sums), nil
		case defaultUpdateR2DownloadBase + "/v" + ver + "/" + asset:
			return mk(503, "down"), nil
		case defaultUpdateDownloadURL + "/v" + ver + "/" + asset:
			return mk(200, string(payload)), nil
		default:
			return mk(404, "not found"), nil
		}
	})
	res, code := executeUpdate(context.Background(), updateOptions{
		GOOS: "linux", GOARCH: "amd64", CurrentVersion: "0.0.60", Info: info,
		ManifestURL: defaultUpdateManifestURL, FallbackURL: defaultUpdateFallbackURL,
		HTTPClient: &http.Client{Transport: rt},
		ApplyBinary: func(_ string, p []byte) error { applied = p; return nil },
	})
	if code != exitOK || res.Status != "updated" || string(applied) != string(payload) {
		t.Fatalf("artifact fallback failed: code=%d res=%+v", code, res)
	}

	// URL validation & untrusted redirect host rejection.
	if validateUpdateHTTPURL("http://updates.evolocal.ai/latest.json") || validateUpdateHTTPURL("https://user:pass@updates.evolocal.ai/latest.json") || !validateUpdateHTTPURL("http://127.0.0.1:8080/latest.json") {
		t.Fatal("validateUpdateHTTPURL policy mismatch")
	}
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/payload", http.StatusFound)
	}))
	defer redirSrv.Close()
	if _, code := executeUpdate(context.Background(), updateOptions{
		Check: true, ManifestURL: redirSrv.URL + "/latest.json", CurrentVersion: "0.0.60", Info: info, HTTPClient: redirSrv.Client(),
	}); code != exitError {
		t.Fatalf("expected untrusted redirect rejection, got code=%d", code)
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
	_ = os.WriteFile(cliPath, rawBin, 0o755)

	if code, _, stderr := runCLICmd(t, cliPath, nil, "update", "--version", "1.2.3-bad"); code != exitBlocked || !strings.Contains(stderr, "invalid --version") {
		t.Fatalf("invalid --version expected exit %d, got %d stderr=%q", exitBlocked, code, stderr)
	}
	srv, _ := newUpdateFixtureServer(t, "9.9.9", []byte("new-payload"), nil)
	code, stdout, stderr := runCLICmd(t, cliPath, nil, "update", "--check", "--json", "--manifest-url", srv.URL+"/latest.json")
	if code != exitOK {
		t.Fatalf("update --check failed: code=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	var out updateResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &out); err != nil || out.Status != "update_available" || out.TargetVersion != "9.9.9" {
		t.Fatalf("unexpected CLI update --check output: %+v err=%v", out, err)
	}
}
