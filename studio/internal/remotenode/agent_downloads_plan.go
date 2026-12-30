package remotenode

import (
	"cmp"
	"encoding/hex"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func (m *DownloadManager) planDownloadTask(params map[string]any) (DownloadRecord, downloadPlan, *remote.RPCError) {
	type planned struct {
		rec  DownloadRecord
		plan downloadPlan
	}
	res, err := catchRPC(func() planned {
		reqStringParams(params, []string{"task_id", "kind", "title", "source_url", "source", "format", "out_name"}, true)
		taskID, kind, title, sourceURL, source, format, outName :=
			stringField(params, "task_id"), stringField(params, "kind"), stringField(params, "title"),
			stringField(params, "source_url"), stringField(params, "source"), stringField(params, "format"), stringField(params, "out_name")
		assertRPC((source == "" || source == "huggingface" || source == "modelscope" || source == "github") && (kind == "model" || kind == "engine") && strings.TrimSpace(title) != "", "", "invalid download kind, title, or source")
		managed := kind == "engine" && usesManagedVenv(params)
		if managed {
			for _, k := range []string{"packages", "wheel_urls"} {
				if raw := params[k]; raw != nil {
					list, ok := extractStringSlice(raw)
					assertRPC(ok && !slices.ContainsFunc(list, func(s string) bool { return strings.HasPrefix(s, "-") }), "", k+" must contain package names or URLs")
				}
			}
		}
		assertRPC(sourceURL != "" || managed, "", "source_url is required")
		reqProxyOrigin(params, []string{"proxy_origin"}, false, "invalid_proxy_origin")
		checkRPC(validateHFEndpoint(params["hf_endpoint"]))
		var totalBytes int64
		if raw, exists := params["total_bytes"]; exists {
			v, ok := jsonNumberInt64(raw)
			assertRPC(ok && v >= 0, "", "total_bytes must be a non-negative integer")
			totalBytes = v
		}
		plan := m.reqDownloadPlan(params, kind, sourceURL, outName, managed)
		if kind == "model" && totalBytes > 0 {
			checkRPC(checkRemoteDownloadDiskSpace(filepath.Dir(plan.destination), totalBytes))
		}
		return planned{DownloadRecord{
			TaskID: cmp.Or(taskID, randomHexID()), Kind: kind, Title: title, Format: format,
			Source: source, SourceURL: sourceURL, State: "queued", Stage: "queued", TotalBytes: totalBytes,
			Percent: pick[*float64](totalBytes > 0, ptrOf(0.0), nil), StartedAt: nowRFC3339(),
		}, plan}
	})
	return res.rec, res.plan, err
}

func (m *DownloadManager) reqDownloadPlan(params map[string]any, kind, sourceURL, outName string, managed bool) downloadPlan {
	workspaces := allWorkspaces(m.dbRef(), m.stateDir)
	currentWS, keepPartial := workspaces[0], boolField(params, "resume") && !managed
	checkNoSyms := func(dest string) {
		assertRPC(!slices.ContainsFunc([]string{currentWS, filepath.Dir(dest), dest}, isSymlinkPath), "", "download output cannot be a symlink")
	}
	if kind == "model" {
		assertRPC((params["upgrade"] == nil || params["upgrade"] == false) && params["replace_path"] == nil, "", "upgrade and replace_path are only supported for engines")
		src, err := provisioning.ParseResolvableSourceWithEndpoint(strings.TrimRight(provisioning.RewriteModelScopeLegacyURL(sourceURL), "/"), "auto", stringField(params, "hf_endpoint"))
		assertRPC(err == nil, "", "invalid_model_source")
		defaultName := path.Base(src.Repository)
		if src.Path != "" {
			defaultName = pick(src.Kind != "directory", strings.TrimSuffix(path.Base(src.Path), ".gguf"), path.Base(src.Path))
		}
		name := cmp.Or(outName, defaultName)
		checkRPC(validateSafeOutputNameForOS(name, runtime.GOOS))
		dest := filepath.Join(currentWS, "models", name)
		checkNoSyms(dest)
		return downloadPlan{destination: dest, keepPartial: keepPartial}
	}
	upgrade, replaceRaw, expectedFamily := reqBoolParam(params, "upgrade", "upgrade must be a boolean"), "", trimField(params, "family")
	if rawRep := params["replace_path"]; rawRep != nil {
		s, ok := rawRep.(string)
		assertRPC(ok && strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0), "", "replace_path must be a non-empty string")
		assertRPC(upgrade, "", "replace_path requires upgrade=true")
		replaceRaw = s
	}
	assertRPC(!upgrade || expectedFamily != "", "", "family is required for engine upgrade")
	var defaultDest string
	if !(upgrade && managed && replaceRaw != "") {
		fam, rel, trimmedOut := stringField(params, "family"), stringField(params, "release_id"), strings.TrimSpace(outName)
		assertRPC(validServiceID(fam) && validServiceID(rel), "", "invalid engine family or release_id")
		assertRPC(trimmedOut == "" || validServiceID(trimmedOut), "", "invalid engine out_name")
		name := cmp.Or(trimmedOut, fam+"-"+rel)
		checkRPC(validateSafeOutputNameForOS(name, runtime.GOOS))
		defaultDest = filepath.Join(currentWS, "engines", name)
		checkNoSyms(defaultDest)
	}
	targetWS := replaceTargetWorkspace(replaceRaw, workspaces)
	if upgrade && managed {
		dest := defaultDest
		if replaceRaw != "" {
			dest = reqManagedEngineUnit(replaceRaw, targetWS)
		}
		assertRPC(dest != "" && isExistingDir(dest), "not_found", "managed engine venv not found")
		if err := provisioning.ValidateManagedVenvTarget(dest, expectedFamily); err != nil {
			checkRPC(rpcErrInvalid(err.Error()))
		}
		checkRPC(m.requireEngineIdle(dest))
		return downloadPlan{destination: dest, preserveDestination: true, managed: true}
	}
	if replaceRaw == "" {
		return downloadPlan{destination: defaultDest, keepPartial: keepPartial}
	}
	replaceUnit := reqManagedEngineUnit(replaceRaw, targetWS)
	assertRPC(replaceUnit != "", "", "replace_path must point to a managed engine directory")
	assertRPC(replaceUnit != resolvePathLikePython(defaultDest), "conflict", "upgrade destination matches replace_path")
	assertRPC(readManagedEngineFamily(replaceUnit) == expectedFamily, "", "replace_path family mismatch")
	checkRPC(m.requireEngineIdle(replaceUnit))
	_, statErr := os.Stat(defaultDest)
	cleanupOnly := statErr == nil && canReusePreparedUpgradeDest(defaultDest, expectedFamily, params)
	return downloadPlan{destination: defaultDest, keepPartial: keepPartial, preserveDestination: cleanupOnly, cleanupOnly: cleanupOnly, replaceUnit: replaceUnit}
}

func canReusePreparedUpgradeDest(dest, expectedFamily string, params map[string]any) bool {
	if !isExistingDir(dest) || isSymlinkPath(dest) || readManagedEngineFamily(dest) != expectedFamily {
		return false
	}
	destReal, err := filepath.EvalSymlinks(dest)
	if err != nil {
		return false
	}
	usableBin := func(exe string) bool {
		if exe == "" || !isPlainRegularFile(exe) {
			return false
		}
		res, err := filepath.EvalSymlinks(exe)
		if err != nil || (res != destReal && !isPathStrictlyWithin(res, destReal)) {
			return false
		}
		if runtime.GOOS == "windows" {
			return true
		}
		info, err := os.Stat(res)
		return err == nil && info.Mode()&0o111 != 0
	}
	if trimField(params, "runtime_profile") == "" {
		if doc, err := readExistingJSONMap(filepath.Join(dest, "engine-prepare.json")); err == nil && doc != nil {
			reqURL, docURL := trimField(params, "source_url"), trimField(doc, "source_url")
			reqSHA, docSHA := strings.ToLower(trimField(params, "expected_sha256")), strings.ToLower(trimField(doc, "sha256"))
			if (reqURL != "" && docURL != reqURL) || (reqSHA != "" && docSHA != reqSHA) {
				return false
			}
			specs, sErr := provisioning.NormalizeRuntimeSpecs(map[string]any{
				"source_url": cmp.Or(reqURL, docURL), "runtime_profile": params["runtime_profile"],
				"runtime_source_url": params["runtime_source_url"], "runtime_expected_sha256": params["runtime_expected_sha256"],
				"runtime_sources": params["runtime_sources"],
			})
			if sErr != nil {
				return false
			}
			if len(specs) > 0 {
				recorded := extractAnyMapSlice(doc["runtime_archives"])
				if len(recorded) < len(specs) {
					return false
				}
				for _, spec := range specs {
					if !slices.ContainsFunc(recorded, func(rec map[string]any) bool {
						return trimField(rec, "source_url") == spec.URL && (spec.ExpectedSHA256 == "" || strings.ToLower(trimField(rec, "sha256")) == spec.ExpectedSHA256)
					}) {
						return false
					}
				}
			}
			return usableBin(trimField(doc, "engine"))
		}
	}
	doc, err := readExistingJSONMap(filepath.Join(dest, "runtime-receipt.json"))
	if err != nil || doc == nil {
		return false
	}
	if reqProf := trimField(params, "runtime_profile"); reqProf != "" && trimField(doc, "profile") != reqProf {
		return false
	}
	byRole := map[string]map[string]any{}
	for _, item := range extractAnyMapSlice(doc["archives"]) {
		byRole[stringField(item, "role")] = item
	}
	for _, c := range [2][3]string{{"engine", "source_url", "expected_sha256"}, {"runtime", "runtime_source_url", "runtime_expected_sha256"}} {
		reqURL, reqSHA := trimField(params, c[1]), strings.ToLower(trimField(params, c[2]))
		if reqURL == "" && reqSHA == "" {
			continue
		}
		entry := byRole[c[0]]
		if entry == nil || (reqURL != "" && cmp.Or(trimField(entry, "source_url"), trimField(entry, "url")) != reqURL) ||
			(reqSHA != "" && strings.ToLower(trimField(entry, "sha256")) != reqSHA) {
			return false
		}
	}
	relBin := trimField(doc, "engine_binary")
	return relBin != "" && usableBin(filepath.Join(dest, filepath.FromSlash(strings.ReplaceAll(relBin, "\\", "/"))))
}

func (m *DownloadManager) requireEngineIdle(targetDir string) *remote.RPCError {
	if (m.hasActiveJobs != nil && m.hasActiveJobs()) || hasActiveJobsInDB(m.dbRef(), m.stateDir) {
		return rpcErr("run_active", "benchmark run is active on this node")
	}
	return pick[*remote.RPCError](isEngineDirInUse(targetDir, m.receipts), rpcErr("service_active", "engine is in use by an active service"), nil)
}

func usesManagedVenv(params map[string]any) bool {
	if t := trimField(params, "install_mode"); t != "" {
		return t == "managed_venv"
	}
	return len(coerceStrings(params["packages"])) > 0 || len(coerceStrings(params["wheel_urls"])) > 0
}

func validateHFEndpoint(raw any) *remote.RPCError {
	if raw == nil {
		return nil
	}
	s, ok := raw.(string)
	u, err := url.Parse(s)
	if !ok || s == "" || err != nil || strings.ContainsAny(s, "?#") || strings.ContainsFunc(s, func(r rune) bool { return r < 33 || r >= 127 }) ||
		!strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") || strings.Contains(u.Host, "@") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return rpcErrInvalid("invalid_hf_endpoint")
	}
	if pStr := u.Port(); pStr != "" {
		if p, pErr := strconv.Atoi(pStr); pErr != nil || p < 1 || p > 65535 || strings.ContainsFunc(pStr, func(r rune) bool { return r < '0' || r > '9' }) {
			return rpcErrInvalid("invalid_hf_endpoint")
		}
	}
	return nil
}

func validateSafeOutputNameForOS(name, goos string) *remote.RPCError {
	if name == "" || name == "." || name == ".." || name != strings.TrimSpace(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 || strings.ContainsRune(`/\:<>|?*"`, r) }) {
		return rpcErrInvalid("invalid download output name")
	}
	if goos == "windows" {
		s := strings.ToUpper(strings.SplitN(strings.TrimRight(name, ". "), ".", 2)[0])
		if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || s == "CON" || s == "PRN" || s == "AUX" || s == "NUL" ||
			(len(s) == 4 && (strings.HasPrefix(s, "COM") || strings.HasPrefix(s, "LPT")) && s[3] >= '1' && s[3] <= '9') {
			return rpcErrInvalid("invalid download output name")
		}
	}
	return nil
}

func reqManagedEngineUnit(rawPath, workspace string) string {
	if strings.TrimSpace(rawPath) == "" || strings.ContainsRune(rawPath, 0) {
		return ""
	}
	assertRPC(!isSymlinkPath(workspace), "", "asset_delete_symlink_refused")
	target, ws := filepath.Clean(rawPath), filepath.Clean(workspace)
	if !isPathStrictlyWithin(target, ws) {
		ws = resolvePathLikePython(ws)
	}
	if !isPathStrictlyWithin(target, ws) || hasParentTraversalSegment(rawPath) {
		return ""
	}
	checkRPC(checkNoSymlinkAncestors(rawPath, ws, "asset_delete_symlink_refused"))
	if resolved, err := filepath.EvalSymlinks(managedDeleteUnit(target, ws)); err == nil && filepath.Dir(resolved) == resolvePathLikePython(filepath.Join(ws, "engines")) && isExistingDir(resolved) {
		return resolved
	}
	return ""
}

func replaceTargetWorkspace(rawPath string, workspaces []string) string {
	if valid, ok := validAbsolutePath(rawPath); ok {
		return cmp.Or(owningWorkspace(valid, workspaces), workspaces[0])
	}
	return workspaces[0]
}

func isHexString(s string) bool { _, err := hex.DecodeString(s); return err == nil }

func parseTimeoutSeconds(raw any) time.Duration {
	if f, ok := jsonNumberFloat(raw); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f != 0 {
		return time.Duration(f * float64(time.Second))
	}
	return 0
}
