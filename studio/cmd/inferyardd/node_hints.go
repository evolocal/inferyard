package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"inferyard/studio/internal/remote"
	"inferyard/studio/internal/remotenode"
)

var nodeJoinFn = remotenode.Join

func nodeJoinLANFirewallHint() string {
	return fmt.Sprintf("Hint: ensure both machines are on the same LAN and allow Hub firewall port %d (TCP/UDP), or retry across networks with --tsnet.", remote.DefaultHubPort)
}

func formatNodeJoinError(err error) (int, string) {
	var pairErr *remotenode.PairingError
	if errors.As(err, &pairErr) {
		base := fmt.Sprintf("node join failed (%s): %s", pairErr.Reason, pairErr.Error())
		if hint := nodeJoinPairingReasonHint(pairErr.Reason); hint != "" {
			return 2, base + "\n" + hint
		}
		return 2, base
	}
	base := fmt.Sprintf("node join failed: %v", err)
	if isNodeJoinNetworkErr(err) {
		return 1, base + "\n" + nodeJoinLANFirewallHint()
	}
	return 1, base
}

func nodeJoinPairingReasonHint(reason string) string {
	switch strings.TrimSpace(reason) {
	case "hub_discovery_timeout", "pairing_connection_failed", "paired_hub_verification_failed":
		return nodeJoinLANFirewallHint()
	case remote.PairingErrorCodeInvalid:
		return "Hint: verify the 6-digit pairing code shown in InferYard Studio and retry."
	case remote.PairingErrorCodeLocked:
		return "Hint: pairing code was locked after repeated invalid attempts; generate a new pairing code in InferYard Studio."
	case remote.PairingErrorCodeExpired:
		return "Hint: pairing code expired or is no longer active; generate a new pairing code in InferYard Studio."
	case remote.PairingErrorRejected:
		return "Hint: pairing was declined in InferYard Studio; start a new pairing request if you intended to pair this machine."
	case "credentials_exist":
		return "Hint: existing node credentials were found; remove stale credentials before re-pairing or specify another --state-dir."
	case "tsnet_login_timeout", "tsnet_login_failed", "tsnet_start_failed":
		return "Hint: complete Tailscale authorization or check --tsnet-control-url and network connectivity, then retry."
	default:
		return ""
	}
}

func isNodeJoinNetworkErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{"timeout", "timed out", "unreachable", "connection refused", "no route", "no active"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}
