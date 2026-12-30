package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func propRemoteHex64() *rapid.Generator[string] {
	return rapid.StringMatching(`[0-9a-f]{64}`)
}

func propRemoteValidNonce() *rapid.Generator[string] {
	return rapid.StringMatching(`[0-9a-fA-F_-]{16,64}`)
}

func TestPropDiscoveryOfferMACPortAndDelimiterInjectivity(t *testing.T) {
	fieldGen := rapid.StringMatching(`[a-zA-Z0-9.:,_\[\]-]{0,20}`)

	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "key")
		nonce := fieldGen.Draw(rt, "nonce")
		ca := fieldGen.Draw(rt, "ca")
		port1 := rapid.IntRange(1, 65535).Draw(rt, "port1")
		port2 := rapid.IntRange(1, 65535).Filter(func(p int) bool { return p != port1 }).Draw(rt, "port2")
		addrs := rapid.SliceOfN(fieldGen, 0, 5).Draw(rt, "addrs")

		mac1 := DiscoveryOfferMAC(key, nonce, ca, port1, addrs)

		macPort2 := DiscoveryOfferMAC(key, nonce, ca, port2, addrs)
		if mac1 == macPort2 {
			rt.Fatalf("hubPort mutation %d -> %d produced identical MAC %s", port1, port2, mac1)
		}

		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padR")
		macCanon := DiscoveryOfferMAC(key, nonce, padL+strings.ToUpper(ca)+padR, port1, addrs)
		if mac1 != macCanon {
			rt.Fatalf("caSha256 case/whitespace normalization broke MAC: %s != %s", mac1, macCanon)
		}

		a := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "a")
		b := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "b")
		c := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "c")
		delim := rapid.SampledFrom([]string{",", ":"}).Draw(rt, "delim")

		mJoined := DiscoveryOfferMAC(key, nonce, ca, port1, []string{a + delim + b})
		mSplit := DiscoveryOfferMAC(key, nonce, ca, port1, []string{a, b})
		if mJoined == mSplit {
			rt.Fatalf("delimiter collision between [%q] and [%q, %q]", a+delim+b, a, b)
		}

		mShiftL := DiscoveryOfferMAC(key, nonce, ca, port1, []string{a + delim + b, c})
		mShiftR := DiscoveryOfferMAC(key, nonce, ca, port1, []string{a, b + delim + c})
		if mShiftL == mShiftR {
			rt.Fatalf("delimiter shift collision between [%q, %q] and [%q, %q]", a+delim+b, c, a, b+delim+c)
		}

		mNonceCA1 := DiscoveryOfferMAC(key, a+":"+b, c, port1, addrs)
		mNonceCA2 := DiscoveryOfferMAC(key, a, b+":"+c, port1, addrs)
		if mNonceCA1 == mNonceCA2 {
			rt.Fatalf("cross-field collision between (nonce=%q, ca=%q) and (nonce=%q, ca=%q)", a+":"+b, c, a, b+":"+c)
		}
	})

	const code, nonce = "123456", "0123456789abcdef0123456789abcdef"
	key, err := DiscoveryMACKey(code, nonce)
	if err != nil {
		t.Fatalf("DiscoveryMACKey: %v", err)
	}
	ca := strings.Repeat("a", 64)
	addrs := []string{"192.168.1.10:21434", "[::1]:21434"}
	got := DiscoveryOfferMAC(key, nonce, ca, 21434, addrs)
	if len(got) != 64 || got != DiscoveryOfferMAC(key, nonce, " "+strings.ToUpper(ca)+" ", 21434, addrs) {
		t.Fatalf("DiscoveryOfferMAC canonicalization mismatch: %q", got)
	}
}

func TestPropDiscoveryProbeDedupeOversizedMAC(t *testing.T) {
	ca, err := loadCertificateAuthority(t.TempDir())
	if err != nil {
		t.Fatalf("loadCertificateAuthority: %v", err)
	}
	h := &hub{
		ca:           ca,
		pairRequests: make(map[string]*pendingPairing),
		peers:        make(map[string]*controlV2Peer),
		tunnels:      make(map[string]*nodeTunnel),
	}

	for i := range 4 {
		nonce := fmt.Sprintf("abcdef0123456789abcdef01234567%02x", i)
		active := &activePairing{
			session: PairingSession{
				Code:      "654321",
				ExpiresAt: time.Now().Add(5 * time.Minute),
			},
		}
		h.mu.Lock()
		h.pairing = active
		h.mu.Unlock()

		oversized := strings.Repeat(fmt.Sprintf("ab%02x", i), 40+i*120)
		if _, ok := h.verifyAndBuildDiscoveryOffer(nonce, oversized); ok {
			t.Fatalf("oversized invalid MAC unexpectedly succeeded")
		}
		h.mu.RLock()
		attemptsAfterFirst := active.failedAttempts
		h.mu.RUnlock()
		if attemptsAfterFirst != 1 {
			t.Fatalf("after first oversized probe: failedAttempts=%d, want 1", attemptsAfterFirst)
		}

		for range 3 {
			variant := "  " + strings.ToUpper(oversized) + "\t"
			if _, ok := h.verifyAndBuildDiscoveryOffer(nonce, variant); ok {
				t.Fatalf("repeated oversized probe unexpectedly succeeded")
			}
		}
		h.mu.RLock()
		attemptsAfterReps := active.failedAttempts
		sum := sha256.Sum256([]byte(strings.ToLower(oversized)))
		wantHashKey := nonce + ":sha256:" + hex.EncodeToString(sum[:])
		_, hasHashKey := active.failedProbes[wantHashKey]
		h.mu.RUnlock()
		if attemptsAfterReps != 1 {
			t.Fatalf("repeated oversized probe bypassed dedupe cache: failedAttempts=%d, want 1", attemptsAfterReps)
		}
		if !hasHashKey {
			t.Fatalf("oversized probe key %q not stored in failedProbes", wantHashKey)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		nonce := propRemoteValidNonce().Draw(rt, "nonce")
		longLen := rapid.IntRange(129, 2048).Draw(rt, "longLen")
		chunk := rapid.StringMatching(`[0-9a-fA-F]{4,16}`).Draw(rt, "chunk")
		longMAC := strings.Repeat(chunk, longLen/len(chunk)+1)[:longLen]
		longLower := strings.ToLower(strings.TrimSpace(longMAC))
		sum := sha256.Sum256([]byte(longLower))
		longKey := nonce + ":sha256:" + hex.EncodeToString(sum[:])

		shortMAC := rapid.OneOf(
			rapid.Just("sha256:"+hex.EncodeToString(sum[:])),
			rapid.Just(":sha256:"+hex.EncodeToString(sum[:])),
			rapid.Just(":raw:"+hex.EncodeToString(sum[:])),
			rapid.Just(hex.EncodeToString(sum[:])),
			rapid.StringMatching(`[0-9a-fA-F:_-]{0,128}`),
		).Draw(rt, "shortMAC")
		shortLower := strings.ToLower(strings.TrimSpace(shortMAC))
		if len(shortLower) > 128 {
			shortLower = shortLower[:128]
		}
		shortKey := nonce + ":raw:" + shortLower

		if shortKey == longKey {
			rt.Fatalf("short :raw: key collided with oversized :sha256: key: %q", shortKey)
		}

		active := &activePairing{
			session:      PairingSession{Code: "112233", ExpiresAt: time.Now().Add(time.Minute)},
			failedProbes: map[string]struct{}{longKey: {}},
		}
		h.mu.Lock()
		h.pairing = active
		h.mu.Unlock()

		if _, ok := h.verifyAndBuildDiscoveryOffer(nonce, " "+strings.ToUpper(longLower)+" "); ok {
			rt.Fatalf("deduped oversized probe unexpectedly succeeded")
		}
		h.mu.RLock()
		_, matchedShort := active.failedProbes[shortKey]
		attempts := active.failedAttempts
		h.mu.RUnlock()
		if matchedShort {
			rt.Fatalf("short probe key %q falsely matched oversized failedProbe %q", shortKey, longKey)
		}
		if attempts != 0 {
			rt.Fatalf("deduped oversized probe incremented failedAttempts to %d", attempts)
		}
	})
}

func TestPropDiscoveryNonceValidationAndMACTamperRejection(t *testing.T) {
	ca, err := loadCertificateAuthority(t.TempDir())
	if err != nil {
		t.Fatalf("loadCertificateAuthority: %v", err)
	}
	h := &hub{
		ca:           ca,
		pairRequests: make(map[string]*pendingPairing),
		peers:        make(map[string]*controlV2Peer),
		tunnels:      make(map[string]*nodeTunnel),
	}

	rapid.Check(t, func(rt *rapid.T) {
		var rawNonce string
		switch rapid.IntRange(0, 2).Draw(rt, "invalidKind") {
		case 0:
			rawNonce = rapid.StringMatching(`[0-9a-fA-F_-]{0,15}`).Draw(rt, "tooShort")
		case 1:
			rawNonce = rapid.StringMatching(`[0-9a-fA-F_-]{65,80}`).Draw(rt, "tooLong")
		default:
			badCh := rapid.SampledFrom([]string{"g", "Z", " ", "\t", "\n", "!", ":", "/"}).Draw(rt, "badCh")
			pfx := rapid.StringMatching(`[0-9a-fA-F_-]{8,20}`).Draw(rt, "pfx")
			sfx := rapid.StringMatching(`[0-9a-fA-F_-]{8,20}`).Draw(rt, "sfx")
			rawNonce = pfx + badCh + sfx
		}

		active := &activePairing{
			session: PairingSession{Code: "998877", ExpiresAt: time.Now().Add(time.Minute)},
		}
		h.mu.Lock()
		h.pairing = active
		h.mu.Unlock()
		if _, ok := h.verifyAndBuildDiscoveryOffer(rawNonce, "00"); ok {
			rt.Fatalf("verifyAndBuildDiscoveryOffer accepted invalid nonce %q", rawNonce)
		}
		h.mu.RLock()
		attempts := active.failedAttempts
		h.mu.RUnlock()
		if attempts != 0 {
			rt.Fatalf("invalid nonce %q unexpectedly reached KDF/failure counter (%d)", rawNonce, attempts)
		}

		key := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "key")
		key2 := append([]byte(nil), key...)
		flipIdx := rapid.IntRange(0, 31).Draw(rt, "flipIdx")
		key2[flipIdx] ^= 0x01

		nonce := propRemoteValidNonce().Draw(rt, "macNonce")
		nonceAlt := nonce[:len(nonce)-1] + map[bool]string{true: "0", false: "1"}[nonce[len(nonce)-1] != '0']
		caHex := propRemoteHex64().Draw(rt, "ca")
		caAlt := caHex[:63] + map[bool]string{true: "a", false: "b"}[caHex[63] != 'a']
		port := rapid.IntRange(1, 65535).Draw(rt, "port")
		addrs := rapid.SliceOfN(rapid.SampledFrom([]string{"127.0.0.1:21434", "192.168.1.2:21434", "[::1]:21434"}), 1, 3).Draw(rt, "addrs")

		p1 := DiscoveryProbeMAC(key, nonce)
		if p1 != DiscoveryProbeMAC(key, nonce) {
			rt.Fatalf("DiscoveryProbeMAC not deterministic")
		}
		if p1 == DiscoveryProbeMAC(key2, nonce) || p1 == DiscoveryProbeMAC(key, nonceAlt) {
			rt.Fatalf("DiscoveryProbeMAC failed to change on key/nonce mutation")
		}

		o1 := DiscoveryOfferMAC(key, nonce, caHex, port, addrs)
		if o1 != DiscoveryOfferMAC(key, nonce, " "+strings.ToUpper(caHex)+" ", port, addrs) {
			rt.Fatalf("DiscoveryOfferMAC failed to canonicalize caSha256")
		}
		if o1 == DiscoveryOfferMAC(key2, nonce, caHex, port, addrs) ||
			o1 == DiscoveryOfferMAC(key, nonceAlt, caHex, port, addrs) ||
			o1 == DiscoveryOfferMAC(key, nonce, caAlt, port, addrs) ||
			o1 == DiscoveryOfferMAC(key, nonce, caHex, port, append(append([]string(nil), addrs...), "10.0.0.1:21434")) {
			rt.Fatalf("DiscoveryOfferMAC failed to detect mutation")
		}
	})

	th := startTestHub(t)
	session, err := th.hub.StartPairingSession(t.Context(), PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	if _, ok := th.hub.verifyAndBuildDiscoveryOffer("short", "00"); ok {
		t.Fatalf("verifyAndBuildDiscoveryOffer accepted invalid nonce")
	}
	validNonces := []string{
		"fedcba9876543210",
		"fedcba9876543210-ABCD_0123456789",
		strings.Repeat("abCD-_", 10) + "0123",
	}
	for _, nonce := range validNonces {
		key, err := DiscoveryMACKey(session.Code, nonce)
		if err != nil {
			t.Fatalf("DiscoveryMACKey: %v", err)
		}
		validMAC := DiscoveryProbeMAC(key, nonce)
		tampered := validMAC[:len(validMAC)-1] + map[bool]string{true: "0", false: "1"}[validMAC[len(validMAC)-1] != '0']

		if _, ok := th.hub.verifyAndBuildDiscoveryOffer(nonce, tampered); ok {
			t.Fatalf("verifyAndBuildDiscoveryOffer accepted tampered MAC")
		}
		offer, ok := th.hub.verifyAndBuildDiscoveryOffer(nonce, validMAC)
		if !ok {
			t.Fatalf("verifyAndBuildDiscoveryOffer rejected valid probe MAC for nonce %q", nonce)
		}
		wantOfferMAC := DiscoveryOfferMAC(key, nonce, offer.CASha256, offer.HubPort, offer.HubAddrs)
		if offer.MAC != wantOfferMAC {
			t.Fatalf("offer MAC mismatch: got %q want %q", offer.MAC, wantOfferMAC)
		}
	}
}
