package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func retryTaskID(r *downloadRetrySpec) string { return cmpOrRetryID(r) }

func cmpOrRetryID(r *downloadRetrySpec) string {
	if r == nil {
		return ""
	}
	return r.retryOf
}

func inspectResumeDirectory(dir string) (bool, int64) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return true, 0
	}
	entries, rErr := os.ReadDir(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || rErr != nil {
		return false, 0
	}
	var total int64
	for _, e := range entries {
		if st, err := os.Lstat(filepath.Join(dir, e.Name())); !strings.HasSuffix(e.Name(), ".part") || err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return false, 0
		} else if !strings.HasSuffix(e.Name(), ".json.part") {
			total += st.Size()
		}
	}
	return true, total
}

func (s *Service) retryModelDownload(task DownloadTask, tokenEnv string, allowUnsafe bool, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	srcURL, reqURL := task.SourceUrl, task.RequestedSourceUrl
	if entry, ok := CatalogEntryByURL(srcURL); ok && entry.Kind == CatalogModel {
		nextURL := ""
		switch s.userSettings().DownloadSource {
		case DownloadSourceModelScope:
			nextURL = strings.TrimSpace(entry.MirrorURL)
		case DownloadSourceHuggingFace:
			nextURL = strings.TrimSpace(entry.URL)
		}
		if nextURL != "" && nextURL != srcURL {
			srcURL, reqURL, tokenEnv = nextURL, "", ""
			if retry != nil {
				retry.switchedMirror = true
			}
		}
	}
	return s.startTransferDownload("model", srcURL, reqURL, "", "", "", tokenEnv, allowUnsafe, 0, "", nil, retry, s.download)
}

func (s *Service) cleanupSwitchedMirrorDirLocked(root string, retry *downloadRetrySpec) bool {
	if retry == nil || !retry.switchedMirror {
		return false
	}
	prevDir := strings.TrimSpace(retry.prevOutDir)
	retry.prevOutDir = ""
	if prevDir == "" {
		return false
	}
	prev, err := Resolve(root, prevDir)
	if err != nil {
		return false
	}
	if slices.ContainsFunc(s.downloads, func(o *downloadEntry) bool {
		if o.Task.State != "downloading" && o.Task.State != "done" {
			return false
		}
		if o.Task.OutDir == prev || o.Task.OutDir == prevDir {
			return true
		}
		resolved, rErr := Resolve(root, o.Task.OutDir)
		return rErr == nil && resolved == prev
	}) {
		return false
	}
	canClean, _ := inspectResumeDirectory(prev)
	if !canClean {
		return false
	}
	entries, rErr := os.ReadDir(prev)
	if rErr != nil {
		return false
	}
	removed := false
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".part") {
			if os.Remove(filepath.Join(prev, e.Name())) == nil {
				removed = true
			}
		}
	}
	return removed
}
