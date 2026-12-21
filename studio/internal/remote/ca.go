package remote

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type certificateAuthority struct {
	dir                string
	key                ed25519.PrivateKey
	cert               *x509.Certificate
	certPEM            []byte
	pool               *x509.CertPool
	mu                 sync.RWMutex
	revoked            map[string]bool
	allowedAfterRevoke map[string]string
}

type persistedRevocations struct {
	Revoked            []string          `json:"revoked"`
	AllowedAfterRevoke map[string]string `json:"allowed_after_revoke,omitempty"`
}

type issuedClientCredentials struct {
	NodeID, Serial, Fingerprint string
	CertPEM, KeyPEM, CAPEM      []byte
}

func loadCertificateAuthority(dataDir string) (*certificateAuthority, error) {
	dir := filepath.Join(dataDir, "ca")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create CA directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	ca := &certificateAuthority{dir: dir, revoked: map[string]bool{}, allowedAfterRevoke: map[string]string{}}
	keyPath, certPath := filepath.Join(dir, "root-key.pem"), filepath.Join(dir, "root-cert.pem")
	keyData, keyErr := os.ReadFile(keyPath)
	certData, certErr := os.ReadFile(certPath)
	switch {
	case keyErr == nil && certErr == nil:
		kb, _ := pem.Decode(keyData)
		cb, _ := pem.Decode(certData)
		if kb == nil || cb == nil {
			return nil, fmt.Errorf("invalid CA PEM data")
		}
		parsedKey, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse CA key: %w", err)
		}
		priv, ok := parsedKey.(ed25519.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("CA key is not Ed25519")
		}
		cert, err := x509.ParseCertificate(cb.Bytes)
		if err != nil || !cert.IsCA || !priv.Public().(ed25519.PublicKey).Equal(cert.PublicKey) {
			return nil, fmt.Errorf("invalid CA certificate or key mismatch")
		}
		ca.key, ca.cert, ca.certPEM = priv, cert, certData
	case !os.IsNotExist(keyErr) || !os.IsNotExist(certErr):
		return nil, fmt.Errorf("CA key and certificate must both exist")
	default:
		der, priv, _, err := ca.createSignedCert("InferYard Studio Root CA", 10, true, 0, nil)
		if err != nil {
			return nil, err
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		if ca.cert, err = x509.ParseCertificate(der); err != nil {
			return nil, err
		}
		ca.key, ca.certPEM = priv, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		if err = writePrivateFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})); err != nil {
			return nil, err
		}
		if err = writePrivateFile(certPath, ca.certPEM); err != nil {
			return nil, err
		}
	}
	ca.pool = x509.NewCertPool()
	ca.pool.AddCert(ca.cert)
	if err := os.Chmod(keyPath, 0o600); err != nil {
		return nil, err
	}
	if data, err := os.ReadFile(filepath.Join(dir, "revoked.json")); err == nil {
		var s persistedRevocations
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, fmt.Errorf("decode revoked nodes: %w", err)
		}
		for _, id := range s.Revoked {
			ca.revoked[id] = true
		}
		for id, serial := range s.AllowedAfterRevoke {
			if serial != "" {
				ca.allowedAfterRevoke[id] = serial
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return ca, nil
}

func (ca *certificateAuthority) createSignedCert(cn string, years int, isCA bool, usage x509.ExtKeyUsage, mutate func(*x509.Certificate)) ([]byte, ed25519.PrivateKey, *big.Int, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, nil, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: cn}, NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(years, 0, 0)}
	parent, signer := ca.cert, ca.key
	if isCA {
		tmpl.KeyUsage, tmpl.BasicConstraintsValid, tmpl.IsCA, tmpl.MaxPathLenZero = x509.KeyUsageCertSign|x509.KeyUsageCRLSign, true, true, true
		parent, signer = tmpl, priv
	} else {
		tmpl.KeyUsage, tmpl.ExtKeyUsage = x509.KeyUsageDigitalSignature, []x509.ExtKeyUsage{usage}
	}
	if mutate != nil {
		mutate(tmpl)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	return der, priv, serial, err
}

// HubSNI returns the deterministic DNS SAN embedded in every Hub server
// certificate so pairing and reconnect verify the exact Hub identity regardless
// of NAT, Tailscale MagicDNS, or dynamic IP changes.
func HubSNI(caSHA256 string) string {
	cleaned := strings.ToLower(strings.TrimSpace(caSHA256))
	if len(cleaned) < 16 {
		return ""
	}
	for _, r := range cleaned[:16] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return ""
		}
	}
	return "hub-" + cleaned[:16] + ".inferyard.internal"
}

func (ca *certificateAuthority) sha256() string {
	d := sha256.Sum256(ca.cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(d[:])
}

func (ca *certificateAuthority) hubSNI() string { return HubSNI(ca.sha256()) }

func (ca *certificateAuthority) serverCertificate(hosts []string) (tls.Certificate, error) {
	der, priv, _, err := ca.createSignedCert("InferYard Studio Hub", 1, false, x509.ExtKeyUsageServerAuth, func(tmpl *x509.Certificate) {
		seen := map[string]bool{}
		allHosts := append(slices.Clone(hosts), "localhost", "127.0.0.1", "::1")
		if sni := ca.hubSNI(); sni != "" {
			allHosts = append(allHosts, sni)
		}
		for _, host := range allHosts {
			host = strings.TrimSpace(strings.Trim(host, "[]"))
			if host == "" || seen[host] {
				continue
			}
			seen[host] = true
			if ip := net.ParseIP(host); ip != nil {
				tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
			} else if validDNSName(host) {
				tmpl.DNSNames = append(tmpl.DNSNames, host)
			}
		}
	})
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: priv, Leaf: leaf}, nil
}

func (ca *certificateAuthority) issueNode(nodeID string) (issuedClientCredentials, error) {
	if !validTokenID(nodeID) {
		return issuedClientCredentials{}, fmt.Errorf("invalid node ID")
	}
	der, priv, serial, err := ca.createSignedCert(nodeID, 2, false, x509.ExtKeyUsageClientAuth, nil)
	if err != nil {
		return issuedClientCredentials{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return issuedClientCredentials{}, err
	}
	ca.mu.Lock()
	if ca.revoked[nodeID] {
		ca.allowedAfterRevoke[nodeID] = serial.String()
		if err := ca.persistRevocationsLocked(); err != nil {
			ca.mu.Unlock()
			return issuedClientCredentials{}, err
		}
	}
	ca.mu.Unlock()
	digest := sha256.Sum256(der)
	return issuedClientCredentials{
		NodeID: nodeID, Serial: serial.String(), Fingerprint: hex.EncodeToString(digest[:]),
		CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		KeyPEM:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), CAPEM: ca.certPEM,
	}, nil
}

func (ca *certificateAuthority) verifyPeer(certs []*x509.Certificate) (string, error) {
	if len(certs) == 0 {
		return "", fmt.Errorf("client certificate required")
	}
	leaf, nodeID := certs[0], certs[0].Subject.CommonName
	ca.mu.RLock()
	revoked, allowed := ca.revoked[nodeID], ca.allowedAfterRevoke[nodeID]
	ca.mu.RUnlock()
	if !validTokenID(nodeID) || (revoked && (allowed == "" || leaf.SerialNumber == nil || leaf.SerialNumber.String() != allowed)) {
		return "", fmt.Errorf("node certificate revoked or invalid")
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca.pool, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return "", fmt.Errorf("verify node certificate: %w", err)
	}
	return nodeID, nil
}

func (ca *certificateAuthority) revoke(nodeID string) error {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	ca.revoked[nodeID] = true
	delete(ca.allowedAfterRevoke, nodeID)
	return ca.persistRevocationsLocked()
}

func (ca *certificateAuthority) persistRevocationsLocked() error {
	payload := persistedRevocations{Revoked: slices.Sorted(maps.Keys(ca.revoked))}
	if len(ca.allowedAfterRevoke) > 0 {
		payload.AllowedAfterRevoke = ca.allowedAfterRevoke
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(ca.dir, "revoked.json"), append(data, '\n'))
}

func writePrivateFile(path string, data []byte) (retErr error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if retErr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err = os.Chmod(tmpName, 0o600); err == nil {
		if _, err = tmp.Write(data); err == nil {
			if err = tmp.Sync(); err == nil {
				err = tmp.Close()
			}
		}
	}
	if err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func validDNSName(host string) bool {
	if len(host) == 0 || len(host) > 253 || strings.ContainsAny(host, "/\\@: \t\r\n") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") ||
			strings.IndexFunc(label, func(r rune) bool { return !isASCIIAlphaNum(r) && r != '-' && r != '_' }) >= 0 {
			return false
		}
	}
	return true
}

func validTokenID(id string) bool {
	return len(id) >= 1 && len(id) <= 128 && strings.IndexFunc(id, func(r rune) bool { return !isASCIIAlphaNum(r) && r != '-' && r != '_' && r != '.' }) < 0
}
