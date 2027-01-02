package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

func sendPairHelloAndDecode(t *testing.T, h *testHub, code string) pairingResponse {
	t.Helper()
	conn, reader := h.dialTLS(t, nil)
	_, err := io.WriteString(conn, HandshakePairPrefix+"\n")
	must(t, err)
	must(t, writeJSONLine(conn, pairHello{
		Code: code, Hostname: "wave3-node", OS: "linux", Arch: "amd64",
		Platform: "linux/amd64", CLIVersion: "1.2.3", HardwareSummary: "Test GPU",
	}))
	return decodePairingResponse(t, reader)
}

func TestPairingDistinguishesInvalidLockedAndExpiredErrors(t *testing.T) {
	h := startTestHub(t)

	noSessResp := sendPairHelloAndDecode(t, h, "123456")
	if noSessResp.OK || noSessResp.Error != PairingErrorCodeExpired {
		t.Fatalf("no session response = %+v, want error %q", noSessResp, PairingErrorCodeExpired)
	}

	s1, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)
	wrongCode := "000000"
	if s1.Code == wrongCode {
		wrongCode = "999999"
	}

	for attempt := 1; attempt < maxPairingFailures; attempt++ {
		resp := sendPairHelloAndDecode(t, h, wrongCode)
		if resp.OK || resp.Error != PairingErrorCodeInvalid {
			t.Fatalf("attempt %d response = %+v, want error %q", attempt, resp, PairingErrorCodeInvalid)
		}
	}

	lockTriggerResp := sendPairHelloAndDecode(t, h, wrongCode)
	if lockTriggerResp.OK || lockTriggerResp.Error != PairingErrorCodeLocked {
		t.Fatalf("lockout trigger response = %+v, want error %q", lockTriggerResp, PairingErrorCodeLocked)
	}

	afterLockResp := sendPairHelloAndDecode(t, h, s1.Code)
	if afterLockResp.OK || afterLockResp.Error != PairingErrorCodeLocked {
		t.Fatalf("post-lockout response = %+v, want error %q", afterLockResp, PairingErrorCodeLocked)
	}

	s2, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: 20 * time.Millisecond})
	must(t, err)
	time.Sleep(40 * time.Millisecond)
	expiredResp := sendPairHelloAndDecode(t, h, s2.Code)
	if expiredResp.OK || expiredResp.Error != PairingErrorCodeExpired {
		t.Fatalf("expired session response = %+v, want error %q", expiredResp, PairingErrorCodeExpired)
	}
}

func TestControlV2SendsCertRevokedEventForRevokedCASignedCert(t *testing.T) {
	h := startTestHub(t)
	paired, cert := approvePairing(t, h)
	must(t, h.hub.RevokeNode(paired.NodeID))

	conn, err := DialControlV2(context.Background(), h.hub.Addr(), h.clientTLSConfig(&cert))
	must(t, err)
	defer conn.Close()

	rawHello, err := json.Marshal(ControlV2Hello{
		NodePeerInfo:    NodePeerInfo{NodeID: paired.NodeID, Hostname: "revoked-node", Platform: "linux/amd64"},
		ProtocolVersion: ProtocolVersionV2,
	})
	must(t, err)
	_ = WriteControlV2Frame(conn, ControlV2Frame{Type: ControlV2FrameHello, Data: rawHello})

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	frame, err := ReadControlV2Frame(bufio.NewReader(conn))
	if err != nil {
		t.Fatalf("expected cert revoked event frame, got err=%v", err)
	}
	if frame.Type != ControlV2FrameEvent || frame.Event != EventNodeCertRevoked || frame.Reason != NodeErrorCertRevoked {
		t.Fatalf("unexpected revoked frame: %+v", frame)
	}
}
