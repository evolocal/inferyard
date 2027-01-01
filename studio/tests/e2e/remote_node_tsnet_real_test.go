package e2e

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

func resolveTSNetE2EAuthKey(getenv func(string) string, readFile func(string) ([]byte, error)) (string, error) {
	if key := strings.TrimSpace(getenv(remote.TSNetAuthKeyEnvVar)); key != "" {
		return key, nil
	}
	if key := strings.TrimSpace(getenv(remote.TSNetLegacyAuthKeyEnvVar)); key != "" {
		return key, nil
	}
	path := strings.TrimSpace(getenv("INFERYARD_TSNET_AUTHKEY_FILE"))
	if path == "" {
		return "", nil
	}
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, path[2:])
		}
	}
	raw, err := readFile(path)
	if err != nil {
		return "", fmt.Errorf("read INFERYARD_TSNET_AUTHKEY_FILE (%s): %w", path, err)
	}
	key := strings.TrimSpace(string(raw))
	if key == "" {
		return "", fmt.Errorf("INFERYARD_TSNET_AUTHKEY_FILE (%s) is empty", path)
	}
	return key, nil
}

func parseTSNetTunnelPort(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	port, err := strconv.Atoi(trimmed)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid INFERYARD_TSNET_TUNNEL_PORT %q: must be in 1..65535", raw)
	}
	return port, nil
}

func TestTSNetRealE2EHelpers(t *testing.T) {
	t.Parallel()
	key, err := resolveTSNetE2EAuthKey(
		func(k string) string {
			if k == remote.TSNetAuthKeyEnvVar {
				return " tskey-from-env "
			}
			return ""
		},
		func(string) ([]byte, error) { return nil, os.ErrNotExist },
	)
	require(t, err == nil && key == "tskey-from-env", "expected env authkey, got %q err=%v", key, err)

	tmpFile := filepath.Join(t.TempDir(), "ts-authkey")
	mustOK(t, os.WriteFile(tmpFile, []byte("tskey-from-file\n"), 0o600), "write authkey file")
	key, err = resolveTSNetE2EAuthKey(
		func(k string) string {
			if k == "INFERYARD_TSNET_AUTHKEY_FILE" {
				return tmpFile
			}
			return ""
		},
		os.ReadFile,
	)
	require(t, err == nil && key == "tskey-from-file", "expected file authkey, got %q err=%v", key, err)

	key, err = resolveTSNetE2EAuthKey(func(string) string { return "" }, os.ReadFile)
	require(t, err == nil && key == "", "expected empty authkey when unset, got %q err=%v", key, err)

	port, err := parseTSNetTunnelPort("")
	require(t, err == nil && port == 0, "expected 0 for empty tunnel port, got %d err=%v", port, err)
	port, err = parseTSNetTunnelPort("18899")
	require(t, err == nil && port == 18899, "expected 18899, got %d err=%v", port, err)
	if _, err := parseTSNetTunnelPort("70000"); err == nil {
		t.Fatalf("expected error for out-of-range tunnel port")
	}
}

func TestRemoteNodeTSNetReal(t *testing.T) {
	if strings.TrimSpace(os.Getenv("INFERYARD_TSNET_E2E")) != "1" {
		t.Skip("set INFERYARD_TSNET_E2E=1 (or run `mise run test:studio:e2e:tsnet`) to execute real-machine cross-network tsnet E2E")
	}
	authKey, err := resolveTSNetE2EAuthKey(os.Getenv, os.ReadFile)
	mustOK(t, err, "resolve tsnet auth key")
	interactive := strings.TrimSpace(os.Getenv("INFERYARD_TSNET_INTERACTIVE")) == "1"
	if authKey == "" && !interactive {
		t.Skip("set INFERYARD_TS_AUTHKEY, INFERYARD_TSNET_AUTHKEY_FILE, or INFERYARD_TSNET_INTERACTIVE=1 to run cross-network tsnet E2E")
	}
	if authKey != "" {
		t.Setenv(remote.TSNetAuthKeyEnvVar, authKey)
	}
	tunnelPort, err := parseTSNetTunnelPort(os.Getenv("INFERYARD_TSNET_TUNNEL_PORT"))
	mustOK(t, err, "parse tunnel port")
	tunnelExpect := strings.TrimSpace(os.Getenv("INFERYARD_TSNET_TUNNEL_EXPECT"))
	controlURL := strings.TrimSpace(os.Getenv("INFERYARD_TSNET_CONTROL_URL"))
	hostname := cmp.Or(
		strings.TrimSpace(os.Getenv("INFERYARD_TSNET_HOSTNAME")),
		fmt.Sprintf("inferyard-e2e-hub-%d", time.Now().Unix()%100000),
	)

	env := NewEnv(t, "")
	hub, err := remote.NewHub(remote.HubConfig{
		DataDir:        filepath.Join(t.TempDir(), "hub-tsnet"),
		ListenAddr:     "127.0.0.1:0",
		HTTPJoinAddr:   "127.0.0.1:0",
		CandidateHosts: []string{"127.0.0.1"},
		CLIVersion:     "0.0.68-e2e",
	})
	mustOK(t, err, "NewHub")
	mustOK(t, hub.Start(context.Background()), "hub.Start")
	ctrl, ok := hub.(remote.HubTSNetController)
	require(t, ok, "Hub must implement HubTSNetController")
	env.Options.RemoteHub = hub
	svc := newPairingService(t, env)
	t.Cleanup(func() {
		outCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		mustOK(t, ctrl.LogoutTSNet(outCtx), "logout tsnet Hub")
	})

	mustOK(t, ctrl.ConfigureTSNet(remote.TSNetConfig{
		Enabled:    true,
		Hostname:   hostname,
		ControlURL: controlURL,
	}), "ConfigureTSNet")

	var lastAuthURL string
	var tsStatus remote.TSNetStatus
	waitUntil(t, parseEnvDuration("INFERYARD_TSNET_LOGIN_TIMEOUT", 2*time.Minute), 200*time.Millisecond, "embedded tsnet Hub connected", func() bool {
		st := ctrl.TSNetStatus()
		tsStatus = st
		if interactive && st.State == remote.TSNetStateNeedsLogin && st.AuthURL != "" && st.AuthURL != lastAuthURL {
			lastAuthURL = st.AuthURL
			t.Logf("=== TSNET REAL E2E HUB AUTH URL === %s", st.AuthURL)
		}
		if st.State == remote.TSNetStateError {
			t.Fatalf("embedded tsnet Hub error: %s", st.Error)
		}
		return st.State == remote.TSNetStateConnected && st.ListenAddr != ""
	})

	waitTimeout := parseEnvDuration("INFERYARD_TSNET_WAIT_TIMEOUT", 3*time.Minute)
	session, apiErr := svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{TTL: max(waitTimeout+2*time.Minute, 5*time.Minute)})
	mustAPI(t, apiErr, "StartNodePairing")
	require(t, len(session.TSNetAddrs) > 0 && session.TSNetCommand != "", "missing TSNetAddrs/TSNetCommand: %+v", session)

	if readyPath := strings.TrimSpace(os.Getenv("INFERYARD_TSNET_READY_FILE")); readyPath != "" {
		_, err := writeJSONIndentFile(readyPath, map[string]any{
			"code":              session.Code,
			"formatted_code":    session.FormattedCode,
			"ca_sha256":         session.CASha256,
			"hub_sni":           session.HubSNI,
			"tsnet_ipv4":        tsStatus.IPv4,
			"tsnet_dns_name":    tsStatus.DNSName,
			"tsnet_listen_addr": tsStatus.ListenAddr,
			"tsnet_addrs":       session.TSNetAddrs,
			"tsnet_command":     session.TSNetCommand,
			"expires_at":        session.ExpiresAt.Format(time.RFC3339),
		})
		mustOK(t, err, "write INFERYARD_TSNET_READY_FILE")
	} else {
		t.Logf("=== TSNET REAL E2E HUB READY === code=%s addr=%s cmd=%s", session.FormattedCode, tsStatus.ListenAddr, session.TSNetCommand)
	}

	var pairReq remote.PairingRequest
	waitUntil(t, waitTimeout, 150*time.Millisecond, "remote tsnet peer pairing request", func() bool {
		if pending := svc.PendingPairingRequests(); len(pending) > 0 {
			pairReq = pending[0]
			return true
		}
		return false
	})
	require(t, pairReq.SourceHint == "Tailscale", "expected SourceHint=Tailscale, got %q (source_ip=%q)", pairReq.SourceHint, pairReq.SourceIP)

	creds, apiErr := svc.DecideNodePairing(remote.PairingDecision{
		RequestID:   pairReq.RequestID,
		Option:      remote.PairingApprove,
		DisplayName: "TSNet-Real-E2E-Peer",
	})
	mustAPI(t, apiErr, "DecideNodePairing")

	evidence := map[string]any{
		"node_id":          creds.NodeID,
		"hostname":         pairReq.Hostname,
		"platform":         pairReq.Platform,
		"source_ip":        pairReq.SourceIP,
		"source_hint":      pairReq.SourceHint,
		"hub_tsnet_ipv4":   tsStatus.IPv4,
		"hub_tsnet_dns":    tsStatus.DNSName,
		"hub_tsnet_listen": tsStatus.ListenAddr,
		"tunnel_checked":   false,
		"device_rpc_ok":    false,
	}

	if strings.TrimSpace(os.Getenv("INFERYARD_TSNET_SKIP_AGENT")) != "1" {
		waitNode(t, svc, creds.NodeID, parseEnvDuration("INFERYARD_TSNET_AGENT_TIMEOUT", 90*time.Second), 200*time.Millisecond, "tsnet peer online", func(s core.NodeSnapshot) bool {
			return s.Online
		})
		peer, ok := hub.Peer(creds.NodeID)
		require(t, ok && peer.Connected(), "peer %s not connected on hub", creds.NodeID)
		require(t, peer.Info().RouteKind == remote.RouteKindTailscale, "expected RouteKind=%q, got %q", remote.RouteKindTailscale, peer.Info().RouteKind)
		evidence["route_kind"] = peer.Info().RouteKind
		evidence["peer_remote_addr"] = peer.Info().RemoteAddr

		devResp, apiErr := svc.RefreshNodeDevice(context.Background(), creds.NodeID)
		require(t, apiErr == nil && len(devResp.Snapshot) > 0, "cross-network RefreshNodeDevice failed: %+v %#v", devResp, apiErr)
		evidence["device_rpc_ok"] = true
		evidence["snapshot_bytes"] = len(devResp.Snapshot)

		if tunnelPort > 0 {
			tun, tErr := hub.OpenTunnel(context.Background(), remote.OpenTunnelRequest{
				NodeID:     creds.NodeID,
				ServiceID:  "tsnet-real-e2e",
				RemotePort: tunnelPort,
			})
			mustOK(t, tErr, "OpenTunnel over tsnet")
			defer func() { mustOK(t, hub.CloseTunnel(tun.TunnelID), "close tsnet tunnel") }()

			httpClient := &http.Client{Timeout: 15 * time.Second}
			resp, gErr := httpClient.Get(strings.TrimSuffix(tun.LocalURL, "/v1") + "/")
			mustOK(t, gErr, "HTTP GET via tsnet tunnel")
			body, rErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			mustOK(t, rErr, "read tunnel HTTP body")
			require(t, resp.StatusCode == http.StatusOK, "tunnel HTTP status = %d, want 200 (body=%q)", resp.StatusCode, string(body))
			if tunnelExpect != "" {
				require(t, strings.Contains(string(body), tunnelExpect), "tunnel HTTP body %q missing %q", string(body), tunnelExpect)
			}
			evidence["tunnel_checked"] = true
			evidence["tunnel_port"] = tunnelPort
			evidence["tunnel_status"] = resp.StatusCode
			evidence["tunnel_body"] = strings.TrimSpace(string(body))
		}
	}

	if evPath := strings.TrimSpace(os.Getenv("INFERYARD_TSNET_EVIDENCE_FILE")); evPath != "" {
		_, err := writeJSONIndentFile(evPath, evidence)
		mustOK(t, err, "write INFERYARD_TSNET_EVIDENCE_FILE")
	}
}
