package remotenode

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/scrypt"

	"inferyard/studio/internal/remote"
)

const (
	discoveryScryptN     = 32768
	discoveryScryptR     = 8
	discoveryScryptP     = 1
	discoveryScryptDkLen = 32

	defaultDiscoveryTimeout   = 1800 * time.Millisecond
	minDiscoveryOverallBudget = 200 * time.Millisecond
	minDiscoveryRoundBudget   = 150 * time.Millisecond
	discoveryRounds           = 3
	defaultPairInfoTimeout    = 4 * time.Second
	maxPairInfoUDPBudget      = 450 * time.Millisecond
	maxPairInfoBodyBytes      = 8192
)

// DiscoverOptions configures zero-IP LAN UDP discovery.
type DiscoverOptions struct {
	Port    int
	Timeout time.Duration
	Targets []string
}

// DiscoveryResult contains verified Hub candidate addresses and pinned CA SPKI SHA-256.
type DiscoveryResult struct {
	HubAddrs []string
	CASha256 string
}

type discoveryProbeMsg struct {
	Magic string `json:"magic"`
	Nonce string `json:"nonce"`
	MAC   string `json:"mac"`
}

type discoveryOfferMsg struct {
	Magic    string   `json:"magic"`
	Nonce    string   `json:"nonce"`
	HubPort  int      `json:"hub_port"`
	HubAddrs []string `json:"hub_addrs"`
	CASha256 string   `json:"ca_sha256"`
	MAC      string   `json:"mac"`
}

// NormalizePairCode strips whitespace and hyphens and enforces a 6-digit pairing code.
func NormalizePairCode(raw string) (string, error) {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if unicode.IsSpace(r) || r == '-' {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := b.String()
	if len(cleaned) != 6 {
		return "", errors.New("pairing code must be 6 digits")
	}
	for i := range len(cleaned) {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return "", errors.New("pairing code must be 6 digits")
		}
	}
	return cleaned, nil
}

// NormalizeFingerprint strips whitespace and colons, lowercases, and validates 64 hex chars.
func NormalizeFingerprint(raw string) (string, error) {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if unicode.IsSpace(r) || r == ':' {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	cleaned := b.String()
	if len(cleaned) != 64 {
		return "", errors.New("CA fingerprint must be a SHA-256 hex value")
	}
	if _, err := hex.DecodeString(cleaned); err != nil {
		return "", errors.New("CA fingerprint must be a SHA-256 hex value")
	}
	return cleaned, nil
}

func discoveryMACKey(code, nonce string) ([]byte, error) {
	normalized, err := NormalizePairCode(code)
	if err != nil {
		return nil, err
	}
	return scrypt.Key(
		[]byte(normalized),
		[]byte("inferyard:discover:v1:"+nonce),
		discoveryScryptN,
		discoveryScryptR,
		discoveryScryptP,
		discoveryScryptDkLen,
	)
}

func discoveryProbeMACWithKey(key []byte, nonce string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("discover:" + nonce))
	return hex.EncodeToString(mac.Sum(nil))
}

func writeLenPrefixedMACField(mac hash.Hash, s string) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s)))
	_, _ = mac.Write(lenBuf[:])
	_, _ = mac.Write([]byte(s))
}

func firstHubAddrPort(hubAddrs []string) int {
	if len(hubAddrs) == 0 {
		return 0
	}
	_, portStr, err := net.SplitHostPort(hubAddrs[0])
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

func discoveryOfferMACWithKey(key []byte, nonce, caSHA256 string, hubPort int, hubAddrs []string) string {
	mac := hmac.New(sha256.New, key)
	writeLenPrefixedMACField(mac, "offer:v2")
	writeLenPrefixedMACField(mac, nonce)
	writeLenPrefixedMACField(mac, strconv.Itoa(hubPort))
	writeLenPrefixedMACField(mac, strings.ToLower(strings.TrimSpace(caSHA256)))
	var countBuf [4]byte
	binary.BigEndian.PutUint32(countBuf[:], uint32(len(hubAddrs)))
	_, _ = mac.Write(countBuf[:])
	for _, addr := range hubAddrs {
		writeLenPrefixedMACField(mac, addr)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// DiscoveryProbeMAC computes the scrypt+HMAC-SHA256 probe authenticator.
func DiscoveryProbeMAC(code, nonce string) (string, error) {
	key, err := discoveryMACKey(code, nonce)
	if err != nil {
		return "", err
	}
	return discoveryProbeMACWithKey(key, nonce), nil
}

// DiscoveryOfferMAC computes the scrypt+HMAC-SHA256 offer authenticator.
// The bound hub port is derived from hubAddrs[0] (or 0 if absent/invalid).
func DiscoveryOfferMAC(code, nonce, caSHA256 string, hubAddrs []string) (string, error) {
	key, err := discoveryMACKey(code, nonce)
	if err != nil {
		return "", err
	}
	return discoveryOfferMACWithKey(key, nonce, caSHA256, firstHubAddrPort(hubAddrs), hubAddrs), nil
}

func buildDiscoveryProbe(code string) (string, []byte, []byte, error) {
	var rawNonce [16]byte
	if _, err := rand.Read(rawNonce[:]); err != nil {
		return "", nil, nil, err
	}
	nonce := hex.EncodeToString(rawNonce[:])
	key, err := discoveryMACKey(code, nonce)
	if err != nil {
		return "", nil, nil, err
	}
	payload, err := json.Marshal(discoveryProbeMsg{
		Magic: remote.DiscoveryMagic,
		Nonce: nonce,
		MAC:   discoveryProbeMACWithKey(key, nonce),
	})
	if err != nil {
		return "", nil, nil, err
	}
	return nonce, key, payload, nil
}

func parseVerifiedOfferWithKey(
	raw, key []byte, nonce, senderHost string,
) (DiscoveryResult, bool) {
	var offer discoveryOfferMsg
	if err := json.Unmarshal(raw, &offer); err != nil {
		return DiscoveryResult{}, false
	}
	if offer.Magic != remote.DiscoveryMagic || offer.Nonce != nonce || len(offer.HubAddrs) == 0 {
		return DiscoveryResult{}, false
	}
	for _, item := range offer.HubAddrs {
		if item == "" {
			return DiscoveryResult{}, false
		}
	}
	caSHA256, err := NormalizeFingerprint(offer.CASha256)
	if err != nil {
		return DiscoveryResult{}, false
	}
	wantMAC := discoveryOfferMACWithKey(key, nonce, caSHA256, offer.HubPort, offer.HubAddrs)
	gotMAC := strings.ToLower(strings.TrimSpace(offer.MAC))
	if subtle.ConstantTimeCompare([]byte(gotMAC), []byte(wantMAC)) != 1 {
		return DiscoveryResult{}, false
	}
	ordered := make([]string, 0, len(offer.HubAddrs)+1)
	if senderHost != "" && offer.HubPort >= 1 && offer.HubPort <= 65535 {
		ordered = append(ordered, net.JoinHostPort(senderHost, strconv.Itoa(offer.HubPort)))
	}
	ordered = append(ordered, offer.HubAddrs...)
	return DiscoveryResult{
		HubAddrs: dedupeStrings(ordered),
		CASha256: caSHA256,
	}, true
}

func parseVerifiedOffer(raw []byte, code, nonce, senderHost string) (DiscoveryResult, bool) {
	key, err := discoveryMACKey(code, nonce)
	if err != nil {
		return DiscoveryResult{}, false
	}
	return parseVerifiedOfferWithKey(raw, key, nonce, senderHost)
}

func readDiscoveryOffers(
	conn net.PacketConn, key []byte, nonce string, foundCh chan<- DiscoveryResult, stop <-chan struct{},
) {
	buf := make([]byte, 4096)
	for {
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if isStopOrClosed(stop, err) {
				return
			}
			continue
		}
		if res, ok := parseVerifiedOfferWithKey(buf[:n], key, nonce, udpSenderHost(remoteAddr)); ok {
			select {
			case foundCh <- res:
			default:
			}
			return
		}
	}
}

func isStopOrClosed(stop <-chan struct{}, err error) bool {
	select {
	case <-stop:
		return true
	default:
	}
	if errors.Is(err, net.ErrClosed) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func udpSenderHost(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	if udpAddr, ok := addr.(*net.UDPAddr); ok && udpAddr.IP != nil {
		return udpAddr.IP.String()
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return ""
	}
	return host
}

// DiscoverHubLAN broadcasts an authenticated UDP probe across active LAN
// interfaces and returns the first MAC-verified Hub offer.
func DiscoverHubLAN(
	ctx context.Context, code string, opts DiscoverOptions,
) (DiscoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := NormalizePairCode(code)
	if err != nil {
		return DiscoveryResult{}, err
	}
	nonce, key, packet, err := buildDiscoveryProbe(normalized)
	if err != nil {
		return DiscoveryResult{}, err
	}
	port := opts.Port
	if port <= 0 {
		port = remote.DefaultHubPort
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultDiscoveryTimeout
	}
	sockets := openDiscoverySockets(ctx, port, opts.Targets)
	if len(sockets) == 0 {
		return DiscoveryResult{}, errors.New("no UDP discovery sockets available")
	}
	return runDiscoveryRounds(ctx, discoveryRunSpec{
		sockets: sockets,
		packet:  packet,
		key:     key,
		nonce:   nonce,
		timeout: timeout,
	})
}

type discoveryRunSpec struct {
	sockets []discoverySocketEntry
	packet  []byte
	key     []byte
	nonce   string
	timeout time.Duration
}

func runDiscoveryRounds(ctx context.Context, spec discoveryRunSpec) (DiscoveryResult, error) {
	overall := max(minDiscoveryOverallBudget, spec.timeout)
	roundBudget := max(minDiscoveryRoundBudget, spec.timeout/discoveryRounds)
	discCtx, cancel := context.WithTimeout(ctx, overall)
	defer cancel()

	stop := make(chan struct{})
	foundCh := make(chan DiscoveryResult, 1)
	var wg sync.WaitGroup
	for _, entry := range spec.sockets {
		wg.Add(1)
		go func(c net.PacketConn) {
			defer wg.Done()
			readDiscoveryOffers(c, spec.key, spec.nonce, foundCh, stop)
		}(entry.conn)
	}
	defer func() {
		close(stop)
		for _, entry := range spec.sockets {
			_ = entry.conn.Close()
		}
		wg.Wait()
	}()

	for range discoveryRounds {
		if discCtx.Err() != nil {
			break
		}
		sendDiscoveryProbeRound(spec.sockets, spec.packet)
		if res, ok := waitDiscoveryRound(discCtx, foundCh, roundBudget); ok {
			return res, nil
		}
	}
	select {
	case res := <-foundCh:
		return res, nil
	default:
		return DiscoveryResult{}, errors.New("hub discovery timed out")
	}
}

func sendDiscoveryProbeRound(sockets []discoverySocketEntry, packet []byte) {
	for _, entry := range sockets {
		for _, dest := range entry.dests {
			_, _ = entry.conn.WriteTo(packet, dest)
		}
	}
}

func waitDiscoveryRound(
	ctx context.Context, foundCh <-chan DiscoveryResult, budget time.Duration,
) (DiscoveryResult, bool) {
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case res := <-foundCh:
		return res, true
	case <-ctx.Done():
		return DiscoveryResult{}, false
	case <-timer.C:
		return DiscoveryResult{}, false
	}
}

// FetchPairInfo negotiates ca_sha256 and Hub candidate addresses from explicit
// --hub endpoints via unicast UDP first, then HTTP GET /pair-info with proxies disabled.
func FetchPairInfo(
	ctx context.Context, hubs []string, code string, timeout time.Duration,
) (DiscoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalizedCode, err := NormalizePairCode(code)
	if err != nil {
		return DiscoveryResult{}, err
	}
	normalizedHubs, err := NormalizeHubAddrsInput(hubs)
	if err != nil {
		return DiscoveryResult{}, err
	}
	if timeout <= 0 {
		timeout = defaultPairInfoTimeout
	}
	udpBudget := min(maxPairInfoUDPBudget, timeout)
	if udpRes, udpErr := DiscoverHubLAN(ctx, normalizedCode, DiscoverOptions{
		Timeout: udpBudget,
		Targets: normalizedHubs,
	}); udpErr == nil {
		merged := dedupeStrings(append(append([]string(nil), normalizedHubs...), udpRes.HubAddrs...))
		return DiscoveryResult{HubAddrs: merged, CASha256: udpRes.CASha256}, nil
	}
	return fetchPairInfoHTTP(ctx, normalizedHubs, normalizedCode, timeout)
}

func fetchPairInfoHTTP(
	ctx context.Context, hubs []string, code string, timeout time.Duration,
) (DiscoveryResult, error) {
	transport := &http.Transport{
		Proxy:       nil,
		DialContext: (&net.Dialer{Timeout: timeout}).DialContext,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for _, rawHub := range hubs {
		if ctx.Err() != nil {
			break
		}
		if res, ok := fetchSinglePairInfoHTTP(ctx, client, rawHub, code, timeout); ok {
			return res, nil
		}
	}
	return DiscoveryResult{}, errors.New("unable to negotiate pairing session with hub")
}

func fetchSinglePairInfoHTTP(
	ctx context.Context, client *http.Client, rawHub, code string, timeout time.Duration,
) (DiscoveryResult, bool) {
	host, _, err := ParseHubAddr(rawHub)
	if err != nil {
		return DiscoveryResult{}, false
	}
	var rawNonce [16]byte
	if _, err := rand.Read(rawNonce[:]); err != nil {
		return DiscoveryResult{}, false
	}
	nonce := hex.EncodeToString(rawNonce[:])
	key, err := discoveryMACKey(code, nonce)
	if err != nil {
		return DiscoveryResult{}, false
	}
	query := url.Values{
		"nonce": {nonce},
		"mac":   {discoveryProbeMACWithKey(key, nonce)},
	}.Encode()
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("http://%s/pair-info?%s", rawHub, query), nil)
	if err != nil {
		return DiscoveryResult{}, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return DiscoveryResult{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return DiscoveryResult{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPairInfoBodyBytes))
	if err != nil {
		return DiscoveryResult{}, false
	}
	verified, ok := parseVerifiedOfferWithKey(body, key, nonce, host)
	if !ok {
		return DiscoveryResult{}, false
	}
	merged := dedupeStrings(append([]string{rawHub}, verified.HubAddrs...))
	return DiscoveryResult{HubAddrs: merged, CASha256: verified.CASha256}, true
}
