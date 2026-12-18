package localnode

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const defaultAdoptPollInterval = 2 * time.Second

// Config configures a single-owner localnode Daemon instance.
type Config struct {
	StateDir          string
	SocketPath        string
	HostLockDir       string
	HostLockPath      string
	HostStatePath     string
	ProcessOps        ProcessOps
	AdoptPollInterval time.Duration
}

type managedService struct {
	rec         ServiceRecord
	leases      map[string]struct{}
	pendingStop bool
	stopping    bool
	reaped      chan struct{}
}

type stopTarget struct {
	serviceID  string
	pid        int64
	startTicks int64
	reaped     <-chan struct{}
	endpoint   string
	port       int
	family     string
}

type adoptedCandidate struct {
	serviceID  string
	pid        int64
	startTicks int64
}

type clientConn struct {
	id   uint64
	conn net.Conn
}

// Daemon is the single local owner of node.lock, node.sock, node.db, and managed child services.
type Daemon struct {
	cfg           Config
	lock          *InstanceLock
	ln            net.Listener
	sockPath      string
	hostLockPath  string
	hostStatePath string
	adoptPoll     time.Duration
	store         *Store
	ops           ProcessOps
	handlers      map[string]rpcHandler

	stopCh        chan struct{}
	mu            sync.Mutex
	closing       bool
	closed        bool
	revision      uint64
	nextConnID    uint64
	activeClients map[string]uint64
	services      map[string]*managedService
	starting      map[string]struct{}
	conns         map[*clientConn]struct{}
	wg            sync.WaitGroup
	dbUpdateWG    sync.WaitGroup
}

// Start acquires node.lock FIRST, validates the socket path, opens SQLite WAL node.db
// (checking PRAGMA integrity_check == ok), adopts verified running services, and binds
// the transport socket. Competing instances return ErrAlreadyRunning before touching DB or socket.
func Start(cfg Config) (*Daemon, error) {
	if cfg.StateDir == "" {
		return nil, fmt.Errorf("state dir is required")
	}
	sockPath := ResolveSocketPath(cfg.StateDir, cfg.SocketPath)
	lock, err := AcquireInstanceLock(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	if err := ValidateSocketPath(sockPath); err != nil {
		_ = lock.Close()
		return nil, err
	}
	store, err := openVerifiedStore(filepath.Join(cfg.StateDir, DefaultDBName))
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	d := newDaemonInstance(cfg, lock, store)
	if err := d.adoptPersistedServices(); err != nil {
		d.cleanupStartFailure()
		return nil, err
	}
	ln, boundPath, err := listenTransport(cfg.StateDir, sockPath)
	if err != nil {
		d.cleanupStartFailure()
		return nil, err
	}
	d.ln = ln
	d.sockPath = boundPath

	d.wg.Add(2)
	go d.acceptLoop()
	go d.adoptLivenessLoop()
	return d, nil
}

func openVerifiedStore(dbPath string) (*Store, error) {
	store, err := OpenStore(dbPath)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	integrity, err := store.IntegrityCheck(ctx)
	cancel()
	if err != nil || integrity != "ok" {
		_ = store.Close()
		return nil, fmt.Errorf("sqlite integrity check failed (%q): %w", integrity, err)
	}
	return store, nil
}

func newDaemonInstance(cfg Config, lock *InstanceLock, store *Store) *Daemon {
	poll := cfg.AdoptPollInterval
	if poll <= 0 {
		poll = defaultAdoptPollInterval
	}
	hostLockPath, hostStatePath := ResolveHostLockPaths(cfg.HostLockDir, cfg.HostLockPath, cfg.HostStatePath)
	d := &Daemon{
		cfg:           cfg,
		lock:          lock,
		hostLockPath:  hostLockPath,
		hostStatePath: hostStatePath,
		adoptPoll:     poll,
		store:         store,
		ops:           cfg.ProcessOps,
		stopCh:        make(chan struct{}),
		activeClients: make(map[string]uint64),
		services:      make(map[string]*managedService),
		starting:      make(map[string]struct{}),
		conns:         make(map[*clientConn]struct{}),
	}
	d.handlers = d.buildHandlers()
	return d
}

func (d *Daemon) cleanupStartFailure() {
	_ = d.store.Close()
	_ = d.lock.Close()
}

// SocketPath returns the bound transport address.
func (d *Daemon) SocketPath() string { return d.sockPath }

// Store returns the underlying narrow SQLite store.
func (d *Daemon) Store() *Store { return d.store }

// Close gracefully shuts down the listener, adopted-service liveness loop, active client
// connections, SQLite store, and instance lock while preserving keep_on_exit children.
func (d *Daemon) Close() error {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		return nil
	}
	d.closing = true
	close(d.stopCh)
	conns := make([]*clientConn, 0, len(d.conns))
	for c := range d.conns {
		conns = append(conns, c)
	}
	d.mu.Unlock()

	var firstErr error
	if d.ln != nil {
		if err := d.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			firstErr = err
		}
	}
	for _, c := range conns {
		_ = c.conn.Close()
	}
	d.wg.Wait()
	d.dbUpdateWG.Wait()

	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()

	if d.sockPath != "" {
		_ = os.Remove(d.sockPath)
	}
	if err := d.store.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := d.lock.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (d *Daemon) isClosing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closing
}

func (d *Daemon) bumpRevisionLocked() uint64 {
	d.revision++
	return d.revision
}

func (d *Daemon) bumpRevision() uint64 {
	d.mu.Lock()
	rev := d.bumpRevisionLocked()
	d.mu.Unlock()
	return rev
}

func (d *Daemon) currentRevision() uint64 {
	d.mu.Lock()
	rev := d.revision
	d.mu.Unlock()
	return rev
}

func (d *Daemon) adoptPersistedServices() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	records, err := d.store.ListServices(ctx)
	if err != nil {
		return fmt.Errorf("list persisted services: %w", err)
	}
	now := nowRFC3339()
	for _, rec := range records {
		if rec.State != ServiceStateRunning && rec.State != ServiceStateIdentityUnverified {
			continue
		}
		d.reconcilePersistedService(ctx, rec, now)
	}
	return nil
}

func (d *Daemon) reconcilePersistedService(ctx context.Context, rec ServiceRecord, now string) {
	ticks, err := d.ops.readTicks(rec.PID)
	switch {
	case err == nil && ticks > 0 && ticks == rec.StartTicks:
		if rec.State != ServiceStateRunning {
			_, _ = d.store.UpdateServiceStateIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, ServiceStateRunning, now)
			rec.State = ServiceStateRunning
			rec.UpdatedAt = now
		}
		rec.Adopted = true
		d.services[rec.ServiceID] = &managedService{
			rec:    rec,
			leases: make(map[string]struct{}),
		}
	case errors.Is(err, os.ErrNotExist):
		_, _ = d.store.UpdateServiceStateIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, ServiceStateExited, now)
	default:
		_, _ = d.store.UpdateServiceStateIfMatch(ctx, rec.ServiceID, rec.PID, rec.StartTicks, ServiceStateIdentityUnverified, now)
		rec.State = ServiceStateIdentityUnverified
		rec.UpdatedAt = now
		rec.Adopted = true
		d.services[rec.ServiceID] = &managedService{
			rec:    rec,
			leases: make(map[string]struct{}),
		}
	}
}

func (d *Daemon) adoptLivenessLoop() {
	defer d.wg.Done()
	ticker := time.NewTicker(d.adoptPoll)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			d.sweepAdoptedServices()
		}
	}
}

func (d *Daemon) sweepAdoptedServices() {
	candidates := d.snapshotAdoptedCandidates()
	for _, cand := range candidates {
		ticks, err := d.ops.readTicks(cand.pid)
		if err == nil && ticks > 0 && ticks == cand.startTicks {
			continue
		}
		newState := ServiceStateIdentityUnverified
		if errors.Is(err, os.ErrNotExist) {
			newState = ServiceStateExited
		}
		d.transitionAdoptedState(cand, newState)
	}
}

func (d *Daemon) snapshotAdoptedCandidates() []adoptedCandidate {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing || d.closed {
		return nil
	}
	var out []adoptedCandidate
	for _, ms := range d.services {
		if ms.rec.Adopted && !ms.stopping && ms.rec.State == ServiceStateRunning {
			out = append(out, adoptedCandidate{
				serviceID:  ms.rec.ServiceID,
				pid:        ms.rec.PID,
				startTicks: ms.rec.StartTicks,
			})
		}
	}
	return out
}

func (d *Daemon) transitionAdoptedState(cand adoptedCandidate, newState string) {
	updatedAt := nowRFC3339()
	d.mu.Lock()
	if d.closing || d.closed {
		d.mu.Unlock()
		return
	}
	ms, ok := d.services[cand.serviceID]
	if !ok || !ms.rec.Adopted || ms.stopping || ms.rec.PID != cand.pid || ms.rec.StartTicks != cand.startTicks {
		d.mu.Unlock()
		return
	}
	if newState == ServiceStateIdentityUnverified {
		ms.rec.State = ServiceStateIdentityUnverified
		ms.rec.UpdatedAt = updatedAt
	} else {
		delete(d.services, cand.serviceID)
	}
	d.dbUpdateWG.Add(1)
	d.mu.Unlock()
	defer d.dbUpdateWG.Done()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, _ = d.store.UpdateServiceStateIfMatch(ctx, cand.serviceID, cand.pid, cand.startTicks, newState, updatedAt)
	cancel()
	d.bumpRevision()
}

func (d *Daemon) statusSummary() (StatusResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	integrity, err := d.store.IntegrityCheck(ctx)
	if err != nil {
		return StatusResult{}, err
	}
	services, err := d.store.ListServices(ctx)
	if err != nil {
		return StatusResult{}, err
	}
	jobs, err := d.store.ListJobs(ctx)
	if err != nil {
		return StatusResult{}, err
	}
	runningServices := 0
	for _, s := range services {
		if s.State == ServiceStateRunning {
			runningServices++
		}
	}
	queuedJobs := 0
	for _, j := range jobs {
		if j.State == JobStateQueued {
			queuedJobs++
		}
	}
	pid := int64(os.Getpid())
	ticks, _ := d.ops.readTicks(pid)
	return StatusResult{
		PID:                 pid,
		StartTicks:          ticks,
		Revision:            d.currentRevision(),
		StateDir:            d.cfg.StateDir,
		SocketPath:          d.sockPath,
		DBIntegrity:         integrity,
		ServiceCount:        len(services),
		RunningServiceCount: runningServices,
		JobCount:            len(jobs),
		QueuedJobCount:      queuedJobs,
		HostLock:            CheckHostLockAdmission(d.hostLockPath, d.hostStatePath),
	}, nil
}
