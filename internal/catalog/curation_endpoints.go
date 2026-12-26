package catalog

import (
	"net/url"
	"strings"
)

const curationDefaultMSBase = "https://modelscope.cn"

func effectiveCurationMSEndpoint(overrides ...string) string {
	override := ""
	if len(overrides) > 0 {
		override = overrides[0]
	}
	return normalizeEndpoint(override, curationDefaultMSBase, true)
}

func resolveCurationURLPlatform(scheme, host, hfOverride, msOverride string) (string, string) {
	if scheme == "https" {
		if plat := knownResolveHosts[host]; plat != "" {
			return plat, ""
		}
	}
	if bp, ok := matchCurationOverrideHost(effectiveCurationHFEndpoint(hfOverride), scheme, host, strings.TrimSpace(hfOverride) != ""); ok {
		return "huggingface", bp
	}
	if strings.TrimSpace(msOverride) != "" {
		if bp, ok := matchCurationOverrideHost(normalizeEndpoint(msOverride, "", true), scheme, host, true); ok {
			return "modelscope", bp
		}
	}
	return "", ""
}

func stripCurationBasePath(rawPath, basePath string) (string, bool) {
	if basePath == "" {
		return rawPath, true
	}
	return strings.CutPrefix(rawPath, basePath+"/")
}

func matchCurationOverrideHost(rawBase, scheme, host string, allowHTTP bool) (string, bool) {
	u, err := url.Parse(rawBase)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Host, host) {
		return "", false
	}
	if scheme != "https" && (!allowHTTP || !strings.EqualFold(u.Scheme, scheme)) {
		return "", false
	}
	return strings.Trim(u.Path, "/"), true
}
