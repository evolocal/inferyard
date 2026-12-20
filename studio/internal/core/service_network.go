package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"inferyard/studio/internal/inferyard"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func claimProcessPort(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	processReservedPortsMu.Lock()
	defer processReservedPortsMu.Unlock()
	if processReservedPorts[port] {
		return false
	}
	processReservedPorts[port] = true
	return true
}

func releaseProcessPort(port int) {
	if port <= 0 {
		return
	}
	processReservedPortsMu.Lock()
	delete(processReservedPorts, port)
	processReservedPortsMu.Unlock()
}

func isProcessPortReserved(port int) bool {
	processReservedPortsMu.Lock()
	defer processReservedPortsMu.Unlock()
	return processReservedPorts[port]
}

func addProcessReservedPorts(exclude map[int]bool) {
	processReservedPortsMu.Lock()
	for p := range processReservedPorts {
		exclude[p] = true
	}
	processReservedPortsMu.Unlock()
}

func listenLoopbackPort(port int) (int, error) { return listenTCPPort("127.0.0.1", port) }

func listenTCPPort(host string, port int) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(cmp.Or(host, "127.0.0.1"), strconv.Itoa(port)))
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 {
		return 0, errors.New("unexpected listener address")
	}
	return addr.Port, nil
}

func listenPortOnHost(host string, port int) (int, error) {
	if host == "" || host == "127.0.0.1" || host == "localhost" {
		return reservePortFunc(port)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if port > 0 {
			if _, err := reservePortFunc(port); err != nil {
				return 0, err
			}
			return listenTCPPort(host, port)
		}
		allocated, err := listenTCPPort(host, 0)
		if err != nil {
			return 0, err
		}
		if _, err := reservePortFunc(allocated); err != nil {
			return 0, err
		}
		return allocated, nil
	}
	return listenTCPPort(host, port)
}

func ChooseFreeLoopbackPort(preferred int) (int, error) {
	return ChooseFreePortExcluding("127.0.0.1", preferred, nil)
}

func portAvailableForChoice(port int, exclude map[int]bool) bool {
	return port > 0 && !exclude[port] && !isProcessPortReserved(port)
}

func ChooseFreePortExcluding(host string, preferred int, exclude map[int]bool) (int, error) {
	host = cmp.Or(host, "127.0.0.1")
	if preferred <= 65535 && portAvailableForChoice(preferred, exclude) {
		if port, err := reservePortOnHostFunc(host, preferred); err == nil && portAvailableForChoice(port, exclude) {
			return port, nil
		}
	}
	for range 32 {
		port, err := reservePortOnHostFunc(host, 0)
		if err != nil {
			return 0, err
		}
		if portAvailableForChoice(port, exclude) {
			return port, nil
		}
	}
	return 0, errors.New("no free port available")
}

func checkBindPortAvailable(host string, port int) error {
	_, err := reservePortOnHostFunc(cmp.Or(host, "127.0.0.1"), port)
	return err
}

func localHealthEndpoint(endpoint string) string {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	if host := u.Hostname(); host != "0.0.0.0" && host != "::" {
		return trimmed
	}
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort("127.0.0.1", port)
	} else {
		u.Host = "127.0.0.1"
	}
	return u.String()
}

func applyLANAccess(startup Startup, serveDir string, lanAccess bool) (Startup, *ApiError) {
	startup.LANAccess = lanAccess
	targetHost := "127.0.0.1"
	if lanAccess {
		targetHost = "0.0.0.0"
	}
	port := portFromEndpoint(startup.Endpoint)
	if port <= 0 {
		_, port = startupAddress(startup.Args)
	}
	if port > 0 {
		startup.Endpoint = "http://" + net.JoinHostPort(targetHost, strconv.Itoa(port))
	}
	if !lanAccess {
		return startup, nil
	}
	if inferyard.SupportsRuntimeConfig(startup.Family) {
		if cfgPath, idx, inline := findConfigArg(startup.Args); cfgPath != "" {
			lanCfgPath, err := writePolystrataLANConfig(cfgPath, serveDir, targetHost)
			if err != nil {
				return Startup{}, Err("internal_error")
			}
			args := append([]string(nil), startup.Args...)
			if inline {
				args[idx] = "--config=" + lanCfgPath
			} else if idx+1 < len(args) {
				args[idx+1] = lanCfgPath
			}
			startup.Args = args
		}
		if hasHostArg(startup.Args) {
			startup.Args = replaceOrAppendFlag(startup.Args, []string{"--host"}, "--host", targetHost)
		}
		return startup, nil
	}
	startup.Args = replaceOrAppendFlag(startup.Args, []string{"--host"}, "--host", targetHost)
	return startup, nil
}

func hasHostArg(args []string) bool {
	for _, arg := range args {
		if key, _, _ := strings.Cut(arg, "="); key == "--host" {
			return true
		}
	}
	return false
}

func findConfigArg(args []string) (path string, idx int, inline bool) {
	for i := 0; i < len(args); i++ {
		key, value, isInline := strings.Cut(args[i], "=")
		if key != "--config" {
			continue
		}
		if isInline {
			return strings.TrimSpace(value), i, true
		}
		if i+1 < len(args) {
			return strings.TrimSpace(args[i+1]), i, false
		}
	}
	return "", -1, false
}

func writePolystrataLANConfig(srcPath, serveDir, targetHost string) (string, error) {
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		return "", err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	doc["host"] = targetHost
	if server, ok := doc["server"].(map[string]any); ok {
		server["host"] = targetHost
	}
	dstPath := filepath.Join(cmp.Or(serveDir, filepath.Dir(srcPath)), "polystrata-lan.json")
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return dstPath, writeFileAtomicPath(dstPath, encoded, 0o700, 0)
}
