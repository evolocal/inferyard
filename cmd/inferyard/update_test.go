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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpdateResolvePlanDefaultsAndSynthesis(t *testing.T) {
	const ver = "0.0.70"
	asset := cliReleaseAssetName(ver, "linux", "amd64")

	// 1. Explicit TargetVersion defaults to R2 primary + GitHub fallback.
	plan, err := resolveUpdatePlan(context.Background(), http.DefaultClient, updateOptions{
		TargetVersion: "v" + ver,
		GOOS:          "linux",
		GOARCH:        "amd64",
	})
	if err != nil {
		t.Fatalf("resolveUpdatePlan explicit version failed: %v", err)
	}
	wantPrimaryBase := defaultUpdateR2DownloadBase + "/v" + ver
	wantFallbackBase := defaultUpdateDownloadURL + "/v" + ver
	if plan.AssetURL != wantPrimaryBase+"/"+asset || plan.ChecksumsURL != wantPrimaryBase+"/SHA256SUMS" {
		t.Fatalf("unexpected R2 primary URLs: %+v", plan)
	}
	if plan.FallbackAssetURL != wantFallbackBase+"/"+asset || plan.FallbackChecksumsURL != wantFallbackBase+"/SHA256SUMS" {
		t.Fatalf("unexpected GitHub fallback URLs: %+v", plan)
	}

	// 2. Explicit TargetVersion with DownloadBase disables fallback.
	planOverride, err := resolveUpdatePlan(context.Background(), http.DefaultClient, updateOptions{
		TargetVersion: ver,
		DownloadBase:  "https://mirror.example.com/v" + ver + "/",
		GOOS:          "linux",
		GOARCH:        "amd64",
	})
	if err != nil {
		t.Fatalf("resolveUpdatePlan override failed: %v", err)
	}
	if planOverride.AssetURL != "https://mirror.example.com/v"+ver+"/"+asset ||
		planOverride.ChecksumsURL != "https://mirror.example.com/v"+ver+"/SHA256SUMS" ||
		planOverride.FallbackAssetURL != "" || planOverride.FallbackChecksumsURL != "" {
		t.Fatalf("DownloadBase must disable fallback: %+v", planOverride)
	}

	// 3. Default manifest omitting fallback_download_url synthesizes official GitHub fallback when primary is R2.
	manifestR2 := updateManifest{
		TagName: "v" + ver,
		Assets: []updateReleaseAsset{
			{Name: "SHA256SUMS", BrowserDownloadURL: wantPrimaryBase + "/SHA256SUMS"},
			{Name: asset, BrowserDownloadURL: wantPrimaryBase + "/" + asset},
		},
	}
	manifestR2Bytes, _ := json.Marshal(manifestR2)
	r2Client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != defaultUpdateManifestURL {
			return nil, fmt.Errorf("unexpected URL %s", r.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(manifestR2Bytes)),
		}, nil
	})}
	planSynth, err := resolveUpdatePlan(context.Background(), r2Client, updateOptions{
		ManifestURL: defaultUpdateManifestURL,
		FallbackURL: defaultUpdateFallbackURL,
		GOOS:        "linux",
		GOARCH:      "amd64",
	})
	if err != nil {
		t.Fatalf("resolveUpdatePlan default manifest failed: %v", err)
	}
	if planSynth.FallbackAssetURL != wantFallbackBase+"/"+asset || planSynth.FallbackChecksumsURL != wantFallbackBase+"/SHA256SUMS" {
		t.Fatalf("expected synthesized GitHub fallbacks, got %+v", planSynth)
	}

	// 4. When default manifest already points at GitHub URLs (e.g., fell back to GitHub API), fallback URLs stay empty.
	manifestGH := updateManifest{
		TagName: "v" + ver,
		Assets: []updateReleaseAsset{
			{Name: "SHA256SUMS", BrowserDownloadURL: wantFallbackBase + "/SHA256SUMS"},
			{Name: asset, BrowserDownloadURL: wantFallbackBase + "/" + asset},
		},
	}
	manifestGHBytes, _ := json.Marshal(manifestGH)
	ghClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(manifestGHBytes)),
		}, nil
	})}
	planNoDup, err := resolveUpdatePlan(context.Background(), ghClient, updateOptions{
		ManifestURL: defaultUpdateManifestURL,
		FallbackURL: defaultUpdateFallbackURL,
		GOOS:        "linux",
		GOARCH:      "amd64",
	})
	if err != nil {
		t.Fatalf("resolveUpdatePlan github manifest failed: %v", err)
	}
	if planNoDup.FallbackAssetURL != "" || planNoDup.FallbackChecksumsURL != "" {
		t.Fatalf("duplicate GitHub fallback should be omitted: %+v", planNoDup)
	}

	// 5. Custom manifest URL without fallback_download_url does NOT synthesize official GitHub fallback,
	// while explicit fallback_download_url is restricted to trusted/configured hosts.
	customManifest := updateManifest{
		TagName: "v" + ver,
		Assets: []updateReleaseAsset{
			{Name: "SHA256SUMS", BrowserDownloadURL: "https://custom.example/SHA256SUMS", FallbackDownloadURL: "ftp://bad.example/SHA256SUMS"},
			{Name: asset, BrowserDownloadURL: "https://custom.example/" + asset, FallbackDownloadURL: "https://custom.example/backup/" + asset},
		},
	}
	customBytes, _ := json.Marshal(customManifest)
	customClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(customBytes)),
		}, nil
	})}
	planCustom, err := resolveUpdatePlan(context.Background(), customClient, updateOptions{
		ManifestURL: "https://custom.example/latest.json",
		GOOS:        "linux",
		GOARCH:      "amd64",
	})
	if err != nil {
		t.Fatalf("resolveUpdatePlan custom manifest failed: %v", err)
	}
	if planCustom.FallbackChecksumsURL != "" || planCustom.FallbackAssetURL != "https://custom.example/backup/"+asset {
		t.Fatalf("unexpected custom manifest fallbacks: %+v", planCustom)
	}

	// Untrusted third-party fallback host is rejected even for custom manifests.
	untrustedManifest := updateManifest{
		TagName: "v" + ver,
		Assets: []updateReleaseAsset{
			{Name: "SHA256SUMS", BrowserDownloadURL: "https://custom.example/SHA256SUMS"},
			{Name: asset, BrowserDownloadURL: "https://custom.example/" + asset, FallbackDownloadURL: "https://evil.example/" + asset},
		},
	}
	untrustedBytes, _ := json.Marshal(untrustedManifest)
	untrustedClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(untrustedBytes)),
		}, nil
	})}
	planUntrusted, err := resolveUpdatePlan(context.Background(), untrustedClient, updateOptions{
		ManifestURL: "https://custom.example/latest.json",
		GOOS:        "linux",
		GOARCH:      "amd64",
	})
	if err != nil {
		t.Fatalf("resolveUpdatePlan untrusted fallback failed: %v", err)
	}
	if planUntrusted.FallbackAssetURL != "" {
		t.Fatalf("expected untrusted fallback host rejected, got %+v", planUntrusted)
	}

	// 6. Manifest resolution with explicit DownloadBase uses only DownloadBase and clears fallbacks.
	planCustomOverride, err := resolveUpdatePlan(context.Background(), customClient, updateOptions{
		ManifestURL:  "https://custom.example/latest.json",
		DownloadBase: "https://override.example/bin/",
		GOOS:         "linux",
		GOARCH:       "amd64",
	})
	if err != nil {
		t.Fatalf("resolveUpdatePlan manifest with DownloadBase failed: %v", err)
	}
	if planCustomOverride.AssetURL != "https://override.example/bin/"+asset ||
		planCustomOverride.ChecksumsURL != "https://override.example/bin/SHA256SUMS" ||
		planCustomOverride.FallbackAssetURL != "" || planCustomOverride.FallbackChecksumsURL != "" {
		t.Fatalf("manifest + DownloadBase must disable fallback: %+v", planCustomOverride)
	}
}

func TestUpdateR2PrimarySuccessSkipsFallback(t *testing.T) {
	const ver = "0.0.71"
	asset := cliReleaseAssetName(ver, runtime.GOOS, runtime.GOARCH)
	payload := []byte("#!/bin/sh\necho r2-primary\n")
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(payload), asset)

	var fbReqs atomic.Int32
	fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fbReqs.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer fbSrv.Close()

	var r2URL string
	r2Srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			manifest := updateManifest{
				TagName: "v" + ver,
				Assets: []updateReleaseAsset{
					{
						Name:                "SHA256SUMS",
						BrowserDownloadURL:  r2URL + "/releases/v" + ver + "/SHA256SUMS",
						FallbackDownloadURL: fbSrv.URL + "/releases/download/v" + ver + "/SHA256SUMS",
					},
					{
						Name:                asset,
						BrowserDownloadURL:  r2URL + "/releases/v" + ver + "/" + asset,
						FallbackDownloadURL: fbSrv.URL + "/releases/download/v" + ver + "/" + asset,
					},
				},
			}
			_ = json.NewEncoder(w).Encode(manifest)
		case "/releases/v" + ver + "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/releases/v" + ver + "/" + asset:
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	r2URL = "http://" + r2Srv.Listener.Addr().String()
	r2Srv.Start()
	defer r2Srv.Close()

	// Manifest-based R2 primary update.
	tmp := t.TempDir()
	target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, code := executeUpdate(context.Background(), updateOptions{
		ManifestURL:    r2Srv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.0.70",
		Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:     r2Srv.Client(),
	})
	if code != exitOK || res.Status != "updated" || res.SHA256 != sha256Hex(payload) {
		t.Fatalf("expected R2 primary update success, got code=%d res=%+v", code, res)
	}
	if fbReqs.Load() != 0 {
		t.Fatalf("expected zero fallback requests when R2 succeeds, got %d", fbReqs.Load())
	}
	got, _ := os.ReadFile(target)
	if string(got) != string(payload) {
		t.Fatalf("unexpected binary payload: %q", got)
	}

	// Explicit --version R2 primary update.
	if err := os.WriteFile(target, []byte("old-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	res2, code2 := executeUpdate(context.Background(), updateOptions{
		TargetVersion:        ver,
		primaryDownloadBase:  r2Srv.URL + "/releases",
		fallbackDownloadBase: fbSrv.URL + "/releases/download",
		GOOS:                 runtime.GOOS,
		GOARCH:               runtime.GOARCH,
		CurrentVersion:       "0.0.70",
		Info:                 installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
		HTTPClient:           r2Srv.Client(),
	})
	if code2 != exitOK || res2.Status != "updated" {
		t.Fatalf("expected explicit-version R2 primary success, got code=%d res=%+v", code2, res2)
	}
	if fbReqs.Load() != 0 {
		t.Fatalf("expected zero fallback requests on explicit-version R2 success, got %d", fbReqs.Load())
	}
}

func TestUpdateArtifactFallbackFromR2ToGitHub(t *testing.T) {
	const ver = "0.0.72"
	asset := cliReleaseAssetName(ver, runtime.GOOS, runtime.GOARCH)
	goodPayload := []byte("#!/bin/sh\necho github-fallback-good\n")
	goodSums := fmt.Sprintf("%s  %s\n", sha256Hex(goodPayload), asset)
	staleSums := fmt.Sprintf("%s  %s\n", strings.Repeat("b", 64), asset)

	cases := []struct {
		name              string
		r2SumsStatus      int
		r2SumsBody        string
		r2BinStatus       int
		r2BinBody         []byte
		explicitVersion   bool
		useDownloadBase   bool
		cancelContext     bool
		wantCode          int
		wantFBReqsAtLeast int32
		wantFBReqsExact   *int32
	}{
		{
			name:              "r2_checksums_404_falls_back_to_github",
			r2SumsStatus:      http.StatusNotFound,
			r2BinStatus:       http.StatusNotFound,
			wantCode:          exitOK,
			wantFBReqsAtLeast: 2,
		},
		{
			name:              "r2_binary_500_falls_back_to_github",
			r2SumsStatus:      http.StatusOK,
			r2SumsBody:        goodSums,
			r2BinStatus:       http.StatusInternalServerError,
			wantCode:          exitOK,
			wantFBReqsAtLeast: 1,
		},
		{
			name:              "r2_corrupt_binary_checksum_mismatch_falls_back",
			r2SumsStatus:      http.StatusOK,
			r2SumsBody:        goodSums,
			r2BinStatus:       http.StatusOK,
			r2BinBody:         []byte("corrupted-r2-bytes"),
			wantCode:          exitOK,
			wantFBReqsAtLeast: 1,
		},
		{
			name:              "r2_stale_checksums_refetches_github_checksums_and_verifies",
			r2SumsStatus:      http.StatusOK,
			r2SumsBody:        staleSums,
			r2BinStatus:       http.StatusOK,
			r2BinBody:         goodPayload,
			wantCode:          exitOK,
			wantFBReqsAtLeast: 2,
		},
		{
			name:              "explicit_version_r2_404_falls_back_to_github",
			r2SumsStatus:      http.StatusNotFound,
			r2BinStatus:       http.StatusNotFound,
			explicitVersion:   true,
			wantCode:          exitOK,
			wantFBReqsAtLeast: 2,
		},
		{
			name:            "explicit_download_base_does_not_fallback",
			r2SumsStatus:    http.StatusNotFound,
			r2BinStatus:     http.StatusNotFound,
			explicitVersion: true,
			useDownloadBase: true,
			wantCode:        exitError,
			wantFBReqsExact: new(int32),
		},
		{
			name:            "canceled_context_does_not_fallback",
			r2SumsStatus:    http.StatusNotFound,
			r2BinStatus:     http.StatusNotFound,
			explicitVersion: true,
			cancelContext:   true,
			wantCode:        exitError,
			wantFBReqsExact: new(int32),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fbReqs atomic.Int32
			ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fbReqs.Add(1)
				switch r.URL.Path {
				case "/releases/download/v" + ver + "/SHA256SUMS":
					_, _ = w.Write([]byte(goodSums))
				case "/releases/download/v" + ver + "/" + asset:
					_, _ = w.Write(goodPayload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ghSrv.Close()

			var r2URL string
			r2Srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/latest.json":
					manifest := updateManifest{
						TagName: "v" + ver,
						Assets: []updateReleaseAsset{
							{
								Name:                "SHA256SUMS",
								BrowserDownloadURL:  r2URL + "/releases/v" + ver + "/SHA256SUMS",
								FallbackDownloadURL: ghSrv.URL + "/releases/download/v" + ver + "/SHA256SUMS",
							},
							{
								Name:                asset,
								BrowserDownloadURL:  r2URL + "/releases/v" + ver + "/" + asset,
								FallbackDownloadURL: ghSrv.URL + "/releases/download/v" + ver + "/" + asset,
							},
						},
					}
					_ = json.NewEncoder(w).Encode(manifest)
				case "/releases/v" + ver + "/SHA256SUMS":
					w.WriteHeader(tc.r2SumsStatus)
					if tc.r2SumsStatus == http.StatusOK {
						_, _ = w.Write([]byte(tc.r2SumsBody))
					}
				case "/releases/v" + ver + "/" + asset:
					w.WriteHeader(tc.r2BinStatus)
					if tc.r2BinStatus == http.StatusOK {
						_, _ = w.Write(tc.r2BinBody)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			r2URL = "http://" + r2Srv.Listener.Addr().String()
			r2Srv.Start()
			defer r2Srv.Close()

			tmp := t.TempDir()
			target := filepath.Join(tmp, cliBinaryNameForOS(runtime.GOOS))
			original := []byte("original-cli")
			if err := os.WriteFile(target, original, 0o755); err != nil {
				t.Fatal(err)
			}

			ctx := context.Background()
			if tc.cancelContext {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			opts := updateOptions{
				GOOS:           runtime.GOOS,
				GOARCH:         runtime.GOARCH,
				CurrentVersion: "0.0.70",
				Info:           installInfo{ExecutablePath: target, ResolvedPath: target, ManagedBy: installOwnershipStandalone},
				HTTPClient:     r2Srv.Client(),
			}
			if tc.explicitVersion {
				opts.TargetVersion = ver
				opts.primaryDownloadBase = r2Srv.URL + "/releases"
				opts.fallbackDownloadBase = ghSrv.URL + "/releases/download"
				if tc.useDownloadBase {
					opts.DownloadBase = r2Srv.URL + "/releases/v" + ver
				}
			} else {
				opts.ManifestURL = r2Srv.URL + "/latest.json"
			}

			res, code := executeUpdate(ctx, opts)
			if code != tc.wantCode {
				t.Fatalf("expected code %d, got %d (res=%+v)", tc.wantCode, code, res)
			}
			if tc.wantFBReqsExact != nil {
				if fbReqs.Load() != *tc.wantFBReqsExact {
					t.Fatalf("expected exactly %d fallback requests, got %d", *tc.wantFBReqsExact, fbReqs.Load())
				}
			} else if fbReqs.Load() < tc.wantFBReqsAtLeast {
				t.Fatalf("expected at least %d fallback requests, got %d", tc.wantFBReqsAtLeast, fbReqs.Load())
			}

			got, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantCode == exitOK {
				if res.Status != "updated" || res.SHA256 != sha256Hex(goodPayload) {
					t.Fatalf("unexpected success result: %+v", res)
				}
				if string(got) != string(goodPayload) {
					t.Fatalf("expected fallback payload on disk, got %q", got)
				}
			} else if string(got) != string(original) {
				t.Fatalf("original binary must be preserved on error, got %q", got)
			}
		})
	}
}

func TestUpdateURLValidationAndRedirectPolicy(t *testing.T) {
	validURLs := []string{
		"https://updates.evolocal.ai/latest.json",
		"https://github.com/evolocal/inferyard/releases/download/v1.0.0/inferyard",
		"http://127.0.0.1:8080/latest.json",
		"http://localhost:8080/latest.json",
		"http://[::1]:8080/latest.json",
	}
	for _, raw := range validURLs {
		if !validateUpdateHTTPURL(raw) {
			t.Errorf("validateUpdateHTTPURL(%q) = false, want true", raw)
		}
	}
	invalidURLs := []string{
		"",
		"http://updates.evolocal.ai/latest.json",
		"http://evil.example/latest.json",
		"http://127.0.0.1.evil.example/latest.json",
		"ftp://updates.evolocal.ai/latest.json",
		"https://user:pass@updates.evolocal.ai/latest.json",
		"https://updates.evolocal.ai/bad\npath",
	}
	for _, raw := range invalidURLs {
		if validateUpdateHTTPURL(raw) {
			t.Errorf("validateUpdateHTTPURL(%q) = true, want false", raw)
		}
	}

	prodPolicy := defaultUpdateURLPolicy()
	for _, allowed := range []string{
		"https://updates.evolocal.ai/latest.json",
		"https://api.github.com/repos/evolocal/inferyard/releases/latest",
		"https://github.com/evolocal/inferyard/releases/download/v1.0.0/a",
		"https://objects.githubusercontent.com/x",
		"https://release-assets.githubusercontent.com/x",
		"https://github-releases.githubusercontent.com/x",
	} {
		if !prodPolicy.allowsURL(allowed) {
			t.Errorf("defaultUpdateURLPolicy().allowsURL(%q) = false, want true", allowed)
		}
	}
	for _, denied := range []string{
		"http://updates.evolocal.ai/latest.json",
		"http://127.0.0.1:8080/latest.json",
		"https://evil.example/inferyard",
	} {
		if prodPolicy.allowsURL(denied) {
			t.Errorf("defaultUpdateURLPolicy().allowsURL(%q) = true, want false", denied)
		}
	}

	// Redirect downgrade / untrusted host must be refused by CheckRedirect.
	client := newUpdateHTTPClient(updateCheckTimeout)
	downgradeReq, _ := http.NewRequest(http.MethodGet, "http://updates.evolocal.ai/asset", nil)
	if err := client.CheckRedirect(downgradeReq, nil); err == nil {
		t.Fatal("expected HTTP downgrade redirect rejected")
	}
	evilReq, _ := http.NewRequest(http.MethodGet, "https://evil.example/asset", nil)
	if err := client.CheckRedirect(evilReq, nil); err == nil {
		t.Fatal("expected untrusted host redirect rejected")
	}
	loopbackReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:9999/asset", nil)
	if err := client.CheckRedirect(loopbackReq, nil); err == nil {
		t.Fatal("expected loopback HTTP redirect rejected under default policy")
	}
	okReq, _ := http.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/asset", nil)
	if err := client.CheckRedirect(okReq, nil); err != nil {
		t.Fatalf("expected trusted host redirect allowed, got %v", err)
	}
	via := make([]*http.Request, 10)
	if err := client.CheckRedirect(okReq, via); err == nil {
		t.Fatal("expected redirect cap at 10 hops")
	}

	// End-to-end httptest redirect from loopback server to an untrusted host fails closed.
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("pwned"))
	}))
	defer evilSrv.Close()
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/latest.json", http.StatusFound)
	}))
	defer redirSrv.Close()
	_, code := executeUpdate(context.Background(), updateOptions{
		Check:       true,
		ManifestURL: redirSrv.URL + "/latest.json",
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		CurrentVersion: "0.0.1",
		Info:        installInfo{ManagedBy: installOwnershipStandalone},
		HTTPClient:  redirSrv.Client(),
	})
	if code != exitError {
		t.Fatalf("expected exitError when manifest redirects to untrusted host, got %d", code)
	}
}

func TestUpdateResolvePlanFallbackOnDraftPrereleaseInvalidAndCurrentVersion(t *testing.T) {
	const ver = "0.10.0"
	asset := cliReleaseAssetName(ver, runtime.GOOS, runtime.GOARCH)
	fbSrv, _ := newUpdateFixtureServer(t, ver, []byte("good-fb"), nil)

	for _, tc := range []struct {
		name     string
		manifest updateManifest
	}{
		{name: "draft", manifest: updateManifest{TagName: "v" + ver, Draft: true}},
		{name: "prerelease", manifest: updateManifest{TagName: "v" + ver, Prerelease: true}},
		{name: "invalid_tag", manifest: updateManifest{TagName: "not-a-semver"}},
	} {
		t.Run("fallback_"+tc.name, func(t *testing.T) {
			primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(tc.manifest)
			}))
			defer primarySrv.Close()

			plan, err := resolveUpdatePlan(context.Background(), fbSrv.Client(), updateOptions{
				ManifestURL: primarySrv.URL + "/latest.json",
				FallbackURL: fbSrv.URL + "/latest.json",
				GOOS:        runtime.GOOS,
				GOARCH:      runtime.GOARCH,
			})
			if err != nil {
				t.Fatalf("expected fallback for %s primary manifest, got err=%v", tc.name, err)
			}
			if plan.TargetVersion != ver || plan.AssetName != asset {
				t.Fatalf("unexpected fallback plan: %+v", plan)
			}
		})
	}

	// Prerelease CurrentVersion must not silently downgrade to older stable release,
	// while upgrading to the matching stable release is still offered.
	olderSrv, _ := newUpdateFixtureServer(t, "0.9.9", []byte("older"), nil)
	resOlder, codeOlder := executeUpdate(context.Background(), updateOptions{
		Check:          true,
		ManifestURL:    olderSrv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.10.0-rc.1",
		Info:           installInfo{ManagedBy: installOwnershipStandalone},
		HTTPClient:     olderSrv.Client(),
	})
	if codeOlder != exitOK || resOlder.Status != "up_to_date" || resOlder.UpdateAvailable {
		t.Fatalf("prerelease 0.10.0-rc.1 must not downgrade to 0.9.9: code=%d res=%+v", codeOlder, resOlder)
	}

	resSame, codeSame := executeUpdate(context.Background(), updateOptions{
		Check:          true,
		ManifestURL:    fbSrv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "0.10.0-rc.1",
		Info:           installInfo{ManagedBy: installOwnershipStandalone},
		HTTPClient:     fbSrv.Client(),
	})
	if codeSame != exitOK || resSame.Status != "update_available" || !resSame.UpdateAvailable {
		t.Fatalf("prerelease 0.10.0-rc.1 should upgrade to 0.10.0: code=%d res=%+v", codeSame, resSame)
	}

	resBad, codeBad := executeUpdate(context.Background(), updateOptions{
		Check:          true,
		ManifestURL:    fbSrv.URL + "/latest.json",
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		CurrentVersion: "dev",
		Info:           installInfo{ManagedBy: installOwnershipStandalone},
		HTTPClient:     fbSrv.Client(),
	})
	if codeBad != exitError || !strings.Contains(resBad.Error, "invalid current version") {
		t.Fatalf("unparseable current version should fail cleanly: code=%d res=%+v", codeBad, resBad)
	}
}
