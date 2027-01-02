package remotenode

import (
	"crypto/tls"
	"errors"
	"fmt"
	"strings"

	"inferyard/studio/internal/remote"
)

var ErrNodeCertRevoked = errors.New(remote.NodeErrorCertRevoked)

func certRevokedError(detail string) error {
	if clean := strings.TrimSpace(detail); clean != "" && clean != remote.NodeErrorCertRevoked {
		return fmt.Errorf("%w (%s): node certificate was revoked by Hub; re-pair with 'inferyardd node join <CODE>'", ErrNodeCertRevoked, clean)
	}
	return fmt.Errorf("%w: node certificate was revoked by Hub; re-pair with 'inferyardd node join <CODE>'", ErrNodeCertRevoked)
}

func mapPairingServerErrorReason(resp PairingResponse) string {
	switch strings.TrimSpace(resp.Error) {
	case remote.PairingErrorCodeInvalid:
		return remote.PairingErrorCodeInvalid
	case remote.PairingErrorCodeLocked:
		return remote.PairingErrorCodeLocked
	case remote.PairingErrorCodeExpired:
		return remote.PairingErrorCodeExpired
	case remote.PairingErrorRejected:
		return remote.PairingErrorRejected
	default:
		return remote.PairingErrorRejected
	}
}

func isTLSCertRevokedAlert(err error) bool {
	if err == nil {
		return false
	}
	var alertErr tls.AlertError
	if errors.As(err, &alertErr) {
		return alertErr == 42 || alertErr == 44 || alertErr == 46
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "tls: certificate revoked") || strings.Contains(low, "tls: bad certificate")
}
