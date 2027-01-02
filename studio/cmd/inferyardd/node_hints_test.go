package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"inferyard/studio/internal/remote"
	"inferyard/studio/internal/remotenode"
)

func TestNodeJoinFailureActionableHints(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode int
		needles  []string
	}{
		{
			name:     "hub_discovery_timeout",
			err:      &remotenode.PairingError{Reason: "hub_discovery_timeout", Message: "no active InferYard Studio pairing session found on LAN"},
			wantCode: 2,
			needles:  []string{"LAN", "48860", "--tsnet"},
		},
		{
			name:     "pairing_connection_failed",
			err:      &remotenode.PairingError{Reason: "pairing_connection_failed", Message: "dial tcp: i/o timeout"},
			wantCode: 2,
			needles:  []string{"LAN", "48860", "--tsnet"},
		},
		{
			name:     "pairing_code_invalid",
			err:      &remotenode.PairingError{Reason: remote.PairingErrorCodeInvalid, Message: "invalid code"},
			wantCode: 2,
			needles:  []string{"pairing_code_invalid", "6-digit"},
		},
		{
			name:     "pairing_code_locked",
			err:      &remotenode.PairingError{Reason: remote.PairingErrorCodeLocked, Message: "locked"},
			wantCode: 2,
			needles:  []string{"pairing_code_locked", "new pairing code"},
		},
		{
			name:     "pairing_expired",
			err:      &remotenode.PairingError{Reason: remote.PairingErrorCodeExpired, Message: "expired"},
			wantCode: 2,
			needles:  []string{"pairing_expired", "new pairing code"},
		},
		{
			name:     "pair_rejected",
			err:      &remotenode.PairingError{Reason: remote.PairingErrorRejected, Message: "rejected"},
			wantCode: 2,
			needles:  []string{"pair_rejected", "declined"},
		},
		{
			name:     "generic_deadline_exceeded",
			err:      context.DeadlineExceeded,
			wantCode: 1,
			needles:  []string{"48860", "--tsnet"},
		},
		{
			name:     "generic_unreachable",
			err:      errors.New("dial tcp 192.168.1.50:48860: connect: host is unreachable"),
			wantCode: 1,
			needles:  []string{"48860", "--tsnet"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := nodeJoinFn
			t.Cleanup(func() { nodeJoinFn = orig })
			nodeJoinFn = func(context.Context, remotenode.JoinOptions) (remotenode.JoinResult, error) {
				return remotenode.JoinResult{}, tc.err
			}
			var out, errBuf bytes.Buffer
			code := runNodeJoin([]string{"123-456", "--state-dir", t.TempDir(), "--no-autostart"}, &out, &errBuf)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", code, tc.wantCode, errBuf.String())
			}
			got := errBuf.String()
			for _, needle := range tc.needles {
				if !strings.Contains(got, needle) {
					t.Fatalf("stderr missing %q:\n%s", needle, got)
				}
			}
		})
	}
}
