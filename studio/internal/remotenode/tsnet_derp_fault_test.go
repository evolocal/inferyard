package remotenode

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"inferyard/studio/internal/remote"
)

func TestCrossDERPJoinSurvivesColdHandshakeAndHighRTT(t *testing.T) {
	stateDir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		hub := newSyntheticTSNetHub(t, "100.64.99.1:48860")
		defer hub.closeAll()

		backend := &faultInjectedTSNetBackend{
			t:        t,
			hub:      hub,
			closedCh: make(chan struct{}),
			profile: crossDERPProfile{
				authConnectDelay: 7500 * time.Millisecond,
				coldDialDelay:    4600 * time.Millisecond,
				warmDialDelay:    16 * time.Second,
				oneWayLatency:    450 * time.Millisecond,
			},
		}
		res, err := Join(context.Background(), JoinOptions{
			Code:         "123456",
			Hubs:         []string{hub.hubAddr},
			CASha256:     hub.caSHA256,
			StateDir:     stateDir,
			NoAutostart:  true,
			UseTSNet:     true,
			TSNetFactory: func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) { return backend, nil },
		})
		if err != nil {
			t.Fatalf("cross-DERP tsnet Join failed under realistic 900ms-RTT cold handshake: %v", err)
		}
		if res.NodeID != hub.nodeID {
			t.Fatalf("NodeID = %q, want %q", res.NodeID, hub.nodeID)
		}
		if hub.pairCount.Load() != 1 || hub.verifyCount.Load() != 1 {
			t.Fatalf("expected pair=1 verify=1, got pair=%d verify=%d", hub.pairCount.Load(), hub.verifyCount.Load())
		}
	})
}

func TestCrossDERPJoinFailureSurfacesStageAndCause(t *testing.T) {
	t.Run("dial_blackhole_reports_stage_and_deadline", func(t *testing.T) {
		stateDir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			hub := newSyntheticTSNetHub(t, "100.64.99.1:48860")
			defer hub.closeAll()

			backend := &faultInjectedTSNetBackend{
				t:        t,
				hub:      hub,
				closedCh: make(chan struct{}),
				profile:  crossDERPProfile{coldDialDelay: 60 * time.Second},
			}
			_, err := Join(context.Background(), JoinOptions{
				Code:         "123456",
				Hubs:         []string{hub.hubAddr},
				CASha256:     hub.caSHA256,
				StateDir:     stateDir,
				NoAutostart:  true,
				UseTSNet:     true,
				TSNetFactory: func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) { return backend, nil },
			})
			var pe *PairingError
			if !errors.As(err, &pe) || pe.Reason != "pairing_connection_failed" {
				t.Fatalf("expected pairing_connection_failed, got %v", err)
			}
			var entries []map[string]string
			if jErr := json.Unmarshal([]byte(pe.Message), &entries); jErr != nil || len(entries) != 1 {
				t.Fatalf("unexpected error JSON %q: %v", pe.Message, jErr)
			}
			detail := entries[0]["detail"]
			if !strings.Contains(detail, "dial:") || !strings.Contains(detail, "context deadline exceeded") {
				t.Fatalf("missing actionable dial timeout detail in %+v", entries[0])
			}
		})
	})

	t.Run("tls_stall_reports_stage_and_timeout", func(t *testing.T) {
		stateDir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			hub := newSyntheticTSNetHub(t, "100.64.99.1:48860")
			defer hub.closeAll()

			backend := &faultInjectedTSNetBackend{
				t:        t,
				hub:      hub,
				closedCh: make(chan struct{}),
				profile:  crossDERPProfile{stallServerTLS: true},
			}
			_, err := Join(context.Background(), JoinOptions{
				Code:           "123456",
				Hubs:           []string{hub.hubAddr},
				CASha256:       hub.caSHA256,
				StateDir:       stateDir,
				NoAutostart:    true,
				UseTSNet:       true,
				ConnectTimeout: 200 * time.Millisecond,
				TSNetFactory:   func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) { return backend, nil },
			})
			var pe *PairingError
			if !errors.As(err, &pe) || pe.Reason != "pairing_connection_failed" {
				t.Fatalf("expected pairing_connection_failed, got %v", err)
			}
			var entries []map[string]string
			if jErr := json.Unmarshal([]byte(pe.Message), &entries); jErr != nil || len(entries) != 1 {
				t.Fatalf("unexpected error JSON %q: %v", pe.Message, jErr)
			}
			detail := entries[0]["detail"]
			if !strings.Contains(detail, "tls handshake:") || (!strings.Contains(detail, "deadline exceeded") && !strings.Contains(detail, "i/o timeout")) {
				t.Fatalf("missing actionable TLS handshake timeout detail in %+v", entries[0])
			}
		})
	})
}

func TestCrossDERPAgentReconnectAndTunnelSurviveHighRTT(t *testing.T) {
	stateDir := t.TempDir()
	localLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen local target: %v", err)
	}
	t.Cleanup(func() { _ = localLn.Close() })
	go func() {
		for {
			c, aErr := localLn.Accept()
			if aErr != nil {
				return
			}
			_, _ = io.WriteString(c, "derp-tunnel-payload")
			_ = c.Close()
		}
	}()
	localPort := localLn.Addr().(*net.TCPAddr).Port

	synctest.Test(t, func(t *testing.T) {
		hub := newSyntheticTSNetHub(t, "100.64.99.1:48860")
		defer hub.closeAll()

		pingOK := make(chan struct{})
		tunnelPayload := make(chan string, 1)
		hub.onTunnelConn = func(conn *tls.Conn) {
			data, _ := io.ReadAll(conn)
			tunnelPayload <- string(data)
		}
		hub.onControlConn = func(conn *tls.Conn, reader *bufio.Reader) {
			if err := remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FramePing, RequestID: "derp-ping"}); err != nil {
				return
			}
			if pong, err := remote.ReadControlV2Frame(reader); err == nil && pong.Type == remote.ControlV2FramePong {
				close(pingOK)
			}
			_ = remote.WriteControlV2Frame(conn, remote.ControlV2Frame{
				Type:       remote.ControlV2FrameOpenTunnel,
				StreamID:   "stream-derp-1",
				ServiceID:  "svc-derp",
				TargetPort: localPort,
			})
			_, _ = io.Copy(io.Discard, reader)
		}

		certPEM, keyPEM := hub.issueClientCert(t)
		_, err := SavePairing(stateDir, PairingResponse{
			OK:            true,
			Decision:      string(remote.PairingApprove),
			NodeID:        hub.nodeID,
			CACertPEM:     string(hub.caCertPEM),
			ClientCertPEM: string(certPEM),
			ClientKeyPEM:  string(keyPEM),
			HubAddrs:      []string{},
			HubSNI:        remote.HubSNI(hub.caSHA256),
			TSNet:         &remote.TSNetRouteConfig{Enabled: true, HubAddrs: []string{hub.hubAddr}},
		}, hub.caSHA256, "none")
		if err != nil {
			t.Fatalf("SavePairing: %v", err)
		}
		creds, err := LoadCredentials(stateDir)
		if err != nil {
			t.Fatalf("LoadCredentials: %v", err)
		}
		creds.Config.HubAddrs = nil
		creds.Config.AllowedTunnelPorts = []int{localPort}
		if err := writeAtomicPrivateJSON(filepath.Join(stateDir, configFileName), creds.Config); err != nil {
			t.Fatalf("update agent_config.json: %v", err)
		}

		backend := &faultInjectedTSNetBackend{
			t:        t,
			hub:      hub,
			closedCh: make(chan struct{}),
			profile: crossDERPProfile{
				authConnectDelay: 18 * time.Second,
				coldDialDelay:    14 * time.Second,
				warmDialDelay:    12 * time.Second,
				oneWayLatency:    450 * time.Millisecond,
			},
		}
		agent, err := NewAgent(AgentOptions{
			StateDir:     stateDir,
			CLIVersion:   "0.99.0-test",
			TSNetFactory: func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) { return backend, nil },
		})
		if err != nil {
			t.Fatalf("NewAgent: %v", err)
		}
		agentCtx, cancelAgent := context.WithCancel(context.Background())
		agentDone := make(chan error, 1)
		go func() { agentDone <- agent.Run(agentCtx) }()
		defer func() {
			cancelAgent()
			_ = agent.Close()
			<-agentDone
		}()

		select {
		case <-pingOK:
		case <-time.After(45 * time.Second):
			t.Fatalf("agent failed to connect over slow cross-DERP link (control_conns=%d dials=%d)", hub.controlCount.Load(), backend.dialCount.Load())
		}
		select {
		case got := <-tunnelPayload:
			if got != "derp-tunnel-payload" {
				t.Fatalf("tunnel payload = %q, want %q", got, "derp-tunnel-payload")
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("agent tunnel failed over slow cross-DERP link (tunnels=%d dials=%d)", hub.tunnelCount.Load(), backend.dialCount.Load())
		}
		if got := backend.dialCount.Load(); got != 2 {
			t.Fatalf("expected exactly 2 tsnet dials (1 control + 1 tunnel, zero timeout retries), got %d", got)
		}
	})
}

func TestCrossDERPExplicitConnectTimeoutStillFailsFast(t *testing.T) {
	stateDir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		hub := newSyntheticTSNetHub(t, "100.64.99.1:48860")
		defer hub.closeAll()

		backend := &faultInjectedTSNetBackend{
			t:        t,
			hub:      hub,
			closedCh: make(chan struct{}),
			profile:  crossDERPProfile{coldDialDelay: 2 * time.Second},
		}
		started := time.Now()
		_, err := Join(context.Background(), JoinOptions{
			Code:           "123456",
			Hubs:           []string{hub.hubAddr},
			CASha256:       hub.caSHA256,
			StateDir:       stateDir,
			NoAutostart:    true,
			UseTSNet:       true,
			ConnectTimeout: 300 * time.Millisecond,
			TSNetFactory:   func(remote.TSNetBackendOptions) (remote.TSNetBackend, error) { return backend, nil },
		})
		if err == nil {
			t.Fatalf("expected explicit ConnectTimeout failure")
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("explicit ConnectTimeout was not honored: elapsed=%v", elapsed)
		}
	})
}
