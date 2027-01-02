package remotenode

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func TestJoinMapsDistinctPairingErrorReasons(t *testing.T) {
	hub := startTestHub(t)

	_, err := Join(context.Background(), JoinOptions{
		Code:        "123456",
		Hubs:        []string{hub.Addr()},
		CASha256:    hub.CASha256(),
		StateDir:    t.TempDir(),
		NoAutostart: true,
	})
	var pe *PairingError
	if !errors.As(err, &pe) || pe.Reason != remote.PairingErrorCodeExpired {
		t.Fatalf("no-session Join err = %v, want reason %q", err, remote.PairingErrorCodeExpired)
	}

	sess, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	wrongCode := "000000"
	if sess.Code == wrongCode {
		wrongCode = "999999"
	}

	for attempt := 1; attempt <= 9; attempt++ {
		_, err = Join(context.Background(), JoinOptions{
			Code:        wrongCode,
			Hubs:        []string{hub.Addr()},
			CASha256:    hub.CASha256(),
			StateDir:    t.TempDir(),
			NoAutostart: true,
		})
		pe = nil
		if !errors.As(err, &pe) || pe.Reason != remote.PairingErrorCodeInvalid {
			t.Fatalf("attempt %d Join err = %v, want reason %q", attempt, err, remote.PairingErrorCodeInvalid)
		}
	}

	_, err = Join(context.Background(), JoinOptions{
		Code:        wrongCode,
		Hubs:        []string{hub.Addr()},
		CASha256:    hub.CASha256(),
		StateDir:    t.TempDir(),
		NoAutostart: true,
	})
	pe = nil
	if !errors.As(err, &pe) || pe.Reason != remote.PairingErrorCodeLocked {
		t.Fatalf("lockout Join err = %v, want reason %q", err, remote.PairingErrorCodeLocked)
	}
}

func TestAgentStopsReconnectLoopWhenCertificateRevoked(t *testing.T) {
	t.Run("active_session_revoked_exits_without_retry", func(t *testing.T) {
		hub := startTestHub(t)
		stateDir := t.TempDir()
		joined := pairTestNode(t, hub, stateDir)
		nodeID := joined.NodeID

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		connected := make(chan struct{}, 2)
		agent, err := NewAgent(AgentOptions{
			StateDir:       stateDir,
			CLIVersion:     "0.0.82",
			Logger:         logger,
			InitialBackoff: 10 * time.Millisecond,
			MaxBackoff:     20 * time.Millisecond,
			OnConnected:    func(string) { connected <- struct{}{} },
		})
		if err != nil {
			t.Fatalf("NewAgent: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		runErrCh := make(chan error, 1)
		go func() { runErrCh <- agent.Run(ctx) }()

		select {
		case <-connected:
		case <-ctx.Done():
			t.Fatal("agent failed to connect before revoke")
		}

		if err := hub.RevokeNode(nodeID); err != nil {
			t.Fatalf("RevokeNode: %v", err)
		}

		select {
		case runErr := <-runErrCh:
			if !errors.Is(runErr, ErrNodeCertRevoked) {
				t.Fatalf("Agent.Run err = %v, want ErrNodeCertRevoked", runErr)
			}
			if !strings.Contains(runErr.Error(), remote.NodeErrorCertRevoked) || !strings.Contains(runErr.Error(), "inferyardd node join") {
				t.Fatalf("Agent.Run err missing code or re-pair hint: %v", runErr)
			}
		case <-ctx.Done():
			t.Fatal("Agent.Run kept looping instead of stopping on cert revoke")
		}

		if !strings.Contains(logBuf.String(), remote.NodeErrorCertRevoked) || !strings.Contains(logBuf.String(), "inferyardd node join") {
			t.Fatalf("expected revocation log with re-pair instruction, got:\n%s", logBuf.String())
		}
	})

	t.Run("startup_with_already_revoked_cert_exits_immediately", func(t *testing.T) {
		hub := startTestHub(t)
		stateDir := t.TempDir()
		joined := pairTestNode(t, hub, stateDir)
		nodeID := joined.NodeID
		if err := hub.RevokeNode(nodeID); err != nil {
			t.Fatalf("RevokeNode: %v", err)
		}

		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		agent, err := NewAgent(AgentOptions{
			StateDir:       stateDir,
			CLIVersion:     "0.0.82",
			Logger:         logger,
			InitialBackoff: 10 * time.Millisecond,
			MaxBackoff:     20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewAgent: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		runErr := agent.Run(ctx)
		if !errors.Is(runErr, ErrNodeCertRevoked) {
			t.Fatalf("Agent.Run err = %v, want ErrNodeCertRevoked", runErr)
		}
		if strings.Contains(logBuf.String(), "remotenode_reconnect_backoff") {
			t.Fatalf("agent must not enter reconnect backoff after cert revoke:\n%s", logBuf.String())
		}
		if _, err := NewAgent(AgentOptions{StateDir: stateDir}); !errors.Is(err, ErrNodeCertRevoked) {
			t.Fatalf("second NewAgent after revoke err = %v, want ErrNodeCertRevoked", err)
		}
		plist, err := RenderLaunchAgentPlist(stateDir, nil)
		if err != nil {
			t.Fatalf("RenderLaunchAgentPlist: %v", err)
		}
		if strings.Contains(string(plist), "<key>KeepAlive</key>\n\t<true/>") || !strings.Contains(string(plist), certRevokedMarkerFilename) {
			t.Fatalf("launchd plist must guard KeepAlive on %s:\n%s", certRevokedMarkerFilename, string(plist))
		}
		unit, err := RenderSystemdUnit("/tmp/node-state", nil)
		if err != nil {
			t.Fatalf("RenderSystemdUnit: %v", err)
		}
		if !strings.Contains(unit, "RestartPreventExitStatus=78") {
			t.Fatalf("systemd unit must include RestartPreventExitStatus=78:\n%s", unit)
		}
	})
}

func TestJoinPendingCodeRotationReturnsPairingExpired(t *testing.T) {
	hub := startTestHub(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := hub.StartPairingSession(ctx, remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	events, unsub := hub.SubscribeEvents()
	defer unsub()

	resCh := make(chan error, 1)
	go func() {
		_, jErr := Join(ctx, JoinOptions{
			Code:        sess.Code,
			Hubs:        []string{hub.Addr()},
			CASha256:    hub.CASha256(),
			StateDir:    t.TempDir(),
			NoAutostart: true,
		})
		resCh <- jErr
	}()

	for {
		select {
		case ev := <-events:
			if ev.Type != remote.HubEventPairingRequested {
				continue
			}
			if _, err := hub.StartPairingSession(ctx, remote.PairingSessionOptions{TTL: time.Minute}); err != nil {
				t.Fatalf("rotate StartPairingSession: %v", err)
			}
		case jErr := <-resCh:
			var pe *PairingError
			if !errors.As(jErr, &pe) || pe.Reason != remote.PairingErrorCodeExpired {
				t.Fatalf("rotated pending join err = %v, want reason %q", jErr, remote.PairingErrorCodeExpired)
			}
			return
		case <-ctx.Done():
			t.Fatalf("timed out waiting for rotated join response: %v", ctx.Err())
		}
	}
}

func TestJoinPendingNaturalExpiryReturnsPairingExpired(t *testing.T) {
	hub := startTestHub(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	events, unsub := hub.SubscribeEvents()
	defer unsub()

	sess, err := hub.StartPairingSession(ctx, remote.PairingSessionOptions{TTL: 200 * time.Millisecond})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	resCh := make(chan error, 1)
	go func() {
		_, jErr := Join(ctx, JoinOptions{
			Code:        sess.Code,
			Hubs:        []string{hub.Addr()},
			CASha256:    hub.CASha256(),
			StateDir:    t.TempDir(),
			NoAutostart: true,
		})
		resCh <- jErr
	}()

	for {
		select {
		case ev := <-events:
			if ev.Type != remote.HubEventPairingRequested {
				continue
			}
			select {
			case jErr := <-resCh:
				var pe *PairingError
				if !errors.As(jErr, &pe) || pe.Reason != remote.PairingErrorCodeExpired {
					t.Fatalf("expired pending join err = %v, want reason %q", jErr, remote.PairingErrorCodeExpired)
				}
				return
			case <-ctx.Done():
				t.Fatalf("timed out waiting for natural expiry response: %v", ctx.Err())
			}
		case jErr := <-resCh:
			t.Fatalf("join ended before pending event: %v", jErr)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for pending event: %v", ctx.Err())
		}
	}
}
