package config

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func readVerifiedJSON(ctx context.Context, targetPath string, id FileIdentity) ([]byte, any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return nil, nil, &evidence.PreflightError{Code: "local_engine_json_unreadable"}
	}
	if evidence.SHA256Bytes(raw) != id.SHA256 {
		return nil, nil, &evidence.PreflightError{Code: "identity_file_changed_during_hash"}
	}
	if !utf8.Valid(raw) {
		return nil, nil, &evidence.PreflightError{Code: "local_engine_json_unreadable"}
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, nil, &evidence.PreflightError{Code: "local_engine_json_unreadable"}
	}
	return raw, val, nil
}

// ReadBoundJSON mirrors platforms/local_engines/assets.py:bound_json.
func ReadBoundJSON(ctx context.Context, targetPath, expectedSHA string) (map[string]any, FileIdentity, error) {
	id, err := HashFile(ctx, targetPath, expectedSHA)
	if err != nil {
		return nil, FileIdentity{}, err
	}
	raw, val, err := readVerifiedJSON(ctx, targetPath, id)
	if err != nil {
		return nil, FileIdentity{}, err
	}
	canon, err := canonicaljson.MarshalCompact(val)
	if err != nil || !bytes.Equal(raw, canon) {
		return nil, FileIdentity{}, &evidence.PreflightError{Code: "local_engine_frozen_json_not_canonical"}
	}
	obj, ok := asMap(val)
	if !ok {
		return nil, FileIdentity{}, &evidence.PreflightError{Code: "local_engine_json_unreadable"}
	}
	return obj, id, nil
}

func verifyPolystrataConfig(ctx context.Context, cfg, declaration map[string]any) (FileIdentity, error) {
	eng, _ := asMap(cfg["engine"])
	psPath := stringVal(eng["polystrata_config_path"])
	psFile, err := HashFile(ctx, psPath, stringVal(eng["polystrata_config_sha256"]))
	if err != nil {
		return FileIdentity{}, err
	}
	_, val, err := readVerifiedJSON(ctx, psPath, psFile)
	if err != nil {
		return FileIdentity{}, err
	}
	payload, ok := asMap(val)
	if !ok {
		return FileIdentity{}, &evidence.PreflightError{Code: "local_engine_json_unreadable"}
	}
	bases := []string{stringVal(declaration["working_directory"]), filepath.Dir(psPath)}
	if dd := stringVal(declaration["data_dir"]); dd != "" {
		bases = append(bases, dd)
	}
	inspect := InspectPolystrataPayload
	if stringVal(eng["family"]) == "strata" {
		inspect = InspectStrataPayload
	}
	assetPath, ctxPtr, _, _, err := inspect(payload, bases, true)
	if err != nil {
		var pe *PreparationError
		if errors.As(err, &pe) {
			return FileIdentity{}, &evidence.PreflightError{Code: pe.Reason}
		}
		return FileIdentity{}, err
	}
	modelCfg, _ := asMap(cfg["model"])
	expectedModel, err := filepath.EvalSymlinks(stringVal(modelCfg["local_path"]))
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "local_engine_model_unreadable"}
	}
	expectedModel = filepath.Clean(expectedModel)
	if assetPath == "" {
		parent := filepath.Dir(psPath)
		if isRegularFile(filepath.Join(parent, "tokenizer_config.json")) || isRegularFile(filepath.Join(parent, "chat_template.jinja")) {
			if res, ok := safeResolveStrict(parent); ok {
				assetPath = res
			}
		}
	}
	if assetPath == "" || assetPath != expectedModel {
		return FileIdentity{}, &evidence.PreflightError{Code: "local_engine_model_argument_mismatch"}
	}
	effectiveCtx := int64(UpstreamDefaultContext)
	if ctxPtr != nil {
		effectiveCtx = *ctxPtr
	}
	if cond, ok := asMap(cfg["conditions"]); ok {
		if csRaw, exists := cond["context_size"]; exists {
			if cs, ok := asInt64(csRaw); !ok || cs != effectiveCtx {
				return FileIdentity{}, &evidence.PreflightError{Code: "local_engine_context_argument_mismatch"}
			}
		}
	}
	return psFile, nil
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func verifyModelPath(model map[string]any) error {
	info, err := os.Stat(stringVal(model["local_path"]))
	if err != nil {
		return &evidence.PreflightError{Code: "local_engine_model_unreadable"}
	}
	if model["kind"] == "directory" {
		if !info.IsDir() {
			return &evidence.PreflightError{Code: "local_engine_model_unreadable"}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return &evidence.PreflightError{Code: "local_engine_model_unreadable"}
	}
	return nil
}

// InspectLocalAssets mirrors platforms/local_engines/assets.py:assets / _inspect.
func InspectLocalAssets(ctx context.Context, cfg map[string]any) (map[string]any, []FileIdentity, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	eng, _ := asMap(cfg["engine"])
	model, _ := asMap(cfg["model"])
	runtimeDoc, runtimeFile, err := ReadBoundJSON(ctx, stringVal(eng["installation_path"]), stringVal(eng["installation_sha256"]))
	if err != nil {
		return nil, nil, nil, err
	}
	runtimeFiles, err := VerifyInstallation(ctx, runtimeDoc)
	if err != nil {
		return nil, nil, nil, err
	}
	declaration, _ := asMap(runtimeDoc["installation"])
	if declaration["family"] != eng["family"] {
		return nil, nil, nil, &evidence.PreflightError{Code: "local_engine_family_mismatch"}
	}
	engEnv := declaration["environment"]
	if customEnv, exists := eng["environment"]; exists {
		engEnv = customEnv
	}
	if !evidence.ValuesEqual(engEnv, declaration["environment"]) {
		return nil, nil, nil, &evidence.PreflightError{Code: "local_engine_environment_mismatch"}
	}
	var extraFiles []FileIdentity
	if isStrataFamily(stringVal(eng["family"])) {
		psFile, err := verifyPolystrataConfig(ctx, cfg, declaration)
		if err != nil {
			return nil, nil, nil, err
		}
		extraFiles = append(extraFiles, psFile)
	}
	if err := verifyModelPath(model); err != nil {
		return nil, nil, nil, err
	}
	templateFile, err := HashFile(ctx, stringVal(model["template_path"]), stringVal(model["template_sha256"]))
	if err != nil {
		return nil, nil, nil, err
	}
	return runtimeDoc, runtimeFiles, append([]FileIdentity{runtimeFile, templateFile}, extraFiles...), nil
}

const localAssetCacheLimit = 8

type localAssetStamp struct {
	path    string
	device  uint64
	inode   uint64
	size    int64
	mtimeNS int64
}

type cachedLocalAssets struct {
	runtime      map[string]any
	runtimeFiles []FileIdentity
	assetFiles   []FileIdentity
	stamps       []localAssetStamp
}

var (
	localAssetCacheMu    sync.Mutex
	localAssetCacheOrder []string
	localAssetCache      = map[string]cachedLocalAssets{}
)

func localAssetCacheKey(cfg map[string]any) (string, bool) {
	eng, _ := asMap(cfg["engine"])
	// Bypass whole-result cache for Strata/PolyStrata so indirect pack dependencies are always re-checked.
	if isStrataFamily(stringVal(eng["family"])) {
		return "", false
	}
	model, _ := asMap(cfg["model"])
	cond, _ := asMap(cfg["conditions"])
	var ctxVal string
	hasCtx := false
	if rawCtx, exists := cond["context_size"]; exists {
		n, ok := asInt64(rawCtx)
		if !isStrictInt(rawCtx) || !ok {
			return "", false
		}
		hasCtx, ctxVal = true, strconv.FormatInt(n, 10)
	}
	hasEnv := false
	var envKeys []string
	var envMap map[string]any
	if rawEnv, exists := eng["environment"]; exists {
		m, ok := asMap(rawEnv)
		if !ok {
			return "", false
		}
		hasEnv, envMap = true, m
		for k, v := range m {
			if _, ok := v.(string); !ok {
				return "", false
			}
			envKeys = append(envKeys, k)
		}
		sort.Strings(envKeys)
	}
	var b strings.Builder
	for _, part := range []string{
		stringVal(eng["family"]), stringVal(eng["installation_path"]), stringVal(eng["installation_sha256"]),
		stringVal(eng["polystrata_config_path"]), stringVal(eng["polystrata_config_sha256"]),
		stringVal(model["local_path"]), stringVal(model["kind"]),
		stringVal(model["template_path"]), stringVal(model["template_sha256"]),
		strconv.FormatBool(hasCtx), ctxVal, strconv.FormatBool(hasEnv),
	} {
		b.WriteString(part)
		b.WriteByte(0)
	}
	for _, k := range envKeys {
		b.WriteString(k + "=" + stringVal(envMap[k]) + "\x00")
	}
	return b.String(), true
}

func statLocalAssetStamp(p string) (localAssetStamp, bool) {
	info, err := os.Stat(p)
	if err != nil {
		return localAssetStamp{}, false
	}
	dev, ino, ok := pathDevIno(p, info)
	if !ok || ino == 0 {
		return localAssetStamp{}, false
	}
	return localAssetStamp{path: p, device: dev, inode: ino, size: info.Size(), mtimeNS: info.ModTime().UnixNano()}, true
}

func buildLocalAssetStamps(ids []FileIdentity) ([]localAssetStamp, bool) {
	stamps := make([]localAssetStamp, 0, len(ids)*2)
	seen := map[string]bool{}
	add := func(p string) bool {
		if seen[p] {
			return true
		}
		seen[p] = true
		st, ok := statLocalAssetStamp(p)
		if !ok {
			return false
		}
		stamps = append(stamps, st)
		return true
	}
	for _, item := range ids {
		if !add(item.Path) || !add(filepath.Dir(item.Path)) {
			return nil, false
		}
	}
	return stamps, len(stamps) > 0
}

func localAssetStampsUnchanged(stamps []localAssetStamp) bool {
	if len(stamps) == 0 {
		return false
	}
	for _, st := range stamps {
		if cur, ok := statLocalAssetStamp(st.path); !ok || cur != st {
			return false
		}
	}
	return true
}

// InspectLocalAssetsCached returns InspectLocalAssets results backed by a bounded, stat-validated cache.
func InspectLocalAssetsCached(ctx context.Context, cfg map[string]any) (map[string]any, []FileIdentity, []FileIdentity, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	eng, _ := asMap(cfg["engine"])
	model, _ := asMap(cfg["model"])
	key, cacheable := localAssetCacheKey(cfg)
	if cacheable {
		localAssetCacheMu.Lock()
		cached, ok := localAssetCache[key]
		localAssetCacheMu.Unlock()
		if ok && localAssetStampsUnchanged(cached.stamps) {
			if _, _, pErr := CheckFamilyPlatform(stringVal(eng["family"])); pErr == nil && verifyModelPath(model) == nil {
				return deepCopyMap(cached.runtime), append([]FileIdentity(nil), cached.runtimeFiles...), append([]FileIdentity(nil), cached.assetFiles...), nil
			}
		}
	}
	runtimeDoc, runtimeFiles, assetFiles, err := InspectLocalAssets(ctx, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	if cacheable {
		allIDs := append(append([]FileIdentity(nil), runtimeFiles...), assetFiles...)
		unchanged := true
		for _, id := range allIDs {
			if !id.Unchanged() {
				unchanged = false
				break
			}
		}
		if unchanged {
			if stamps, ok := buildLocalAssetStamps(allIDs); ok {
				localAssetCacheMu.Lock()
				if _, exists := localAssetCache[key]; !exists {
					localAssetCacheOrder = append(localAssetCacheOrder, key)
				}
				localAssetCache[key] = cachedLocalAssets{
					runtime:      deepCopyMap(runtimeDoc),
					runtimeFiles: append([]FileIdentity(nil), runtimeFiles...),
					assetFiles:   append([]FileIdentity(nil), assetFiles...),
					stamps:       stamps,
				}
				for len(localAssetCacheOrder) > localAssetCacheLimit {
					delete(localAssetCache, localAssetCacheOrder[0])
					localAssetCacheOrder = localAssetCacheOrder[1:]
				}
				localAssetCacheMu.Unlock()
			}
		}
	}
	return runtimeDoc, runtimeFiles, assetFiles, nil
}
