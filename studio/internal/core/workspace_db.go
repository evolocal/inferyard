package core

import (
	"context"
	"inferyard/internal/community"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// serviceDBs owns the lazy-opened low-memory SQLite handles for workspace.db and studio.db.
// Lock ordering invariant: wsMu and studioMu are strict leaf locks and must never acquire Service.mu.
type serviceDBs struct {
	wsMu     sync.Mutex
	wsClosed bool
	wsPath   string
	wsDB     *store.WorkspaceDB

	studioMu     sync.Mutex
	studioClosed bool
	studioPath   string
	studioDB     *studioDB
}

func (s *Service) currentWorkspaceRoot() string {
	if s == nil {
		return ""
	}
	if s.paths != nil && strings.TrimSpace(s.paths.Workspace) != "" {
		return strings.TrimSpace(s.paths.Workspace)
	}
	if w := workspaceRoot(s.userSettings()); w != nil {
		return strings.TrimSpace(*w)
	}
	return ""
}

func (s *Service) currentWorkspaceRootLocked() string {
	if s == nil {
		return ""
	}
	if s.paths != nil && strings.TrimSpace(s.paths.Workspace) != "" {
		return strings.TrimSpace(s.paths.Workspace)
	}
	if w := workspaceRoot(s.settings); w != nil {
		return strings.TrimSpace(*w)
	}
	return ""
}

// workspaceDB returns the active *store.WorkspaceDB for the current workspace.
// When create is false and workspace.db does not yet exist on disk, it returns (nil, canonWS, nil)
// without creating any files on disk.
func (s *Service) workspaceDB(create bool) (*store.WorkspaceDB, string, error) {
	if s == nil {
		return nil, "", nil
	}
	return s.workspaceDBFor(s.currentWorkspaceRoot(), create)
}

// workspaceDBFor opens or reuses workspace.db for wsRoot. Safe to call while holding Service.mu.
func (s *Service) workspaceDBFor(wsRoot string, create bool) (*store.WorkspaceDB, string, error) {
	if s == nil {
		return nil, "", nil
	}
	ws := strings.TrimSpace(wsRoot)
	if ws == "" {
		return nil, "", nil
	}
	if isSymlinkPath(ws) {
		return nil, "", store.ErrSymlinkRefused
	}
	canonWS, err := canonical(ws)
	if err != nil || !filepath.IsAbs(canonWS) {
		return nil, "", store.ErrInvalidPath
	}

	s.dbs.wsMu.Lock()
	defer s.dbs.wsMu.Unlock()
	if s.dbs.wsClosed {
		return nil, canonWS, store.ErrClosed
	}
	if s.dbs.wsDB != nil && s.dbs.wsPath == canonWS {
		return s.dbs.wsDB, canonWS, nil
	}
	if !create {
		dbPath := filepath.Join(canonWS, store.WorkspaceDBFileName)
		info, statErr := os.Lstat(dbPath)
		if os.IsNotExist(statErr) {
			return nil, canonWS, nil
		}
		if statErr != nil {
			return nil, canonWS, statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, canonWS, store.ErrSymlinkRefused
		}
	}
	if s.dbs.wsDB != nil {
		_ = s.dbs.wsDB.Close()
		s.dbs.wsDB = nil
		s.dbs.wsPath = ""
	}
	wdb, err := store.OpenWorkspaceDB(canonWS, store.OpenOptions{
		RootDir:             canonWS,
		AllowDeleteFallback: true,
	})
	if err != nil {
		return nil, canonWS, err
	}
	s.dbs.wsDB = wdb
	s.dbs.wsPath = canonWS
	return wdb, canonWS, nil
}

func (s *Service) closeWorkspaceDB() {
	if s == nil {
		return
	}
	s.dbs.wsMu.Lock()
	wdb := s.dbs.wsDB
	s.dbs.wsDB = nil
	s.dbs.wsPath = ""
	s.dbs.wsMu.Unlock()
	if wdb != nil {
		_ = wdb.Close()
	}
}

func (s *Service) closeDatabasesOnShutdown() {
	if s == nil {
		return
	}
	s.dbs.wsMu.Lock()
	s.dbs.wsClosed = true
	wdb := s.dbs.wsDB
	s.dbs.wsDB = nil
	s.dbs.wsPath = ""
	s.dbs.wsMu.Unlock()
	if wdb != nil {
		_ = wdb.Close()
	}

	s.dbs.studioMu.Lock()
	s.dbs.studioClosed = true
	sdb := s.dbs.studioDB
	s.dbs.studioDB = nil
	s.dbs.studioPath = ""
	s.dbs.studioMu.Unlock()
	if sdb != nil {
		_ = sdb.Close()
	}
}

// clearWorkspaceDBArtifacts wipes transient tables in workspace.db while keeping protected
// asset metadata (models, engines, engine_files, bundles) intact.
func (s *Service) clearWorkspaceDBArtifacts(wsRoot string) error {
	wdb, _, err := s.workspaceDBFor(wsRoot, false)
	if err != nil || wdb == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return wdb.ClearArtifacts(ctx)
}

func canUseWorkspaceAssetCache(ws string) bool {
	if ws == "" {
		return false
	}
	info, err := os.Lstat(ws)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if isInitializedWorkspace(ws) {
		return true
	}
	_, dbErr := os.Lstat(filepath.Join(ws, store.WorkspaceDBFileName))
	return dbErr == nil
}

func (s *Service) withWorkspaceModelCache(ctx context.Context) context.Context {
	if s == nil {
		return ctx
	}
	ws := s.currentWorkspaceRoot()
	if !canUseWorkspaceAssetCache(ws) {
		return ctx
	}
	if wdb, _, err := s.workspaceDBFor(ws, true); err == nil && wdb != nil {
		return platforms.WithGGUFMetaStore(ctx, wdb)
	}
	return ctx
}

// workspaceDBForRead opens workspace.db for read + lazy backfill when the workspace
// is initialized (preparation.json present) or already contains workspace.db.
// It avoids creating workspace.db inside arbitrary uninitialized directories.
func (s *Service) workspaceDBForRead() *store.WorkspaceDB {
	if s == nil {
		return nil
	}
	ws := s.currentWorkspaceRoot()
	if !canUseWorkspaceAssetCache(ws) {
		return nil
	}
	wdb, _, err := s.workspaceDBFor(ws, true)
	if err != nil {
		return nil
	}
	return wdb
}

// workspaceDBForWrite opens (creating if needed) workspace.db for explicit write operations
// such as starting a benchmark run or creating a report inside an existing workspace dir.
func (s *Service) workspaceDBForWrite() *store.WorkspaceDB {
	if s == nil {
		return nil
	}
	ws := s.currentWorkspaceRoot()
	if ws == "" {
		return nil
	}
	info, err := os.Lstat(ws)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	wdb, _, err := s.workspaceDBFor(ws, true)
	if err != nil {
		return nil
	}
	return wdb
}

// releaseDBMemoryForModel releases idle SQLite memory at cold boundaries (e.g. before engine load).
func (s *Service) releaseDBMemoryForModel(ctx context.Context) {
	if s == nil {
		return
	}
	var dbs []*store.DB
	s.dbs.wsMu.Lock()
	if s.dbs.wsDB != nil {
		dbs = append(dbs, s.dbs.wsDB.DB())
	}
	s.dbs.wsMu.Unlock()
	s.dbs.studioMu.Lock()
	if s.dbs.studioDB != nil {
		dbs = append(dbs, s.dbs.studioDB.db)
	}
	s.dbs.studioMu.Unlock()
	if len(dbs) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	relCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, db := range dbs {
		_ = db.ReleaseMemoryForModel(relCtx)
	}
}

// ResolveRunShareDigest returns the canonical community share digest for a local run:
// runs.run_digest when indexed and sealed in workspace.db (zero evidence file hashing),
// falling back to ManifestSHA256 otherwise.
func (s *Service) ResolveRunShareDigest(ctx context.Context, runDir, runID string) (string, error) {
	return community.ResolveRunShareDigest(ctx, s.workspaceDBForRead(), runDir, runID)
}

// ProjectRunForCommunity verifies runDir's disk evidence and projects it into
// community-submission.v1 using the active workspace.db when the run is indexed & sealed.
func (s *Service) ProjectRunForCommunity(ctx context.Context, runDir, runID string, opts community.ProjectOptions) (community.SubmissionPayload, error) {
	opts.WorkspaceDB = s.workspaceDBForRead()
	if opts.RunID == "" {
		opts.RunID = runID
	}
	return community.ProjectRunDir(runDir, opts)
}

// ProjectReportRunForCommunity verifies runDir's disk evidence and projects a Studio report run
// into community-submission.v1 using the active workspace.db when the run is indexed & sealed.
func (s *Service) ProjectReportRunForCommunity(ctx context.Context, runDir string, run ReportRun, opts community.ProjectOptions) (community.SubmissionPayload, error) {
	opts.WorkspaceDB = s.workspaceDBForRead()
	if opts.RunID == "" {
		opts.RunID = run.Source.RunID
	}
	in := community.StudioRunInputFromReportRun(run)
	return community.ProjectStudioRun(runDir, in, opts)
}
