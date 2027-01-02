package e2e

import (
	"crypto/tls"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func assertRevokedV2ReconnectClosed(t *testing.T, conn *tls.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	frame, rErr := remote.ReadControlV2Frame(conn)
	if rErr == nil {
		require(t, frame.Type == remote.ControlV2FrameEvent && frame.Event == remote.EventNodeCertRevoked && frame.Reason == remote.NodeErrorCertRevoked, "unexpected frame on revoked reconnect: %+v", frame)
		_, rErr = remote.ReadControlV2Frame(conn)
	}
	assertNonTimeoutErr(t, "revoked v2 reconnect", rErr)
}
