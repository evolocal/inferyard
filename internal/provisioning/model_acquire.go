package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/platforms"
)

var (
	validAcquireKinds   = map[string]bool{"auto": true, "gguf": true, "ninfer": true, "directory": true}
	validAcquireMirrors = map[string]bool{"": true, "huggingface": true, "modelscope": true}
)

// ModelAcquireOptions configures AcquireModel for single-file, multi-shard GGUF, directory,
// and catalog artifact ID model downloads.
type ModelAcquireOptions struct {
	Source      string // catalog artifact ID, pinned URL, or unpinned HF/ModelScope URL
	OutDir      string
	Kind        string // "", "auto", "gguf", "ninfer", "directory"
	Mirror      string // "", "huggingface", "modelscope"
	TokenEnv    string
	Timeout     time.Duration // default 1800s
	ProxyOrigin string
	HFEndpoint  string
	Resume      bool
	// RestartInPlace allows reusing an output directory left behind by a failed attempt
	// while every file restarts from zero. It exists for the mirror fallback retry so a
	// partially downloaded mirror file can never be spliced with official bytes.
	RestartInPlace bool
	RequirePinned  bool                 // when true, rejects unpinned URLs (matching strict CLI `model acquire`)
	ExpectedSHA256 string               // optional expected primary file SHA-256; falls back to catalog SHA-256 when empty
	Companions     []ModelCompanionSpec // optional explicit companion files; auto-resolved from catalog when nil
	ProgressStream io.Writer
	OnProgress     ProgressCallback
	Client         *HTTPClient
}

// outDirResume reports whether an existing output directory may be reused.
func (o ModelAcquireOptions) outDirResume() bool { return o.Resume || o.RestartInPlace }

func utcNowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

func writeJSONIndentedFile(dir, relName string, value any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return diskErr(err)
	}
	target := filepath.Join(dir, relName)
	if info, err := os.Lstat(target); err == nil {
		if isSymlinkOrNonRegular(info) {
			return NewPrepError("output_exists", 2, nil)
		}
		if err := os.Remove(target); err != nil {
			return diskErr(err)
		}
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return diskErr(err)
	}
	_, wErr := f.Write(buf.Bytes())
	if sErr, cErr := f.Sync(), f.Close(); wErr != nil {
		return diskErr(wErr)
	} else if sErr != nil {
		return diskErr(sErr)
	} else if cErr != nil {
		return diskErr(cErr)
	}
	return nil
}

func splitDirectoryTail(tail []string, defaultRef string, allowMSTabs bool) (string, []string, bool) {
	if len(tail) == 0 || (allowMSTabs && len(tail) == 1 && (tail[0] == "files" || tail[0] == "summary")) {
		return defaultRef, nil, true
	}
	if len(tail) >= 2 && tail[0] == "tree" {
		return tail[1], tail[2:], true
	}
	if len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve") {
		return tail[1], tail[2 : len(tail)-1], true
	}
	return "", nil, false
}

func extractDirectorySegments(host string, decoded []string) (owner, repo, ref string, sub []string, ok bool) {
	if host == "modelscope.cn" && len(decoded) >= 3 && decoded[0] == "models" {
		ref, sub, ok = splitDirectoryTail(decoded[3:], "master", true)
		return decoded[1], decoded[2], ref, sub, ok
	}
	defaultRef := "main"
	if host == "modelscope.cn" {
		defaultRef = "master"
	}
	ref, sub, ok = splitDirectoryTail(decoded[2:], defaultRef, false)
	return decoded[0], decoded[1], ref, sub, ok
}

func extractFileSegments(host string, decoded []string) (owner, repo, ref string, sub []string, ok bool) {
	if host == "modelscope.cn" && len(decoded) >= 6 && decoded[0] == "models" {
		if decoded[3] == "blob" || decoded[3] == "resolve" {
			return decoded[1], decoded[2], decoded[4], decoded[5:], true
		}
		if len(decoded) >= 7 && decoded[3] == "file" && decoded[4] == "view" {
			return decoded[1], decoded[2], decoded[5], decoded[6:], true
		}
	}
	if len(decoded) >= 5 && (decoded[2] == "blob" || decoded[2] == "resolve") {
		return decoded[0], decoded[1], decoded[3], decoded[4:], true
	}
	return "", "", "", nil, false
}

func readStrictJSON(body io.Reader) (any, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 16*1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 16*1024*1024 {
		return nil, fmt.Errorf("read json failed")
	}
	return canonicaljson.ParseStrict(raw)
}

func extractRawTreeItems(payload any, platform string) ([]map[string]any, bool) {
	if platform == "huggingface" {
		arr, ok := payload.([]any)
		if !ok {
			return nil, false
		}
		items := make([]map[string]any, 0, len(arr))
		for _, el := range arr {
			if m, ok := el.(map[string]any); ok && m["type"] == "file" {
				items = append(items, m)
			}
		}
		return items, true
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return nil, false
	}
	if succ, ok := obj["Success"].(bool); ok && !succ {
		return nil, false
	}
	files, ok := extractModelScopeFiles(obj)
	if !ok {
		return nil, false
	}
	items := make([]map[string]any, 0, len(files))
	for _, el := range files {
		if m, ok := el.(map[string]any); ok {
			if t := m["Type"]; t == nil || t == "blob" || t == "file" {
				items = append(items, m)
			}
		}
	}
	return items, true
}

func authOriginForHost(host, token, hfEndpoint string) *URLOrigin {
	if token == "" {
		return nil
	}
	base := "https://" + host
	if host == "huggingface.co" {
		base = effectiveHFEndpoint(hfEndpoint)
	}
	orig := OriginOf(base)
	return &orig
}

func bundleResponse(outPath, modelPath, kind string, totalBytes int64, manifestSHA string, extra map[string]any) map[string]any {
	res := map[string]any{
		"out": outPath, "model": modelPath, "kind": kind,
		"source_record": filepath.Join(outPath, "source.json"),
		"bytes":         totalBytes, "sha256": manifestSHA,
		"ready_to_run": false, "model_requests_sent": 0,
	}
	for k, v := range extra {
		res[k] = v
	}
	return res
}

func maybeResolveUnpinnedURL(
	ctx context.Context, rawURL, kind string, opts ModelAcquireOptions, client *HTTPClient,
) (string, string, error) {
	rewritten := RewriteModelScopeLegacyURL(rawURL)
	if kind == "directory" || (kind == "auto" && strings.Contains(rewritten, "/tree/")) {
		if _, err := parseDirectorySourceWithEndpoint(rewritten, true, opts.HFEndpoint); err == nil {
			return rewritten, "directory", nil
		}
	} else if _, err := parseSourceWithEndpoint(rewritten, opts.HFEndpoint); err == nil {
		return rewritten, kind, nil
	}
	trimmed := strings.TrimRight(rewritten, "/")
	resolvable, err := parseResolvableSourceWithEndpoint(trimmed, kind, opts.HFEndpoint)
	if err != nil {
		return "", "", err
	}
	if revisionRE.MatchString(resolvable.Ref) {
		mode := "blob"
		if resolvable.Kind == "directory" {
			mode = "tree"
		}
		suffix := ""
		if resolvable.Path != "" {
			suffix = "/" + quoteURLPath(resolvable.Path)
		}
		return fmt.Sprintf("https://%s/%s/%s/%s%s", resolvable.Host(), resolvable.Repository, mode, strings.ToLower(resolvable.Ref), suffix), resolvable.Kind, nil
	}
	resolved, err := ResolveModelURL(ctx, ModelResolveOptions{
		URL: trimmed, Kind: resolvable.Kind, TokenEnv: opts.TokenEnv,
		Timeout: opts.Timeout, ProxyOrigin: opts.ProxyOrigin, HFEndpoint: opts.HFEndpoint, Client: client,
	})
	if err != nil {
		return "", "", err
	}
	pinnedURL, _ := resolved["pinned_url"].(string)
	if pinnedURL == "" {
		return "", "", resolveErr("resolve", "upstream_http_error")
	}
	return pinnedURL, resolvable.Kind, nil
}

func acquireSingleFileModel(
	ctx context.Context, source ModelSource, opts ModelAcquireOptions,
	token string, client *HTTPClient, emitter *ProgressEmitter,
) (map[string]any, error) {
	name := sourceFilename(source.Path)
	temporary := name + ".part"
	outPath, err := openOutputDirectoryChecked(
		opts.OutDir, opts.outDirResume(),
		map[string]bool{temporary: true, "source.json.part": true},
		map[string]bool{name: true, "source.json": true},
	)
	if err != nil {
		return nil, err
	}
	var publishedFiles []string
	cleanupOnErr := func() {
		if opts.Resume {
			CleanupParts(outPath, "source.json.part")
		} else {
			CleanupParts(outPath, temporary, "source.json.part")
		}
		CleanupParts(outPath, publishedFiles...)
	}
	downloadURL := buildFileDownloadURLWithEndpoint(source.Platform, source.Repository, source.Revision, source.Path, opts.HFEndpoint)
	var authOrigin *URLOrigin
	if token != "" {
		orig := OriginOf(downloadURL)
		authOrigin = &orig
	}
	dlRes, err := DownloadFile(ctx, DownloadFileOptions{
		URL: downloadURL, DestPath: filepath.Join(outPath, temporary),
		ExpectedSHA256: opts.ExpectedSHA256,
		Token:          token, ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: opts.Timeout,
		Emitter: emitter, Client: client, AuthOrigin: authOrigin,
		IncompleteReason: modelAcquireIncomplete, ChecksumMismatchReason: "checksum_mismatch", RequireNonEmpty: true,
	})
	if err != nil {
		cleanupOnErr()
		return nil, wrapDownloadOriginError(downloadURL, err)
	}
	sz := dlRes.Bytes
	emitter.Emit("preparing", sz, &sz, nil, nil, nil, "", false)
	if err := renamePathWithRetry(filepath.Join(outPath, temporary), filepath.Join(outPath, name), false); err != nil {
		cleanupOnErr()
		return nil, diskErr(err)
	}
	publishedFiles = append(publishedFiles, name)
	if err := SyncDirectory(outPath); err != nil {
		cleanupOnErr()
		return nil, diskErr(err)
	}
	record := map[string]any{
		"definition": ModelSourceDefinitionV3, "parser": ModelSourceParser,
		"platform": source.Platform, "repository": source.Repository,
		"revision": source.Revision, "path": source.Path,
		"bytes": dlRes.Bytes, "sha256": dlRes.SHA256, "retrieved_at": utcNowISO(),
	}
	if err := writeJSONIndentedFile(outPath, "source.json.part", record); err != nil {
		cleanupOnErr()
		return nil, err
	}
	if err := renamePathWithRetry(filepath.Join(outPath, "source.json.part"), filepath.Join(outPath, "source.json"), false); err != nil {
		cleanupOnErr()
		return nil, diskErr(err)
	}
	if err := SyncDirectory(outPath); err != nil {
		return nil, diskErr(err)
	}
	return map[string]any{
		"out": outPath, "model": filepath.Join(outPath, name),
		"source_record": filepath.Join(outPath, "source.json"),
		"bytes":         dlRes.Bytes, "sha256": dlRes.SHA256,
		"ready_to_run": false, "model_requests_sent": 0,
	}, nil
}

type modelAcquirePreflight struct {
	kind, token, sourceURL string
	primaryExpectedSHA256  string
	timeout                time.Duration
	companions             []resolvedModelCompanion
}

func sourceFilename(sourcePath string) string {
	if idx := strings.LastIndexByte(sourcePath, '/'); idx >= 0 {
		return sourcePath[idx+1:]
	}
	return sourcePath
}

func isDirectoryAcquireTarget(kind, sourceURL string) bool {
	return kind == "directory" || (kind == "auto" && strings.Contains(sourceURL, "/tree/"))
}

func validateSingleFileKind(sourcePath, kind string) error {
	lowerName := strings.ToLower(sourceFilename(sourcePath))
	if (kind == "gguf" && !strings.HasSuffix(lowerName, ".gguf")) ||
		(kind == "ninfer" && !strings.HasSuffix(lowerName, ".ninfer")) {
		return NewPrepError("invalid_model_source", 2, nil)
	}
	return nil
}

func validatePinnedModelSource(sourceURL, kind, hfEndpoint string) error {
	if isDirectoryAcquireTarget(kind, sourceURL) {
		_, err := parseDirectorySourceWithEndpoint(sourceURL, true, hfEndpoint)
		return err
	}
	source, err := parseSourceWithEndpoint(sourceURL, hfEndpoint)
	if err != nil {
		return err
	}
	return validateSingleFileKind(source.Path, kind)
}

func validateModelAcquireSourceSync(sourceURL, kind string, opts ModelAcquireOptions) error {
	if opts.RequirePinned {
		return validatePinnedModelSource(sourceURL, kind, opts.HFEndpoint)
	}
	rewritten := RewriteModelScopeLegacyURL(sourceURL)
	if validatePinnedModelSource(rewritten, kind, opts.HFEndpoint) == nil {
		return nil
	}
	_, err := parseResolvableSourceWithEndpoint(strings.TrimRight(rewritten, "/"), kind, opts.HFEndpoint)
	return err
}

func preflightSingleFileName(sourceURL, kind, hfEndpoint string) string {
	if isDirectoryAcquireTarget(kind, sourceURL) {
		return ""
	}
	if src, err := parseSourceWithEndpoint(sourceURL, hfEndpoint); err == nil {
		return sourceFilename(src.Path)
	}
	return ""
}

func validateModelAcquireOptions(opts ModelAcquireOptions) (string, time.Duration, error) {
	kind := firstNonEmpty(opts.Kind, "auto")
	if !validAcquireKinds[kind] || !validAcquireMirrors[opts.Mirror] || opts.Timeout < 0 {
		return "", 0, NewPrepError("invalid_model_source", 2, nil)
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return "", 0, err
		}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultTransferTimeout
	}
	return kind, timeout, nil
}

func preflightModelAcquire(opts ModelAcquireOptions) (modelAcquirePreflight, error) {
	kind, timeout, err := validateModelAcquireOptions(opts)
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	token, err := ReadTokenEnv(opts.TokenEnv, modelAcquireIncomplete)
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	sourceURL, catalogArt, err := resolveCatalogArtifactForAcquire(opts.Source, opts.Mirror, opts.HFEndpoint)
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	if err := validateModelAcquireSourceSync(sourceURL, kind, opts); err != nil {
		return modelAcquirePreflight{}, err
	}
	primaryExpectedSHA := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	if primaryExpectedSHA != "" && !sha256RE.MatchString(primaryExpectedSHA) {
		return modelAcquirePreflight{}, NewPrepError("invalid_model_source", 2, nil)
	}
	if primaryExpectedSHA == "" && catalogArt != nil && !isDirectoryAcquireTarget(kind, sourceURL) {
		if cand := strings.ToLower(strings.TrimSpace(catalogArt.SHA256)); sha256RE.MatchString(cand) {
			primaryExpectedSHA = cand
		}
	}
	finalName := preflightSingleFileName(sourceURL, kind, opts.HFEndpoint)
	companionSpecs := opts.Companions
	if companionSpecs == nil && catalogArt != nil && len(catalogArt.CompanionFiles) > 0 {
		companionSpecs = CompanionSpecsForCatalogArtifact(*catalogArt, sourceURLIsModelScope(sourceURL))
	}
	if len(companionSpecs) > 0 && isDirectoryAcquireTarget(kind, sourceURL) {
		return modelAcquirePreflight{}, NewPrepError("invalid_model_source", 2, nil)
	}
	companions, err := resolveModelCompanions(finalName, companionSpecs, opts.HFEndpoint)
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	if err := preflightModelAcquireOutDir(opts.OutDir, opts.outDirResume(), preflightCompanionFinalNames(finalName, companions)...); err != nil {
		return modelAcquirePreflight{}, err
	}
	return modelAcquirePreflight{
		kind: kind, timeout: timeout, token: token, sourceURL: sourceURL,
		primaryExpectedSHA256: primaryExpectedSHA, companions: companions,
	}, nil
}

// PreflightModelAcquire validates acquire options, catalog lookup, source/pin format,
// and deterministic output conflicts without network I/O or filesystem mutations.
func PreflightModelAcquire(opts ModelAcquireOptions) error {
	_, err := preflightModelAcquire(opts)
	return err
}

// AcquireModel downloads a single-file (.gguf/.ninfer), multi-shard GGUF, or directory model
// (from a catalog artifact ID or HF/ModelScope URL) atomically into opts.OutDir.
//
// When the attempt runs against a Hugging Face mirror and fails with a mirror-side cause
// (timeout, connection, rate limit, 5xx, missing pinned revision, or missing credentials),
// the same pinned revision is retried exactly once against the official endpoint. The
// retry never resumes: a partially downloaded mirror file is discarded so bytes from two
// sources can never be spliced into one file.
func AcquireModel(ctx context.Context, opts ModelAcquireOptions) (map[string]any, error) {
	res, sourceURL, fromHF, err := acquireModelOnce(ctx, opts)
	if err == nil {
		return res, nil
	}
	cause, ok := shouldFallbackToOfficial(ctx, opts, sourceURL, fromHF, err)
	if !ok {
		return nil, unwrapDownloadOriginError(err)
	}
	fallback := opts
	fallback.HFEndpoint = officialHFEndpoint
	fallback.Resume = false
	fallback.RestartInPlace = true
	res, _, _, fbErr := acquireModelOnce(ctx, fallback)
	if fbErr != nil {
		return nil, unwrapDownloadOriginError(fbErr)
	}
	if res != nil {
		res["mirror_fallback"] = true
		res["mirror_fallback_from"] = effectiveHFEndpoint(opts.HFEndpoint)
		res["mirror_fallback_to"] = officialHFEndpoint
		res["mirror_fallback_cause"] = cause
	}
	return res, nil
}

func acquireModelOnce(ctx context.Context, opts ModelAcquireOptions) (map[string]any, string, bool, error) {
	pre, err := preflightModelAcquire(opts)
	if err != nil {
		return nil, "", false, err
	}
	kind, token, sourceURL := pre.kind, pre.token, pre.sourceURL
	opts.Timeout = pre.timeout
	opts.ExpectedSHA256 = pre.primaryExpectedSHA256
	isHFSource := sourceURLIsHuggingFace(sourceURL, opts.HFEndpoint)
	if isHFSource {
		token = tokenForPlatform("huggingface", token, opts.HFEndpoint)
	}
	client := opts.Client
	if client == nil {
		if client, err = newHTTPClientForHF(opts.ProxyOrigin, opts.HFEndpoint, isHFSource, pre.timeout); err != nil {
			return nil, sourceURL, isHFSource, err
		}
		defer client.CloseIdleConnections()
	}
	if !opts.RequirePinned {
		resolvedURL, resolvedKind, err := maybeResolveUnpinnedURL(ctx, sourceURL, kind, opts, client)
		if err != nil {
			return nil, sourceURL, isHFSource, err
		}
		sourceURL, kind = resolvedURL, resolvedKind
		isHFSource = sourceURLIsHuggingFace(sourceURL, opts.HFEndpoint)
	}
	emitter := NewProgressEmitter(opts.ProgressStream, opts.OnProgress)
	if isDirectoryAcquireTarget(kind, sourceURL) {
		res, err := acquireDirectoryModel(ctx, sourceURL, opts, token, client, emitter)
		return res, sourceURL, isHFSource, err
	}
	source, err := parseSourceWithEndpoint(sourceURL, opts.HFEndpoint)
	if err != nil {
		return nil, sourceURL, isHFSource, err
	}
	if err := validateSingleFileKind(source.Path, kind); err != nil {
		return nil, sourceURL, isHFSource, err
	}
	if _, _, _, isShard := platforms.ParseGGUFShardFilename(sourceFilename(source.Path)); isShard {
		res, err := acquireShardedGGUF(ctx, source, pre.companions, opts, token, client, emitter)
		return res, sourceURL, isHFSource, err
	}
	if len(pre.companions) > 0 {
		res, err := acquireBundledGGUFWithCompanions(ctx, source, pre.companions, opts, token, client, emitter)
		return res, sourceURL, isHFSource, err
	}
	res, err := acquireSingleFileModel(ctx, source, opts, token, client, emitter)
	return res, sourceURL, isHFSource, err
}
