package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newUpdateTestService(t *testing.T, opts UpdateOptions) *Service {
	t.Helper()
	if opts.StagingRoot == "" {
		opts.StagingRoot = filepath.Join(t.TempDir(), "staging")
	}
	if opts.StartupDelay == 0 {
		opts.StartupDelay = 5 * time.Millisecond
	}
	if opts.CheckTimeout == 0 {
		opts.CheckTimeout = 5 * time.Second
	}
	opts.AllowInsecureHTTP = true
	return newTestService(t, Options{Update: opts})
}

func newLinuxUpdateSvc(t *testing.T, apiURL string, mutate ...func(*UpdateOptions)) *Service {
	t.Helper()
	opts := UpdateOptions{
		APIURL: apiURL, CurrentVersion: "0.9.9", GOOS: "linux", GOARCH: "amd64",
		InspectTarget: func() updateInstallTarget {
			return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
		},
	}
	for _, fn := range mutate {
		fn(&opts)
	}
	return newUpdateTestService(t, opts)
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func buildTestTarGz(t *testing.T, files map[string][]byte, symlinks map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		mode := int64(0o644)
		if strings.HasSuffix(name, "inferyard-studio") {
			mode = 0o755
		}
		must(t, tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(content)), Typeflag: tar.TypeReg}))
		_, err := tw.Write(content)
		must(t, err)
	}
	for name, target := range symlinks {
		must(t, tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target}))
	}
	must(t, tw.Close())
	must(t, gz.Close())
	return buf.Bytes()
}

type mockUpdateServer struct {
	srv               *httptest.Server
	tag               atomic.Value
	payload           []byte
	badPayload        []byte
	checksumHex       string
	contentLength     string
	serveCorrupted    atomic.Bool
	slowDownload      atomic.Bool
	failChecks        atomic.Bool
	failFirstCheck    bool
	failFirstAsset    bool
	checkHits         atomic.Int32
	assetHits         atomic.Int32
	firstAssetStarted chan struct{}
	firstAssetOnce    sync.Once
}

func newMockUpdateServer(t *testing.T, payload []byte) *mockUpdateServer {
	t.Helper()
	m := &mockUpdateServer{payload: payload, checksumHex: sha256Hex(payload), firstAssetStarted: make(chan struct{})}
	m.tag.Store("v0.10.0")
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := m.tag.Load().(string)
		assetName := "inferyard-studio-" + tag + "-linux-amd64.tar.gz"
		switch r.URL.Path {
		case "/latest":
			hits := m.checkHits.Add(1)
			if m.failChecks.Load() || (m.failFirstCheck && hits == 1) {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: tag, HTMLURL: m.srv.URL + "/releases/" + tag,
				Assets: []githubReleaseAsset{
					{Name: assetName, BrowserDownloadURL: m.srv.URL + "/asset", Size: int64(len(m.payload))},
					{Name: "SHA256SUMS", BrowserDownloadURL: m.srv.URL + "/SHA256SUMS", Size: 128},
				},
			})
		case "/asset":
			hits := m.assetHits.Add(1)
			m.firstAssetOnce.Do(func() { close(m.firstAssetStarted) })
			if m.failFirstAsset && hits == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			body := m.payload
			if m.serveCorrupted.Load() && len(m.badPayload) > 0 {
				body = m.badPayload
			}
			if m.contentLength != "" {
				w.Header().Set("Content-Length", m.contentLength)
			}
			if m.slowDownload.Load() {
				_, _ = w.Write(body[:1024])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
				return
			}
			_, _ = w.Write(body)
		case "/SHA256SUMS":
			_, _ = w.Write([]byte(m.checksumHex + "  " + assetName + "\n"))
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func TestUpdateDownloadVerifyChecksumRejectionCancelAndRetry(t *testing.T) {
	goodPayload := bytes.Repeat([]byte("inferyard-binary-payload-"), 4096)
	badPayload := append([]byte(nil), goodPayload...)
	badPayload[42] ^= 0xff

	m := newMockUpdateServer(t, goodPayload)
	m.badPayload, m.contentLength = badPayload, "102400"
	m.serveCorrupted.Store(true)

	stagingRoot := filepath.Join(t.TempDir(), "staging")
	s := newLinuxUpdateSvc(t, m.srv.URL+"/latest", func(o *UpdateOptions) {
		o.StagingRoot, o.DisableAutoDownload = stagingRoot, true
	})

	_, err := s.CheckForUpdate(context.Background())
	must(t, err)

	st, err := s.updater.downloadUpdate(context.Background(), true)
	if err == nil || st.State != UpdateError || st.ErrorCode != "update_checksum_mismatch" || st.FallbackPath != "" {
		t.Fatalf("expected checksum mismatch with empty fallback, got state=%+v err=%v", st, err)
	}
	if entries, _ := os.ReadDir(stagingRoot); len(entries) != 0 {
		t.Fatalf("corrupted staging files were not deleted: %v", entries)
	}

	m.serveCorrupted.Store(false)
	m.slowDownload.Store(true)
	dlDone := make(chan struct{})
	go func() { _, _ = s.updater.downloadUpdate(context.Background(), true); close(dlDone) }()
	wait(t, func() bool { return s.UpdateStatus().State == UpdateDownloading })
	cancelled := s.CancelUpdate()
	<-dlDone
	if cancelled.State != UpdateAvailable {
		t.Fatalf("cancel expected available state, got %+v", cancelled)
	}
	if entries, _ := os.ReadDir(stagingRoot); len(entries) != 0 {
		t.Fatalf("cancelled staging files were not deleted: %v", entries)
	}

	m.slowDownload.Store(false)
	st, err = s.updater.downloadUpdate(context.Background(), true)
	if err != nil || st.State != UpdateReadyToApply || st.DownloadedBytes != int64(len(goodPayload)) {
		t.Fatalf("retry download failed: state=%+v err=%v", st, err)
	}
}

func TestUpdateCheckPrimaryAndFallback(t *testing.T) {
	var primaryStatus, fallbackHits atomic.Int32
	primaryStatus.Store(http.StatusOK)
	var lastPrimaryAccept atomic.Value

	var srv *httptest.Server
	encodeRelease := func(w http.ResponseWriter, tag, assetPath string, size int64) {
		_ = json.NewEncoder(w).Encode(githubReleasePayload{
			TagName: tag, HTMLURL: srv.URL + "/releases/" + tag,
			Assets: []githubReleaseAsset{
				{Name: "inferyard-studio-" + tag + "-linux-amd64.tar.gz", BrowserDownloadURL: srv.URL + assetPath, Size: size},
				{Name: "SHA256SUMS", BrowserDownloadURL: srv.URL + "/SHA256SUMS", Size: 64},
			},
		})
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			lastPrimaryAccept.Store(r.Header.Get("Accept"))
			if st := int(primaryStatus.Load()); st != http.StatusOK {
				w.WriteHeader(st)
				return
			}
			encodeRelease(w, "v0.10.0", "/asset", 100)
		case "/fallback":
			fallbackHits.Add(1)
			encodeRelease(w, "v0.10.1", "/asset-fb", 120)
		}
	}))
	defer srv.Close()

	s := newLinuxUpdateSvc(t, srv.URL+"/latest.json", func(o *UpdateOptions) {
		o.FallbackAPIURL, o.DisableAutoDownload = srv.URL+"/fallback", true
	})

	for _, tc := range []struct {
		status  int32
		wantVer string
		wantFB  int32
	}{
		{http.StatusOK, "0.10.0", 0},
		{http.StatusNotFound, "0.10.1", 1},
		{http.StatusServiceUnavailable, "0.10.1", 2},
	} {
		primaryStatus.Store(tc.status)
		st, err := s.CheckForUpdate(context.Background())
		if err != nil || st.State != UpdateAvailable || st.Release == nil || st.Release.Version != tc.wantVer {
			t.Fatalf("status=%d check failed: state=%+v err=%v", tc.status, st, err)
		}
		if fallbackHits.Load() != tc.wantFB {
			t.Fatalf("status=%d fallback hits=%d, want %d", tc.status, fallbackHits.Load(), tc.wantFB)
		}
		if tc.status == http.StatusOK {
			if got, _ := lastPrimaryAccept.Load().(string); got != "application/json" {
				t.Fatalf("expected Accept=application/json for static manifest, got %q", got)
			}
		}
	}
}

func TestApplyLinuxExtractedUpdatesBundledCLIAndCompanions(t *testing.T) {
	tmp := t.TempDir()
	archive := filepath.Join(tmp, "update.tar.gz")
	prefix := "inferyard-studio-v0.10.0-linux-amd64/"
	wantFiles := map[string]string{
		"inferyard-studio":        "studio-v2",
		"inferyard":               "cli-v2",
		"LICENSE":                 "MIT-v2",
		"THIRD_PARTY_NOTICES.txt": "notices-v2",
		"README.txt":              "readme-v2",
		"icon.png":                "png-v2",
		"catalog.bundle.json":     `{"catalog":{"version":2}}`,
	}
	tarEntries := make(map[string][]byte, len(wantFiles))
	for name, body := range wantFiles {
		tarEntries[prefix+name] = []byte(body)
	}
	mustWriteFile(t, archive, buildTestTarGz(t, tarEntries, nil), 0o600)

	extracted, err := extractUpdateTarGz(archive, filepath.Join(tmp, "extract"))
	must(t, err)

	installDir := filepath.Join(tmp, "install")
	studioExe := filepath.Join(installDir, "inferyard-studio")
	cliExe := filepath.Join(installDir, "inferyard")
	mustWriteFile(t, studioExe, []byte("studio-v1"), 0o755)
	mustWriteFile(t, cliExe, []byte("cli-v1"), 0o755)
	mustWriteFile(t, filepath.Join(installDir, "catalog.bundle.json"), []byte(`{"catalog":{"version":1}}`), 0o644)

	must(t, applyLinuxExtracted(extracted, studioExe))

	for name, want := range wantFiles {
		got, readErr := os.ReadFile(filepath.Join(installDir, name))
		must(t, readErr)
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", name, string(got), want)
		}
	}
	if runtime.GOOS != "windows" {
		for _, bin := range []string{studioExe, cliExe} {
			info, statErr := os.Stat(bin)
			must(t, statErr)
			if perm := info.Mode().Perm(); perm != 0o755 {
				t.Fatalf("%s perm = %#o, want 0755", filepath.Base(bin), perm)
			}
		}
	}
	entries, err := os.ReadDir(installDir)
	must(t, err)
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".update-") {
			t.Fatalf("leftover temp update file in install dir: %s", entry.Name())
		}
	}
}

func TestApplyLinuxExtractedLegacyArchiveWithoutCLI(t *testing.T) {
	tmp := t.TempDir()
	archive := filepath.Join(tmp, "legacy.tar.gz")
	mustWriteFile(t, archive, buildTestTarGz(t, map[string][]byte{
		"inferyard-studio-v0.9.9-linux-amd64/inferyard-studio": []byte("studio-legacy"),
		"inferyard-studio-v0.9.9-linux-amd64/LICENSE":          []byte("MIT"),
	}, nil), 0o600)

	extracted, err := extractUpdateTarGz(archive, filepath.Join(tmp, "extract"))
	must(t, err)

	installDir := filepath.Join(tmp, "install")
	studioExe := filepath.Join(installDir, "inferyard-studio")
	mustWriteFile(t, studioExe, []byte("studio-v1"), 0o755)

	must(t, applyLinuxExtracted(extracted, studioExe))
	got, err := os.ReadFile(studioExe)
	must(t, err)
	if string(got) != "studio-legacy" {
		t.Fatalf("inferyard-studio = %q, want studio-legacy", string(got))
	}
	if _, err := os.Stat(filepath.Join(installDir, "inferyard")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected inferyard file in legacy archive install: err=%v", err)
	}
}

func TestApplyLinuxExtractedReturnsErrorWhenCLIReplaceFails(t *testing.T) {
	tmp := t.TempDir()
	extracted := filepath.Join(tmp, "extract")
	mustWriteFile(t, filepath.Join(extracted, "inferyard-studio"), []byte("studio-v2"), 0o755)
	mustWriteFile(t, filepath.Join(extracted, "inferyard"), []byte("cli-v2"), 0o755)

	installDir := filepath.Join(tmp, "install")
	studioExe := filepath.Join(installDir, "inferyard-studio")
	mustWriteFile(t, studioExe, []byte("studio-v1"), 0o755)
	// A directory at targetDir/inferyard blocks atomic rename of the CLI binary.
	must(t, os.MkdirAll(filepath.Join(installDir, "inferyard"), 0o755))

	err := applyLinuxExtracted(extracted, studioExe)
	var ce *updateCheckError
	if !errors.As(err, &ce) || ce.code != "update_apply_failed" {
		t.Fatalf("expected update_apply_failed error, got %v", err)
	}
	gotStudio, readStudioErr := os.ReadFile(studioExe)
	must(t, readStudioErr)
	if string(gotStudio) != "studio-v1" {
		t.Fatalf("expected studio binary rolled back to studio-v1, got %q", string(gotStudio))
	}
	entries, readErr := os.ReadDir(installDir)
	must(t, readErr)
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".update-") {
			t.Fatalf("leftover temp update file after failed CLI replace: %s", entry.Name())
		}
	}
}
