package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func propGenHex64() *rapid.Generator[string] {
	return rapid.StringMatching(`[0-9a-f]{64}`)
}

func propGenValidNonce() *rapid.Generator[string] {
	return rapid.StringMatching(`[0-9a-fA-F_-]{16,64}`)
}

// TestPropDiscoveryOfferMACPortAndDelimiterInjectivity covers INF-696-studio-remote-01:
// discoveryOfferMACWithKey binds hubPort and uses length-prefixed framing via writeLenPrefixedMACField
// so port tampering or splitting/joining across ':' and ',' boundaries always changes the HMAC digest,
// while casing and surrounding whitespace on caSha256 normalize identically.
func TestPropDiscoveryOfferMACPortAndDelimiterInjectivity(t *testing.T) {
	fieldGen := rapid.StringMatching(`[a-zA-Z0-9.:,_\[\]-]{0,20}`)

	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "key")
		nonce := fieldGen.Draw(rt, "nonce")
		ca := fieldGen.Draw(rt, "ca")
		port1 := rapid.IntRange(1, 65535).Draw(rt, "port1")
		port2 := rapid.IntRange(1, 65535).Filter(func(p int) bool { return p != port1 }).Draw(rt, "port2")
		addrs := rapid.SliceOfN(fieldGen, 0, 5).Draw(rt, "addrs")

		mac1 := discoveryOfferMACWithKey(key, nonce, ca, port1, addrs)

		// 1. Port tampering ALWAYS changes MAC.
		macPort2 := discoveryOfferMACWithKey(key, nonce, ca, port2, addrs)
		if mac1 == macPort2 {
			rt.Fatalf("hubPort mutation %d -> %d produced identical MAC %s", port1, port2, mac1)
		}

		// 2. Casing and surrounding whitespace on caSha256 normalize identically.
		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "padR")
		macCanon := discoveryOfferMACWithKey(key, nonce, padL+strings.ToUpper(ca)+padR, port1, addrs)
		if mac1 != macCanon {
			rt.Fatalf("caSha256 case/whitespace normalization broke MAC: %s != %s", mac1, macCanon)
		}

		// 3. Delimiter-splitting collision pairs across ',' and ':' NEVER collide.
		a := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "a")
		b := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "b")
		c := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "c")
		delim := rapid.SampledFrom([]string{",", ":"}).Draw(rt, "delim")

		mJoined := discoveryOfferMACWithKey(key, nonce, ca, port1, []string{a + delim + b})
		mSplit := discoveryOfferMACWithKey(key, nonce, ca, port1, []string{a, b})
		if mJoined == mSplit {
			rt.Fatalf("delimiter collision between [%q] and [%q, %q]", a+delim+b, a, b)
		}

		mShiftL := discoveryOfferMACWithKey(key, nonce, ca, port1, []string{a + delim + b, c})
		mShiftR := discoveryOfferMACWithKey(key, nonce, ca, port1, []string{a, b + delim + c})
		if mShiftL == mShiftR {
			rt.Fatalf("delimiter shift collision between [%q, %q] and [%q, %q]", a+delim+b, c, a, b+delim+c)
		}

		// Cross-field boundary collision between nonce and caSha256.
		mNonceCA1 := discoveryOfferMACWithKey(key, a+":"+b, c, port1, addrs)
		mNonceCA2 := discoveryOfferMACWithKey(key, a, b+":"+c, port1, addrs)
		if mNonceCA1 == mNonceCA2 {
			rt.Fatalf("cross-field collision between (nonce=%q, ca=%q) and (nonce=%q, ca=%q)", a+":"+b, c, a, b+":"+c)
		}
	})

	// Cross-check discoveryOfferMAC wrapper agrees with discoveryOfferMACWithKey using derived key.
	const code, nonce = "123456", "0123456789abcdef0123456789abcdef"
	key, err := discoveryMACKey(code, nonce)
	if err != nil {
		t.Fatalf("discoveryMACKey: %v", err)
	}
	ca := strings.Repeat("a", 64)
	addrs := []string{"192.168.1.10:21434", "[::1]:21434"}
	if got, want := discoveryOfferMAC(code, nonce, ca, 21434, addrs), discoveryOfferMACWithKey(key, nonce, ca, 21434, addrs); got != want {
		t.Fatalf("discoveryOfferMAC mismatch: got %q want %q", got, want)
	}
}

// TestPropDiscoveryProbeDedupeOversizedMAC covers INF-696-studio-remote-02:
// hub.verifyAndBuildDiscoveryOffer hashes oversized (>128 byte) MAC probes into the :sha256: namespace
// so repeated oversized probes hit the replay/dedupe cache instead of bypassing it, and short :raw: keys
// never collide with hashed oversized keys.
func TestPropDiscoveryProbeDedupeOversizedMAC(t *testing.T) {
	// 1. Real end-to-end oversized probe dedupe through verifyAndBuildDiscoveryOffer (bounded scrypt count).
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

	// Run 4 real scrypt-backed end-to-end oversized probes to keep -short and -race fast.
	for i := 0; i < 4; i++ {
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

		oversized := strings.Repeat(fmt.Sprintf("ab%02x", i), 40+i*120) // 160..1600 bytes (>128)
		if _, ok := h.verifyAndBuildDiscoveryOffer(nonce, oversized); ok {
			t.Fatalf("oversized invalid MAC unexpectedly succeeded")
		}
		h.mu.RLock()
		attemptsAfterFirst := active.failedAttempts
		h.mu.RUnlock()
		if attemptsAfterFirst != 1 {
			t.Fatalf("after first oversized probe: failedAttempts=%d, want 1", attemptsAfterFirst)
		}

		// Re-sending with uppercase and surrounding whitespace MUST hit dedupe cache (instant, no increment).
		for rep := 0; rep < 3; rep++ {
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

	// 2. Full rapid property over short (<=128) vs oversized (129..2048) MAC namespace separation
	// and fast dedupe short-circuiting inside verifyAndBuildDiscoveryOffer.
	rapid.Check(t, func(rt *rapid.T) {
		nonce := propGenValidNonce().Draw(rt, "nonce")
		longLen := rapid.IntRange(129, 2048).Draw(rt, "longLen")
		chunk := rapid.StringMatching(`[0-9a-fA-F]{4,16}`).Draw(rt, "chunk")
		longMAC := strings.Repeat(chunk, longLen/len(chunk)+1)[:longLen]
		longLower := strings.ToLower(strings.TrimSpace(longMAC))
		sum := sha256.Sum256([]byte(longLower))
		longKey := nonce + ":sha256:" + hex.EncodeToString(sum[:])

		// Construct adversarial short MACs (<= 128 bytes) trying to forge the sha256 or raw namespace.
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
			shortMAC = shortLower
		}
		shortKey := nonce + ":raw:" + shortLower

		if shortKey == longKey {
			rt.Fatalf("short :raw: key collided with oversized :sha256: key: %q", shortKey)
		}

		// Pre-seed longKey in failedProbes and verify verifyAndBuildDiscoveryOffer short-circuits immediately.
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
		if h.hasFailedDiscoveryProbe(active, shortKey) {
			rt.Fatalf("short probe key %q falsely matched oversized failedProbe %q", shortKey, longKey)
		}
		h.mu.RLock()
		attempts := active.failedAttempts
		h.mu.RUnlock()
		if attempts != 0 {
			rt.Fatalf("deduped oversized probe incremented failedAttempts to %d", attempts)
		}
	})
}

// TestPropDiscoveryNonceValidationAndMACTamperRejection covers INF-SBE-5331c3f0-02:
// validDiscoveryNonce accepts iff 16<=len<=64 and every byte is in [0-9a-fA-F_-],
// discoveryProbeMACWithKey / discoveryOfferMACWithKey are deterministic and tamper-sensitive,
// and verifyAndBuildDiscoveryOffer accepts valid offers and rejects invalid nonces / tampered MACs.
func TestPropDiscoveryNonceValidationAndMACTamperRejection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var rawNonce string
		switch rapid.IntRange(0, 3).Draw(rt, "nonceKind") {
		case 0:
			rawNonce = propGenValidNonce().Draw(rt, "validNonce")
		case 1:
			rawNonce = rapid.StringMatching(`[0-9a-fA-F_-]{0,15}`).Draw(rt, "tooShort")
		case 2:
			rawNonce = rapid.StringMatching(`[0-9a-fA-F_-]{65,80}`).Draw(rt, "tooLong")
		default:
			rawNonce = rapid.StringOfN(rapid.RuneFrom([]rune("0123456789abcdefABCDEFgGzZ-_ \t\n!@#:/")), 0, 72, 72).Draw(rt, "mixed")
		}

		wantValid := len(rawNonce) >= 16 && len(rawNonce) <= 64
		for _, r := range rawNonce {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') || r == '-' || r == '_') {
				wantValid = false
				break
			}
		}
		if got := validDiscoveryNonce(rawNonce); got != wantValid {
			rt.Fatalf("validDiscoveryNonce(%q) = %v, want %v", rawNonce, got, wantValid)
		}

		// Probe and offer MAC determinism + tamper sensitivity.
		key := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(rt, "key")
		key2 := append([]byte(nil), key...)
		flipIdx := rapid.IntRange(0, 31).Draw(rt, "flipIdx")
		key2[flipIdx] ^= 0x01

		nonce := propGenValidNonce().Draw(rt, "macNonce")
		nonceAlt := nonce[:len(nonce)-1] + map[bool]string{true: "0", false: "1"}[nonce[len(nonce)-1] != '0']
		ca := propGenHex64().Draw(rt, "ca")
		caAlt := ca[:63] + map[bool]string{true: "a", false: "b"}[ca[63] != 'a']
		port := rapid.IntRange(1, 65535).Draw(rt, "port")
		addrs := rapid.SliceOfN(rapid.SampledFrom([]string{"127.0.0.1:21434", "192.168.1.2:21434", "[::1]:21434"}), 1, 3).Draw(rt, "addrs")

		p1 := discoveryProbeMACWithKey(key, nonce)
		if p1 != discoveryProbeMACWithKey(key, nonce) {
			rt.Fatalf("discoveryProbeMACWithKey not deterministic")
		}
		if p1 == discoveryProbeMACWithKey(key2, nonce) || p1 == discoveryProbeMACWithKey(key, nonceAlt) {
			rt.Fatalf("discoveryProbeMACWithKey failed to change on key/nonce mutation")
		}

		o1 := discoveryOfferMACWithKey(key, nonce, ca, port, addrs)
		if o1 != discoveryOfferMACWithKey(key, nonce, " "+strings.ToUpper(ca)+" ", port, addrs) {
			rt.Fatalf("discoveryOfferMACWithKey failed to canonicalize caSha256")
		}
		if o1 == discoveryOfferMACWithKey(key2, nonce, ca, port, addrs) ||
			o1 == discoveryOfferMACWithKey(key, nonceAlt, ca, port, addrs) ||
			o1 == discoveryOfferMACWithKey(key, nonce, caAlt, port, addrs) ||
			o1 == discoveryOfferMACWithKey(key, nonce, ca, port, append(append([]string(nil), addrs...), "10.0.0.1:21434")) {
			rt.Fatalf("discoveryOfferMACWithKey failed to detect mutation")
		}
	})

	// Bounded end-to-end scrypt verification through verifyAndBuildDiscoveryOffer (3 draws).
	th := startTestHub(t)
	session, err := th.hub.StartPairingSession(t.Context(), PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	if _, ok := th.hub.verifyAndBuildDiscoveryOffer("short", "00"); ok {
		t.Fatalf("verifyAndBuildDiscoveryOffer accepted invalid nonce")
	}
	for i := 0; i < 3; i++ {
		nonce := fmt.Sprintf("fedcba9876543210fedcba98765432%02x", i)
		key, err := discoveryMACKey(session.Code, nonce)
		if err != nil {
			t.Fatalf("discoveryMACKey: %v", err)
		}
		validMAC := discoveryProbeMACWithKey(key, nonce)
		tampered := validMAC[:len(validMAC)-1] + map[bool]string{true: "0", false: "1"}[validMAC[len(validMAC)-1] != '0']

		if _, ok := th.hub.verifyAndBuildDiscoveryOffer(nonce, tampered); ok {
			t.Fatalf("verifyAndBuildDiscoveryOffer accepted tampered MAC")
		}
		offer, ok := th.hub.verifyAndBuildDiscoveryOffer(nonce, validMAC)
		if !ok {
			t.Fatalf("verifyAndBuildDiscoveryOffer rejected valid probe MAC")
		}
		wantOfferMAC := discoveryOfferMACWithKey(key, nonce, offer.CASha256, offer.HubPort, offer.HubAddrs)
		if offer.MAC != wantOfferMAC {
			t.Fatalf("offer MAC mismatch: got %q want %q", offer.MAC, wantOfferMAC)
		}
	}
}

// TestPropPairingLockoutThresholdAndDiscoveryDedup covers INF-SBE-5331c3f0-01:
// rapid.StateMachine verifying constant-time code rejection, idempotent discovery probe failure dedup,
// and exact lockout on the 10th distinct failure (cancelling all pending requests with ErrPairingExpired/'pairing_locked').
func TestPropPairingLockoutThresholdAndDiscoveryDedup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := &hub{
			pairRequests: make(map[string]*pendingPairing),
			peers:        make(map[string]*controlV2Peer),
			tunnels:      make(map[string]*nodeTunnel),
		}
		evCh, unsub := h.SubscribeEvents()
		defer unsub()

		code := fmt.Sprintf("%06d", rapid.IntRange(0, 999999).Draw(rt, "code"))
		active := &activePairing{
			session: PairingSession{
				Code:      code,
				ExpiresAt: time.Now().Add(5 * time.Minute),
			},
		}
		h.pairing = active

		distinctFailures := 0
		lockedOut := false
		seenProbes := make(map[string]bool)
		var pending []*pendingPairing

		drainEvents := func() []HubEvent {
			var out []HubEvent
			for {
				select {
				case ev := <-evCh:
					out = append(out, ev)
				default:
					return out
				}
			}
		}

		steps := rapid.IntRange(5, 30).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			act := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("act_%d", step))
			switch act {
			case 0:
				// Wrong code attempt via validPairingCode (mutation / prefix / suffix / empty).
				wrongKind := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("wk_%d", step))
				var wrong string
				switch wrongKind {
				case 0:
					// Single-digit mutation.
					pos := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("pos_%d", step))
					b := []byte(code)
					if b[pos] == '9' {
						b[pos] = '0'
					} else {
						b[pos]++
					}
					wrong = string(b)
				case 1:
					wrong = code[:5]
				case 2:
					wrong = code + "0"
				default:
					wrong = ""
				}

				if _, ok := h.validPairingCode(wrong); ok {
					rt.Fatalf("validPairingCode accepted wrong code %q for session %q", wrong, code)
				}
				if !lockedOut {
					distinctFailures++
					if distinctFailures >= maxPairingFailures {
						lockedOut = true
					}
				}

			case 1:
				// Fresh or repeated discovery failure via recordDiscoveryFailure.
				var probeKey string
				if len(seenProbes) > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("repeat_%d", step)) {
					for k := range seenProbes {
						probeKey = k
						break
					}
				} else {
					probeKey = fmt.Sprintf("probe-%d", step)
				}
				wasSeen := seenProbes[probeKey]
				h.recordDiscoveryFailure(active, probeKey)
				if !lockedOut && !wasSeen {
					seenProbes[probeKey] = true
					distinctFailures++
					if distinctFailures >= maxPairingFailures {
						lockedOut = true
					}
				}

			case 2:
				// Valid code check via validPairingCode.
				_, ok := h.validPairingCode(code)
				if lockedOut && ok {
					rt.Fatalf("validPairingCode accepted real code after lockout (failures=%d)", distinctFailures)
				}
				if !lockedOut && !ok {
					rt.Fatalf("validPairingCode rejected real code before lockout (failures=%d < %d)", distinctFailures, maxPairingFailures)
				}

			case 3:
				// Attach a pending pairing request (before lockout) to test cancellation on 10th failure.
				if !lockedOut {
					reqID := fmt.Sprintf("pair-req-%d", step)
					p := &pendingPairing{
						request:      PairingRequest{RequestID: reqID, Code: code},
						result:       make(chan pairingResult, 1),
						disconnected: make(chan struct{}),
					}
					h.mu.Lock()
					h.pairRequests[reqID] = p
					h.mu.Unlock()
					pending = append(pending, p)
				}

			default:
				// Verify hasFailedDiscoveryProbe matches seenProbes when not locked out.
				for k := range seenProbes {
					got := h.hasFailedDiscoveryProbe(active, k)
					if !lockedOut && !got {
						rt.Fatalf("hasFailedDiscoveryProbe(%q) = false while active", k)
					}
					if lockedOut && got {
						rt.Fatalf("hasFailedDiscoveryProbe(%q) = true after lockout cleared h.pairing", k)
					}
				}
			}

			// Verify state invariants after every step.
			h.mu.RLock()
			curPairing := h.pairing
			curFailed := active.failedAttempts
			remainingReqs := len(h.pairRequests)
			h.mu.RUnlock()

			if !lockedOut {
				if curPairing != active {
					rt.Fatalf("step %d: pairing cleared prematurely at %d failures", step, distinctFailures)
				}
				if curFailed != distinctFailures {
					rt.Fatalf("step %d: failedAttempts=%d, want %d", step, curFailed, distinctFailures)
				}
			} else {
				if curPairing != nil {
					rt.Fatalf("step %d: h.pairing not cleared on lockout (%d failures)", step, distinctFailures)
				}
				if remainingReqs != 0 {
					rt.Fatalf("step %d: %d pending requests left after lockout", step, remainingReqs)
				}
				// Verify every pending request resolved with ErrPairingExpired and 'pairing_locked' event.
				if len(pending) > 0 {
					evs := drainEvents()
					lockedEvents := 0
					for _, ev := range evs {
						if ev.Type == HubEventPairingResolved && ev.Reason == "pairing_locked" {
							lockedEvents++
						}
					}
					if lockedEvents != len(pending) {
						rt.Fatalf("step %d: got %d pairing_locked events, want %d", step, lockedEvents, len(pending))
					}
					for _, p := range pending {
						select {
						case res := <-p.result:
							if res.err != ErrPairingExpired {
								rt.Fatalf("pending request resolved with err=%v, want ErrPairingExpired", res.err)
							}
						default:
							rt.Fatalf("pending request %q not resolved on lockout", p.request.RequestID)
						}
					}
					pending = nil
				}
			}
		}
	})
}

// TestPropManualCLIJoinCommandAlwaysPinsCASha256 covers INF-SBE-5331c3f0-03:
// formatCandidateCLICommand always includes --hub and --ca-sha256 when !zeroIPReady and caSha256 != "",
// returns exact zero-IP join command when zeroIPReady==true, and buildPairingCandidates deduplicates hosts
// and falls back to 127.0.0.1 when addrs is empty.
func TestPropManualCLIJoinCommandAlwaysPinsCASha256(t *testing.T) {
	hubAddrGen := rapid.SampledFrom([]string{
		"127.0.0.1:21434",
		"192.168.1.50:21434",
		"[::1]:21434",
		"gpu-host.local:21434",
		"my host's.local:21434",
	})

	rapid.Check(t, func(rt *rapid.T) {
		codeNum := rapid.IntRange(0, 999999).Draw(rt, "codeNum")
		code := fmt.Sprintf("%06d", codeNum)
		formatted := code[:3] + "-" + code[3:]
		hubAddr := hubAddrGen.Draw(rt, "hubAddr")
		caSha := propGenHex64().Draw(rt, "caSha")
		zeroIPReady := rapid.Bool().Draw(rt, "zeroIPReady")

		cmd := formatCandidateCLICommand(formatted, hubAddr, caSha, zeroIPReady)
		if zeroIPReady {
			want := "inferyardd node join " + formatted
			if cmd != want {
				rt.Fatalf("zeroIPReady=true: got %q, want %q", cmd, want)
			}
		} else {
			if !strings.Contains(cmd, "--hub ") {
				rt.Fatalf("explicit hub command missing '--hub ': %q", cmd)
			}
			if !strings.Contains(cmd, "--ca-sha256 "+caSha) {
				rt.Fatalf("explicit hub command missing '--ca-sha256 %s': %q", caSha, cmd)
			}
			if !isSafeBareURL(hubAddr) && !strings.Contains(cmd, shellQuote(hubAddr)) {
				rt.Fatalf("unsafe hubAddr %q not shell-quoted in %q", hubAddr, cmd)
			}
		}

		// buildPairingCandidates invariants.
		addrs := rapid.SliceOfN(rapid.SampledFrom([]string{
			"192.168.1.10:21434", "192.168.1.10:9999", "10.0.0.5:21434",
			"[::1]:21434", "invalid-no-port", ":21434", "",
		}), 0, 8).Draw(rt, "addrs")
		hubPort := rapid.IntRange(1024, 65535).Draw(rt, "hubPort")
		httpPort := rapid.IntRange(1024, 65535).Draw(rt, "httpPort")

		cands := buildPairingCandidates(addrs, hubPort, httpPort, code, formatted, caSha, zeroIPReady)
		if len(cands) == 0 {
			rt.Fatalf("buildPairingCandidates returned 0 candidates for addrs=%v", addrs)
		}
		seenHosts := map[string]bool{}
		for _, c := range cands {
			if seenHosts[c.Host] {
				rt.Fatalf("duplicate candidate host %q in %+v", c.Host, cands)
			}
			seenHosts[c.Host] = true
			if !zeroIPReady && !strings.Contains(c.CLICommand, "--ca-sha256 "+caSha) {
				rt.Fatalf("candidate %+v omitted --ca-sha256", c)
			}
		}

		// When no valid host:port exists, must fall back to 127.0.0.1.
		hasValidHost := false
		for _, a := range addrs {
			if host, _, err := net.SplitHostPort(a); err == nil && host != "" {
				hasValidHost = true
				break
			}
		}
		if !hasValidHost && (len(cands) != 1 || cands[0].Host != "127.0.0.1") {
			rt.Fatalf("expected 127.0.0.1 fallback for addrs=%v, got %+v", addrs, cands)
		}
	})
}

// TestPropJoinScriptsSingleInvocationAllHubsAndSafeQuoting covers INF-SBE-56dd4632-01:
// unixJoinScript and windowsJoinScript reject CR/LF/NUL metadata, emit a single 'node join' invocation
// carrying all CandidateAddrs with pinned --code/--ca-sha256, never emit 'exit 0' in PowerShell,
// and safely quote single-quote-bearing inputs in shellQuote and powerShellQuote.
func TestPropJoinScriptsSingleInvocationAllHubsAndSafeQuoting(t *testing.T) {
	addrGen := rapid.SampledFrom([]string{
		"127.0.0.1:21434",
		"192.168.1.42:21434",
		"[::1]:21434",
		"node.example.com:21434",
		"my hub's host:21434",
		"hub with spaces:21434",
	})
	cleanMetaGen := rapid.SampledFrom([]string{
		"",
		"latest",
		"0.1.2",
		"v1.2.3",
		"modelscope",
		"hf-mirror",
		"https://mirror.example.com/path?x=1",
		"http://127.0.0.1:7890",
		"O'Brien's proxy",
	})
	badCharGen := rapid.SampledFrom([]string{"\r", "\n", "\x00"})

	rapid.Check(t, func(rt *rapid.T) {
		// 1. shellQuote and powerShellQuote safety over arbitrary strings including single quotes.
		rawStr := rapid.StringOfN(rapid.RuneFrom([]rune("abcABC019 '$\"`\\;|\t/:[]-")), 0, 40, 40).Draw(rt, "rawStr")
		sq := shellQuote(rawStr)
		if len(sq) < 2 || sq[0] != '\'' || sq[len(sq)-1] != '\'' {
			rt.Fatalf("shellQuote(%q) = %q not single-quoted", rawStr, sq)
		}
		innerSQ := strings.ReplaceAll(sq[1:len(sq)-1], `'"'"'`, "")
		if strings.Contains(innerSQ, "'") {
			rt.Fatalf("shellQuote(%q) = %q left unescaped single quote", rawStr, sq)
		}

		pq := powerShellQuote(rawStr)
		if len(pq) < 2 || pq[0] != '\'' || pq[len(pq)-1] != '\'' {
			rt.Fatalf("powerShellQuote(%q) = %q not single-quoted", rawStr, pq)
		}
		innerPQ := strings.ReplaceAll(pq[1:len(pq)-1], "''", "")
		if strings.Contains(innerPQ, "'") {
			rt.Fatalf("powerShellQuote(%q) = %q left unescaped single quote", rawStr, pq)
		}

		// 2. Valid metadata script generation invariants.
		addrs := rapid.SliceOfN(addrGen, 1, 6).Draw(rt, "addrs")
		code := fmt.Sprintf("%06d", rapid.IntRange(0, 999999).Draw(rt, "code"))
		caSha := propGenHex64().Draw(rt, "caSha")
		session := PairingSession{
			Code:           code,
			FormattedCode:  code[:3] + "-" + code[3:],
			CASha256:       caSha,
			CandidateAddrs: addrs,
		}
		version := cleanMetaGen.Draw(rt, "version")
		source := cleanMetaGen.Draw(rt, "source")
		proxy := cleanMetaGen.Draw(rt, "proxy")

		uScript, uErr := unixJoinScript(session, version, source, proxy)
		if uErr != nil {
			rt.Fatalf("unixJoinScript rejected clean metadata: %v", uErr)
		}
		wScript, wErr := windowsJoinScript(session, version, source, proxy)
		if wErr != nil {
			rt.Fatalf("windowsJoinScript rejected clean metadata: %v", wErr)
		}

		if got := strings.Count(uScript, "node join"); got != 1 {
			rt.Fatalf("unixJoinScript emitted %d 'node join' invocations, want 1", got)
		}
		if got := strings.Count(uScript, " --hub "); got != len(addrs) {
			rt.Fatalf("unixJoinScript emitted %d --hub flags, want %d", got, len(addrs))
		}
		for _, a := range addrs {
			if !strings.Contains(uScript, "--hub "+shellQuote(a)) {
				rt.Fatalf("unixJoinScript missing quoted --hub %q", a)
			}
			if !strings.Contains(wScript, powerShellQuote(a)) {
				rt.Fatalf("windowsJoinScript missing quoted hub %q", a)
			}
		}
		if !strings.Contains(uScript, "--code "+shellQuote(code)) || !strings.Contains(uScript, "--ca-sha256 "+shellQuote(caSha)) {
			rt.Fatalf("unixJoinScript missing --code or --ca-sha256")
		}
		if got := strings.Count(wScript, "node join"); got != 1 {
			rt.Fatalf("windowsJoinScript emitted %d 'node join' invocations, want 1", got)
		}
		if !strings.Contains(wScript, "@HubArgs") || !strings.Contains(wScript, "--code "+powerShellQuote(code)) || !strings.Contains(wScript, "--ca-sha256 "+powerShellQuote(caSha)) {
			rt.Fatalf("windowsJoinScript missing @HubArgs, --code, or --ca-sha256")
		}
		if strings.Contains(wScript, "exit 0") {
			rt.Fatalf("windowsJoinScript must NEVER emit 'exit 0'")
		}

		// 3. Injection rejection for CR, LF, NUL in version, source, or proxy.
		badChar := badCharGen.Draw(rt, "badChar")
		badField := rapid.IntRange(0, 2).Draw(rt, "badField")
		bv, bs, bp := version, source, proxy
		switch badField {
		case 0:
			bv = bv + badChar + "injected"
		case 1:
			bs = bs + badChar + "injected"
		default:
			bp = bp + badChar + "injected"
		}
		if _, err := unixJoinScript(session, bv, bs, bp); err == nil {
			rt.Fatalf("unixJoinScript accepted control char %q in field %d", badChar, badField)
		}
		if _, err := windowsJoinScript(session, bv, bs, bp); err == nil {
			rt.Fatalf("windowsJoinScript accepted control char %q in field %d", badChar, badField)
		}
	})
}
