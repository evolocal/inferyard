package remote

import (
	"net"
	"strings"
)

const (
	maxHTTPPairingFailureIPs     = 256
	maxGlobalHTTPPairingFailures = 100
)

func pairingClientIPKey(remoteAddr string) string {
	trimmed := strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		trimmed = host
	}
	trimmed = strings.ToLower(strings.Trim(strings.TrimSpace(trimmed), "[]"))
	if trimmed == "" {
		return "unknown"
	}
	return trimmed
}

func (h *hub) recordDiscoveryFailure(target *activePairing, probeKey string) {
	if target == nil {
		return
	}
	h.mu.Lock()
	if h.pairing != target {
		h.mu.Unlock()
		return
	}
	if probeKey != "" {
		if target.failedProbes == nil {
			target.failedProbes = make(map[string]struct{}, maxPairingFailures)
		}
		if _, seen := target.failedProbes[probeKey]; seen {
			h.mu.Unlock()
			return
		}
		target.failedProbes[probeKey] = struct{}{}
	}
	target.failedAttempts++
	var pending []*pendingPairing
	if target.failedAttempts >= maxPairingFailures {
		h.pairing = nil
		pending = h.drainPairRequestsLocked(target.session.Code)
	}
	h.mu.Unlock()
	h.resolvePairingErrors(pending, ErrPairingExpired, "pairing_locked")
}

func (h *hub) isHTTPPeerLockedOut(target *activePairing, peerIP string) bool {
	if target == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.pairing != target || target.httpFailuresByIP == nil {
		return false
	}
	return target.httpFailuresByIP[peerIP] >= maxPairingFailures
}

func (h *hub) recordHTTPPairingFailure(target *activePairing, peerIP string) {
	if target == nil {
		return
	}
	h.mu.Lock()
	if h.pairing != target {
		h.mu.Unlock()
		return
	}
	if target.httpFailuresByIP == nil {
		target.httpFailuresByIP = make(map[string]int, 8)
	}
	if _, exists := target.httpFailuresByIP[peerIP]; exists || len(target.httpFailuresByIP) < maxHTTPPairingFailureIPs {
		target.httpFailuresByIP[peerIP]++
	}
	target.httpFailuresTotal++
	var pending []*pendingPairing
	if target.httpFailuresTotal >= maxGlobalHTTPPairingFailures {
		h.pairing = nil
		pending = h.drainPairRequestsLocked(target.session.Code)
	}
	h.mu.Unlock()
	h.resolvePairingErrors(pending, ErrPairingExpired, "pairing_locked")
}
