package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"inferyard/internal/evidence"
	iyprogress "inferyard/internal/progress"
	"inferyard/internal/provisioning"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type ProgressResponse struct {
	Status   inferyard.ExitStatus         `json:"status"`
	ExitCode int                          `json:"exit_code"`
	Progress *inferyard.WorkspaceProgress `json:"progress"`
}

type cachedProgressEntry struct {
	signature string
	response  ProgressResponse
}

var (
	inspectWorkspace     = iyprogress.InspectWorkspaceTyped
	syncWorkspaceBundles = provisioning.SyncWorkspaceBundles
)

func normalizeProgressCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (s *Service) progressInspectOptions(u UserSettings, workspace string) iyprogress.InspectOptions {
	opts := iyprogress.InspectOptions{Workspace: workspace}
	if res := s.resultsRoot(u); res != nil && !sameDirPath(*res, filepath.Join(workspace, "results")) {
		opts.Results = *res
	}
	if rp := s.reportsRoot(u); rp != nil && !sameDirPath(*rp, filepath.Join(workspace, "reports")) {
		opts.Reports = *rp
	}
	if canUseWorkspaceAssetCache(workspace) {
		if wdb, _, err := s.workspaceDBFor(workspace, true); err == nil && wdb != nil {
			opts.WorkspaceDB = wdb
		}
	}
	return opts
}

func (s *Service) Progress(ctx context.Context) (ProgressResponse, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return ProgressResponse{}, Err("cancelled")
	}
	u := s.userSettings()
	w := workspaceRoot(u)
	if w == nil {
		return ProgressResponse{}, Conflict("settings_incomplete")
	}
	syncWorkspaceBundles(*w)
	return s.inspectProgress(ctx, u, *w)
}

func (s *Service) inspectProgress(ctx context.Context, u UserSettings, workspace string) (ProgressResponse, *ApiError) {
	value, err := inspectWorkspace(ctx, s.progressInspectOptions(u, workspace))
	if isContextCancelled(ctx, err) || store.IsClosedError(err) {
		return ProgressResponse{}, Err("cancelled")
	}
	if !sameDirPath(s.currentWorkspaceRoot(), workspace) {
		return ProgressResponse{}, Err("cancelled")
	}
	if err != nil {
		return ProgressResponse{Status: inferyard.MapExitCode(inferyard.ExitBlocked), ExitCode: inferyard.ExitBlocked},
			&ApiError{Code: "workspace_artifact_unreadable", Limitations: []string{"workspace_artifact_unreadable"}}
	}
	return ProgressResponse{Status: inferyard.MapExitCode(inferyard.ExitComplete), ExitCode: inferyard.ExitComplete, Progress: &value}, nil
}

func sameDirPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, errA := canonical(ca)
	rb, errB := canonical(cb)
	return errA == nil && errB == nil && ra == rb
}

func appendWorkspaceRootSig(h io.Writer, ws string) {
	info, err := os.Lstat(ws)
	if err != nil {
		if os.IsNotExist(err) {
			_, _ = fmt.Fprintf(h, "ws|missing\n")
		} else {
			_, _ = fmt.Fprintf(h, "ws|err|%v\n", err)
		}
		return
	}
	_, _ = fmt.Fprintf(h, "ws|%d\n", info.Mode())
	if info.Mode()&os.ModeSymlink != 0 {
		if target, tErr := filepath.EvalSymlinks(ws); tErr == nil {
			_, _ = fmt.Fprintf(h, "ws->|%s\n", target)
		} else {
			_, _ = fmt.Fprintf(h, "ws->|err|%v\n", tErr)
		}
		if targetInfo, sErr := os.Stat(ws); sErr == nil {
			_, _ = fmt.Fprintf(h, "ws->mode|%d\n", targetInfo.Mode())
		}
	}
}

func appendFileSig(h io.Writer, label, path string) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			_, _ = fmt.Fprintf(h, "%s|missing\n", label)
		} else {
			_, _ = fmt.Fprintf(h, "%s|err|%v\n", label, err)
		}
		return
	}
	_, _ = fmt.Fprintf(h, "%s|%d|%d|%d\n", label, info.Mode(), info.Size(), info.ModTime().UnixNano())
	if info.Mode()&os.ModeSymlink != 0 {
		if target, tErr := os.Stat(path); tErr == nil {
			_, _ = fmt.Fprintf(h, "%s->|%d|%d|%d\n", label, target.Mode(), target.Size(), target.ModTime().UnixNano())
		}
	}
}

func appendTreeSigs(h io.Writer, label, root string) bool {
	appendFileSig(h, label, root)
	if _, err := os.Lstat(root); err != nil {
		return os.IsNotExist(err)
	}
	ok := true
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			ok = false
			return err
		}
		if rel, relErr := filepath.Rel(root, path); relErr == nil && rel != "." {
			appendFileSig(h, label+"/"+filepath.ToSlash(rel), path)
		}
		return nil
	})
	return ok && err == nil
}

func walkDirChildrenSigs(h io.Writer, label, dir string, onDir func(name, child string)) bool {
	appendFileSig(h, label, dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return os.IsNotExist(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		child := filepath.Join(dir, name)
		appendFileSig(h, label+"/"+name, child)
		if entry.IsDir() && onDir != nil {
			onDir(name, child)
		}
	}
	return true
}

func appendDirChildrenSigs(h io.Writer, label, dir string, markers ...string) bool {
	return walkDirChildrenSigs(h, label, dir, func(name, child string) {
		for _, m := range markers {
			appendFileSig(h, label+"/"+name+"/"+m, filepath.Join(child, m))
		}
	})
}

func appendPreparationDirSigs(h io.Writer, label, dir string, refKeys ...string) bool {
	return walkDirChildrenSigs(h, label, dir, func(name, child string) {
		prepPath := filepath.Join(child, "preparation.json")
		appendFileSig(h, label+"/"+name+"/preparation.json", prepPath)
		raw, err := os.ReadFile(prepPath)
		if err != nil {
			return
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil {
			return
		}
		for _, k := range refKeys {
			if v, ok := doc[k].(string); ok && strings.TrimSpace(v) != "" {
				appendFileSig(h, label+"/"+name+"/@"+k, v)
			}
		}
	})
}

func appendResultsProgressSigs(h io.Writer, resultsDir string) bool {
	runMarkers := []string{"inputs.json", "manifest.json", "events.jsonl", "events.jsonl.gz", "run.json"}
	extraMarkers := []string{"batch.json", "plan.json", "config.json", "frozen-plan/plan.json", "frozen-plan/config.json"}
	return walkDirChildrenSigs(h, "results", resultsDir, func(name, child string) {
		for _, m := range append(runMarkers, extraMarkers...) {
			appendFileSig(h, "results/"+name+"/"+m, filepath.Join(child, filepath.FromSlash(m)))
		}
		runsSub := filepath.Join(child, "runs")
		if subEntries, err := os.ReadDir(runsSub); err == nil {
			appendFileSig(h, "results/"+name+"/runs", runsSub)
			for _, sub := range subEntries {
				subChild := filepath.Join(runsSub, sub.Name())
				appendFileSig(h, "results/"+name+"/runs/"+sub.Name(), subChild)
				if sub.IsDir() {
					for _, m := range runMarkers {
						appendFileSig(h, "results/"+name+"/runs/"+sub.Name()+"/"+m, filepath.Join(subChild, m))
					}
				}
			}
		}
	})
}

func (s *Service) resolveProgressDirs(u UserSettings) (ws, res, rep string, ok bool) {
	w := workspaceRoot(u)
	if w == nil || *w == "" {
		return "", "", "", false
	}
	ws = filepath.Clean(*w)
	res, rep = filepath.Join(ws, "results"), filepath.Join(ws, "reports")
	if r := s.resultsRoot(u); r != nil && *r != "" {
		res = filepath.Clean(*r)
	}
	if r := s.reportsRoot(u); r != nil && *r != "" {
		rep = filepath.Clean(*r)
	}
	return ws, res, rep, true
}

func (s *Service) workspaceProgressSignature(u UserSettings) (string, bool) {
	ws, res, rep, ok := s.resolveProgressDirs(u)
	if !ok {
		return "", false
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "go-progress|v%d|%s|%s|%s|%s\n", iyprogress.ProgressVersion, Version, ws, res, rep)
	appendWorkspaceRootSig(h, ws)
	appendFileSig(h, "ws/prep", filepath.Join(ws, "preparation.json"))
	if !appendDirChildrenSigs(h, "bundles", filepath.Join(ws, "bundles")) ||
		!appendTreeSigs(h, "preflight", filepath.Join(ws, "preflight")) ||
		!appendPreparationDirSigs(h, "candidates", filepath.Join(ws, "candidates"), "candidate", "bundle") ||
		!appendPreparationDirSigs(h, "bound", filepath.Join(ws, "bound"), "candidate", "config") ||
		!appendResultsProgressSigs(h, res) ||
		!appendDirChildrenSigs(h, "reports", rep, "studio.json") {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func (s *Service) cachedProgressHit(sig string) (ProgressResponse, bool) {
	s.caches.mu.Lock()
	entry := s.caches.progress
	s.caches.mu.Unlock()
	if entry != nil && entry.signature == sig {
		return cloneProgressResponse(entry.response), true
	}
	return ProgressResponse{}, false
}

func (s *Service) storeProgressCache(sig string, resp ProgressResponse) {
	entry := &cachedProgressEntry{signature: sig, response: cloneProgressResponse(resp)}
	s.caches.mu.Lock()
	s.caches.progress = entry
	s.caches.mu.Unlock()
}

func (s *Service) progressCacheLookup(u UserSettings) (string, bool, ProgressResponse, bool) {
	sig, ok := s.workspaceProgressSignature(u)
	if !ok {
		return "", false, ProgressResponse{}, false
	}
	resp, hit := s.cachedProgressHit(sig)
	return sig, true, resp, hit
}

func progressCacheable(resp ProgressResponse, apiErr *ApiError) bool {
	return apiErr == nil && resp.ExitCode == inferyard.ExitComplete && resp.Progress != nil
}

func (s *Service) ProgressCached(ctx context.Context) (ProgressResponse, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return ProgressResponse{}, Err("cancelled")
	}
	if _, _, resp, hit := s.progressCacheLookup(s.userSettings()); hit {
		return resp, nil
	}
	s.progressExecMu.Lock()
	defer s.progressExecMu.Unlock()
	if ctx.Err() != nil {
		return ProgressResponse{}, Err("cancelled")
	}
	u := s.userSettings()
	w := workspaceRoot(u)
	if w == nil {
		return ProgressResponse{}, Conflict("settings_incomplete")
	}
	syncWorkspaceBundles(*w)
	preSig, preOK, resp, hit := s.progressCacheLookup(u)
	if hit {
		return resp, nil
	}
	resp, apiErr := s.inspectProgress(ctx, u, *w)
	if !progressCacheable(resp, apiErr) {
		return resp, apiErr
	}
	if postSig, postOK := s.workspaceProgressSignature(s.userSettings()); preOK && postOK && preSig == postSig {
		s.storeProgressCache(postSig, resp)
	}
	return resp, nil
}

func qualityExempt(category string) bool { return category == "performance" || category == "svg" }

func runScore(cases []CaseProgress, categories map[string]string, complete bool) (RunScore, bool) {
	score, counted := RunScore{}, false
	for _, c := range cases {
		if folded, counts := foldCase(score, c, categories); counts {
			score, counted = folded, true
		}
	}
	if !counted {
		return RunScore{}, false
	}
	if complete && score.Valid > 0 && score.Unscorable == 0 && score.Missing == 0 {
		score.Rate = ptr(float64(score.Passed) / float64(score.Valid))
	}
	return score, true
}

func foldCase(score RunScore, c CaseProgress, categories map[string]string) (RunScore, bool) {
	if c.State != "completed" && c.State != "failed" {
		return score, false
	}
	if category, known := categories[c.CaseId]; known {
		if qualityExempt(category) {
			return score, false
		}
	} else if str(c.QualityState) == "not_applicable" {
		return score, false
	}
	score.Valid++
	if c.State == "failed" {
		score.Failed++
		return score, true
	}
	switch str(c.QualityState) {
	case "pass":
		score.Passed++
	case "unscorable":
		score.Unscorable++
	case "fail":
	default:
		score.Missing++
	}
	return score, true
}

func caseCategories(inputs []byte) map[string]string {
	categories := map[string]string{}
	var env struct {
		Documents map[string]struct {
			Payload struct {
				Cases []struct {
					CaseID   string `json:"case_id"`
					Category string `json:"category"`
				} `json:"cases"`
			} `json:"payload"`
		} `json:"documents"`
	}
	if json.Unmarshal(inputs, &env) != nil {
		return categories
	}
	for _, c := range env.Documents["bundle"].Payload.Cases {
		if c.CaseID != "" {
			categories[c.CaseID] = c.Category
		}
	}
	return categories
}

func runComplete(progress RunProgress, r evidence.Run, run object, stop *string) bool {
	if str(stop) != "plan_finished" || str(text(run["kind"])) != "run" || run["diagnostic"] == true ||
		str(text(run["relation"])) == "resume" || r.State != evidence.Sealed || progress.Total == nil || progress.Done != *progress.Total {
		return false
	}
	for _, c := range progress.Cases {
		if c.State != "failed" && (c.State != "completed" || (str(c.QualityState) != "pass" && str(c.QualityState) != "fail" && str(c.QualityState) != "not_applicable")) {
			return false
		}
	}
	return true
}
