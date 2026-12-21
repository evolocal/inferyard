//go:build darwin

package provisioning

import (
	"context"
	"os/exec"
	"sync"
	"time"
)

const darwinScutilCacheTTL = 5 * time.Second

var (
	darwinScutilMu          sync.Mutex
	darwinScutilCachedRaw   string
	darwinScutilCachedUntil time.Time
)

func readOSProxyConfig() (string, []string, bool) {
	darwinScutilMu.Lock()
	raw, hit := darwinScutilCachedRaw, time.Now().Before(darwinScutilCachedUntil)
	darwinScutilMu.Unlock()
	if !hit {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy")
		cmd.Stdin = nil
		out, err := cmd.Output()
		raw = pick(err == nil, string(out), "")
		darwinScutilMu.Lock()
		darwinScutilCachedRaw, darwinScutilCachedUntil = raw, time.Now().Add(darwinScutilCacheTTL)
		darwinScutilMu.Unlock()
	}
	origin, bypass := parseDarwinScutilProxy(raw)
	return origin, pick(origin != "", bypass, nil), true
}
