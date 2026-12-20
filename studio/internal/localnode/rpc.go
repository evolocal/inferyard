package localnode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

type connSession struct {
	connID               uint64
	clientID             string
	clientKind           string
	gracefulDisconnected bool
}

type rpcHandler func(sess *connSession, raw json.RawMessage) (any, error)

func (d *Daemon) buildHandlers() map[string]rpcHandler {
	return map[string]rpcHandler{
		"Ping":             d.handlePing,
		"Status":           d.handleStatus,
		"RegisterClient":   d.handleRegisterClient,
		"StartService":     d.handleStartService,
		"AcquireLease":     d.handleAcquireLease,
		"ReleaseLease":     d.handleReleaseLease,
		"ListServices":     d.handleListServices,
		"StopService":      d.handleStopService,
		"EnqueueJob":       d.handleEnqueueJob,
		"CancelJob":        d.handleCancelJob,
		"ListJobs":         d.handleListJobs,
		"ClientDisconnect": d.handleClientDisconnect,
		"CheckHostLock":    d.handleCheckHostLock,
	}
}

func (d *Daemon) acceptLoop() {
	defer d.wg.Done()
	for {
		conn, err := d.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || d.isClosing() {
				return
			}
			continue
		}
		d.mu.Lock()
		if d.closing {
			d.mu.Unlock()
			_ = conn.Close()
			return
		}
		d.nextConnID++
		cc := &clientConn{id: d.nextConnID, conn: conn}
		d.conns[cc] = struct{}{}
		d.wg.Add(1)
		d.mu.Unlock()
		go d.serveConn(cc)
	}
}

func (d *Daemon) serveConn(cc *clientConn) {
	sess := &connSession{connID: cc.id}
	defer func() {
		_ = cc.conn.Close()
		d.mu.Lock()
		delete(d.conns, cc)
		closing := d.closing
		if closing && sess.clientID != "" {
			if ownerConnID, ok := d.activeClients[sess.clientID]; ok && ownerConnID == sess.connID {
				delete(d.activeClients, sess.clientID)
			}
		}
		d.mu.Unlock()

		if sess.clientID != "" && !sess.gracefulDisconnected && !closing {
			_, _ = d.handleDisconnect(sess.connID, sess.clientID, sess.clientKind, false, true)
		}
		d.wg.Done()
	}()

	for {
		var req RPCRequest
		if err := ReadFrame(cc.conn, &req); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return
			}
			return
		}
		resp := d.dispatch(sess, req)
		if err := WriteFrame(cc.conn, resp); err != nil {
			return
		}
	}
}

func (d *Daemon) dispatch(sess *connSession, req RPCRequest) RPCResponse {
	handler, ok := d.handlers[req.Method]
	if !ok {
		return errResponse(req.ID, fmt.Errorf("unknown method: %s", req.Method))
	}
	res, err := handler(sess, req.Params)
	if err != nil {
		return errResponse(req.ID, err)
	}
	return okResponse(req.ID, res)
}

func (d *Daemon) handlePing(_ *connSession, _ json.RawMessage) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	integrity, err := d.store.IntegrityCheck(ctx)
	cancel()
	if err != nil {
		return nil, err
	}
	pid := int64(os.Getpid())
	ticks, _ := d.ops.readTicks(pid)
	return PingResult{PID: pid, StartTicks: ticks, Revision: d.currentRevision(), DBIntegrity: integrity}, nil
}

func (d *Daemon) handleStatus(_ *connSession, _ json.RawMessage) (any, error) {
	return d.statusSummary()
}

func (d *Daemon) handleRegisterClient(sess *connSession, raw json.RawMessage) (any, error) {
	var params RegisterClientParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	if params.ClientID == "" || (params.ClientKind != ClientKindStudio && params.ClientKind != ClientKindCLI) {
		return nil, fmt.Errorf("invalid register params")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if sess.clientID != "" && sess.clientID != params.ClientID && !sess.gracefulDisconnected {
		return nil, fmt.Errorf("connection already registered as %s", sess.clientID)
	}
	if ownerConnID, exists := d.activeClients[params.ClientID]; exists && ownerConnID != sess.connID {
		return nil, fmt.Errorf("%w: %s", ErrClientIDInUse, params.ClientID)
	}
	d.activeClients[params.ClientID] = sess.connID
	sess.clientID = params.ClientID
	sess.clientKind = params.ClientKind
	sess.gracefulDisconnected = false
	return RegisterClientResult(params), nil
}

func (d *Daemon) handleStartService(sess *connSession, raw json.RawMessage) (any, error) {
	if sess.clientID == "" {
		return nil, fmt.Errorf("client not registered")
	}
	var params StartServiceParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	return d.startService(sess.clientID, sess.clientKind, params)
}

func (d *Daemon) handleAcquireLease(sess *connSession, raw json.RawMessage) (any, error) {
	if sess.clientID == "" {
		return nil, fmt.Errorf("client not registered")
	}
	var params LeaseParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	return d.acquireLease(sess.clientID, params.ServiceID)
}

func (d *Daemon) handleReleaseLease(sess *connSession, raw json.RawMessage) (any, error) {
	if sess.clientID == "" {
		return nil, fmt.Errorf("client not registered")
	}
	var params LeaseParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	return d.releaseLease(sess.clientID, params.ServiceID)
}

func (d *Daemon) handleListServices(_ *connSession, _ json.RawMessage) (any, error) {
	records, err := d.listServices()
	if err != nil {
		return nil, err
	}
	return ListServicesResult{Services: records}, nil
}

func (d *Daemon) handleStopService(_ *connSession, raw json.RawMessage) (any, error) {
	var params StopServiceParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	return d.stopService(params.ServiceID)
}

func (d *Daemon) handleEnqueueJob(sess *connSession, raw json.RawMessage) (any, error) {
	if sess.clientID == "" {
		return nil, fmt.Errorf("client not registered")
	}
	var params EnqueueJobParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	if params.JobID == "" {
		return nil, fmt.Errorf("job_id is required")
	}
	ownerID := params.OwnerClientID
	if ownerID == "" {
		ownerID = sess.clientID
	} else if ownerID != sess.clientID {
		return nil, fmt.Errorf("owner_client_id mismatch")
	}
	now := nowRFC3339()
	job := JobRecord{
		JobID:         params.JobID,
		OwnerClientID: ownerID,
		OwnerKind:     sess.clientKind,
		State:         JobStateQueued,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := d.store.InsertJob(ctx, job)
	cancel()
	if err != nil {
		return nil, err
	}
	d.bumpRevision()
	return job, nil
}

func (d *Daemon) handleCancelJob(_ *connSession, raw json.RawMessage) (any, error) {
	var params CancelJobParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	if params.JobID == "" {
		return nil, fmt.Errorf("job_id is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	job, err := d.store.CancelJob(ctx, params.JobID, nowRFC3339())
	cancel()
	if err != nil {
		return nil, err
	}
	d.bumpRevision()
	return job, nil
}

func (d *Daemon) handleListJobs(_ *connSession, _ json.RawMessage) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	jobs, err := d.store.ListJobs(ctx)
	cancel()
	if err != nil {
		return nil, err
	}
	return ListJobsResult{Jobs: jobs}, nil
}

func (d *Daemon) handleClientDisconnect(sess *connSession, raw json.RawMessage) (any, error) {
	var params ClientDisconnectParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, err
	}
	if sess.clientID == "" {
		return nil, fmt.Errorf("client not registered")
	}
	clientID := params.ClientID
	if clientID == "" {
		clientID = sess.clientID
	}
	if clientID != sess.clientID {
		return nil, fmt.Errorf("client_id mismatch")
	}
	sess.gracefulDisconnected = true
	return d.handleDisconnect(sess.connID, clientID, sess.clientKind, params.StopOwnedServices, false)
}

func (d *Daemon) handleCheckHostLock(_ *connSession, _ json.RawMessage) (any, error) {
	return CheckHostLockAdmission(d.hostLockPath, d.hostStatePath), nil
}

func okResponse(id string, result any) RPCResponse {
	raw, err := json.Marshal(result)
	if err != nil {
		return errResponse(id, err)
	}
	return RPCResponse{ID: id, OK: true, Result: raw}
}

func errResponse(id string, err error) RPCResponse {
	return RPCResponse{ID: id, OK: false, Error: err.Error()}
}
