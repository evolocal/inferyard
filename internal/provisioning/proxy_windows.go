//go:build windows

package provisioning

import (
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const winInetSettingsPath = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

func readOSProxyConfig() (string, []string, bool) {
	key, err := registry.OpenKey(registry.CURRENT_USER, winInetSettingsPath, registry.QUERY_VALUE)
	if err != nil {
		return "", nil, false
	}
	defer key.Close()
	enabled := false
	if val, _, err := key.GetIntegerValue("ProxyEnable"); err == nil {
		enabled = val != 0
	} else if sv, _, err := key.GetStringValue("ProxyEnable"); err == nil {
		n, pErr := strconv.Atoi(strings.TrimSpace(sv))
		enabled = pErr == nil && n != 0
	}
	serverRaw, _, _ := key.GetStringValue("ProxyServer")
	origin := parseWindowsProxyServer(serverRaw)
	if !enabled || origin == "" {
		return "", nil, false
	}
	overrideRaw, _, _ := key.GetStringValue("ProxyOverride")
	return origin, splitNonEmpty(overrideRaw, ";"), false
}
