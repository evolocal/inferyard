package core

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func httpBody(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func stubInstall(t *testing.T) {
	t.Helper()
	clearUVVersionCache()
	look, stat, httpDo, cmdOut := installLookPath, installStat, installHTTPDo, installCommandOutput
	t.Cleanup(func() {
		clearUVVersionCache()
		installLookPath, installStat, installHTTPDo, installCommandOutput = look, stat, httpDo, cmdOut
	})
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MISE_DATA_DIR", "")
	t.Setenv("LOCALAPPDATA", "")
}

func TestDownloadUVChecksumMismatch(t *testing.T) {
	stubInstall(t)
	installHTTPDo = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, ".sha256") {
			return httpBody(200, strings.Repeat("0", 64)+"  uv.tar.gz"), nil
		}
		return httpBody(200, "payload"), nil
	}).Do
	if _, e := downloadUV(context.Background(), t.TempDir()); e == nil || e.Code != "install_checksum_failed" {
		t.Fatalf("err = %+v", e)
	}
}
