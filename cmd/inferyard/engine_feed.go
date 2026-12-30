package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"inferyard/internal/enginecatalog"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

func ensureCommandRuntimeLoaded(cmd string, subArgs []string) {
	ensureExtensionsLoaded(cmd)
	ensureCLIEngineFeedLoaded(cmd, subArgs)
}

func ensureCLIEngineFeedLoaded(cmd string, subArgs []string) {
	if !slices.Contains([]string{
		"model", "engine", "runtime", "launch", "serve", "service",
		"tune", "run", "eval", "matrix", "probe", "plan",
	}, cmd) {
		return
	}
	if cmd == "engine" && len(subArgs) > 0 && slices.Contains([]string{"verify-catalog", "mirror-manifest", "refresh"}, subArgs[0]) {
		return
	}
	_, _, _ = enginecatalog.LoadCachedFeed(enginecatalog.FeedLoadOptions{
		CurrentVersion: effectiveVersion(),
	})
}

func handleEngineMirrorManifest(a *parsedOpts) int {
	const cmd = "engine mirror-manifest"
	base, ok := provisioning.ValidateEngineMirrorBase(a.s("mirror-base"))
	if !ok {
		return emitArgumentError(cmd, "invalid --mirror-base URL")
	}
	var manifest provisioning.EngineMirrorManifest
	if p := strings.TrimSpace(a.s("file")); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return emitIOError(cmd, err)
		}
		cat, err := enginecatalog.Parse(raw)
		if err != nil {
			return emitStatus(exitBlocked, cmd, "invalid", "", nil, []string{err.Error()}, map[string]any{"source": p})
		}
		manifest = provisioning.BuildTier2MirrorManifestForCatalog(cat, base)
	} else {
		manifest = provisioning.BuildTier2MirrorManifest(base)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(manifest)
	if err == nil && a.has("out") {
		if a.s("out") == "" {
			return emitArgumentError(cmd, "--out cannot be empty")
		}
		var absOut string
		if absOut, err = evidence.AbsolutePreserveLinks(a.s("out")); err == nil {
			err = evidence.AtomicBytes(absOut, buf.Bytes())
		}
	} else if err == nil {
		_, err = os.Stdout.Write(buf.Bytes())
	}
	if err != nil {
		return emitIOError(cmd, err)
	}
	return exitOK
}

func handleEngineRefresh(a *parsedOpts) int {
	res := enginecatalog.RefreshRemote(context.Background(), enginecatalog.RefreshFeedOptions{
		URL:            a.s("url"),
		ExpectedSHA256: a.s("expected-sha256"),
		ProxyOrigin:    a.s("proxy-origin"),
		CurrentVersion: effectiveVersion(),
	})
	if slices.Contains([]string{"updated", "not_modified", "disabled", "offline_fallback"}, res.Status) {
		return emitOK("engine refresh", res.Status, res)
	}
	return emitStatus(exitBlocked, "engine refresh", res.Status, "incomplete", nil, []string{"engine_refresh_failed"}, res)
}
