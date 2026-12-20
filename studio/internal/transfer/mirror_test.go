package transfer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerifyMirrorCandidateFailsClosedWithoutMirrorSHA256(t *testing.T) {
	wantSHA := strings.Repeat("a", 64)
	if got := verifyExpectedSHA(wantSHA, "", wantSHA); got != "missing_mirror_sha256" {
		t.Fatalf("verifyExpectedSHA(primary, empty mirror, expected) = %q, want missing_mirror_sha256", got)
	}
	if got := verifyExpectedSHA("", "", wantSHA); got != "checksum_unverified" {
		t.Fatalf("verifyExpectedSHA(empty, empty, expected) = %q, want checksum_unverified", got)
	}
	if got := verifyExpectedSHA(wantSHA, wantSHA, wantSHA); got != "" {
		t.Fatalf("verifyExpectedSHA matching hashes = %q, want empty", got)
	}

	payload, sha := makePayload(1024)
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Checksum-Sha256", sha)
		serveRangePayload(w, r, payload, `"etag-p"`)
	}))
	defer primarySrv.Close()

	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRangePayload(w, r, payload, `"etag-p"`)
	}))
	defer mirrorSrv.Close()

	res, err := VerifyMirrorCandidate(
		context.Background(),
		primarySrv.Client(),
		MirrorCandidate{URL: primarySrv.URL + "/file.bin", ExpectedSHA256: sha},
		MirrorCandidate{URL: mirrorSrv.URL + "/file.bin", ExpectedSHA256: sha},
		nil,
	)
	if err != nil || res.Equivalent || res.Reason != "missing_mirror_sha256" {
		t.Fatalf("expected fail-closed missing_mirror_sha256, got res=%+v err=%v", res, err)
	}
}
