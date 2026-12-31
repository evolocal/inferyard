package remote

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPPairingFailureIsolatedPerClientIP(t *testing.T) {
	h := startTestHub(t)
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)

	handler := h.hub.joinHTTPHandler()
	badIP := "10.0.0.99:51234"
	goodIP := "10.0.0.42:54321"

	for i := range maxPairingFailures {
		wrong := fmt.Sprintf("%06d", (i+123456)%1000000)
		if wrong == session.Code {
			wrong = "999999"
		}
		req := httptest.NewRequest(http.MethodGet, "/"+wrong, nil)
		req.RemoteAddr = badIP
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bad attempt %d status = %d, want 404", i, rec.Code)
		}
	}

	if _, ok := h.hub.ActivePairingSession(); !ok {
		t.Fatal("anonymous bad GETs from one peer must not globally lock out pairing session")
	}

	badValidReq := httptest.NewRequest(http.MethodGet, "/"+session.Code, nil)
	badValidReq.RemoteAddr = badIP
	badValidRec := httptest.NewRecorder()
	handler.ServeHTTP(badValidRec, badValidReq)
	if badValidRec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked-out bad peer got status %d, want 429", badValidRec.Code)
	}

	goodReq := httptest.NewRequest(http.MethodGet, "/"+session.Code, nil)
	goodReq.RemoteAddr = goodIP
	goodRec := httptest.NewRecorder()
	handler.ServeHTTP(goodRec, goodReq)
	if goodRec.Code != http.StatusOK || !strings.Contains(goodRec.Body.String(), session.Code) {
		t.Fatalf("legitimate peer failed after bad peer lockout: status=%d body=%q", goodRec.Code, goodRec.Body.String())
	}

	_, reader, pairReq := h.requestPairing(t, session, "legit-node")
	creds, err := h.hub.DecidePairing(PairingDecision{RequestID: pairReq.RequestID, Option: PairingApprove, DisplayName: "Legit"})
	must(t, err)
	resp := decodePairingResponse(t, reader)
	if !resp.OK || resp.NodeID != creds.NodeID {
		t.Fatalf("legitimate peer TLS pairing failed: %+v", resp)
	}
}

func assertPerIPPairingLockout(t *testing.T, h *hub, handler http.Handler, code string) {
	t.Helper()
	for i := range maxPairingFailures {
		rec := httptest.NewRecorder()
		wrong := fmt.Sprintf("%06d", (i+123456)%1000000)
		if wrong == code {
			wrong = "999999"
		}
		req := httptest.NewRequest(http.MethodGet, "/"+wrong, nil)
		req.RemoteAddr = "192.0.2.1:1234"
		handler.ServeHTTP(rec, req)
	}
	lockedRec := httptest.NewRecorder()
	lockedReq := httptest.NewRequest(http.MethodGet, "/"+code, nil)
	lockedReq.RemoteAddr = "192.0.2.1:1234"
	handler.ServeHTTP(lockedRec, lockedReq)
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("offending peer status = %d, want %d", lockedRec.Code, http.StatusTooManyRequests)
	}
	if _, ok := h.ActivePairingSession(); !ok {
		t.Fatal("single offending peer should not lock out the global pairing session")
	}
	otherRec := httptest.NewRecorder()
	otherReq := httptest.NewRequest(http.MethodGet, "/"+code, nil)
	otherReq.RemoteAddr = "198.51.100.7:4321"
	handler.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusOK {
		t.Fatalf("legitimate peer status = %d, want %d", otherRec.Code, http.StatusOK)
	}
}

func TestDiscoveryOfferCachesVerifiedKeyWithoutCachingFailures(t *testing.T) {
	h := startTestHub(t)
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)

	nonce := "0123456789abcdef0123456789abcdef"
	key, err := DiscoveryMACKey(session.Code, nonce)
	must(t, err)
	validMAC := DiscoveryProbeMAC(key, nonce)
	badMAC := strings.Repeat("0", len(validMAC))
	if badMAC == validMAC {
		badMAC = strings.Repeat("1", len(validMAC))
	}

	if _, ok := h.hub.verifyAndBuildDiscoveryOffer(nonce, badMAC); ok {
		t.Fatal("verifyAndBuildDiscoveryOffer accepted invalid MAC")
	}
	h.hub.mu.RLock()
	_, cachedAfterBad := h.hub.pairing.verifiedKeys[nonce]
	h.hub.mu.RUnlock()
	if cachedAfterBad {
		t.Fatal("failed probe must not populate verifiedKeys")
	}

	first, ok := h.hub.verifyAndBuildDiscoveryOffer(nonce, validMAC)
	if !ok {
		t.Fatal("verifyAndBuildDiscoveryOffer rejected valid MAC")
	}
	h.hub.mu.RLock()
	_, cachedAfterGood := h.hub.pairing.verifiedKeys[nonce]
	h.hub.mu.RUnlock()
	if !cachedAfterGood {
		t.Fatal("valid probe must cache verified key for duplicate UDP retries")
	}

	second, ok := h.hub.verifyAndBuildDiscoveryOffer(nonce, validMAC)
	if !ok || second.MAC != first.MAC {
		t.Fatalf("cached duplicate probe mismatch: first=%+v second=%+v ok=%v", first, second, ok)
	}
	tampered := validMAC[:len(validMAC)-1] + map[bool]string{true: "0", false: "1"}[validMAC[len(validMAC)-1] != '0']
	if _, ok := h.hub.verifyAndBuildDiscoveryOffer(nonce, tampered); ok {
		t.Fatal("cached key must still reject tampered MAC")
	}
}
