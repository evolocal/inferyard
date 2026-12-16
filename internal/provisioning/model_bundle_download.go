package provisioning

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/platforms"
)

type stagedBundleItem struct {
	relPath        string
	url            string
	partName       string
	expectedSize   *int64
	expectedSHA256 string
	authOrigin     *URLOrigin
	omitToken      bool
}

func safeRelPath(rawPath, prefix string) (string, bool) {
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\\") ||
		strings.HasPrefix(rawPath, "/") || strings.HasSuffix(rawPath, "/") {
		return "", false
	}
	parts := strings.Split(rawPath, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.Contains(p, ":") || strings.HasPrefix(p, ".") {
			return "", false
		}
	}
	if prefix != "" {
		pfxParts := strings.Split(prefix, "/")
		if len(parts) <= len(pfxParts) || !slices.Equal(parts[:len(pfxParts)], pfxParts) {
			return "", false
		}
		parts = parts[len(pfxParts):]
	}
	for _, p := range parts {
		if strings.HasPrefix(p, ".") {
			return "", false
		}
	}
	return strings.Join(parts, "/"), true
}

func partNameForRelPath(relPath string, idx int, used map[string]bool) string {
	cand := relPath + ".part"
	part := cand
	if strings.Contains(relPath, "/") || used[cand] {
		part = fmt.Sprintf("part_%04d_%s.part", idx, path.Base(relPath))
	}
	used[part] = true
	return part
}

func probeOptionalSize(ctx context.Context, client *HTTPClient, rawURL, token string, authOrigin *URLOrigin) *int64 {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept-Encoding", "identity")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.DoWithAuthOrigin(req, authOrigin)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
		return parseContentLength(resp.Header)
	}
	return nil
}

func ensureSafeSubdirs(outPath, relDir string) error {
	if relDir == "" || relDir == "." {
		return nil
	}
	root, err := os.OpenRoot(outPath)
	if err != nil {
		return diskErr(err)
	}
	defer root.Close()
	cur := ""
	for _, seg := range strings.Split(relDir, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}
		if info, err := root.Lstat(cur); err == nil {
			if !isNonSymlinkDir(info) {
				return NewPrepError("output_exists", 2, nil)
			}
		} else if err := root.Mkdir(cur, 0o755); err != nil {
			return diskErr(err)
		}
	}
	return nil
}

func finalizeBundleDownload(
	ctx context.Context, client *HTTPClient, outPath string, items []stagedBundleItem,
	allowedParts map[string]bool, opts ModelAcquireOptions, token string, authOrigin *URLOrigin,
	emitter *ProgressEmitter, recordFields map[string]any, includeShards bool,
) ([]map[string]any, int64, string, error) {
	return finalizeBundleDownloadWithCompanions(
		ctx, client, outPath, items, allowedParts, opts, token, authOrigin, emitter,
		recordFields, includeShards, nil, "",
	)
}

func finalizeBundleDownloadWithCompanions(
	ctx context.Context, client *HTTPClient, outPath string, items []stagedBundleItem,
	allowedParts map[string]bool, opts ModelAcquireOptions, token string, authOrigin *URLOrigin,
	emitter *ProgressEmitter, recordFields map[string]any, includeShards bool,
	companions []resolvedModelCompanion, primaryRelPath string,
) ([]map[string]any, int64, string, error) {
	cleanup := func() {
		if opts.Resume {
			CleanupParts(outPath, "source.json.part", "model-assets.json.part")
			return
		}
		names := make([]string, 0, len(allowedParts))
		for k := range allowedParts {
			names = append(names, k)
		}
		CleanupParts(outPath, names...)
	}
	var combinedTotal *int64
	var sumKnown int64
	allKnown := len(items) > 0
	for _, it := range items {
		if it.expectedSize != nil && *it.expectedSize > 0 {
			sumKnown += *it.expectedSize
		} else {
			allKnown = false
		}
	}
	if allKnown && sumKnown > 0 {
		combinedTotal = &sumKnown
	}
	useFileTotal := len(items) == 1
	type downloadedItem struct {
		relPath, partName, sha256 string
		size                      int64
	}
	downloaded := make([]downloadedItem, 0, len(items))
	var offset int64
	for _, it := range items {
		itemTok, itemAuth := itemTokenAndAuth(it, token, authOrigin)
		dlRes, err := DownloadFile(ctx, DownloadFileOptions{
			URL: it.url, DestPath: filepath.Join(outPath, it.partName),
			ExpectedSize: it.expectedSize, ExpectedSHA256: it.expectedSHA256,
			Token: itemTok, ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: opts.Timeout,
			Emitter: emitter, Client: client, AuthOrigin: itemAuth,
			IncompleteReason: modelAcquireIncomplete, ChecksumMismatchReason: "checksum_mismatch",
			RequireNonEmpty: true, BaseOffset: offset, CombinedTotal: combinedTotal, UseFileTotal: &useFileTotal,
		})
		if err != nil {
			cleanup()
			return nil, 0, "", err
		}
		offset += dlRes.Bytes
		downloaded = append(downloaded, downloadedItem{it.relPath, it.partName, dlRes.SHA256, dlRes.Bytes})
	}
	prepTotal := offset
	if combinedTotal != nil && *combinedTotal > 0 {
		prepTotal = *combinedTotal
	}
	emitter.Emit("preparing", offset, &prepTotal, nil, nil, nil, "", false)

	entries := make([]map[string]any, 0, len(downloaded))
	for _, item := range downloaded {
		if err := ensureSafeSubdirs(outPath, path.Dir(item.relPath)); err != nil {
			cleanup()
			return nil, 0, "", err
		}
		finalDest := filepath.Join(append([]string{outPath}, strings.Split(item.relPath, "/")...)...)
		if err := os.Rename(filepath.Join(outPath, item.partName), finalDest); err != nil {
			cleanup()
			return nil, 0, "", diskErr(err)
		}
		entries = append(entries, map[string]any{"path": item.relPath, "sha256": item.sha256, "size": item.size})
	}
	if err := SyncDirectory(outPath); err != nil {
		cleanup()
		return nil, 0, "", diskErr(err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i]["path"].(string) < entries[j]["path"].(string) })

	manifestSHA, err := canonicaljson.Digest(entries, true)
	if err != nil {
		cleanup()
		return nil, 0, "", diskErr(err)
	}
	manifest := map[string]any{"definition": ModelAssetsDefinition, "path": outPath, "sha256": manifestSHA, "files": entries}
	if err := writeJSONIndentedFile(outPath, "model-assets.json.part", manifest); err != nil {
		cleanup()
		return nil, 0, "", err
	}
	if err := os.Rename(filepath.Join(outPath, "model-assets.json.part"), filepath.Join(outPath, "model-assets.json")); err != nil {
		cleanup()
		return nil, 0, "", diskErr(err)
	}
	record := map[string]any{
		"definition": ModelSourceDefinitionV3, "parser": ModelSourceParser,
		"bytes": offset, "sha256": manifestSHA, "retrieved_at": utcNowISO(),
	}
	for k, v := range recordFields {
		record[k] = v
	}
	if includeShards {
		record["shards"] = entries
	}
	if compRecords := companionRecordMaps(companions, entries); len(compRecords) > 0 {
		record["companions"] = compRecords
	}
	if primaryRelPath != "" {
		if psha := primarySHAFromEntries(entries, primaryRelPath); psha != "" {
			record["primary_sha256"] = psha
		}
	}
	if err := writeJSONIndentedFile(outPath, "source.json.part", record); err != nil {
		cleanup()
		return nil, 0, "", err
	}
	if err := os.Rename(filepath.Join(outPath, "source.json.part"), filepath.Join(outPath, "source.json")); err != nil {
		cleanup()
		return nil, 0, "", diskErr(err)
	}
	_ = SyncDirectory(outPath)
	return entries, offset, manifestSHA, nil
}

func acquireShardedGGUF(
	ctx context.Context, source ModelSource, companions []resolvedModelCompanion, opts ModelAcquireOptions,
	token string, client *HTTPClient, emitter *ProgressEmitter,
) (map[string]any, error) {
	filename, remoteDir := source.Path, ""
	if idx := strings.LastIndexByte(source.Path, '/'); idx >= 0 {
		remoteDir, filename = source.Path[:idx], source.Path[idx+1:]
	}
	prefix, _, total, ok := platforms.ParseGGUFShardFilename(filename)
	if !ok {
		return nil, NewPrepError("invalid_model_source", 2, nil)
	}
	compByName := make(map[string]resolvedModelCompanion, len(companions))
	for _, c := range companions {
		compByName[strings.ToLower(c.filename)] = c
	}
	usedCompanion := map[string]bool{}
	shardNames := make([]string, total)
	usedParts := map[string]bool{}
	allowedParts := map[string]bool{"source.json.part": true, "model-assets.json.part": true}
	finalNames := map[string]bool{"source.json": true, "model-assets.json": true}
	items := make([]stagedBundleItem, 0, total+len(companions))
	authOrigin := authOriginForHost(source.Host(), token, opts.HFEndpoint)

	for i := 0; i < total; i++ {
		shardName := fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, i+1, total)
		shardNames[i], finalNames[shardName] = shardName, true
		partName := partNameForRelPath(shardName, i, usedParts)
		allowedParts[partName] = true
		if comp, hasOverride := compByName[strings.ToLower(shardName)]; hasOverride {
			usedCompanion[strings.ToLower(shardName)] = true
			omitTok, compAuth := companionItemAuth(source.Platform, comp, authOrigin)
			items = append(items, stagedBundleItem{
				relPath:        shardName,
				url:            buildFileDownloadURLWithEndpoint(comp.source.Platform, comp.source.Repository, comp.source.Revision, comp.source.Path, opts.HFEndpoint),
				partName:       partName,
				expectedSize:   comp.expectedSize,
				expectedSHA256: comp.expectedSHA256,
				authOrigin:     compAuth,
				omitToken:      omitTok,
			})
			continue
		}
		remotePath := shardName
		if remoteDir != "" {
			remotePath = remoteDir + "/" + shardName
		}
		expSHA := ""
		if i == 0 {
			expSHA = opts.ExpectedSHA256
		}
		items = append(items, stagedBundleItem{
			relPath: shardName, url: buildFileDownloadURLWithEndpoint(source.Platform, source.Repository, source.Revision, remotePath, opts.HFEndpoint),
			partName: partName, expectedSHA256: expSHA, authOrigin: authOrigin,
		})
	}
	for _, comp := range companions {
		if usedCompanion[strings.ToLower(comp.filename)] {
			continue
		}
		finalNames[comp.filename] = true
		partName := partNameForRelPath(comp.filename, len(items), usedParts)
		allowedParts[partName] = true
		omitTok, compAuth := companionItemAuth(source.Platform, comp, authOrigin)
		items = append(items, stagedBundleItem{
			relPath:        comp.filename,
			url:            buildFileDownloadURLWithEndpoint(comp.source.Platform, comp.source.Repository, comp.source.Revision, comp.source.Path, opts.HFEndpoint),
			partName:       partName,
			expectedSize:   comp.expectedSize,
			expectedSHA256: comp.expectedSHA256,
			authOrigin:     compAuth,
			omitToken:      omitTok,
		})
	}
	outPath, err := openOutputDirectoryChecked(opts.OutDir, opts.Resume, allowedParts, finalNames)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if isContextCanceled(ctx, nil) {
			return nil, context.Canceled
		}
		if items[i].expectedSize == nil {
			itemTok, itemAuth := itemTokenAndAuth(items[i], token, authOrigin)
			items[i].expectedSize = probeOptionalSize(ctx, client, items[i].url, itemTok, itemAuth)
		}
	}
	if isContextCanceled(ctx, nil) {
		return nil, context.Canceled
	}
	firstRemote := shardNames[0]
	if remoteDir != "" {
		firstRemote = remoteDir + "/" + shardNames[0]
	}
	entries, totalBytes, manifestSHA, err := finalizeBundleDownloadWithCompanions(
		ctx, client, outPath, items, allowedParts, opts, token, authOrigin, emitter,
		map[string]any{
			"kind": "gguf_sharded", "platform": source.Platform,
			"repository": source.Repository, "revision": source.Revision, "path": firstRemote,
		}, true, companions, shardNames[0],
	)
	if err != nil {
		return nil, err
	}
	extra := map[string]any{"shards": entries}
	if compRecords := companionRecordMaps(companions, entries); len(compRecords) > 0 {
		extra["companions"] = compRecords
	}
	if psha := primarySHAFromEntries(entries, shardNames[0]); psha != "" {
		extra["primary_sha256"] = psha
	}
	return bundleResponse(outPath, filepath.Join(outPath, shardNames[0]), "gguf", totalBytes, manifestSHA, extra), nil
}

func listingErr(cause string) *PreparationError {
	return NewPrepError(modelAcquireIncomplete, 2, FailureDetails("listing", cause))
}

func extractEntrySHA256(item map[string]any, platform string) string {
	var raw string
	if platform == "huggingface" {
		if lfs, ok := item["lfs"].(map[string]any); ok {
			raw, _ = lfs["oid"].(string)
		}
	} else {
		raw, _ = item["Sha256"].(string)
	}
	if cand := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "sha256:"))); sha256RE.MatchString(cand) {
		return cand
	}
	return ""
}

func listDirectoryTree(
	ctx context.Context, client *HTTPClient, dirSource ModelDirectorySource, token string, authOrigin *URLOrigin, hfEndpoint string,
) ([]stagedBundleItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildTreeAPIURLWithEndpoint(dirSource.Platform, dirSource.Repository, dirSource.Revision, dirSource.Subpath, hfEndpoint), nil)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		return nil, listingErr("transfer_error")
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.DoWithAuthOrigin(req, authOrigin)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		return nil, listingErr(ClassifyNetError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, listingErr(ClassifyHTTPStatus(resp.StatusCode))
	}
	payload, err := readStrictJSON(resp.Body)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		return nil, listingErr("upstream_http_error")
	}
	rawItems, ok := extractRawTreeItems(payload, dirSource.Platform)
	if !ok {
		return nil, listingErr("upstream_http_error")
	}
	pathKey := "path"
	if dirSource.Platform != "huggingface" {
		pathKey = "Path"
	}
	seenRel := map[string]bool{}
	var selected []stagedBundleItem
	for _, item := range rawItems {
		repoPath, ok := item[pathKey].(string)
		if !ok {
			continue
		}
		if strings.Contains(repoPath, `\`) || strings.HasPrefix(repoPath, "/") || slices.Contains(strings.Split(repoPath, "/"), "..") {
			return nil, listingErr("invalid_directory_entry")
		}
		relPath, ok := safeRelPath(repoPath, dirSource.Subpath)
		if !ok || seenRel[relPath] || !IsModelAssetPath(relPath) {
			continue
		}
		seenRel[relPath] = true
		selected = append(selected, stagedBundleItem{
			relPath: relPath, url: buildFileDownloadURLWithEndpoint(dirSource.Platform, dirSource.Repository, dirSource.Revision, repoPath, hfEndpoint),
			expectedSize: extractTreeItemSize(item, dirSource.Platform), expectedSHA256: extractEntrySHA256(item, dirSource.Platform),
		})
	}
	var hasConfig, hasTokenizer, hasWeights bool
	for _, it := range selected {
		low := strings.ToLower(it.relPath)
		hasConfig = hasConfig || low == "config.json"
		hasTokenizer = hasTokenizer || low == "tokenizer.json" || low == "tokenizer.model" || low == "tokenizer_config.json" || strings.HasSuffix(low, "/tokenizer.json")
		base := path.Base(low)
		hasWeights = hasWeights || strings.HasSuffix(low, ".safetensors") || (strings.HasPrefix(base, "pytorch_model") && strings.HasSuffix(low, ".bin"))
	}
	if !hasConfig || !hasTokenizer || !hasWeights {
		return nil, listingErr("incomplete_model_directory")
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].relPath < selected[j].relPath })
	return selected, nil
}

func acquireDirectoryModel(
	ctx context.Context, rawURL string, opts ModelAcquireOptions,
	token string, client *HTTPClient, emitter *ProgressEmitter,
) (map[string]any, error) {
	dirSource, err := parseDirectorySourceWithEndpoint(rawURL, true, opts.HFEndpoint)
	if err != nil {
		return nil, err
	}
	authOrigin := authOriginForHost(dirSource.Host(), token, opts.HFEndpoint)
	items, err := listDirectoryTree(ctx, client, dirSource, token, authOrigin, opts.HFEndpoint)
	if err != nil {
		return nil, err
	}
	usedParts := map[string]bool{}
	allowedParts := map[string]bool{"source.json.part": true, "model-assets.json.part": true}
	finalNames := map[string]bool{"source.json": true, "model-assets.json": true}
	for i := range items {
		part := partNameForRelPath(items[i].relPath, i, usedParts)
		items[i].partName, allowedParts[part] = part, true
		top, _, _ := strings.Cut(items[i].relPath, "/")
		finalNames[top] = true
	}
	outPath, err := openOutputDirectoryChecked(opts.OutDir, opts.Resume, allowedParts, finalNames)
	if err != nil {
		return nil, err
	}
	entries, totalBytes, manifestSHA, err := finalizeBundleDownload(
		ctx, client, outPath, items, allowedParts, opts, token, authOrigin, emitter,
		map[string]any{
			"kind": "directory", "platform": dirSource.Platform,
			"repository": dirSource.Repository, "revision": dirSource.Revision, "path": dirSource.Subpath,
		}, false,
	)
	if err != nil {
		return nil, err
	}
	return bundleResponse(outPath, outPath, "directory", totalBytes, manifestSHA, map[string]any{"files": len(entries)}), nil
}
