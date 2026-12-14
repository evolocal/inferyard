package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestUpdateDownloadRejectsUntrustedRedirect(t *testing.T) {
	payload := []byte("update-payload")
	wantSHA := sha256Hex(payload)
	assetName := "inferyard-studio-v0.10.0-linux-amd64.tar.gz"
	var redirectHit atomic.Bool

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "v0.10.0", HTMLURL: srv.URL + "/releases/v0.10.0",
				Assets: []githubReleaseAsset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/asset", Size: int64(len(payload))},
					{Name: "SHA256SUMS", BrowserDownloadURL: srv.URL + "/SHA256SUMS", Size: 128},
				},
			})
		case "/SHA256SUMS":
			_, _ = w.Write([]byte(wantSHA + "  " + assetName + "\n"))
		case "/asset":
			redirectHit.Store(true)
			// validateUpdateURL rejects URLs containing userinfo credentials even when AllowInsecureHTTP is true.
			http.Redirect(w, r, "http://evil:secret@127.0.0.1:1/asset", http.StatusFound)
		}
	}))
	defer srv.Close()

	stagingRoot := filepath.Join(t.TempDir(), "staging-redir")
	s := newLinuxUpdateSvc(t, srv.URL+"/latest", func(o *UpdateOptions) {
		o.StagingRoot, o.DisableAutoDownload = stagingRoot, true
	})
	_, err := s.CheckForUpdate(context.Background())
	must(t, err)

	st, err := s.updater.downloadUpdate(context.Background(), true)
	if err == nil || !redirectHit.Load() || st.State != UpdateError || st.ErrorCode != "update_invalid_url" {
		t.Fatalf("expected untrusted redirect rejected with update_invalid_url, got state=%+v err=%v hit=%v", st, err, redirectHit.Load())
	}
	if entries, _ := os.ReadDir(stagingRoot); len(entries) != 0 {
		t.Fatalf("expected staging dir removed after untrusted redirect, got %v", entries)
	}
}
