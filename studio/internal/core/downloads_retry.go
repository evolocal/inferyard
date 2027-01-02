package core

import (
	"os"
	"path/filepath"
	"strings"
)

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
			srcURL, reqURL = nextURL, ""
			if retry != nil && retry.prevOutDir != "" {
				clearPartFilesForMirrorSwitch(retry.prevOutDir)
				retry.prevOutDir = ""
			}
		}
	}
	return s.startTransferDownload("model", srcURL, reqURL, "", "", "", tokenEnv, allowUnsafe, 0, "", nil, retry, s.download)
}

func clearPartFilesForMirrorSwitch(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".part") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
