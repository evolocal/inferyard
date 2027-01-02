package community

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/agentbench"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/store"
)

type sealedRunDirIdentity struct {
	runID         string
	manifestSHA   string
	manifestKind  string
	trialID       string
	planSHA256    string
	bundleID      string
	bundleVersion string
	bundleSHA256  string
	modelName     string
	engineName    string
	engineFamily  string
	backend       string
	agentID       string
}

func findSealedStoreRun(ctx context.Context, provided *store.WorkspaceDB, runDir, runID string) (*store.WorkspaceDB, store.RunRecord, func(), bool) {
	if provided != nil {
		if rec, found, err := lookupSealedStoreRun(ctx, provided, runDir, runID); err == nil && found {
			return provided, rec, func() {}, true
		}
	}
	wsDir := discoverOwningWorkspaceDir(runDir)
	if wsDir == "" || (provided != nil && provided.DB() != nil && canonicalDirPath(filepath.Dir(provided.DB().Path())) == canonicalDirPath(wsDir)) {
		return nil, store.RunRecord{}, func() {}, false
	}
	wdb, err := store.OpenWorkspaceDB(wsDir, store.OpenOptions{RootDir: wsDir, AllowDeleteFallback: true})
	if err != nil {
		return nil, store.RunRecord{}, func() {}, false
	}
	if rec, found, err := lookupSealedStoreRun(ctx, wdb, runDir, runID); err == nil && found {
		return wdb, rec, func() { _ = wdb.Close() }, true
	}
	_ = wdb.Close()
	return nil, store.RunRecord{}, func() {}, false
}

func lookupSealedStoreRun(ctx context.Context, wdb *store.WorkspaceDB, runDir, runID string) (store.RunRecord, bool, error) {
	canonDir := canonicalDirPath(runDir)
	for _, p := range collectNonEmpty(canonDir, filepath.Clean(strings.TrimSpace(runDir))) {
		if p != "." {
			if rec, found, err := wdb.GetRunByPath(ctx, p); err != nil {
				return store.RunRecord{}, false, err
			} else if found {
				return rec, rec.Sealed && store.IsValidHexSHA256(rec.RunDigest), nil
			}
		}
	}
	if trimmedID := strings.TrimSpace(runID); trimmedID != "" {
		if cand, ok, err := wdb.GetRun(ctx, trimmedID); err != nil {
			return store.RunRecord{}, false, err
		} else if ok && (canonDir == "" || strings.HasPrefix(cand.RunPath, "db://") || canonicalDirPath(cand.RunPath) == canonDir) {
			return cand, cand.Sealed && store.IsValidHexSHA256(cand.RunDigest), nil
		}
		return store.RunRecord{}, false, nil
	}
	if canonDir == "" {
		return store.RunRecord{}, false, nil
	}
	id, ok := extractVerifiedSealedRunIdentity(runDir)
	if !ok {
		return store.RunRecord{}, false, nil
	}
	cand, found, err := wdb.GetRun(ctx, id.runID)
	if err != nil || !found {
		return store.RunRecord{}, false, err
	}
	if !matchesSealedRunIdentity(cand, id) {
		return store.RunRecord{}, false, nil
	}
	return cand, true, nil
}

func canonicalSHA256JSON(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return ""
	}
	canon, err := canonicaljson.MarshalCompact(parsed)
	if err != nil {
		return ""
	}
	return evidence.SHA256Bytes(canon)
}

func extractVerifiedSealedRunIdentity(runDir string) (sealedRunDirIdentity, bool) {
	manifestSHA, err := VerifyManifestAndHash(runDir)
	if err != nil {
		return sealedRunDirIdentity{}, false
	}
	rootReal, rawManifest, m, err := readAndParseManifest(runDir)
	if err != nil {
		return sealedRunDirIdentity{}, false
	}
	var mf struct {
		RunID   string `json:"run_id"`
		TrialID string `json:"trial_id"`
	}
	_ = json.Unmarshal(rawManifest, &mf)
	id := sealedRunDirIdentity{
		runID:        strings.TrimSpace(mf.RunID),
		manifestSHA:  manifestSHA,
		manifestKind: strings.TrimSpace(m.Kind),
		trialID:      strings.TrimSpace(mf.TrialID),
	}
	if id.manifestKind == agentbench.ManifestKind {
		if fi, ok := m.Files["run.json"]; ok && !fi.Derived {
			p, err := safePathInRoot(runDir, rootReal, "run.json", "missing", true)
			if err != nil {
				return sealedRunDirIdentity{}, false
			}
			rawRun, err := os.ReadFile(p)
			if err != nil {
				return sealedRunDirIdentity{}, false
			}
			var doc struct {
				RunID string `json:"run_id"`
				Agent struct {
					ID string `json:"id"`
				} `json:"agent"`
				Model struct {
					DisplayName string `json:"display_name"`
				} `json:"model"`
				Engine struct {
					Adapter string `json:"adapter"`
				} `json:"engine"`
			}
			if json.Unmarshal(rawRun, &doc) != nil {
				return sealedRunDirIdentity{}, false
			}
			rID := strings.TrimSpace(doc.RunID)
			if id.runID != "" && rID != "" && id.runID != rID {
				return sealedRunDirIdentity{}, false
			}
			id.runID = cmp.Or(id.runID, rID)
			id.agentID = strings.TrimSpace(doc.Agent.ID)
			id.modelName = strings.TrimSpace(doc.Model.DisplayName)
			id.engineName = strings.TrimSpace(doc.Engine.Adapter)
		}
		return id, id.runID != ""
	}
	if fi, ok := m.Files["inputs.json"]; ok && !fi.Derived {
		p, err := safePathInRoot(runDir, rootReal, "inputs.json", "missing", true)
		if err != nil {
			return sealedRunDirIdentity{}, false
		}
		rawInputs, err := os.ReadFile(p)
		if err != nil {
			return sealedRunDirIdentity{}, false
		}
		if runRaw := extractInputsDocFromBytes(rawInputs, "run"); len(runRaw) > 0 {
			var runDoc struct {
				RunID      string `json:"run_id"`
				TrialID    string `json:"trial_id"`
				PlanSHA256 string `json:"plan_sha256"`
			}
			if json.Unmarshal(runRaw, &runDoc) == nil {
				rID := strings.TrimSpace(runDoc.RunID)
				rTrial := strings.TrimSpace(runDoc.TrialID)
				if id.runID != "" && rID != "" && id.runID != rID {
					return sealedRunDirIdentity{}, false
				}
				if id.trialID != "" && rTrial != "" && id.trialID != rTrial {
					return sealedRunDirIdentity{}, false
				}
				id.runID = cmp.Or(id.runID, rID)
				id.trialID = cmp.Or(id.trialID, rTrial)
				id.planSHA256 = strings.ToLower(strings.TrimSpace(runDoc.PlanSHA256))
			}
		}
		if planRaw := extractInputsDocFromBytes(rawInputs, "plan"); len(planRaw) > 0 && id.planSHA256 == "" {
			var planDoc struct {
				PlanSHA256 string `json:"plan_sha256"`
			}
			if json.Unmarshal(planRaw, &planDoc) == nil && strings.TrimSpace(planDoc.PlanSHA256) != "" {
				id.planSHA256 = strings.ToLower(strings.TrimSpace(planDoc.PlanSHA256))
			} else {
				id.planSHA256 = canonicalSHA256JSON(planRaw)
			}
		}
		if bundleRaw := extractInputsDocFromBytes(rawInputs, "bundle"); len(bundleRaw) > 0 {
			var bundleDoc struct {
				BundleID string `json:"bundle_id"`
				Version  string `json:"version"`
			}
			if json.Unmarshal(bundleRaw, &bundleDoc) == nil {
				id.bundleID = strings.TrimSpace(bundleDoc.BundleID)
				id.bundleVersion = strings.TrimSpace(bundleDoc.Version)
			}
			id.bundleSHA256 = canonicalSHA256JSON(bundleRaw)
		}
		if cfgRaw := extractInputsDocFromBytes(rawInputs, "config"); len(cfgRaw) > 0 {
			var cfg frozenConfigPayload
			if json.Unmarshal(cfgRaw, &cfg) == nil {
				id.modelName = strings.TrimSpace(cfg.Model.DisplayName)
				id.engineName = strings.TrimSpace(cfg.Engine.Adapter)
				id.engineFamily = strings.TrimSpace(cfg.Engine.Family)
				id.backend = strings.TrimSpace(cfg.Engine.Backend)
			}
		}
	}
	return id, id.runID != ""
}

func matchesSealedRunIdentity(cand store.RunRecord, id sealedRunDirIdentity) bool {
	if !cand.Sealed || !store.IsValidHexSHA256(cand.RunDigest) || !strings.HasPrefix(cand.RunPath, "db://") {
		return false
	}
	if strings.TrimSpace(cand.RunID) != id.runID {
		return false
	}
	isAgent := id.manifestKind == agentbench.ManifestKind
	if cand.IsAgentBench != isAgent {
		return false
	}
	if isAgent {
		if !strings.EqualFold(strings.TrimSpace(cand.RunDigest), id.manifestSHA) {
			return false
		}
		if cAgent := strings.TrimSpace(cand.AgentID); cAgent != "" && id.agentID != "" && cAgent != id.agentID {
			return false
		}
		return true
	}
	strMismatch := func(a, b string) bool {
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		return a != "" && b != "" && a != b
	}
	hexMismatch := func(a, b string) bool {
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		return a != "" && b != "" && !strings.EqualFold(a, b)
	}
	if hexMismatch(cand.PlanSHA256, id.planSHA256) || hexMismatch(cand.BundleSHA256, id.bundleSHA256) {
		return false
	}
	if strMismatch(cand.TrialID, id.trialID) || strMismatch(cand.BundleVersion, id.bundleVersion) {
		return false
	}
	if cb, ib := normalizeSuiteName(cand.BundleID), normalizeSuiteName(id.bundleID); cb != "" && ib != "" && cb != ib {
		return false
	}
	if strMismatch(cand.ModelName, id.modelName) || strMismatch(cand.EngineName, id.engineName) || strMismatch(cand.EngineFamily, id.engineFamily) || strMismatch(cand.Backend, id.backend) {
		return false
	}
	digestMatch := strings.EqualFold(strings.TrimSpace(cand.RunDigest), id.manifestSHA)
	if !digestMatch {
		if strings.TrimSpace(cand.PlanSHA256) != "" && id.planSHA256 == "" {
			return false
		}
		if strings.TrimSpace(cand.BundleSHA256) != "" && id.bundleSHA256 == "" {
			return false
		}
		if strings.TrimSpace(cand.TrialID) != "" && id.trialID == "" {
			return false
		}
	}
	planMatch := strings.TrimSpace(cand.PlanSHA256) != "" && strings.EqualFold(strings.TrimSpace(cand.PlanSHA256), id.planSHA256)
	bundleMatch := strings.TrimSpace(cand.BundleSHA256) != "" && strings.EqualFold(strings.TrimSpace(cand.BundleSHA256), id.bundleSHA256)
	return digestMatch || planMatch || bundleMatch
}

func discoverOwningWorkspaceDir(runDir string) string {
	for cur, i := canonicalDirPath(runDir), 0; i < 4 && cur != "" && filepath.Dir(cur) != cur; i++ {
		cur = filepath.Dir(cur)
		prepPath := filepath.Join(cur, "preparation.json")
		if fileio.IsRegularNonSymlink(prepPath) && fileio.IsRegularNonSymlink(filepath.Join(cur, store.WorkspaceDBFileName)) {
			var doc struct{ Kind string }
			if raw, err := os.ReadFile(prepPath); err == nil && json.Unmarshal(raw, &doc) == nil && doc.Kind == "community_init.v1" {
				return cur
			}
		}
	}
	return ""
}

func canonicalDirPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || strings.HasPrefix(trimmed, "db://") {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs)
}
