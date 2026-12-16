package core

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
)

func safeWorkspaceDirectChildDir(workspace, category, target string) (string, bool) {
	ws := strings.TrimSpace(workspace)
	cat := strings.TrimSpace(category)
	rawTarget := strings.TrimSpace(target)
	if ws == "" || cat == "" || rawTarget == "" || strings.ContainsRune(rawTarget, 0) {
		return "", false
	}
	if isSymlinkPath(ws) {
		return "", false
	}
	canonWS, err := canonical(ws)
	if err != nil || !filepath.IsAbs(canonWS) {
		return "", false
	}
	catDir := filepath.Join(canonWS, cat)
	catInfo, err := os.Lstat(catDir)
	if err != nil || catInfo.Mode()&os.ModeSymlink != 0 || !catInfo.IsDir() {
		return "", false
	}
	cleanTarget := filepath.Clean(rawTarget)
	targetInfo, err := os.Lstat(cleanTarget)
	if err != nil || targetInfo.Mode()&os.ModeSymlink != 0 || !targetInfo.IsDir() {
		return "", false
	}
	base := filepath.Base(cleanTarget)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return "", false
	}
	canonParent, err := canonical(filepath.Dir(cleanTarget))
	if err != nil || !sameFileOrPath(canonParent, catDir) {
		return "", false
	}
	directChild := filepath.Join(catDir, base)
	childInfo, err := os.Lstat(directChild)
	if err != nil || childInfo.Mode()&os.ModeSymlink != 0 || !childInfo.IsDir() {
		return "", false
	}
	if !sameFileOrPath(directChild, cleanTarget) {
		return "", false
	}
	return directChild, true
}

func sameCleanupPath(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	ca, errA := canonical(a)
	if errA != nil {
		ca = filepath.Clean(a)
	}
	cb, errB := canonical(b)
	if errB != nil {
		cb = filepath.Clean(b)
	}
	return sameFileOrPath(ca, cb)
}

func parentDirIfNonEmpty(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	return filepath.Dir(trimmed)
}

func runEntryManagedDirsLocked(t *runEntry) (candidateDir, boundDir string) {
	if t == nil || t.local == nil {
		return "", ""
	}
	candPath := cmp.Or(strings.TrimSpace(t.local.candidate), strings.TrimSpace(str(t.Task.CandidatePath)))
	candidateDir = parentDirIfNonEmpty(candPath)
	boundDir = cmp.Or(parentDirIfNonEmpty(str(t.Task.ConfigPath)), strings.TrimSpace(t.local.boundDir))
	return candidateDir, boundDir
}

func runEntryReferencesDirLocked(r *runEntry, targetDir string) bool {
	if r == nil || targetDir == "" {
		return false
	}
	if r.local != nil {
		if sameCleanupPath(parentDirIfNonEmpty(r.local.candidate), targetDir) ||
			sameCleanupPath(r.local.boundDir, targetDir) {
			return true
		}
	}
	if sameCleanupPath(parentDirIfNonEmpty(str(r.Task.CandidatePath)), targetDir) ||
		sameCleanupPath(parentDirIfNonEmpty(str(r.Task.ConfigPath)), targetDir) {
		return true
	}
	if r.Task.ContextSpeed != nil && sameCleanupPath(r.Task.ContextSpeed.Operations, targetDir) {
		return true
	}
	return false
}

func dirReferencedByOtherActiveRunLocked(runs []*runEntry, self *runEntry, targetDir string) bool {
	if targetDir == "" {
		return false
	}
	for _, other := range runs {
		if other == nil || other == self || terminal(other.Task.State) {
			continue
		}
		if runEntryReferencesDirLocked(other, targetDir) {
			return true
		}
	}
	return false
}

func (s *Service) cleanupManagedRunDirs(t *runEntry) {
	if t == nil || t.local == nil {
		return
	}
	ws := workspaceRoot(s.userSettings())
	if ws == nil || strings.TrimSpace(*ws) == "" {
		return
	}
	s.mu.Lock()
	candDir, boundDir := runEntryManagedDirsLocked(t)
	s.mu.Unlock()

	safeCand, okCand := safeWorkspaceDirectChildDir(*ws, "candidates", candDir)
	safeBound, okBound := safeWorkspaceDirectChildDir(*ws, "bound", boundDir)
	if !okCand && !okBound {
		return
	}

	s.mu.Lock()
	if okCand && dirReferencedByOtherActiveRunLocked(s.runs, t, safeCand) {
		okCand = false
	}
	if okBound && dirReferencedByOtherActiveRunLocked(s.runs, t, safeBound) {
		okBound = false
	}
	s.mu.Unlock()

	if okCand {
		_ = os.RemoveAll(safeCand)
	}
	if okBound {
		_ = os.RemoveAll(safeBound)
	}
}

func (s *Service) cleanupContextSpeedOps(t *runEntry) {
	if t == nil {
		return
	}
	ws := workspaceRoot(s.userSettings())
	if ws == nil || strings.TrimSpace(*ws) == "" {
		return
	}
	s.mu.Lock()
	var ops, taskID string
	if t.Task.ContextSpeed != nil {
		ops = strings.TrimSpace(t.Task.ContextSpeed.Operations)
		taskID = strings.TrimSpace(t.Task.TaskId)
	}
	s.mu.Unlock()
	if ops == "" || taskID == "" || strings.ContainsAny(taskID, `/\:.`) {
		return
	}
	safeOps, ok := safeWorkspaceDirectChildDir(*ws, "context-speed-operations", ops)
	if !ok || filepath.Base(safeOps) != taskID {
		return
	}
	s.mu.Lock()
	inUse := dirReferencedByOtherActiveRunLocked(s.runs, t, safeOps)
	s.mu.Unlock()
	if inUse {
		return
	}
	_ = os.RemoveAll(safeOps)
}

func (s *Service) cleanupQueuedRun(t *runEntry) {
	if t == nil {
		return
	}
	if t.Task.ContextSpeed != nil {
		s.cleanupContextSpeedOps(t)
		return
	}
	s.cleanupManagedRunDirs(t)
}
