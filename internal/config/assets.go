package config

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	fileHashCacheLimit   = 256
	localAssetCacheLimit = 8
)

type FileIdentity struct {
	Path    string
	SHA256  string
	Size    int64
	Device  uint64
	Inode   uint64
	MtimeNS int64
}

type fileHashCacheKey struct {
	resolved      string
	device, inode uint64
	size, mtimeNS int64
}

type fileHashLRUEntry struct {
	key    fileHashCacheKey
	digest string
}

type fileHashLRU struct {
	mu      sync.Mutex
	limit   int
	entries map[fileHashCacheKey]*list.Element
	order   *list.List
}

type cachedLocalAssets struct {
	runtime                  map[string]any
	runtimeFiles, assetFiles []FileIdentity
	stamps                   []fileHashCacheKey
}

type ModelCompanionRecord struct {
	Role       string `json:"role"`
	Path       string `json:"path"`
	Platform   string `json:"platform,omitempty"`
	Repository string `json:"repository,omitempty"`
	Revision   string `json:"revision,omitempty"`
	RemotePath string `json:"remote_path,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

type ResolvedModelCompanions struct {
	Declared     []ModelCompanionRecord
	PresentPaths []string
	RawPaths     []string
	PLEPaths     []string
	MMProjPaths  []string
	MissingRoles []string
	MissingPaths []string
}

var (
	fileHashCache            = newFileHashLRU(fileHashCacheLimit)
	localAssetCacheMu        sync.Mutex
	localAssetCacheOrder     []string
	localAssetCache          = map[string]cachedLocalAssets{}
	companionShardFilenameRE = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)
)

func newFileHashLRU(limit int) *fileHashLRU {
	if limit <= 0 {
		limit = fileHashCacheLimit
	}
	return &fileHashLRU{limit: limit, entries: make(map[fileHashCacheKey]*list.Element, limit), order: list.New()}
}

func (c *fileHashLRU) get(key fileHashCacheKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*fileHashLRUEntry).digest, true
	}
	return "", false
}

func (c *fileHashLRU) put(key fileHashCacheKey, digest string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		el.Value.(*fileHashLRUEntry).digest = digest
		c.order.MoveToFront(el)
		return
	}
	c.entries[key] = c.order.PushFront(&fileHashLRUEntry{key, digest})
	for c.order.Len() > c.limit {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*fileHashLRUEntry).key)
	}
}

func (c *fileHashLRU) len() int { c.mu.Lock(); defer c.mu.Unlock(); return c.order.Len() }

func statFileKey(p string) (fileHashCacheKey, bool) {
	info, err := os.Stat(p)
	if err != nil {
		return fileHashCacheKey{}, false
	}
	dev, ino, ok := pathDevIno(p, info)
	return fileHashCacheKey{p, dev, ino, info.Size(), info.ModTime().UnixNano()}, ok
}

func (f FileIdentity) Unchanged() bool {
	k, ok := statFileKey(f.Path)
	return ok && k.device == f.Device && k.inode == f.Inode && k.size == f.Size && k.mtimeNS == f.MtimeNS
}

func statHandle(f *os.File) (os.FileInfo, uint64, uint64, bool) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, 0, false
	}
	dev, ino, ok := fileDevIno(f, info)
	return info, dev, ino, ok
}

func HashFile(ctx context.Context, targetPath, expected string) (FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return FileIdentity{}, ctx.Err()
	}
	unreadable := pfErr("identity_file_unreadable")
	f, err := os.Open(targetPath)
	if err != nil {
		return FileIdentity{}, unreadable
	}
	defer f.Close()
	before, bDev, bIno, okB := statHandle(f)
	if before != nil && !before.Mode().IsRegular() {
		return FileIdentity{}, pfErr("identity_not_regular_file")
	}
	if !okB {
		return FileIdentity{}, unreadable
	}
	h := sha256.New()
	if _, rErr := fileio.CopyHashFile(ctx, h, f, before.Size()); rErr != nil {
		if ctx != nil && ctx.Err() != nil && errors.Is(rErr, ctx.Err()) {
			return FileIdentity{}, rErr
		}
		return FileIdentity{}, unreadable
	}
	after, aDev, aIno, okA := statHandle(f)
	resolved, rErr := resolvePath(targetPath)
	if !okA || rErr != nil {
		return FileIdentity{}, unreadable
	}
	digest := hex.EncodeToString(h.Sum(nil))
	result := FileIdentity{resolved, digest, after.Size(), aDev, aIno, after.ModTime().UnixNano()}
	if before.Size() != after.Size() || before.ModTime().UnixNano() != after.ModTime().UnixNano() || bDev != aDev || bIno != aIno || !result.Unchanged() {
		return FileIdentity{}, pfErr("identity_file_changed_during_hash")
	}
	if expected != "" && digest != expected {
		return FileIdentity{}, pfErr("identity_hash_mismatch")
	}
	return result, nil
}

func HashFileCached(ctx context.Context, targetPath, expected string) (FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return FileIdentity{}, ctx.Err()
	}
	resolved, rErr := evidence.ResolvePathStrict(targetPath)
	info, sErr := os.Stat(resolved)
	if rErr != nil || sErr != nil {
		return FileIdentity{}, pfErr("identity_file_unreadable")
	}
	if !info.Mode().IsRegular() {
		return FileIdentity{}, pfErr("identity_not_regular_file")
	}
	var id FileIdentity
	if dev, ino, hasID := pathDevIno(resolved, info); hasID && ino != 0 {
		key := fileHashCacheKey{resolved, dev, ino, info.Size(), info.ModTime().UnixNano()}
		if digest, ok := fileHashCache.get(key); ok {
			id = FileIdentity{resolved, digest, key.size, dev, ino, key.mtimeNS}
		}
	}
	if id.SHA256 == "" {
		var err error
		if id, err = HashFile(ctx, resolved, ""); err != nil {
			return FileIdentity{}, err
		}
		if id.Inode != 0 {
			fileHashCache.put(fileHashCacheKey{id.Path, id.Device, id.Inode, id.Size, id.MtimeNS}, id.SHA256)
		}
	}
	if expected != "" && id.SHA256 != expected {
		return FileIdentity{}, pfErr("identity_hash_mismatch")
	}
	return id, nil
}

func readVerifiedJSON(ctx context.Context, targetPath string, id FileIdentity) ([]byte, any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return nil, nil, pfErr("local_engine_json_unreadable")
	}
	if evidence.SHA256Bytes(raw) != id.SHA256 {
		return nil, nil, pfErr("identity_file_changed_during_hash")
	}
	if val, err := canonicaljson.ParseStrict(raw); utf8.Valid(raw) && err == nil {
		return raw, val, nil
	}
	return nil, nil, pfErr("local_engine_json_unreadable")
}

func ReadBoundJSON(ctx context.Context, targetPath, expectedSHA string) (map[string]any, FileIdentity, error) {
	id, err := HashFile(ctx, targetPath, expectedSHA)
	if err != nil {
		return nil, FileIdentity{}, err
	}
	raw, val, err := readVerifiedJSON(ctx, targetPath, id)
	if err != nil {
		return nil, FileIdentity{}, err
	}
	if canon, err := canonicaljson.MarshalCompact(val); err != nil || !bytes.Equal(raw, canon) {
		return nil, FileIdentity{}, pfErr("local_engine_frozen_json_not_canonical")
	}
	if obj, ok := asMap(val); ok {
		return obj, id, nil
	}
	return nil, FileIdentity{}, pfErr("local_engine_json_unreadable")
}

func verifyPolystrataConfig(ctx context.Context, cfg, declaration map[string]any) (FileIdentity, error) {
	eng := mapAt(cfg, "engine")
	psPath := strAt(eng, "polystrata_config_path")
	psFile, err := HashFile(ctx, psPath, strAt(eng, "polystrata_config_sha256"))
	if err != nil {
		return FileIdentity{}, err
	}
	_, val, err := readVerifiedJSON(ctx, psPath, psFile)
	payload, ok := asMap(val)
	if err != nil || !ok {
		return FileIdentity{}, firstErr(err, pfErr("local_engine_json_unreadable"))
	}
	bases := []string{strAt(declaration, "working_directory"), filepath.Dir(psPath)}
	if dd := strAt(declaration, "data_dir"); dd != "" {
		bases = append(bases, dd)
	}
	assetPath, ctxPtr, _, _, err := inspectRuntimePayload(payload, bases, true, strAt(eng, "family") == "strata")
	if err != nil {
		if pe, ok := errors.AsType[*PreparationError](err); ok {
			return FileIdentity{}, pfErr(pe.Reason)
		}
		return FileIdentity{}, err
	}
	expectedModel, ok := safeResolveStrict(strAt(mapAt(cfg, "model"), "local_path"))
	if !ok {
		return FileIdentity{}, pfErr("local_engine_model_unreadable")
	}
	if assetPath == "" {
		if parent := filepath.Dir(psPath); fileio.IsRegularFile(filepath.Join(parent, "tokenizer_config.json")) || fileio.IsRegularFile(filepath.Join(parent, "chat_template.jinja")) {
			assetPath, _ = safeResolveStrict(parent)
		}
	}
	if assetPath == "" || assetPath != expectedModel {
		return FileIdentity{}, pfErr("local_engine_model_argument_mismatch")
	}
	effectiveCtx := int64(UpstreamDefaultContext)
	if ctxPtr != nil {
		effectiveCtx = *ctxPtr
	}
	if csRaw, exists := mapAt(cfg, "conditions")["context_size"]; exists {
		if cs, ok := asInt64(csRaw); !ok || cs != effectiveCtx {
			return FileIdentity{}, pfErr("local_engine_context_argument_mismatch")
		}
	}
	return psFile, nil
}

func verifyModelPath(model map[string]any) error {
	p := strAt(model, "local_path")
	if (model["kind"] == "directory" && !fileio.IsDir(p)) || (model["kind"] != "directory" && !fileio.IsRegularFile(p)) {
		return pfErr("local_engine_model_unreadable")
	}
	return nil
}

func InspectLocalAssets(ctx context.Context, cfg map[string]any) (map[string]any, []FileIdentity, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	eng, model := mapAt(cfg, "engine"), mapAt(cfg, "model")
	runtimeDoc, runtimeFile, err := ReadBoundJSON(ctx, strAt(eng, "installation_path"), strAt(eng, "installation_sha256"))
	if err != nil {
		return nil, nil, nil, err
	}
	runtimeFiles, err := VerifyInstallation(ctx, runtimeDoc)
	if err != nil {
		return nil, nil, nil, err
	}
	decl := mapAt(runtimeDoc, "installation")
	if decl["family"] != eng["family"] {
		return nil, nil, nil, pfErr("local_engine_family_mismatch")
	}
	if customEnv, exists := eng["environment"]; exists && !evidence.ValuesEqual(customEnv, decl["environment"]) {
		return nil, nil, nil, pfErr("local_engine_environment_mismatch")
	}
	var extraFiles []FileIdentity
	if isStrataFamily(strAt(eng, "family")) {
		psFile, err := verifyPolystrataConfig(ctx, cfg, decl)
		if err != nil {
			return nil, nil, nil, err
		}
		extraFiles = append(extraFiles, psFile)
	}
	if err := verifyModelPath(model); err != nil {
		return nil, nil, nil, err
	}
	templateFile, err := HashFile(ctx, strAt(model, "template_path"), strAt(model, "template_sha256"))
	if err != nil {
		return nil, nil, nil, err
	}
	return runtimeDoc, runtimeFiles, append([]FileIdentity{runtimeFile, templateFile}, extraFiles...), nil
}

func localAssetCacheKey(cfg map[string]any) (string, bool) {
	eng, model, cond := mapAt(cfg, "engine"), mapAt(cfg, "model"), mapAt(cfg, "conditions")
	if isStrataFamily(strAt(eng, "family")) {
		return "", false
	}
	parts := []string{
		strAt(eng, "family"), strAt(eng, "installation_path"), strAt(eng, "installation_sha256"),
		strAt(eng, "polystrata_config_path"), strAt(eng, "polystrata_config_sha256"),
		strAt(model, "local_path"), strAt(model, "kind"), strAt(model, "template_path"), strAt(model, "template_sha256"),
	}
	if rawCtx, exists := cond["context_size"]; exists {
		n, ok := asInt64(rawCtx)
		if !ok {
			return "", false
		}
		parts = append(parts, "ctx="+strconv.FormatInt(n, 10))
	}
	if rawEnv, exists := eng["environment"]; exists {
		envMap, ok := asStringMap(rawEnv)
		if !ok {
			return "", false
		}
		parts = append(parts, "env")
		for _, k := range sortedKeys(envMap) {
			parts = append(parts, k+"="+envMap[k])
		}
	}
	return strings.Join(parts, "\x00"), true
}

func InspectLocalAssetsCached(ctx context.Context, cfg map[string]any) (map[string]any, []FileIdentity, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	eng, model := mapAt(cfg, "engine"), mapAt(cfg, "model")
	key, cacheable := localAssetCacheKey(cfg)
	if cacheable {
		localAssetCacheMu.Lock()
		cached, ok := localAssetCache[key]
		localAssetCacheMu.Unlock()
		if ok && len(cached.stamps) > 0 && !slices.ContainsFunc(cached.stamps, func(st fileHashCacheKey) bool { cur, ok := statFileKey(st.resolved); return !ok || cur != st }) {
			if _, _, pErr := CheckFamilyPlatform(strAt(eng, "family")); pErr == nil && verifyModelPath(model) == nil {
				return deepCopyMap(cached.runtime), slices.Clone(cached.runtimeFiles), slices.Clone(cached.assetFiles), nil
			}
		}
	}
	runtimeDoc, runtimeFiles, assetFiles, err := InspectLocalAssets(ctx, cfg)
	if err != nil || !cacheable {
		return runtimeDoc, runtimeFiles, assetFiles, err
	}
	allIDs := append(slices.Clone(runtimeFiles), assetFiles...)
	if slices.ContainsFunc(allIDs, func(id FileIdentity) bool { return !id.Unchanged() }) {
		return runtimeDoc, runtimeFiles, assetFiles, nil
	}
	stamps, seen := make([]fileHashCacheKey, 0, len(allIDs)*2), map[string]bool{}
	for _, item := range allIDs {
		for _, p := range []string{item.Path, filepath.Dir(item.Path)} {
			if !seen[p] {
				seen[p] = true
				if st, ok := statFileKey(p); !ok || st.inode == 0 {
					return runtimeDoc, runtimeFiles, assetFiles, nil
				} else {
					stamps = append(stamps, st)
				}
			}
		}
	}
	if len(stamps) > 0 {
		localAssetCacheMu.Lock()
		if _, exists := localAssetCache[key]; !exists {
			localAssetCacheOrder = append(localAssetCacheOrder, key)
		}
		localAssetCache[key] = cachedLocalAssets{deepCopyMap(runtimeDoc), slices.Clone(runtimeFiles), slices.Clone(assetFiles), stamps}
		for len(localAssetCacheOrder) > localAssetCacheLimit {
			delete(localAssetCache, localAssetCacheOrder[0])
			localAssetCacheOrder = localAssetCacheOrder[1:]
		}
		localAssetCacheMu.Unlock()
	}
	return runtimeDoc, runtimeFiles, assetFiles, nil
}

func IsSafeCompanionFilename(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && name != "." && name != ".." &&
		!strings.HasPrefix(name, ".") && !strings.ContainsAny(name, `/\:`+"\x00")
}

func resolveCompanionFilePath(rawPath string) (string, bool) {
	if !fileio.IsRegularFile(rawPath) {
		return "", false
	}
	if r, ok := safeResolveStrict(rawPath); ok && r != "" {
		rawPath = r
	}
	if abs, err := filepath.Abs(rawPath); err == nil {
		return abs, true
	}
	return rawPath, true
}

func ResolveModelCompanions(modelPath string) ResolvedModelCompanions {
	cleaned := strings.TrimSpace(modelPath)
	var doc struct {
		Path       string                 `json:"path"`
		Companions []ModelCompanionRecord `json:"companions"`
	}
	if cleaned == "" || !readSiblingSourceJSON(cleaned, true, &doc) || len(doc.Companions) == 0 {
		return ResolvedModelCompanions{}
	}
	dir, modelBase := filepath.Dir(cleaned), filepath.Base(cleaned)
	if p := strings.TrimSpace(strings.ReplaceAll(doc.Path, `\`, "/")); p != "" && !strings.EqualFold(path.Base(p), modelBase) {
		return ResolvedModelCompanions{}
	}
	pm := companionShardFilenameRE.FindStringSubmatch(modelBase)
	out := ResolvedModelCompanions{Declared: slices.Clone(doc.Companions)}
	for _, comp := range doc.Companions {
		role, rel := strings.ToLower(strings.TrimSpace(comp.Role)), strings.TrimSpace(comp.Path)
		cand := filepath.Join(dir, rel)
		resolved, ok := "", false
		if IsSafeCompanionFilename(rel) {
			resolved, ok = resolveCompanionFilePath(cand)
		}
		if !ok {
			if role != "" && !slices.Contains(out.MissingRoles, role) {
				out.MissingRoles = append(out.MissingRoles, role)
			}
			out.MissingPaths = append(out.MissingPaths, rel)
			continue
		}
		out.RawPaths, out.PresentPaths = append(out.RawPaths, cand), append(out.PresentPaths, resolved)
		cm := companionShardFilenameRE.FindStringSubmatch(rel)
		if role == "ple" && !(pm != nil && cm != nil && strings.EqualFold(pm[1], cm[1]) && pm[3] == cm[3]) {
			out.PLEPaths = append(out.PLEPaths, resolved)
		} else if role == "mmproj" {
			out.MMProjPaths = append(out.MMProjPaths, resolved)
		}
	}
	return out
}

func (r ResolvedModelCompanions) HasMissingPLE() bool    { return slices.Contains(r.MissingRoles, "ple") }
func (r ResolvedModelCompanions) HasMissingMMProj() bool { return slices.Contains(r.MissingRoles, "mmproj") }
