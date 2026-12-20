package remote

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestW4D_D510StartPairingClosedHubAndOversizedProbeDedupe(t *testing.T) {
	h := startTestHub(t)
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)

	// Repeated identical oversized MACs (>128 chars) must be deduplicated via SHA-256 probeKey.
	oversizedMAC := strings.Repeat("a", 200)
	for range maxPairingFailures + 5 {
		if _, ok := h.hub.verifyAndBuildDiscoveryOffer("0123456789abcdef0123456789abcdef", oversizedMAC); ok {
			t.Fatal("forged oversized discovery MAC unexpectedly succeeded")
		}
	}
	if _, ok := h.hub.ActivePairingSession(); !ok {
		t.Fatal("retransmitted identical oversized probe bypassed dedupe and locked out pairing session")
	}

	// Distinct oversized MACs must still count toward maxPairingFailures lockout.
	for i := range maxPairingFailures {
		distinct := strings.Repeat("b", 190) + string(rune('a'+(i%26))) + string(rune('0'+(i%10)))
		_, _ = h.hub.verifyAndBuildDiscoveryOffer("0123456789abcdef0123456789abcdef", distinct)
	}
	if _, ok := h.hub.ActivePairingSession(); ok {
		t.Fatal("distinct oversized failed probes should lock out pairing session")
	}

	// Closed hub must reject StartPairingSession.
	_ = session
	must(t, h.hub.Close())
	if _, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("expected closed hub error from StartPairingSession, got %v", err)
	}
}

func TestW4D_D507DiscoveryOfferMACIncludesHubPortAndFraming(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	nonce := "0123456789abcdef0123456789abcdef"
	caFP := strings.Repeat("cd", 32)
	if discoveryOfferMACWithKey(key, nonce, caFP, 48860, []string{"127.0.0.1:48860"}) ==
		discoveryOfferMACWithKey(key, nonce, caFP, 48861, []string{"127.0.0.1:48860"}) {
		t.Fatal("discoveryOfferMACWithKey must bind hubPort")
	}
	if discoveryOfferMACWithKey(key, nonce, caFP, 48860, []string{"a,b"}) ==
		discoveryOfferMACWithKey(key, nonce, caFP, 48860, []string{"a", "b"}) {
		t.Fatal("discoveryOfferMACWithKey must be unambiguous across address delimiters")
	}
}
