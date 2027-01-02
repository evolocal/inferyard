package remote

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"time"
)

const (
	maxHTTPPairingFailureIPs     = 256
	maxGlobalHTTPPairingFailures = 100

	PairingErrorCodeInvalid = "pairing_code_invalid"
	PairingErrorCodeLocked  = "pairing_code_locked"
	PairingErrorCodeExpired = "pairing_expired"
	PairingErrorRejected    = "pair_rejected"
	NodeErrorCertRevoked    = "node_cert_revoked"
	EventNodeCertRevoked    = "node.cert_revoked"
)

var ErrNodeCertRevoked = errors.New(NodeErrorCertRevoked)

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
		h.pairingLockedUntil = target.session.ExpiresAt
		pending = h.drainPairRequestsLocked(target.session.Code)
	}
	h.mu.Unlock()
	h.resolvePairingErrors(pending, ErrPairingExpired, "pairing_locked")
}

func (h *hub) validatePairingAttempt(rawCode string) (PairingSession, string, string) {
	code, codeErr := normalizePairCode(rawCode)
	active, session, ok := h.activePairingHandle()
	if !ok {
		h.mu.Lock()
		locked := !h.pairingLockedUntil.IsZero() && time.Now().Before(h.pairingLockedUntil)
		if !locked && !h.pairingLockedUntil.IsZero() {
			h.pairingLockedUntil = time.Time{}
		}
		h.mu.Unlock()
		if locked {
			return PairingSession{}, "", PairingErrorCodeLocked
		}
		return PairingSession{}, "", PairingErrorCodeExpired
	}
	if codeErr == nil && subtle.ConstantTimeCompare([]byte(session.Code), []byte(code)) == 1 {
		return session, code, ""
	}
	h.recordDiscoveryFailure(active, "")
	h.mu.RLock()
	lockedNow := h.pairing != active && !h.pairingLockedUntil.IsZero() && time.Now().Before(h.pairingLockedUntil)
	h.mu.RUnlock()
	if lockedNow {
		return PairingSession{}, "", PairingErrorCodeLocked
	}
	return PairingSession{}, "", PairingErrorCodeInvalid
}

func closeControlAuthFailure(conn *tls.Conn, err error) {
	if errors.Is(err, ErrNodeCertRevoked) {
		_ = conn.SetDeadline(time.Now().Add(supersededFlushTimeout))
		_ = WriteControlV2Frame(conn, ControlV2Frame{
			Type:   ControlV2FrameEvent,
			Event:  EventNodeCertRevoked,
			Reason: NodeErrorCertRevoked,
		})
		_ = conn.CloseWrite()
		var drain [512]byte
		_, _ = conn.Read(drain[:])
	}
	_ = conn.Close()
}

func closeRevokedPeer(peer *controlV2Peer) error {
	ctx, cancel := context.WithTimeout(context.Background(), supersededFlushTimeout)
	if peer.enqueueHigh(ctx, ControlV2Frame{
		Type:   ControlV2FrameEvent,
		Event:  EventNodeCertRevoked,
		Reason: NodeErrorCertRevoked,
	}) == nil {
		t := time.NewTimer(supersededFlushTimeout)
		select {
		case <-peer.done:
		case <-t.C:
		}
		t.Stop()
	}
	cancel()
	if err := peer.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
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
		h.pairingLockedUntil = target.session.ExpiresAt
		pending = h.drainPairRequestsLocked(target.session.Code)
	}
	h.mu.Unlock()
	h.resolvePairingErrors(pending, ErrPairingExpired, "pairing_locked")
}

func pairingResultErrorCode(err error, reason string) string {
	switch strings.TrimSpace(reason) {
	case "pairing_locked", PairingErrorCodeLocked:
		return PairingErrorCodeLocked
	case PairingErrorCodeExpired:
		return PairingErrorCodeExpired
	case string(PairingReject), PairingErrorRejected:
		return PairingErrorRejected
	}
	switch {
	case errors.Is(err, ErrPairingExpired):
		return PairingErrorCodeExpired
	case errors.Is(err, ErrPairingRejected):
		return PairingErrorRejected
	default:
		return PairingErrorRejected
	}
}

func pairingWireErrorCode(result pairingResult) string {
	if code := strings.TrimSpace(result.errorCode); code != "" {
		return code
	}
	return pairingResultErrorCode(result.err, "")
}

func (h *hub) writePairingResult(conn *tls.Conn, result pairingResult) {
	_ = conn.SetWriteDeadline(time.Now().Add(peerWriteTimeout))
	if result.err != nil {
		dec := result.decision
		if dec == "" {
			dec = PairingReject
		}
		_ = writeJSONLine(conn, map[string]any{"ok": false, "decision": dec, "error": pairingWireErrorCode(result)})
		return
	}
	issued := result.issued
	tsAddrs, tsControlURL := h.activeTSNetAddresses()
	respPayload := map[string]any{
		"ok": true, "decision": PairingApprove, "node_id": issued.NodeID, "ca_cert_pem": string(issued.CAPEM),
		"client_cert_pem": string(issued.CertPEM), "client_key_pem": string(issued.KeyPEM),
		"hub_addrs": h.candidateAddresses(listenerPort(h.Addr())), "hub_sni": h.ca.hubSNI(),
		"cert_serial": issued.Serial, "cert_fingerprint": issued.Fingerprint,
	}
	if len(tsAddrs) > 0 {
		respPayload["tsnet"] = TSNetRouteConfig{
			Enabled:    true,
			HubAddrs:   tsAddrs,
			ControlURL: tsControlURL,
		}
	}
	_ = writeJSONLine(conn, respPayload)
}

func (h *hub) expirePendingPairing(requestID string, pending *pendingPairing) (pairingResult, bool) {
	h.mu.Lock()
	current := h.pairRequests[requestID]
	if current == pending {
		delete(h.pairRequests, requestID)
		if h.pairing != nil && !time.Now().Before(h.pairing.session.ExpiresAt) {
			h.pairing = nil
		}
	}
	h.mu.Unlock()
	if current == pending {
		h.resolvePairingErrors([]*pendingPairing{pending}, ErrPairingExpired, PairingErrorCodeExpired)
		return pairingResult{decision: PairingReject, err: ErrPairingExpired, errorCode: PairingErrorCodeExpired}, true
	}
	return pairingResult{}, false
}
