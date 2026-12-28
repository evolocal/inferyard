package provisioning

import "strings"

func IsPinnedModelURL(rawURL string) bool {
	_, err := parseSourceWithEndpoint(strings.TrimSpace(rawURL), "")
	return err == nil
}

func IsPinnedDirectoryURL(rawURL string) bool {
	_, err := parseDirectorySourceWithEndpoint(strings.TrimSpace(rawURL), false, "")
	return err == nil
}

func PinnedModelRevision(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if src, err := parseSourceWithEndpoint(trimmed, ""); err == nil {
		return src.Revision
	}
	if dir, err := parseDirectorySourceWithEndpoint(trimmed, false, ""); err == nil {
		return dir.Revision
	}
	return ""
}

func IsResolvableModelURL(rawURL string) bool {
	_, err := ParseResolvableSource(strings.TrimRight(RewriteModelScopeLegacyURL(strings.TrimSpace(rawURL)), "/"), "auto")
	return err == nil
}

func IsSupportedModelURL(rawURL string) bool {
	return IsPinnedModelURL(rawURL) || IsPinnedDirectoryURL(rawURL) || IsResolvableModelURL(rawURL)
}

func resolveModelScopeRevision(obj, payload map[string]any, parsed ResolvableModelSource) (string, error) {
	cm, _ := payload["LatestCommitter"].(map[string]any)
	files, hasFiles := extractModelScopeFiles(obj)
	isDir, prefix := parsed.Kind == "directory", pick(parsed.Kind == "directory" && parsed.Path != "", parsed.Path+"/", "")
	if !isDir && hasFiles {
		for _, rawItem := range files {
			item, ok := rawItem.(map[string]any)
			if !ok || strVal(item, "Path") != parsed.Path {
				continue
			}
			if rev := strVal(item, "Revision"); revisionRE.MatchString(rev) {
				return strings.ToLower(rev), nil
			}
			break
		}
		return "", dlErr(modelResolveFailed, "resolve", "not_found")
	}
	found := !isDir || prefix == ""
	shortID := strings.ToLower(strings.TrimSpace(strVal(cm, "ShortId")))
	shortMatch, bestRev, bestDate := "", "", int64(-1)
	if hasFiles {
		for _, rawItem := range files {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			itemPath := strVal(item, "Path")
			if isDir && prefix != "" && strings.HasPrefix(itemPath, prefix) {
				found = true
			}
			rev := strings.ToLower(strVal(item, "Revision"))
			if !revisionRE.MatchString(rev) {
				continue
			}
			if shortID != "" && strings.HasPrefix(rev, shortID) {
				shortMatch = rev
			}
			date, _ := strictJSONInt64(item["CommittedDate"])
			if bestRev == "" || date > bestDate {
				bestRev, bestDate = rev, date
			}
		}
		if !found {
			return "", dlErr(modelResolveFailed, "resolve", "not_found")
		}
	}
	for _, cand := range []any{payload["Revision"], payload["sha"], cm["Id"], shortMatch, bestRev} {
		if s, ok := cand.(string); ok && revisionRE.MatchString(s) {
			return strings.ToLower(s), nil
		}
	}
	return "", dlErr(modelResolveFailed, "resolve", "upstream_http_error")
}

func canonicalModelHost(host string) string {
	switch low := strings.ToLower(host); low {
	case "www.huggingface.co", "hf.co", "www.hf.co":
		return "huggingface.co"
	case "www." + HFMirrorHost:
		return HFMirrorHost
	case "www.modelscope.cn":
		return "modelscope.cn"
	default:
		return low
	}
}
