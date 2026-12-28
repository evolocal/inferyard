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
