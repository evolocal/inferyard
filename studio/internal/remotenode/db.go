package remotenode

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/provisioning"
	"inferyard/internal/store"
	"inferyard/studio/internal/remote"
)

const (
	AgentDBFileName      = "remote-agent.db"
	agentDBSchemaVersion = 1
	kvKeyWorkspace       = "workspace"
	kvKeyModelRoots      = "model_roots"
	kvKeyAutostart       = "autostart"
	agentDBTimeout       = 5 * time.Second
)

var agentDBSchemaV1DDL = []string{
	`CREATE TABLE IF NOT EXISTS agent_config_kv (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at TEXT NOT NULL);`,
	`CREATE TABLE IF NOT EXISTS remote_services (service_id TEXT PRIMARY KEY, receipt_json TEXT NOT NULL, status TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_services_status ON remote_services(status);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_services_port ON remote_services(port);`,
	`CREATE TABLE IF NOT EXISTS remote_jobs (job_id TEXT PRIMARY KEY, state TEXT NOT NULL DEFAULT '', cancel_requested INTEGER NOT NULL DEFAULT 0, job_json TEXT NOT NULL, context_speed_result_json TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL);`,
	`CREATE INDEX IF NOT EXISTS idx_remote_jobs_state ON remote_jobs(state);`,
	`PRAGMA user_version = 1;`,
}

type remoteJobRow struct {
	JobID, State, JobJSON, ContextSpeedResultJSON, UpdatedAt string
	CancelRequested                                          bool
}

type agentDB struct {
	db       *store.DB
	stateDir string
}

func openAgentDB(stateDir string) (*agentDB, error) {
	resolved := filepath.Clean(strings.TrimSpace(stateDir))
	if resolved == "" || resolved == "." {
		return nil, errors.New("remotenode: stateDir is required for remote-agent.db")
	}
	db, err := store.Open(filepath.Join(resolved, AgentDBFileName), store.OpenOptions{RootDir: resolved, SynchronousFull: true, AllowDeleteFallback: true})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var ver int
	if err := db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("remotenode: read user_version: %w", err)
	}
	if ver > agentDBSchemaVersion {
		_ = db.Close()
		return nil, fmt.Errorf("remotenode: unsupported remote-agent.db schema version %d > %d", ver, agentDBSchemaVersion)
	}
	if ver < agentDBSchemaVersion {
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			for _, stmt := range agentDBSchemaV1DDL {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("remotenode: apply schema v1: %w", err)
		}
	}
	return &agentDB{db: db, stateDir: resolved}, nil
}

func (d *agentDB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}
func agentDBNowUTC() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func agentDBFileExists(stateDir string) bool {
	return strings.TrimSpace(stateDir) != "" && fileio.IsRegularNonSymlink(filepath.Join(stateDir, AgentDBFileName))
}

type agentDBRef struct {
	stateDir string
	mu       sync.Mutex
	db       *agentDB
	closed   bool
}

func (h *agentDBRef) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	db := h.db
	h.closed, h.db = true, nil
	h.mu.Unlock()
	return db.Close()
}

func withAgentDBCtx(ref *agentDBRef, stateDir string, create bool, fn func(context.Context, *agentDB) error) error {
	run := func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return fn(ctx, db)
	}
	if ref != nil {
		ref.mu.Lock()
		if ref.db == nil && !ref.closed && (create || agentDBFileExists(ref.stateDir)) {
			opened, err := openAgentDB(ref.stateDir)
			if err != nil {
				ref.mu.Unlock()
				return err
			}
			ref.db = opened
		}
		if ref.db != nil {
			err := run(ref.db)
			ref.mu.Unlock()
			return err
		}
		closed, dir := ref.closed, ref.stateDir
		ref.mu.Unlock()
		if !closed {
			return run(nil)
		}
		stateDir = dir
	}
	if strings.TrimSpace(stateDir) == "" || (!create && !agentDBFileExists(stateDir)) {
		return run(nil)
	}
	db, err := openAgentDB(stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return run(db)
}

func (d *agentDB) execWrite(ctx context.Context, query string, args ...any) error {
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}

func (d *agentDB) queryExists(ctx context.Context, query string, args ...any) (bool, error) {
	var one int
	err := d.db.Reader.QueryRowContext(ctx, query, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func (d *agentDB) SetConfigKV(ctx context.Context, key, valueJSON string) error {
	return d.execWrite(ctx, `INSERT INTO agent_config_kv (key, value_json, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at;`, key, valueJSON, agentDBNowUTC())
}

func (d *agentDB) GetRemoteService(ctx context.Context, serviceID string) (ServiceRecord, bool, error) {
	var raw string
	err := d.db.Reader.QueryRowContext(ctx, `SELECT receipt_json FROM remote_services WHERE service_id = ?;`, serviceID).Scan(&raw)
	if err == sql.ErrNoRows {
		return ServiceRecord{}, false, nil
	}
	if err != nil {
		return ServiceRecord{}, false, err
	}
	rec, err := decodeServiceRecordJSON(serviceID, []byte(raw))
	return rec, err == nil, err
}

func (d *agentDB) queryServices(ctx context.Context, query string, args ...any) ([]ServiceRecord, error) {
	rows, err := d.db.Reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ServiceRecord
	for rows.Next() {
		var sid, raw string
		if err := rows.Scan(&sid, &raw); err != nil {
			return nil, err
		}
		if rec, err := decodeServiceRecordJSON(sid, []byte(raw)); err == nil {
			out = append(out, rec)
		}
	}
	return out, rows.Err()
}

func decodeServiceRecordJSON(expectedID string, raw []byte) (ServiceRecord, error) {
	var rec ServiceRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return ServiceRecord{}, fmt.Errorf("decode service receipt: %w", err)
	}
	if expectedID != "" && rec.ServiceID != expectedID {
		return ServiceRecord{}, ErrServiceNotFound
	}
	rec.Endpoint, rec.State = cmp.Or(rec.Endpoint, resolveServiceEndpoint(rec)), cmp.Or(rec.State, rec.Status)
	return rec, nil
}

func (d *agentDB) UpsertRemoteJobsBatch(ctx context.Context, rows []remoteJobRow) error {
	if len(rows) == 0 {
		return nil
	}
	now := agentDBNowUTC()
	return d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			c := 0
			if r.CancelRequested {
				c = 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO remote_jobs (job_id, state, cancel_requested, job_json, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(job_id) DO UPDATE SET state = excluded.state, cancel_requested = MAX(remote_jobs.cancel_requested, excluded.cancel_requested), job_json = excluded.job_json, updated_at = excluded.updated_at WHERE remote_jobs.state NOT IN ('done', 'failed', 'cancelled');`,
				r.JobID, r.State, c, r.JobJSON, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *agentDB) queryJobs(ctx context.Context, where string, args ...any) ([]remoteJobRow, error) {
	rows, err := d.db.Reader.QueryContext(ctx, `SELECT job_id, state, cancel_requested, job_json, context_speed_result_json, updated_at FROM remote_jobs `+where+`;`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []remoteJobRow
	for rows.Next() {
		var r remoteJobRow
		var c int
		if err := rows.Scan(&r.JobID, &r.State, &c, &r.JobJSON, &r.ContextSpeedResultJSON, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.CancelRequested = c != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *agentDB) ReconcileActiveRemoteJobs(ctx context.Context, finishedAt string) (int, error) {
	updated := 0
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT job_id, job_json FROM remote_jobs WHERE state IN ('running', 'starting', 'queued');`)
		if err != nil {
			return err
		}
		var stale [][2]string
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				_ = rows.Close()
				return err
			}
			stale = append(stale, [2]string{id, raw})
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return err
		}
		now := agentDBNowUTC()
		for _, it := range stale {
			var doc map[string]any
			if json.Unmarshal([]byte(it[1]), &doc) != nil || doc == nil {
				doc = map[string]any{"job_id": it[0]}
			}
			doc["task_id"], doc["state"], doc["status"] = cmp.Or(stringField(doc, "task_id"), it[0]), "failed", "failed"
			if doc["code"] == nil {
				doc["code"] = 4
			}
			doc["finished_at"], doc["error"] = cmp.Or(stringField(doc, "finished_at"), finishedAt), map[string]any{"code": "agent_restarted", "message": "node agent restarted before benchmark completed", "limitations": []string{"agent_restarted"}}
			if rawNext, mErr := json.Marshal(doc); mErr == nil {
				if _, err := tx.ExecContext(ctx, `UPDATE remote_jobs SET state = 'failed', job_json = ?, updated_at = ? WHERE job_id = ?;`, string(rawNext), now, it[0]); err != nil {
					return err
				}
				updated++
			}
		}
		return nil
	})
	return updated, err
}

// --- Path, workspace, model roots & JSON helpers ---

func validAbsolutePath(raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, 0) || !filepath.IsAbs(raw) {
		return "", false
	}
	return filepath.Clean(raw), true
}
func isSymlinkPath(path string) bool      { return fileio.IsLinkedPath(path) }
func isPlainRegularFile(path string) bool { return fileio.IsRegularNonSymlink(path) }
func isExistingDir(path string) bool      { return fileio.IsDir(path) }

func resolvePathLikePython(raw string) string {
	if resolved, err := evidence.ResolvePath(raw); err == nil {
		return resolved
	}
	return filepath.Clean(raw)
}

func isPathStrictlyWithin(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isPathWithinRoots(target string, roots []string) bool {
	rt := resolvePathLikePython(target)
	for _, root := range roots {
		if rr := resolvePathLikePython(root); rt == rr || isPathStrictlyWithin(rt, rr) {
			return true
		}
	}
	return false
}

func hasParentTraversalSegment(raw string) bool {
	for _, seg := range strings.FieldsFunc(raw, func(r rune) bool { return r == filepath.Separator || r == '/' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func checkNoSymlinkAncestors(target, root, errMsg string) *remote.RPCError {
	cleanRoot := filepath.Clean(root)
	if isSymlinkPath(cleanRoot) || isSymlinkPath(filepath.Clean(target)) {
		return rpcErrInvalid(errMsg)
	}
	for cur := filepath.Dir(filepath.Clean(target)); cur != cleanRoot && isPathStrictlyWithin(cur, cleanRoot); cur = filepath.Dir(cur) {
		if isSymlinkPath(cur) {
			return rpcErrInvalid(errMsg)
		}
		if filepath.Dir(cur) == cur {
			break
		}
	}
	return nil
}

func getConfigKV(ref *agentDBRef, stateDir, key string) (string, bool) {
	var val string
	var found bool
	_ = withAgentDBCtx(ref, stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db != nil && db.db.Reader.QueryRowContext(ctx, `SELECT value_json FROM agent_config_kv WHERE key = ?;`, key).Scan(&val) == nil {
			found = true
		}
		return nil
	})
	return val, found
}

func loadWorkspaces(ref *agentDBRef, stateDir string) (string, []string) {
	current := filepath.Join(filepath.Clean(stateDir), "workspace")
	if abs, err := filepath.Abs(stateDir); err == nil {
		current = filepath.Join(abs, "workspace")
	}
	raw, ok := getConfigKV(ref, stateDir, kvKeyWorkspace)
	var doc map[string]any
	if !ok || json.Unmarshal([]byte(raw), &doc) != nil || doc == nil {
		return current, nil
	}
	if valid, ok := validAbsolutePath(stringField(doc, "path")); ok {
		current = valid
	}
	var prev []string
	for _, s := range coerceStrings(doc["previous"]) {
		if valid, ok := validAbsolutePath(s); ok && valid != current {
			prev = append(prev, valid)
		}
	}
	return current, dedupeStrings(prev)
}

func allWorkspaces(ref *agentDBRef, stateDir string) []string {
	cur, prev := loadWorkspaces(ref, stateDir)
	return append([]string{cur}, prev...)
}

func normalizeModelRootPath(raw string, requireDir bool) (string, *remote.RPCError) {
	if _, ok := validAbsolutePath(raw); !ok {
		return "", rpcErrInvalid("model root must be a non-empty absolute path")
	}
	resolved := resolvePathLikePython(raw)
	if requireDir && !isExistingDir(resolved) {
		return "", rpcErrInvalid("model root must be an existing directory")
	}
	return resolved, nil
}

func normalizeModelRootsList(rawPaths []string, primary string, requireDir bool) ([]string, *remote.RPCError) {
	pReal, out := resolvePathLikePython(primary), make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		resolved, rpcErr := normalizeModelRootPath(raw, requireDir)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if resolved != pReal {
			out = append(out, resolved)
		}
	}
	return dedupeStrings(out), nil
}

func loadModelRoots(ref *agentDBRef, stateDir string) (primary string, extra []string, workspaceRoot string, rpcErr *remote.RPCError) {
	cur, _ := loadWorkspaces(ref, stateDir)
	primary, workspaceRoot = filepath.Join(cur, "models"), cur
	raw, found := getConfigKV(ref, stateDir, kvKeyModelRoots)
	if !found {
		return primary, []string{}, workspaceRoot, nil
	}
	var parsed []string
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return "", nil, "", rpcErrInvalid("extra_roots must be a list")
	}
	extra, rpcErr = normalizeModelRootsList(parsed, primary, false)
	return primary, extra, workspaceRoot, rpcErr
}

func workspaceSubRoots(ref *agentDBRef, stateDir, sub string, extra []string) []string {
	cur, prev := loadWorkspaces(ref, stateDir)
	roots := append([]string{filepath.Join(cur, sub)}, extra...)
	for _, ws := range prev {
		if cand := filepath.Join(ws, sub); isExistingDir(cand) {
			roots = append(roots, cand)
		}
	}
	return dedupeStrings(roots)
}

func modelScanRoots(ref *agentDBRef, stateDir string, params map[string]any) ([]string, bool, *remote.RPCError) {
	if custom, present, rpcErr := extractStringSliceParam(params, "models_roots"); rpcErr != nil || present {
		return custom, present, rpcErr
	}
	_, extra, _, rpcErr := loadModelRoots(ref, stateDir)
	if rpcErr != nil {
		return nil, false, rpcErr
	}
	return workspaceSubRoots(ref, stateDir, "models", extra), false, nil
}

func owningWorkspace(target string, workspaces []string) string {
	for _, ws := range workspaces {
		for _, cand := range dedupeStrings([]string{ws, resolvePathLikePython(ws)}) {
			if isPathStrictlyWithin(target, filepath.Join(cand, "engines")) || isPathStrictlyWithin(target, filepath.Join(cand, "models")) {
				return cand
			}
		}
	}
	return ""
}

func managedDeleteUnit(target, workspace string) string {
	if modelsRoot := filepath.Join(workspace, "models"); isPathStrictlyWithin(target, modelsRoot) {
		if parent := filepath.Dir(target); isPathStrictlyWithin(parent, modelsRoot) && isPlainRegularFile(filepath.Join(parent, "source.json")) {
			return parent
		}
	}
	enginesRoot := filepath.Join(workspace, "engines")
	for cur := target; isPathStrictlyWithin(cur, enginesRoot); cur = filepath.Dir(cur) {
		if isExistingDir(cur) && (isPlainRegularFile(filepath.Join(cur, "engine-prepare.json")) ||
			isPlainRegularFile(filepath.Join(cur, "runtime-receipt.json")) ||
			isPlainRegularFile(filepath.Join(cur, "installation.json")) || provisioning.ReadManagedEngineReceipt(cur) != nil) {
			return cur
		}
		if filepath.Dir(cur) == cur {
			break
		}
	}
	return target
}

func readExistingJSONMap(path string) (map[string]any, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil || isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return nil, cmp.Or(err, fmt.Errorf("%s must be a regular non-symlink file", filepath.Base(path)))
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, cmp.Or(err, fmt.Errorf("invalid JSON object in %s", filepath.Base(path)))
	}
	return doc, nil
}

func writeAtomicPrivateFile(path string, data []byte, perm os.FileMode) error {
	if err := evidence.AtomicBytes(path, data); err != nil {
		return err
	}
	if runtime.GOOS != "windows" && perm != 0o600 {
		return os.Chmod(path, perm)
	}
	return nil
}

func writeAtomicPrivateJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return evidence.AtomicBytes(path, append(data, '\n'))
}

func dedupeStrings(items []string) []string {
	seen, out := make(map[string]struct{}, len(items)), make([]string, 0, len(items))
	for _, s := range items {
		if _, dup := seen[s]; !dup {
			seen[s], out = struct{}{}, append(out, s)
		}
	}
	return out
}

func coerceStrings(raw any) []string { list, _ := extractStringSlice(raw); return list }

func extractStringSliceParam(params map[string]any, key string) ([]string, bool, *remote.RPCError) {
	rawVal, present := params[key]
	if !present {
		return nil, false, nil
	}
	if out, ok := extractStringSlice(rawVal); ok {
		return out, true, nil
	}
	return nil, true, rpcErrInvalid(key + " must be a list of strings")
}

func stringField(m map[string]any, key string) string { s, _ := m[key].(string); return s }
func firstNonEmptyString(values ...any) string {
	for _, val := range values {
		if s, ok := val.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func extractStringSlice(raw any) ([]string, bool) {
	switch items := raw.(type) {
	case []string:
		return append([]string(nil), items...), true
	case []any:
		out := make([]string, len(items))
		for i, item := range items {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out[i] = s
		}
		return out, true
	default:
		return nil, false
	}
}

func extractAnyMapSlice(raw any) []map[string]any {
	switch s := raw.(type) {
	case []map[string]any:
		return s
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func jsonNumberFloat(raw any) (float64, bool) {
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case uint64:
		return float64(v), true
	}
	return 0, false
}

func jsonNumberInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return 0, false
		}
		n, err := v.Int64()
		return int(n), err == nil
	case int:
		return v, true
	case int64:
		return int(v), true
	case int32:
		return int(v), true
	case uint64:
		return int(v), v <= math.MaxInt
	}
	return 0, false
}

func extractOptionalInt(raw any) *int {
	if v, ok := jsonNumberInt(raw); raw != nil && ok {
		return &v
	}
	return nil
}

func cloneMapShallow(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	return maps.Clone(src)
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func randomHexID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("id-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
