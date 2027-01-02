package remotenode

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"inferyard/studio/internal/remote"
)

const (
	ExitCodeNodeCertRevoked   = 78
	certRevokedMarkerFilename = "cert_revoked"
)

var ErrNodeCertRevoked = errors.New(remote.NodeErrorCertRevoked)

func certRevokedMarkerPath(stateDir string) string {
	return filepath.Join(stateDir, certRevokedMarkerFilename)
}

func clientCertSerialHex(creds *Credentials) string {
	if creds == nil || creds.TLSConfig == nil || len(creds.TLSConfig.Certificates) == 0 {
		return ""
	}
	cert := creds.TLSConfig.Certificates[0]
	if cert.Leaf != nil && cert.Leaf.SerialNumber != nil {
		return strings.ToLower(cert.Leaf.SerialNumber.Text(16))
	}
	if len(cert.Certificate) == 0 {
		return ""
	}
	parsed, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || parsed.SerialNumber == nil {
		return ""
	}
	return strings.ToLower(parsed.SerialNumber.Text(16))
}

func markCertRevoked(stateDir, certSerial string) {
	dir := strings.TrimSpace(stateDir)
	serial := strings.ToLower(strings.TrimSpace(certSerial))
	if dir == "" || serial == "" || requireRealDir(dir) != nil {
		return
	}
	marker := certRevokedMarkerPath(dir)
	if isSymlinkPath(marker) {
		return
	}
	_ = os.WriteFile(marker, []byte(serial+"\n"), 0o600)
}

func clearCertRevoked(stateDir string) {
	dir := strings.TrimSpace(stateDir)
	if dir == "" || requireRealDir(dir) != nil {
		return
	}
	marker := certRevokedMarkerPath(dir)
	if !isSymlinkPath(marker) {
		_ = os.Remove(marker)
	}
}

func isCertSerialRevoked(stateDir, certSerial string) bool {
	dir := strings.TrimSpace(stateDir)
	serial := strings.ToLower(strings.TrimSpace(certSerial))
	if dir == "" || serial == "" {
		return false
	}
	raw, err := readRegularNoSymlink(certRevokedMarkerPath(dir))
	if err != nil {
		return false
	}
	return strings.ToLower(strings.TrimSpace(string(raw))) == serial
}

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
