package remote

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ProtocolVersionV2               = 2
	HandshakePairPrefix             = "INFERYARD_PAIR 1"
	HandshakeControlV2Prefix        = "INFERYARD_CONTROL 2"
	HandshakeTunnelPrefix           = "INFERYARD_TUNNEL 1 "
	DiscoveryMagic                  = "INFERYARD_DISCOVER_V1"
	DiscoveryMulticastAddr          = "239.255.48.86"
	DefaultHubPort                  = 48860
	DefaultTunnelMin                = 18001
	DefaultTunnelMax                = 18099
	DefaultPairTTL                  = 5 * time.Minute
	MaxControlLineBytes             = 16 * 1024 * 1024
	peerHeartbeatInterval           = 30 * time.Second
	peerReadTimeout                 = 90 * time.Second
	peerWriteTimeout                = 15 * time.Second
	rpcCancelEnqueueTimeout         = 100 * time.Millisecond
	supersededFlushTimeout          = 250 * time.Millisecond
	defaultProgressCoalesceInterval = 15 * time.Millisecond

	MethodNodePing           = "node.ping"
	MethodNodeDeviceCheck    = "node.device_check"
	MethodNodeAssetsScan     = "node.assets_scan"
	MethodNodeModelRootsGet  = "node.model_roots_get"
	MethodNodeModelRootsSet  = "node.model_roots_set"
	MethodNodeWorkspaceSet   = "node.workspace_set"
	MethodNodeDownloadStart  = "node.download_start"
	MethodNodeDownloadList   = "node.download_list"
	MethodNodeDownloadCancel = "node.download_cancel"
	MethodNodeAssetDelete    = "node.asset_delete"
	MethodNodeCLIUpgrade     = "node.cli_upgrade"
	MethodServiceList        = "service.list"
	MethodServiceStart       = "service.start"
	MethodServiceStop        = "service.stop"
	MethodServiceLogs        = "service.logs"
	MethodJobList            = "job.list"
	MethodJobStart           = "job.start"
	MethodJobCancel          = "job.cancel"
	MethodJobProgress        = "job.progress"
	MethodAgentBenchDrivers  = "agent_bench.drivers"
	MethodAgentBenchStart    = "agent_bench.start"
	MethodAgentBenchRead     = "agent_bench.read"
	MethodReportList         = "report.list"
	MethodReportExport       = "report.export"
	MethodWorkspaceClean     = "workspace.clean"

	EventServiceUpdated  = "service.updated"
	EventServiceExited   = "service.exited"
	EventJobUpdated      = "job.updated"
	EventJobProgress     = "job.progress"
	EventDeviceUpdated   = "device.updated"
	EventDownloadUpdated = "download.updated"
	EventPeerSuperseded  = "peer.superseded"
)

type PairingOption string

const (
	PairingApprove PairingOption = "approve_pair"
	PairingReject  PairingOption = "reject_pair"
)

var (
	ErrPeerOffline         = errors.New("remote node peer offline")
	ErrNodeOffline         = errors.New("remote node offline")
	ErrUnauthorized        = errors.New("remote node unauthorized")
	ErrCLIOutdated         = errors.New("remote node CLI outdated")
	ErrPlatformUnknown     = errors.New("remote node platform unknown")
	ErrPairingExpired      = errors.New("pairing session expired or unknown")
	ErrPairingRejected     = errors.New("pairing request rejected")
	ErrInvalidOption       = errors.New("invalid explicit decision option")
	ErrInvalidNodeEndpoint = errors.New("invalid remote node endpoint")
	ErrInvalidWorkspace    = errors.New("invalid remote workspace")
	ErrTunnelNotFound      = errors.New("tunnel not found")
	ErrTunnelPortExhaust   = errors.New("no available local tunnel ports")
	ErrRPCNotFound         = errors.New("RPC request not found")
	ErrDuplicateRequestID  = errors.New("duplicate RPC request ID")
)

type HubConfig struct {
	DataDir, ListenAddr, HTTPJoinAddr, UDPJoinAddr string
	TunnelPortMin, TunnelPortMax                   int
	CLIVersion, DownloadSource, DownloadProxy      string
	CandidateHosts                                 []string
	TSNet                                          TSNetConfig
	TSNetFactory                                   TSNetBackendFactory
}

type PairingSessionOptions struct {
	TTL                                       time.Duration
	CLIVersion, DownloadSource, DownloadProxy string
}

type PairingCandidate struct {
	Host           string `json:"host"`
	Network        string `json:"network,omitempty"`
	CLICommand     string `json:"cli_command"`
	UnixCommand    string `json:"unix_command"`
	WindowsCommand string `json:"windows_command"`
}

type PairingSession struct {
	Code           string             `json:"code"`
	FormattedCode  string             `json:"formatted_code"`
	CASha256       string             `json:"ca_sha256"`
	HubSNI         string             `json:"hub_sni,omitempty"`
	CandidateAddrs []string           `json:"candidate_addrs"`
	TSNetAddrs     []string           `json:"tsnet_addrs,omitempty"`
	TSNetCommand   string             `json:"tsnet_command,omitempty"`
	CLICommand     string             `json:"cli_command"`
	Candidates     []PairingCandidate `json:"candidates,omitempty"`
	UnixCommand    string             `json:"unix_command"`
	WindowsCommand string             `json:"windows_command"`
	JoinScriptUnix string             `json:"join_script_unix"`
	JoinScriptWin  string             `json:"join_script_win"`
	CreatedAt      time.Time          `json:"created_at"`
	ExpiresAt      time.Time          `json:"expires_at"`
}

type PairingRequest struct {
	RequestID       string          `json:"request_id"`
	Code            string          `json:"code"`
	FormattedCode   string          `json:"formatted_code"`
	Hostname        string          `json:"hostname"`
	OS              string          `json:"os"`
	Arch            string          `json:"arch"`
	Platform        string          `json:"platform"`
	CLIVersion      string          `json:"cli_version"`
	HardwareSummary string          `json:"hardware_summary"`
	SourceIP        string          `json:"source_ip"`
	SourceHint      string          `json:"source_hint,omitempty"`
	AutostartMode   string          `json:"autostart_mode,omitempty"`
	DeviceSnapshot  json.RawMessage `json:"device_snapshot,omitempty"`
	RequestedAt     time.Time       `json:"requested_at"`
	Options         []PairingOption `json:"options"`
}

type PairingDecision struct {
	RequestID   string        `json:"request_id"`
	Option      PairingOption `json:"option"`
	DisplayName string        `json:"display_name,omitempty"`
}

type PairedNodeCredentials struct {
	NodeID          string          `json:"node_id"`
	DisplayName     string          `json:"display_name"`
	Hostname        string          `json:"hostname"`
	OS              string          `json:"os"`
	Arch            string          `json:"arch"`
	Platform        string          `json:"platform"`
	CLIVersion      string          `json:"cli_version"`
	HardwareSummary string          `json:"hardware_summary"`
	CertSerial      string          `json:"cert_serial"`
	CertFingerprint string          `json:"cert_fingerprint"`
	PairedAt        time.Time       `json:"paired_at"`
	DeviceSnapshot  json.RawMessage `json:"device_snapshot,omitempty"`
}

type NodePeerInfo struct {
	NodeID             string          `json:"node_id"`
	Hostname           string          `json:"hostname"`
	OS                 string          `json:"os"`
	Arch               string          `json:"arch"`
	Platform           string          `json:"platform"`
	CLIVersion         string          `json:"cli_version"`
	HardwareSummary    string          `json:"hardware_summary"`
	RemoteAddr         string          `json:"remote_addr"`
	Transport          string          `json:"transport"`
	RouteKind          string          `json:"route_kind,omitempty"`
	AutostartInstalled bool            `json:"autostart_installed"`
	ConnectedAt        time.Time       `json:"connected_at"`
	LastHeartbeatAt    time.Time       `json:"last_heartbeat_at"`
	DeviceSnapshot     json.RawMessage `json:"device_snapshot,omitempty"`
}

type OpenTunnelRequest struct {
	NodeID     string `json:"node_id"`
	NodeName   string `json:"node_name,omitempty"`
	ServiceID  string `json:"service_id"`
	ModelName  string `json:"model_name,omitempty"`
	EngineName string `json:"engine_name,omitempty"`
	RemotePort int    `json:"remote_port"`
	LocalPort  int    `json:"local_port,omitempty"`
}

type TunnelInfo struct {
	TunnelID    string    `json:"tunnel_id"`
	NodeID      string    `json:"node_id"`
	NodeName    string    `json:"node_name,omitempty"`
	ServiceID   string    `json:"service_id"`
	ModelName   string    `json:"model_name,omitempty"`
	EngineName  string    `json:"engine_name,omitempty"`
	LocalPort   int       `json:"local_port"`
	LocalURL    string    `json:"local_url"`
	RemotePort  int       `json:"remote_port"`
	ActiveConns int64     `json:"active_conns"`
	CreatedAt   time.Time `json:"created_at"`
}

type RPCError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

type HubEventType string

const (
	HubEventPairingRequested HubEventType = "pairing.requested"
	HubEventPairingResolved  HubEventType = "pairing.resolved"
	HubEventPeerConnected    HubEventType = "peer.connected"
	HubEventPeerDisconnected HubEventType = "peer.disconnected"
	HubEventPeerEvent        HubEventType = "peer.event"
	HubEventTunnelOpened     HubEventType = "tunnel.opened"
	HubEventTunnelClosed     HubEventType = "tunnel.closed"
	HubEventTSNetUpdated     HubEventType = "tsnet.updated"
	HubEventResyncRequired   HubEventType = "events.resync_required"
)

type HubEvent struct {
	Type      HubEventType    `json:"type"`
	NodeID    string          `json:"node_id,omitempty"`
	EventName string          `json:"event_name,omitempty"`
	Peer      *NodePeerInfo   `json:"peer,omitempty"`
	Pairing   *PairingRequest `json:"pairing,omitempty"`
	Tunnel    *TunnelInfo     `json:"tunnel,omitempty"`
	TSNet     *TSNetStatus    `json:"tsnet,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	Timestamp time.Time       `json:"timestamp"`
}

type NodePeer interface {
	NodeID() string
	Info() NodePeerInfo
	Connected() bool
	Call(ctx context.Context, method string, params any, result any) error
	Close() error
}

type Hub interface {
	Start(ctx context.Context) error
	Close() error
	Addr() string
	HTTPJoinAddr() string
	CASha256() string
	StartPairingSession(ctx context.Context, opts PairingSessionOptions) (PairingSession, error)
	ActivePairingSession() (PairingSession, bool)
	CancelPairingSession(code string) error
	PendingPairingRequests() []PairingRequest
	DecidePairing(decision PairingDecision) (PairedNodeCredentials, error)
	Peers() []NodePeer
	Peer(nodeID string) (NodePeer, bool)
	RevokeNode(nodeID string) error
	OpenTunnel(ctx context.Context, req OpenTunnelRequest) (TunnelInfo, error)
	CloseTunnel(tunnelID string) error
	Tunnels() []TunnelInfo
	SubscribeEvents() (<-chan HubEvent, func())
}

type RPCTerminalState string

const (
	RPCStateRunning   RPCTerminalState = "running"
	RPCStateCompleted RPCTerminalState = "completed"
	RPCStateFailed    RPCTerminalState = "failed"
	RPCStateCancelled RPCTerminalState = "cancelled"
)

type AdoptedServiceInfo struct {
	ServiceID  string `json:"service_id"`
	PID        int64  `json:"pid"`
	StartTicks int64  `json:"start_ticks,omitempty"`
	Port       int    `json:"port,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
}

type ControlV2Stats struct {
	ReceivedProgress  uint64 `json:"received_progress"`
	DeliveredProgress uint64 `json:"delivered_progress"`
	CoalescedProgress uint64 `json:"coalesced_progress"`
	DroppedProgress   uint64 `json:"dropped_progress"`
	HighTxSent        uint64 `json:"high_tx_sent"`
	LowTxCoalesced    uint64 `json:"low_tx_coalesced"`
}

type ControlV2FrameType string

const (
	ControlV2FrameHello      ControlV2FrameType = "hello"
	ControlV2FrameRPCReq     ControlV2FrameType = "rpc_req"
	ControlV2FrameRPCResp    ControlV2FrameType = "rpc_resp"
	ControlV2FrameRPCCancel  ControlV2FrameType = "rpc_cancel"
	ControlV2FrameEvent      ControlV2FrameType = "event"
	ControlV2FrameOpenTunnel ControlV2FrameType = "open_tunnel"
	ControlV2FramePing       ControlV2FrameType = "ping"
	ControlV2FramePong       ControlV2FrameType = "pong"
)

type ControlV2Frame struct {
	Type          ControlV2FrameType `json:"type"`
	RequestID     string             `json:"request_id,omitempty"`
	Method        string             `json:"method,omitempty"`
	Params        json.RawMessage    `json:"params,omitempty"`
	Result        json.RawMessage    `json:"result,omitempty"`
	Error         *RPCError          `json:"error,omitempty"`
	TerminalState RPCTerminalState   `json:"terminal_state,omitempty"`
	Event         string             `json:"event,omitempty"`
	Data          json.RawMessage    `json:"data,omitempty"`
	CoalesceKey   string             `json:"coalesce_key,omitempty"`
	Priority      string             `json:"priority,omitempty"`
	Seq           uint64             `json:"seq,omitempty"`
	StreamID      string             `json:"stream_id,omitempty"`
	TargetPort    int                `json:"target_port,omitempty"`
	ServiceID     string             `json:"service_id,omitempty"`
	Reason        string             `json:"reason,omitempty"`
}

type ControlV2Hello struct {
	NodePeerInfo
	ProtocolVersion int  `json:"protocol_version,omitempty"`
	VerifyOnly      bool `json:"verify_only,omitempty"`
}

type ControlV2Peer interface {
	NodePeer
	ProtocolVersion() int
	CallWithID(ctx context.Context, requestID, method string, params any, result any) error
	Cancel(ctx context.Context, requestID string) (RPCTerminalState, error)
	RequestState(requestID string) (RPCTerminalState, bool)
	Ping(ctx context.Context) (time.Duration, error)
	Stats() ControlV2Stats
}

func ReadControlV2Frame(r io.Reader) (ControlV2Frame, error) {
	if r == nil {
		return ControlV2Frame{}, fmt.Errorf("control v2 reader is nil")
	}
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return ControlV2Frame{}, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || int(n) > MaxControlLineBytes {
		return ControlV2Frame{}, fmt.Errorf("control v2 frame length %d exceeds limit %d", n, MaxControlLineBytes)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return ControlV2Frame{}, err
	}
	var frame ControlV2Frame
	if err := json.Unmarshal(payload, &frame); err != nil {
		return ControlV2Frame{}, err
	}
	if frame.Type == "" {
		return ControlV2Frame{}, fmt.Errorf("control v2 frame missing type")
	}
	return frame, nil
}

func WriteControlV2Frame(w io.Writer, frame ControlV2Frame) error {
	if w == nil || frame.Type == "" {
		return fmt.Errorf("control v2 writer and frame type are required")
	}
	payload, err := json.Marshal(frame)
	if err != nil || len(payload) == 0 || len(payload) > MaxControlLineBytes {
		if err != nil {
			return err
		}
		return fmt.Errorf("control v2 frame payload size %d out of bounds", len(payload))
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	_, err = w.Write(append(hdr[:], payload...))
	return err
}

func DialControlV2(ctx context.Context, addr string, tlsCfg *tls.Config) (*tls.Conn, error) {
	return DialControlV2WithDialer(ctx, nil, addr, tlsCfg)
}

func DialControlV2WithDialer(ctx context.Context, dialFn func(context.Context, string, string) (net.Conn, error), addr string, tlsCfg *tls.Config) (*tls.Conn, error) {
	return dialHubWithHandshake(ctx, dialFn, addr, tlsCfg, HandshakeControlV2Prefix+"\n")
}

func DialTunnelV1(ctx context.Context, addr string, tlsCfg *tls.Config, streamID string) (*tls.Conn, error) {
	return DialTunnelV1WithDialer(ctx, nil, addr, tlsCfg, streamID)
}

func DialTunnelV1WithDialer(ctx context.Context, dialFn func(context.Context, string, string) (net.Conn, error), addr string, tlsCfg *tls.Config, streamID string) (*tls.Conn, error) {
	if !validTokenID(streamID) {
		return nil, fmt.Errorf("invalid tunnel stream ID")
	}
	return dialHubWithHandshake(ctx, dialFn, addr, tlsCfg, HandshakeTunnelPrefix+streamID+"\n")
}

func dialHubWithHandshake(ctx context.Context, dialFn func(context.Context, string, string) (net.Conn, error), addr string, tlsCfg *tls.Config, line string) (*tls.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(addr) == "" {
		return nil, ErrInvalidNodeEndpoint
	}
	if tlsCfg == nil {
		return nil, fmt.Errorf("TLS config is required")
	}
	cfg := tlsCfg.Clone()
	cfg.MinVersion = max(cfg.MinVersion, tls.VersionTLS13)
	var raw net.Conn
	var err error
	if dialFn != nil {
		raw, err = dialFn(ctx, "tcp", addr)
	} else {
		raw, err = (&net.Dialer{Timeout: peerWriteTimeout}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	conn := tls.Client(raw, cfg)
	deadline := time.Now().Add(peerWriteTimeout)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	if err = conn.SetDeadline(deadline); err == nil {
		if err = conn.HandshakeContext(ctx); err == nil {
			if _, err = io.WriteString(conn, line); err == nil {
				err = conn.SetDeadline(time.Time{})
			}
		}
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func readWireLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if line = append(line, frag...); len(line) > limit {
			return nil, fmt.Errorf("protocol line exceeds %d bytes", limit)
		}
		if err == nil || err != bufio.ErrBufferFull {
			return line, err
		}
	}
}

func writeJSONLine(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if data = append(data, '\n'); len(data) > MaxControlLineBytes {
		return fmt.Errorf("control frame exceeds maximum allowed size")
	}
	_, err = w.Write(data)
	return err
}

func randomID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

type eventSubscriber struct {
	ch           chan HubEvent
	overflowSent bool
}

type eventBus struct {
	mu     sync.Mutex
	nextID uint64
	subs   map[uint64]*eventSubscriber
	closed bool
}

func (b *eventBus) subscribe() (<-chan HubEvent, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		ch := make(chan HubEvent)
		close(ch)
		return ch, func() {}
	}
	b.nextID++
	id, sub := b.nextID, &eventSubscriber{ch: make(chan HubEvent, 64)}
	if b.subs == nil {
		b.subs = map[uint64]*eventSubscriber{}
	}
	b.subs[id] = sub
	var once sync.Once
	return sub.ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if s, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(s.ch)
			}
			b.mu.Unlock()
		})
	}
}

func (b *eventBus) emit(event HubEvent) {
	event.Timestamp = time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	noisy := event.Type == HubEventPeerEvent && event.EventName == EventJobProgress
	for _, sub := range b.subs {
		capN := cap(sub.ch)
		switch {
		case noisy && len(sub.ch) < capN/2:
			select {
			case sub.ch <- event:
			default:
			}
		case !noisy && len(sub.ch) < capN-1:
			sub.ch <- event
			sub.overflowSent = false
		case !noisy && !sub.overflowSent:
			select {
			case sub.ch <- HubEvent{Type: HubEventResyncRequired, Reason: "event_buffer_overflow", Timestamp: event.Timestamp}:
				sub.overflowSent = true
			default:
			}
		}
	}
}

func (b *eventBus) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		for id, sub := range b.subs {
			delete(b.subs, id)
			close(sub.ch)
		}
	}
}

type peekConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *peekConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

type chanListener struct {
	addr      net.Addr
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func (l *chanListener) Addr() net.Addr { return l.addr }
func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *chanListener) Close() error {
	l.closeOnce.Do(func() {
		close(l.closed)
		for len(l.conns) > 0 {
			select {
			case conn := <-l.conns:
				_ = conn.Close()
			default:
			}
		}
	})
	return nil
}

type hub struct {
	cfg                 HubConfig
	ca                  *certificateAuthority
	mu                         sync.RWMutex
	listener, httpLn, tsListener net.Listener
	muxHTTP                    *chanListener
	httpSrv                    *http.Server
	udpConn                    net.PacketConn
	tlsCfg                     *tls.Config
	tsOpMu                     sync.Mutex
	tsBackend                  TSNetBackend
	tsStatus                   TSNetStatus
	tsGen                      uint64
	started, closed            bool
	ctx                        context.Context
	cancel                     context.CancelFunc
	wg                         sync.WaitGroup
	events                     eventBus
	pairing                    *activePairing
	pairingLockedUntil         time.Time
	pairRequests        map[string]*pendingPairing
	pendingConns        map[net.Conn]struct{}
	peers               map[string]*controlV2Peer
	tunnels             map[string]*nodeTunnel
	pendingStreams      map[string]*pendingTunnelStream
	certMu, discoveryMu sync.Mutex
	certHostsKey        string
	serverCert          tls.Certificate
}

var _ HubTSNetController = (*hub)(nil)

func NewHub(cfg HubConfig) (Hub, error) {
	if strings.TrimSpace(cfg.DataDir) == "" {
		return nil, fmt.Errorf("remote hub data directory is required")
	}
	if cfg.TunnelPortMin == 0 {
		cfg.TunnelPortMin = DefaultTunnelMin
	}
	if cfg.TunnelPortMax == 0 {
		cfg.TunnelPortMax = DefaultTunnelMax
	}
	if cfg.TunnelPortMin < 1 || cfg.TunnelPortMax > 65535 || cfg.TunnelPortMin > cfg.TunnelPortMax {
		return nil, fmt.Errorf("invalid tunnel port range")
	}
	ca, err := loadCertificateAuthority(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	initCtrlURL, _ := NormalizeTSNetControlURL(cfg.TSNet.ControlURL)
	cfg.TSNet.ControlURL = initCtrlURL
	return &hub{
		cfg: cfg, ca: ca, tsStatus: TSNetStatus{State: TSNetStateDisabled, Hostname: cfg.TSNet.Hostname, ControlURL: initCtrlURL},
		pairRequests: map[string]*pendingPairing{}, pendingConns: map[net.Conn]struct{}{},
		peers: map[string]*controlV2Peer{}, tunnels: map[string]*nodeTunnel{}, pendingStreams: map[string]*pendingTunnelStream{},
		events: eventBus{subs: map[uint64]*eventSubscriber{}},
	}, nil
}

func (h *hub) currentServerCertificate() (*tls.Certificate, error) {
	hosts := h.certHosts()
	key := strings.Join(hosts, "\x00")
	h.certMu.Lock()
	defer h.certMu.Unlock()
	if key == h.certHostsKey && len(h.serverCert.Certificate) > 0 && h.serverCert.Leaf != nil && time.Until(h.serverCert.Leaf.NotAfter) > 24*time.Hour {
		cert := h.serverCert
		return &cert, nil
	}
	cert, err := h.ca.serverCertificate(hosts)
	if err != nil {
		return nil, err
	}
	h.certHostsKey, h.serverCert = key, cert
	return &cert, nil
}

func (h *hub) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := h.currentServerCertificate(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return fmt.Errorf("remote hub is closed")
	}
	if h.started {
		return nil
	}
	addr := firstNonEmpty(h.cfg.ListenAddr, fmt.Sprintf(":%d", DefaultHubPort))
	baseLn, err := net.Listen("tcp", addr)
	if err != nil && h.cfg.ListenAddr == "" {
		if fbLn, fbErr := net.Listen("tcp", ":0"); fbErr == nil {
			baseLn, err = fbLn, nil
		} else {
			err = errors.Join(err, fbErr)
		}
	}
	if err != nil {
		return fmt.Errorf("listen for remote hub: %w", err)
	}
	muxHTTP := &chanListener{addr: baseLn.Addr(), conns: make(chan net.Conn, 64), closed: make(chan struct{})}
	var httpLn net.Listener
	if h.cfg.HTTPJoinAddr != "" {
		if httpLn, err = net.Listen("tcp", h.cfg.HTTPJoinAddr); err != nil {
			_ = muxHTTP.Close()
			_ = baseLn.Close()
			return fmt.Errorf("listen for pairing HTTP: %w", err)
		}
	}
	h.ctx, h.cancel = context.WithCancel(ctx)
	h.listener, h.muxHTTP, h.httpLn = baseLn, muxHTTP, httpLn
	h.httpSrv = &http.Server{Handler: h.joinHTTPHandler(), ReadHeaderTimeout: 10 * time.Second}
	h.udpConn, h.started = listenDiscoveryUDP(h.cfg.UDPJoinAddr, baseLn.Addr().String()), true
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return h.currentServerCertificate() },
	}
	h.tlsCfg = tlsCfg
	h.wg.Go(func() { h.acceptRawLoop(baseLn, tlsCfg, muxHTTP) })
	h.wg.Go(func() { _ = h.httpSrv.Serve(muxHTTP) })
	if httpLn != nil {
		h.wg.Go(func() { _ = h.httpSrv.Serve(httpLn) })
	}
	if h.udpConn != nil {
		h.wg.Go(func() { h.serveDiscoveryUDP(h.udpConn) })
	}
	if h.cfg.TSNet.Enabled {
		tsCfg := h.cfg.TSNet
		h.wg.Go(func() { _ = h.ConfigureTSNet(tsCfg) })
	}
	return nil
}

func (h *hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	if h.cancel != nil {
		h.cancel()
	}
	var closers []io.Closer
	if h.listener != nil {
		closers = append(closers, h.listener)
	}
	if h.muxHTTP != nil {
		closers = append(closers, h.muxHTTP)
	}
	if h.udpConn != nil {
		closers = append(closers, h.udpConn)
	}
	if h.httpSrv != nil {
		closers = append(closers, h.httpSrv)
	}
	if h.httpLn != nil {
		closers = append(closers, h.httpLn)
	}
	for c := range h.pendingConns {
		if c != nil {
			closers = append(closers, c)
		}
	}
	for _, p := range h.peers {
		if p != nil {
			closers = append(closers, p)
		}
	}
	tunnels, streams, pairings := slices.Collect(maps.Values(h.tunnels)), slices.Collect(maps.Values(h.pendingStreams)), slices.Collect(maps.Values(h.pairRequests))
	h.pendingStreams, h.pendingConns = map[string]*pendingTunnelStream{}, map[net.Conn]struct{}{}
	h.mu.Unlock()
	for _, c := range closers {
		if c != nil {
			_ = c.Close()
		}
	}
	for _, s := range streams {
		s.close()
	}
	for _, r := range pairings {
		r.finish(pairingResult{err: ErrPairingExpired})
	}
	for _, t := range tunnels {
		_ = t.close()
	}
	h.tsOpMu.Lock()
	h.mu.Lock()
	tsBackend, tsLn := h.tsBackend, h.tsListener
	h.tsBackend, h.tsListener = nil, nil
	h.tsGen++
	h.mu.Unlock()
	if tsLn != nil {
		_ = tsLn.Close()
	}
	if tsBackend != nil {
		_ = tsBackend.Close()
	}
	h.tsOpMu.Unlock()
	h.events.close()
	h.wg.Wait()
	return nil
}

func (h *hub) Addr() string { h.mu.RLock(); defer h.mu.RUnlock(); return lnAddr(h.listener) }
func (h *hub) HTTPJoinAddr() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return firstNonEmpty(lnAddr(h.httpLn), lnAddr(h.listener))
}
func (h *hub) UDPAddr() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.udpConn != nil {
		return h.udpConn.LocalAddr().String()
	}
	return ""
}
func (h *hub) CASha256() string                           { return h.ca.sha256() }
func (h *hub) SubscribeEvents() (<-chan HubEvent, func()) { return h.events.subscribe() }
func (h *hub) isClosed() bool                             { h.mu.RLock(); defer h.mu.RUnlock(); return h.closed }
func (h *hub) context() context.Context {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.ctx != nil {
		return h.ctx
	}
	return context.Background()
}
func lnAddr(ln net.Listener) string {
	if ln != nil {
		return ln.Addr().String()
	}
	return ""
}

func (h *hub) TSNetStatus() TSNetStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.tsStatus
}

func (h *hub) ConfigureTSNet(cfg TSNetConfig) error {
	controlURL, err := NormalizeTSNetControlURL(cfg.ControlURL)
	if err != nil {
		return err
	}
	hostname := strings.TrimSpace(cfg.Hostname)
	if hostname == "" {
		hostname = DefaultHubTSNetHostname(h.ca.sha256())
	} else {
		hostname = SanitizeTSNetHostname(hostname, DefaultHubTSNetHostname(h.ca.sha256()))
	}
	cfg.ControlURL = controlURL
	cfg.Hostname = hostname

	h.tsOpMu.Lock()
	defer h.tsOpMu.Unlock()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return fmt.Errorf("remote hub is closed")
	}
	sameRunning := cfg.Enabled && h.tsBackend != nil && h.cfg.TSNet.Enabled &&
		h.cfg.TSNet.Hostname == cfg.Hostname && h.cfg.TSNet.ControlURL == cfg.ControlURL &&
		h.tsStatus.State != TSNetStateError && h.tsStatus.State != TSNetStateDisabled
	if sameRunning {
		h.mu.Unlock()
		return nil
	}
	oldBackend, oldLn := h.tsBackend, h.tsListener
	h.tsBackend, h.tsListener = nil, nil
	h.cfg.TSNet = cfg
	h.tsGen++
	gen := h.tsGen
	if !cfg.Enabled {
		h.tsStatus = TSNetStatus{State: TSNetStateDisabled, Hostname: cfg.Hostname, ControlURL: cfg.ControlURL}
		st := h.tsStatus
		h.mu.Unlock()
		if oldLn != nil {
			_ = oldLn.Close()
		}
		if oldBackend != nil {
			_ = oldBackend.Close()
		}
		h.events.emit(HubEvent{Type: HubEventTSNetUpdated, TSNet: &st})
		return nil
	}
	factory := h.cfg.TSNetFactory
	if factory == nil {
		factory = NewRealTSNetBackend
	}
	started, baseCtx := h.started, h.ctx
	h.tsStatus = TSNetStatus{Enabled: true, State: TSNetStateStarting, Hostname: cfg.Hostname, ControlURL: cfg.ControlURL}
	initSt := h.tsStatus
	h.mu.Unlock()

	if oldLn != nil {
		_ = oldLn.Close()
	}
	if oldBackend != nil {
		_ = oldBackend.Close()
	}
	h.events.emit(HubEvent{Type: HubEventTSNetUpdated, TSNet: &initSt})
	if !started {
		return nil
	}

	backend, err := factory(TSNetBackendOptions{
		StateDir:   tsnetStateDirForHub(h.cfg.DataDir),
		Hostname:   cfg.Hostname,
		ControlURL: cfg.ControlURL,
		AuthKey:    TSNetAuthKeyFromEnv(),
	})
	if err != nil {
		h.setTSNetStatusIfGen(gen, TSNetStatus{Enabled: true, State: TSNetStateError, Hostname: cfg.Hostname, ControlURL: cfg.ControlURL, Error: err.Error()})
		return err
	}
	h.mu.Lock()
	if h.closed || h.tsGen != gen {
		h.mu.Unlock()
		return nil
	}
	h.tsBackend = backend
	h.mu.Unlock()

	if err := backend.Start(baseCtx, func(st TSNetStatus) {
		h.handleTSNetStatusUpdate(gen, backend, st)
	}); err != nil {
		h.mu.Lock()
		var ln net.Listener
		if h.tsGen == gen && h.tsBackend == backend {
			h.tsBackend = nil
			ln, h.tsListener = h.tsListener, nil
		}
		h.mu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		_ = backend.Close()
		h.setTSNetStatusIfGen(gen, TSNetStatus{Enabled: true, State: TSNetStateError, Hostname: cfg.Hostname, ControlURL: cfg.ControlURL, Error: err.Error()})
		return err
	}
	h.mu.Lock()
	aborted := h.closed || h.tsGen != gen
	var abortLn net.Listener
	if aborted {
		if h.tsBackend == backend {
			h.tsBackend = nil
		}
		abortLn, h.tsListener = h.tsListener, nil
	}
	h.mu.Unlock()
	if aborted {
		if abortLn != nil {
			_ = abortLn.Close()
		}
		_ = backend.Close()
	}
	return nil
}

func (h *hub) LogoutTSNet(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	h.tsOpMu.Lock()
	defer h.tsOpMu.Unlock()
	h.mu.Lock()
	backend, ln := h.tsBackend, h.tsListener
	h.tsBackend, h.tsListener = nil, nil
	h.cfg.TSNet.Enabled = false
	h.tsGen++
	h.tsStatus = TSNetStatus{State: TSNetStateDisabled, Hostname: h.cfg.TSNet.Hostname, ControlURL: h.cfg.TSNet.ControlURL}
	st := h.tsStatus
	h.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	var err error
	if backend != nil {
		err = backend.Logout(ctx)
	} else {
		_ = os.RemoveAll(tsnetStateDirForHub(h.cfg.DataDir))
	}
	h.events.emit(HubEvent{Type: HubEventTSNetUpdated, TSNet: &st})
	return err
}

func (h *hub) setTSNetStatusIfGen(gen uint64, st TSNetStatus) {
	h.mu.Lock()
	if h.closed || h.tsGen != gen {
		h.mu.Unlock()
		return
	}
	h.tsStatus = st
	h.mu.Unlock()
	cp := st
	h.events.emit(HubEvent{Type: HubEventTSNetUpdated, TSNet: &cp})
}

func (h *hub) handleTSNetStatusUpdate(gen uint64, backend TSNetBackend, st TSNetStatus) {
	h.mu.Lock()
	if h.closed || h.tsGen != gen || h.tsBackend != backend {
		h.mu.Unlock()
		return
	}
	needListen := st.State == TSNetStateConnected && h.tsListener == nil
	existingLn := h.tsListener
	tlsCfg := h.tlsCfg
	h.mu.Unlock()

	if needListen {
		ln, err := backend.Listen("tcp", fmt.Sprintf(":%d", DefaultHubPort))
		if err != nil {
			ln, err = backend.Listen("tcp", ":0")
		}
		if err != nil {
			st.State = TSNetStateError
			st.Error = fmt.Sprintf("tsnet listen failed: %v", err)
		} else {
			h.mu.Lock()
			if h.closed || h.tsGen != gen || h.tsBackend != backend {
				h.mu.Unlock()
				_ = ln.Close()
				return
			}
			if h.tsListener != nil {
				existingLn = h.tsListener
				h.mu.Unlock()
				_ = ln.Close()
			} else {
				h.tsListener = ln
				existingLn = ln
				h.mu.Unlock()
				h.wg.Go(func() { h.acceptTSNetLoop(ln, tlsCfg) })
			}
		}
	}
	if existingLn != nil && st.State == TSNetStateConnected {
		port := listenerPort(existingLn.Addr().String())
		if port == 0 {
			port = DefaultHubPort
		}
		if st.IPv4 != "" {
			st.ListenAddr = net.JoinHostPort(st.IPv4, fmt.Sprint(port))
		} else {
			st.ListenAddr = existingLn.Addr().String()
		}
	}
	h.setTSNetStatusIfGen(gen, st)
	if st.State == TSNetStateConnected {
		_, _ = h.currentServerCertificate()
	}
}

func (h *hub) acceptTSNetLoop(ln net.Listener, tlsCfg *tls.Config) {
	for {
		raw, err := ln.Accept()
		if err != nil {
			h.mu.RLock()
			stillActive := !h.closed && h.tsListener == ln
			h.mu.RUnlock()
			if !stillActive || errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		h.wg.Go(func() {
			h.mu.Lock()
			if h.closed {
				h.mu.Unlock()
				_ = raw.Close()
				return
			}
			h.pendingConns[raw] = struct{}{}
			h.mu.Unlock()
			defer func() {
				h.mu.Lock()
				delete(h.pendingConns, raw)
				h.mu.Unlock()
			}()
			h.handleTLSConnWithRoute(tls.Server(raw, tlsCfg), RouteKindTailscale, raw.RemoteAddr().String())
		})
	}
}

func (h *hub) acceptRawLoop(base net.Listener, tlsCfg *tls.Config, httpSink *chanListener) {
	for {
		raw, err := base.Accept()
		if err != nil {
			if !h.isClosed() && !errors.Is(err, net.ErrClosed) {
				continue
			}
			return
		}
		h.wg.Go(func() {
			h.mu.Lock()
			if h.closed {
				h.mu.Unlock()
				_ = raw.Close()
				return
			}
			h.pendingConns[raw] = struct{}{}
			h.mu.Unlock()
			untrack := func() { h.mu.Lock(); delete(h.pendingConns, raw); h.mu.Unlock() }
			reader := bufio.NewReaderSize(raw, 4096)
			_ = raw.SetReadDeadline(time.Now().Add(10 * time.Second))
			first, err := reader.Peek(1)
			if err != nil {
				untrack()
				_ = raw.Close()
				return
			}
			_ = raw.SetReadDeadline(time.Time{})
			wrapped := &peekConn{Conn: raw, reader: reader}
			if first[0] == 0x16 {
				defer untrack()
				h.handleTLSConnWithRoute(tls.Server(wrapped, tlsCfg), "", raw.RemoteAddr().String())
				return
			}
			untrack()
			select {
			case httpSink.conns <- wrapped:
			default:
				_ = wrapped.Close()
			}
		})
	}
}

func (h *hub) handleTLSConnWithRoute(tlsConn *tls.Conn, routeKind, remoteLabel string) {
	ctx, cancel := context.WithTimeout(h.context(), peerWriteTimeout)
	defer cancel()
	_ = tlsConn.SetDeadline(time.Now().Add(peerWriteTimeout))
	reader := bufio.NewReaderSize(tlsConn, 64*1024)
	if tlsConn.HandshakeContext(ctx) != nil {
		_ = tlsConn.Close()
		return
	}
	line, err := readWireLine(reader, 256)
	if err != nil {
		_ = tlsConn.Close()
		return
	}
	switch s := strings.TrimSpace(string(line)); {
	case s == HandshakePairPrefix:
		h.handlePairingWithRoute(tlsConn, reader, routeKind, remoteLabel)
	case s == HandshakeControlV2Prefix:
		h.handleControlV2WithRoute(tlsConn, reader, routeKind, remoteLabel)
	case strings.HasPrefix(string(line), HandshakeTunnelPrefix):
		h.handleTunnelStream(tlsConn, reader, strings.TrimSpace(strings.TrimPrefix(string(line), HandshakeTunnelPrefix)))
	default:
		_ = tlsConn.Close()
	}
}

func (h *hub) authenticatedNode(conn *tls.Conn) (string, error) {
	if err := conn.Handshake(); err != nil {
		return "", err
	}
	return h.ca.verifyPeer(conn.ConnectionState().PeerCertificates)
}

func (h *hub) Peers() []NodePeer {
	h.mu.RLock()
	defer h.mu.RUnlock()
	peers := make([]NodePeer, 0, len(h.peers))
	for _, id := range slices.Sorted(maps.Keys(h.peers)) {
		peers = append(peers, h.peers[id])
	}
	return peers
}

func (h *hub) Peer(nodeID string) (NodePeer, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if peer := h.peers[nodeID]; peer != nil && peer.Connected() {
		return peer, true
	}
	return nil, false
}

func (h *hub) RevokeNode(nodeID string) error {
	if err := h.ca.revoke(nodeID); err != nil {
		return err
	}
	h.mu.Lock()
	peer := h.peers[nodeID]
	var tunnels []*nodeTunnel
	var pending []*pendingTunnelStream
	for id, t := range h.tunnels {
		if t.info.NodeID == nodeID {
			tunnels = append(tunnels, t)
			delete(h.tunnels, id)
		}
	}
	for id, s := range h.pendingStreams {
		if s.nodeID == nodeID {
			pending = append(pending, s)
			delete(h.pendingStreams, id)
		}
	}
	h.mu.Unlock()
	for _, s := range pending {
		s.close()
	}
	for _, t := range tunnels {
		_ = t.close()
	}
	if peer != nil {
		return closeRevokedPeer(peer)
	}
	return nil
}

func (h *hub) handleControlV2WithRoute(conn *tls.Conn, reader *bufio.Reader, routeKind, remoteLabel string) {
	nodeID, err := h.authenticatedNode(conn)
	if err != nil {
		closeControlAuthFailure(conn, err)
		return
	}
	peerCerts := slices.Clone(conn.ConnectionState().PeerCertificates)
	frame, err := ReadControlV2Frame(reader)
	var hello ControlV2Hello
	if err != nil || frame.Type != ControlV2FrameHello || (len(frame.Data) > 0 && json.Unmarshal(frame.Data, &hello) != nil) {
		_ = conn.Close()
		return
	}
	if hello.VerifyOnly {
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(peerWriteTimeout))
		if ping, err := ReadControlV2Frame(reader); err == nil && ping.Type == ControlV2FramePing {
			_ = WriteControlV2Frame(conn, ControlV2Frame{Type: ControlV2FramePong, RequestID: ping.RequestID, Data: ping.Data})
		}
		return
	}
	_ = conn.SetDeadline(time.Time{})
	now, info := time.Now(), hello.NodePeerInfo
	resolvedAddr := firstNonEmpty(remoteLabel, conn.RemoteAddr().String())
	info.NodeID, info.RemoteAddr, info.ConnectedAt, info.LastHeartbeatAt, info.Transport = nodeID, resolvedAddr, now, now, firstNonEmpty(info.Transport, "mtls")
	info.RouteKind = classifyRouteKind(routeKind, resolvedAddr)
	peer := &controlV2Peer{
		hub: h, nodeID: nodeID, conn: conn, reader: reader, highTx: make(chan ControlV2Frame, 256),
		inProgress: map[string]ControlV2Frame{}, inProgressNotify: make(chan struct{}, 1),
		rpcCalls: map[string]*rpcCallEntry{}, rpcStates: map[string]RPCTerminalState{}, pendingPings: map[string]chan struct{}{},
		info: info, done: make(chan struct{}),
	}
	h.mu.Lock()
	if verifiedID, vErr := h.ca.verifyPeer(peerCerts); h.closed || vErr != nil || verifiedID != nodeID {
		h.mu.Unlock()
		_ = conn.Close()
		return
	}
	previous := h.peers[nodeID]
	h.peers[nodeID] = peer
	peerInfo := peer.Info()
	h.events.emit(HubEvent{Type: HubEventPeerConnected, NodeID: nodeID, Peer: &peerInfo})
	h.mu.Unlock()
	if previous != nil {
		ctx, cancel := context.WithTimeout(context.Background(), supersededFlushTimeout)
		if previous.enqueueHigh(ctx, ControlV2Frame{Type: ControlV2FrameEvent, Event: EventPeerSuperseded, Reason: "superseded"}) == nil {
			t := time.NewTimer(supersededFlushTimeout)
			select {
			case <-previous.done:
			case <-t.C:
			}
			t.Stop()
		}
		cancel()
		_ = previous.Close()
	}
	peer.wg.Go(peer.writeLoop)
	peer.wg.Go(peer.progressDispatchLoop)
	peer.readLoop()
	peer.wg.Wait()
}

var _ ControlV2Peer = (*controlV2Peer)(nil)

type rpcResponse struct {
	result json.RawMessage
	err    *RPCError
}

type rpcCallEntry struct {
	respCh          chan rpcResponse
	done            chan struct{}
	state           RPCTerminalState
	cancelRequested bool
}

type controlV2Peer struct {
	hub                                                                                 *hub
	nodeID                                                                              string
	conn                                                                                *tls.Conn
	reader                                                                              *bufio.Reader
	highTx                                                                              chan ControlV2Frame
	inProgressMu, pendingMu                                                             sync.Mutex
	inProgress                                                                          map[string]ControlV2Frame
	inProgressNotify, done                                                              chan struct{}
	rpcCalls                                                                            map[string]*rpcCallEntry
	rpcStates                                                                           map[string]RPCTerminalState
	rpcStateOrder                                                                       []string
	pendingPings                                                                        map[string]chan struct{}
	infoMu                                                                              sync.RWMutex
	info                                                                                NodePeerInfo
	closeOnce                                                                           sync.Once
	wg                                                                                  sync.WaitGroup
	receivedProgress, deliveredProgress, coalescedProgress, droppedProgress, highTxSent atomic.Uint64
}

func (p *controlV2Peer) NodeID() string       { return p.nodeID }
func (p *controlV2Peer) ProtocolVersion() int { return ProtocolVersionV2 }
func (p *controlV2Peer) Info() NodePeerInfo {
	p.infoMu.RLock()
	defer p.infoMu.RUnlock()
	info := p.info
	info.DeviceSnapshot = slices.Clone(p.info.DeviceSnapshot)
	return info
}
func (p *controlV2Peer) Connected() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}
func (p *controlV2Peer) Stats() ControlV2Stats {
	return ControlV2Stats{
		ReceivedProgress: p.receivedProgress.Load(), DeliveredProgress: p.deliveredProgress.Load(),
		CoalescedProgress: p.coalescedProgress.Load(), DroppedProgress: p.droppedProgress.Load(), HighTxSent: p.highTxSent.Load(),
	}
}
func (p *controlV2Peer) Call(ctx context.Context, method string, params any, result any) error {
	id, err := randomID("rpc2-")
	if err != nil {
		return err
	}
	return p.CallWithID(ctx, id, method, params, result)
}

func (p *controlV2Peer) CallWithID(ctx context.Context, requestID, method string, params any, result any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if requestID == "" || method == "" {
		return fmt.Errorf("RPC request ID and method are required")
	}
	var rawParams json.RawMessage
	if params != nil {
		var err error
		if rawParams, err = json.Marshal(params); err != nil {
			return err
		}
	}
	entry := &rpcCallEntry{respCh: make(chan rpcResponse, 1), done: make(chan struct{}), state: RPCStateRunning}
	p.pendingMu.Lock()
	if !p.Connected() {
		p.pendingMu.Unlock()
		return ErrPeerOffline
	}
	if _, dup := p.rpcCalls[requestID]; dup || p.rpcStates[requestID] != "" {
		p.pendingMu.Unlock()
		return ErrDuplicateRequestID
	}
	p.rpcCalls[requestID] = entry
	p.pendingMu.Unlock()
	if err := p.enqueueHigh(ctx, ControlV2Frame{Type: ControlV2FrameRPCReq, RequestID: requestID, Method: method, Params: rawParams}); err != nil {
		p.finishRPCCall(requestID, RPCStateFailed, rpcResponse{})
		return err
	}
	select {
	case <-ctx.Done():
		needCancel := false
		p.pendingMu.Lock()
		if cur := p.rpcCalls[requestID]; cur == entry {
			cur.cancelRequested, cur.respCh = true, nil
			needCancel = true
		}
		p.pendingMu.Unlock()
		if needCancel {
			p.enqueueCancelOrShutdown(requestID, ctx.Err().Error(), entry.done)
		}
		return ctx.Err()
	case <-p.done:
		return ErrPeerOffline
	case resp := <-entry.respCh:
		if resp.err != nil {
			return resp.err
		}
		if result != nil && len(resp.result) > 0 {
			return json.Unmarshal(resp.result, result)
		}
		return nil
	}
}

func defaultTimeoutCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx != nil {
		return ctx, func() {}
	}
	return context.WithTimeout(context.Background(), peerWriteTimeout)
}

func (p *controlV2Peer) Cancel(ctx context.Context, requestID string) (RPCTerminalState, error) {
	ctx, cancel := defaultTimeoutCtx(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p.pendingMu.Lock()
	entry, terminal := p.rpcCalls[requestID], p.rpcStates[requestID]
	if entry != nil {
		entry.cancelRequested = true
	}
	p.pendingMu.Unlock()
	if entry == nil {
		if terminal != "" {
			return terminal, nil
		}
		return "", ErrRPCNotFound
	}
	if err := p.enqueueHigh(ctx, ControlV2Frame{Type: ControlV2FrameRPCCancel, RequestID: requestID, Reason: "cancelled"}); err != nil {
		return "", err
	}
	select {
	case <-entry.done:
	case <-p.done:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if state, ok := p.RequestState(requestID); ok {
		return state, nil
	}
	return RPCStateCancelled, nil
}

func (p *controlV2Peer) RequestState(requestID string) (RPCTerminalState, bool) {
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	if entry, ok := p.rpcCalls[requestID]; ok {
		return entry.state, true
	}
	state, ok := p.rpcStates[requestID]
	return state, ok
}

func (p *controlV2Peer) Ping(ctx context.Context) (time.Duration, error) {
	ctx, cancel := defaultTimeoutCtx(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	pingID, err := randomID("ping-")
	if err != nil {
		return 0, err
	}
	ch := make(chan struct{}, 1)
	p.pendingMu.Lock()
	if !p.Connected() {
		p.pendingMu.Unlock()
		return 0, ErrPeerOffline
	}
	p.pendingPings[pingID] = ch
	p.pendingMu.Unlock()
	defer func() { p.pendingMu.Lock(); delete(p.pendingPings, pingID); p.pendingMu.Unlock() }()
	started := time.Now()
	if err := p.enqueueHigh(ctx, ControlV2Frame{Type: ControlV2FramePing, RequestID: pingID}); err != nil {
		return 0, err
	}
	select {
	case <-ch:
		return time.Since(started), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-p.done:
		return 0, ErrPeerOffline
	}
}

func (p *controlV2Peer) Close() error {
	var err error
	if p.conn != nil {
		err = p.conn.Close()
	}
	p.shutdown("closed")
	return err
}

func (p *controlV2Peer) enqueueHigh(ctx context.Context, frame ControlV2Frame) error {
	ctx, cancel := defaultTimeoutCtx(ctx)
	defer cancel()
	select {
	case <-p.done:
		return ErrPeerOffline
	default:
	}
	select {
	case p.highTx <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-p.done:
		return ErrPeerOffline
	}
}

func (p *controlV2Peer) tryEnqueueHigh(frame ControlV2Frame) bool {
	select {
	case <-p.done:
		return false
	default:
	}
	select {
	case <-p.done:
		return false
	case p.highTx <- frame:
		return true
	default:
		return false
	}
}

func (p *controlV2Peer) enqueueCancelOrShutdown(requestID, reason string, entryDone <-chan struct{}) {
	frame := ControlV2Frame{Type: ControlV2FrameRPCCancel, RequestID: requestID, Reason: reason}
	if p.tryEnqueueHigh(frame) {
		return
	}
	select {
	case <-p.done:
		return
	case <-entryDone:
		return
	default:
	}
	timer := time.NewTimer(rpcCancelEnqueueTimeout)
	defer timer.Stop()
	select {
	case <-p.done:
		return
	case <-entryDone:
		return
	case p.highTx <- frame:
		return
	case <-timer.C:
		p.shutdown("rpc cancel queue saturated")
	}
}

func (p *controlV2Peer) writeLoop() {
	hb := time.NewTicker(peerHeartbeatInterval)
	defer hb.Stop()
	for {
		var frame ControlV2Frame
		select {
		case <-p.done:
			return
		case frame = <-p.highTx:
		case <-hb.C:
			frame = ControlV2Frame{Type: ControlV2FramePing}
		}
		_ = p.conn.SetWriteDeadline(time.Now().Add(peerWriteTimeout))
		if WriteControlV2Frame(p.conn, frame) != nil {
			p.shutdown("write failed")
			return
		}
		p.highTxSent.Add(1)
	}
}

func (p *controlV2Peer) readLoop() {
	defer p.shutdown("connection closed")
	for {
		_ = p.conn.SetReadDeadline(time.Now().Add(peerReadTimeout))
		frame, err := ReadControlV2Frame(p.reader)
		if err != nil {
			return
		}
		p.infoMu.Lock()
		p.info.LastHeartbeatAt = time.Now()
		p.infoMu.Unlock()
		switch frame.Type {
		case ControlV2FrameRPCResp:
			if frame.RequestID == "" {
				continue
			}
			state := frame.TerminalState
			if state == "" {
				state = RPCStateCompleted
				if frame.Error != nil {
					if frame.Error.Code == "cancelled" {
						state = RPCStateCancelled
					} else {
						state = RPCStateFailed
					}
				}
			}
			p.finishRPCCall(frame.RequestID, state, rpcResponse{result: frame.Result, err: frame.Error})
		case ControlV2FramePing:
			p.tryEnqueueHigh(ControlV2Frame{Type: ControlV2FramePong, RequestID: frame.RequestID, Data: frame.Data})
		case ControlV2FramePong:
			p.pendingMu.Lock()
			ch := p.pendingPings[frame.RequestID]
			delete(p.pendingPings, frame.RequestID)
			p.pendingMu.Unlock()
			if ch != nil {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		case ControlV2FrameEvent:
			if frame.Event == EventJobProgress || frame.CoalesceKey != "" || strings.EqualFold(frame.Priority, "low") {
				p.enqueueInboundProgress(frame)
			} else if frame.Event != "" {
				p.hub.events.emit(HubEvent{Type: HubEventPeerEvent, NodeID: p.nodeID, EventName: frame.Event, Payload: slices.Clone(frame.Data)})
			}
		}
	}
}

func (p *controlV2Peer) enqueueInboundProgress(frame ControlV2Frame) {
	p.receivedProgress.Add(1)
	key := frame.CoalesceKey
	if key == "" && len(frame.Data) > 0 {
		var m struct {
			JobID      string `json:"job_id"`
			DownloadID string `json:"download_id"`
			ServiceID  string `json:"service_id"`
		}
		if json.Unmarshal(frame.Data, &m) == nil {
			if id := firstNonEmpty(m.JobID, m.DownloadID, m.ServiceID); id != "" {
				key = frame.Event + ":" + id
			}
		}
	}
	key = firstNonEmpty(key, frame.Event, "progress")
	p.inProgressMu.Lock()
	if _, exists := p.inProgress[key]; exists {
		p.inProgress[key] = frame
		p.coalescedProgress.Add(1)
	} else if len(p.inProgress) >= 64 {
		p.droppedProgress.Add(1)
	} else {
		p.inProgress[key] = frame
	}
	p.inProgressMu.Unlock()
	select {
	case p.inProgressNotify <- struct{}{}:
	default:
	}
}

func (p *controlV2Peer) progressDispatchLoop() {
	for {
		select {
		case <-p.done:
			return
		case <-p.inProgressNotify:
		}
		for {
			p.inProgressMu.Lock()
			batch := p.inProgress
			if len(batch) > 0 {
				p.inProgress = map[string]ControlV2Frame{}
			}
			p.inProgressMu.Unlock()
			if len(batch) == 0 {
				break
			}
			for _, frame := range batch {
				p.hub.events.emit(HubEvent{Type: HubEventPeerEvent, NodeID: p.nodeID, EventName: frame.Event, Payload: slices.Clone(frame.Data)})
				p.deliveredProgress.Add(1)
			}
			timer := time.NewTimer(defaultProgressCoalesceInterval)
			select {
			case <-p.done:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (p *controlV2Peer) finishRPCCall(requestID string, state RPCTerminalState, resp rpcResponse) {
	p.pendingMu.Lock()
	entry := p.rpcCalls[requestID]
	if entry == nil {
		p.pendingMu.Unlock()
		return
	}
	delete(p.rpcCalls, requestID)
	entry.state = state
	p.recordRPCStateLocked(requestID, state)
	respCh := entry.respCh
	close(entry.done)
	p.pendingMu.Unlock()
	if respCh != nil {
		select {
		case respCh <- resp:
		default:
		}
	}
}

func (p *controlV2Peer) recordRPCStateLocked(requestID string, state RPCTerminalState) {
	if _, exists := p.rpcStates[requestID]; !exists {
		if len(p.rpcStateOrder) >= 1024 {
			delete(p.rpcStates, p.rpcStateOrder[0])
			p.rpcStateOrder = p.rpcStateOrder[1:]
		}
		p.rpcStateOrder = append(p.rpcStateOrder, requestID)
	}
	p.rpcStates[requestID] = state
}

func (p *controlV2Peer) shutdown(reason string) {
	p.closeOnce.Do(func() {
		close(p.done)
		if p.conn != nil {
			_ = p.conn.Close()
		}
		p.pendingMu.Lock()
		for id, entry := range p.rpcCalls {
			terminal := RPCStateFailed
			if entry.cancelRequested {
				terminal = RPCStateCancelled
			}
			entry.state = terminal
			p.recordRPCStateLocked(id, terminal)
			close(entry.done)
			delete(p.rpcCalls, id)
		}
		p.pendingPings = map[string]chan struct{}{}
		p.pendingMu.Unlock()
		info := p.Info()
		if p.hub != nil {
			p.hub.mu.Lock()
			if p.hub.peers[p.nodeID] == p {
				delete(p.hub.peers, p.nodeID)
				p.hub.events.emit(HubEvent{Type: HubEventPeerDisconnected, NodeID: p.nodeID, Peer: &info, Reason: reason})
			}
			p.hub.mu.Unlock()
		}
	})
}
