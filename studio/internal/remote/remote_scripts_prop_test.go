package remote

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPropPairingLockoutThresholdAndDiscoveryDedup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := &hub{
			pairRequests: make(map[string]*pendingPairing),
			peers:        make(map[string]*controlV2Peer),
			tunnels:      make(map[string]*nodeTunnel),
		}
		evCh, unsub := h.SubscribeEvents()
		defer unsub()
		handler := h.joinHTTPHandler()

		code := fmt.Sprintf("%06d", rapid.IntRange(0, 999999).Draw(rt, "code"))
		active := &activePairing{
			session: PairingSession{
				Code:           code,
				JoinScriptUnix: "#!/bin/sh\necho ok\n",
				ExpiresAt:      time.Now().Add(5 * time.Minute),
			},
		}
		h.pairing = active

		distinctFailures := 0
		lockedOut := false
		seenProbes := make(map[string]bool)
		httpFailuresByIP := make(map[string]int)
		httpFailuresTotal := 0
		peers := []string{"192.0.2.10:40001", "192.0.2.11:40002", "192.0.2.12:40003"}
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

		checkHTTPCode := func(pathCode, remoteAddr string) int {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/"+pathCode, nil)
			req.RemoteAddr = remoteAddr
			handler.ServeHTTP(rec, req)
			return rec.Code
		}

		steps := rapid.IntRange(15, 45).Draw(rt, "steps")
		for step := range steps {
			act := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("act_%d", step))
			peerAddr := peers[rapid.IntRange(0, len(peers)-1).Draw(rt, fmt.Sprintf("peer_%d", step))]
			peerIP := pairingClientIPKey(peerAddr)
			switch act {
			case 0:
				wrongKind := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("wk_%d", step))
				var wrong string
				countsAsFailure := false
				switch wrongKind {
				case 0, 1:
					pos := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("pos_%d", step))
					b := []byte(code)
					if b[pos] == '9' {
						b[pos] = '0'
					} else {
						b[pos]++
					}
					wrong = string(b)
					countsAsFailure = true
				case 2:
					wrong = code[:5]
				default:
					wrong = code + "0"
				}

				status := checkHTTPCode(wrong, peerAddr)
				peerLocked := !lockedOut && httpFailuresByIP[peerIP] >= maxPairingFailures
				if countsAsFailure && peerLocked {
					if status != http.StatusTooManyRequests {
						rt.Fatalf("locked peer %s got status=%d for wrong code, want 429", peerIP, status)
					}
				} else if status != http.StatusNotFound {
					rt.Fatalf("joinHTTPHandler accepted wrong code %q for session %q: status=%d", wrong, code, status)
				}
				if countsAsFailure && !lockedOut && !peerLocked {
					httpFailuresByIP[peerIP]++
					httpFailuresTotal++
					if httpFailuresTotal >= maxGlobalHTTPPairingFailures {
						lockedOut = true
					}
				}

			case 1:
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
				status := checkHTTPCode(code, peerAddr)
				peerLocked := httpFailuresByIP[peerIP] >= maxPairingFailures
				switch {
				case lockedOut:
					if status != http.StatusNotFound {
						rt.Fatalf("joinHTTPHandler status=%d after session lockout, want 404", status)
					}
				case peerLocked:
					if status != http.StatusTooManyRequests {
						rt.Fatalf("joinHTTPHandler status=%d for locked peer %s, want 429", status, peerIP)
					}
				default:
					if status != http.StatusOK {
						rt.Fatalf("joinHTTPHandler rejected real code for unlocked peer %s (peerFails=%d): status=%d", peerIP, httpFailuresByIP[peerIP], status)
					}
				}

			case 3:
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
				h.mu.RLock()
				for k := range seenProbes {
					_, present := active.failedProbes[k]
					if !lockedOut && !present {
						h.mu.RUnlock()
						rt.Fatalf("failedProbes missing %q while active", k)
					}
					if lockedOut && h.pairing != nil {
						h.mu.RUnlock()
						rt.Fatalf("h.pairing remained non-nil after lockout")
					}
				}
				h.mu.RUnlock()
			}

			h.mu.RLock()
			curPairing := h.pairing
			curFailed := active.failedAttempts
			curHTTPTotal := active.httpFailuresTotal
			curHTTPPeer := active.httpFailuresByIP[peerIP]
			remainingReqs := len(h.pairRequests)
			h.mu.RUnlock()

			if !lockedOut {
				if curPairing != active {
					rt.Fatalf("step %d: pairing cleared prematurely at discovery=%d httpTotal=%d", step, distinctFailures, httpFailuresTotal)
				}
				if curFailed != distinctFailures || curHTTPTotal != httpFailuresTotal || curHTTPPeer != httpFailuresByIP[peerIP] {
					rt.Fatalf("step %d: counters=(%d,%d,%d), want (%d,%d,%d)", step, curFailed, curHTTPTotal, curHTTPPeer, distinctFailures, httpFailuresTotal, httpFailuresByIP[peerIP])
				}
			} else {
				if curPairing != nil {
					rt.Fatalf("step %d: h.pairing not cleared on lockout (%d failures)", step, distinctFailures)
				}
				if remainingReqs != 0 {
					rt.Fatalf("step %d: %d pending requests left after lockout", step, remainingReqs)
				}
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
		caSha := propRemoteHex64().Draw(rt, "caSha")
		zeroIPReady := rapid.Bool().Draw(rt, "zeroIPReady")
		hubPort := rapid.IntRange(1024, 65535).Draw(rt, "hubPort")
		httpPort := rapid.IntRange(1024, 65535).Draw(rt, "httpPort")

		hostOnly, _, err := net.SplitHostPort(hubAddr)
		if err != nil {
			rt.Fatalf("SplitHostPort(%q): %v", hubAddr, err)
		}
		joinedHub := net.JoinHostPort(hostOnly, fmt.Sprint(hubPort))
		singleCands := buildPairingCandidates([]string{hubAddr}, hubPort, httpPort, code, formatted, caSha, zeroIPReady)
		if len(singleCands) != 1 {
			rt.Fatalf("expected 1 candidate for %q, got %d", hubAddr, len(singleCands))
		}
		cmd := singleCands[0].CLICommand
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
			if !isSafeBareURL(joinedHub) && !strings.Contains(cmd, shellQuote(joinedHub)) {
				rt.Fatalf("unsafe hubAddr %q not shell-quoted in %q", joinedHub, cmd)
			}
		}

		addrs := rapid.SliceOfN(rapid.SampledFrom([]string{
			"192.168.1.10:21434", "192.168.1.10:9999", "10.0.0.5:21434",
			"[::1]:21434", "invalid-no-port", ":21434", "",
		}), 0, 8).Draw(rt, "addrs")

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

		addrs := rapid.SliceOfN(addrGen, 1, 6).Draw(rt, "addrs")
		code := fmt.Sprintf("%06d", rapid.IntRange(0, 999999).Draw(rt, "code"))
		caSha := propRemoteHex64().Draw(rt, "caSha")
		session := PairingSession{
			Code:           code,
			FormattedCode:  code[:3] + "-" + code[3:],
			CASha256:       caSha,
			CandidateAddrs: addrs,
		}
		version := cleanMetaGen.Draw(rt, "version")
		source := cleanMetaGen.Draw(rt, "source")
		proxy := cleanMetaGen.Draw(rt, "proxy")

		uScript, wScript, err := buildJoinScripts(session, version, source, proxy)
		if err != nil {
			rt.Fatalf("buildJoinScripts rejected clean metadata: %v", err)
		}

		if got := strings.Count(uScript, "node join"); got != 1 {
			rt.Fatalf("unix join script emitted %d 'node join' invocations, want 1", got)
		}
		if got := strings.Count(uScript, " --hub "); got != len(addrs) {
			rt.Fatalf("unix join script emitted %d --hub flags, want %d", got, len(addrs))
		}
		for _, a := range addrs {
			if !strings.Contains(uScript, "--hub "+shellQuote(a)) {
				rt.Fatalf("unix join script missing quoted --hub %q", a)
			}
			if !strings.Contains(wScript, powerShellQuote(a)) {
				rt.Fatalf("windows join script missing quoted hub %q", a)
			}
		}
		if !strings.Contains(uScript, "--code "+shellQuote(code)) || !strings.Contains(uScript, "--ca-sha256 "+shellQuote(caSha)) {
			rt.Fatalf("unix join script missing --code or --ca-sha256")
		}
		if got := strings.Count(wScript, "node join"); got != 1 {
			rt.Fatalf("windows join script emitted %d 'node join' invocations, want 1", got)
		}
		if !strings.Contains(wScript, "@HubArgs") || !strings.Contains(wScript, "--code "+powerShellQuote(code)) || !strings.Contains(wScript, "--ca-sha256 "+powerShellQuote(caSha)) {
			rt.Fatalf("windows join script missing @HubArgs, --code, or --ca-sha256")
		}
		if strings.Contains(wScript, "exit 0") {
			rt.Fatalf("windows join script must NEVER emit 'exit 0'")
		}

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
		if _, _, err := buildJoinScripts(session, bv, bs, bp); err == nil {
			rt.Fatalf("buildJoinScripts accepted control char %q in field %d", badChar, badField)
		}
	})
}
