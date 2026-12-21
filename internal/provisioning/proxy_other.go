//go:build !darwin && !windows

package provisioning

func readOSProxyConfig() (string, []string, bool) { return "", nil, false }
