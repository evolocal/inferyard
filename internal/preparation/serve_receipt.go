package preparation

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/provisioning"
)

var (
	sha256HexRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	receiptProfiles = map[string]string{
		engines.Release + "-win-cpu-x64": "cpu", engines.Release + "-win-cuda-12.4-x64": "cuda",
	}
	receiptRequiredKeys = []string{
		"kind", "schema_version", "profile", "profile_sha256", "platform", "architecture",
		"mode", "engine_release", "archives", "engine_binary", "runtime_library_manifest",
		"engine_sha256", "libraries", "version", "model_requests_sent", "ready_to_run",
	}
	receiptCopyKeys = []string{
		"profile", "platform", "architecture", "mode", "engine_release", "archives",
		"engine_binary", "runtime_library_manifest", "libraries",
	}
)

type validatedReceiptProfile struct {
	raw          map[string]any
	mode         string
	engineBinary string
	manifestRel  string
	libraries    map[string]string
	librariesAny map[string]any
	outputSizes  map[string]int64
}

func loadEmbeddedReceiptProfile(name string) (*validatedReceiptProfile, string, error) {
	mode, ok := receiptProfiles[name]
	if !ok {
		return nil, "", provisioning.NewPrepError("unsupported_runtime_profile", 2, nil)
	}
	raw, err := fs.ReadFile(embeddeddata.FS(), "community/profile/"+name+".json")
	var prof struct {
		EngineBinary string            `json:"engine_binary"`
		Manifest     string            `json:"runtime_library_manifest"`
		Libraries    map[string]string `json:"libraries"`
		Members      []struct {
			Role, Path string
			Bytes      int64
		} `json:"members"`
	}
	var rawObj map[string]any
	if err != nil || json.Unmarshal(raw, &prof) != nil || json.Unmarshal(raw, &rawObj) != nil {
		return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	parent, outSizes, libsAny := path.Dir(prof.EngineBinary), make(map[string]int64, len(prof.Members)), make(map[string]any, len(prof.Libraries))
	for _, m := range prof.Members {
		outSizes[m.Role+"/"+m.Path] = m.Bytes
		if m.Role == "runtime" && strings.EqualFold(path.Ext(m.Path), ".dll") {
			outSizes[path.Join(parent, path.Base(m.Path))] = m.Bytes
		}
	}
	for k, v := range prof.Libraries {
		libsAny[k] = v
	}
	return &validatedReceiptProfile{
		raw: rawObj, mode: mode, engineBinary: prof.EngineBinary, manifestRel: prof.Manifest,
		libraries: prof.Libraries, librariesAny: libsAny, outputSizes: outSizes,
	}, evidence.SHA256Bytes(raw), nil
}

func insideReceiptFile(root, relative string) (string, error) {
	if _, err := provisioning.SafeArchiveMember(relative, false); err != nil {
		return "", err
	}
	absRoot, err := evidence.AbsolutePreserveLinks(root)
	if err != nil || fileio.IsLinkedPath(absRoot) || !fileio.IsDir(absRoot) {
		return "", provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	cur := absRoot
	for _, part := range strings.Split(relative, "/") {
		if cur = evidence.JoinRaw(cur, part); fileio.IsLinkedPath(cur) {
			return "", provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
		}
	}
	resCur, err1 := evidence.ResolvePathStrict(cur)
	resRoot, err2 := evidence.ResolvePathStrict(absRoot)
	if !fileio.IsRegularFile(cur) || err1 != nil || err2 != nil || !fileio.IsWithinRoot(resCur, resRoot) {
		return "", provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	return cur, nil
}

func verifyReceipt(receiptPath, expectedMode string, strictWalk bool) (*validatedReceiptProfile, string, string, error) {
	absPath, err := evidence.AbsolutePreserveLinks(receiptPath)
	if err != nil || fileio.IsLinkedPath(absPath) || !fileio.IsRegularFile(absPath) {
		return nil, "", "", provisioning.NewPrepError("runtime_receipt_invalid", 2, nil)
	}
	parsed, err := readStrictJSON(absPath, "runtime_receipt_invalid")
	receipt, ok := asMap(parsed)
	if err != nil || !ok || !hasExactKeys(receipt, receiptRequiredKeys) {
		return nil, "", "", provisioning.NewPrepError("runtime_receipt_invalid", 2, nil)
	}
	profile, digest, err := loadEmbeddedReceiptProfile(strVal(receipt["profile"]))
	if err != nil {
		return nil, "", "", err
	}
	expected := map[string]any{
		"kind": "community_runtime_receipt.v1", "schema_version": int64(SchemaVersion),
		"profile_sha256": digest, "model_requests_sent": int64(0), "ready_to_run": false,
		"engine_sha256": profile.libraries["llama-server.exe"],
	}
	for _, k := range receiptCopyKeys {
		expected[k] = profile.raw[k]
	}
	for k, want := range expected {
		if !evidence.ValuesEqual(receipt[k], want) {
			return nil, "", "", provisioning.NewPrepError("runtime_profile_mismatch", 2, nil)
		}
	}
	verMap, okV := asMap(receipt["version"])
	rc, okRC := strictInt(verMap["returncode"])
	_, okOut := verMap["stdout"].(string)
	_, okErr := verMap["stderr"].(string)
	if !okV || !hasExactKeys(verMap, []string{"argv", "returncode", "stdout", "stderr"}) ||
		!evidence.ValuesEqual(verMap["argv"], []any{"--version"}) || !okRC || rc != 0 || !okOut || !okErr {
		return nil, "", "", provisioning.NewPrepError("runtime_receipt_invalid", 2, nil)
	}
	if expectedMode != "" && profile.mode != expectedMode {
		return nil, "", "", provisioning.NewPrepError("runtime_profile_mismatch", 2, nil)
	}
	root, _ := splitRawParentBase(absPath)
	if !fileio.IsLinkedPath(root) {
		if res, rErr := evidence.ResolvePathStrict(root); rErr == nil {
			root = res
		}
	}
	if strictWalk {
		if err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, wErr error) error {
			if wErr == nil && p != root && fileio.IsLinkedPath(p) {
				return provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
			}
			return wErr
		}); err != nil {
			return nil, "", "", err
		}
	}
	manifestReason := "runtime_asset_mismatch"
	if strictWalk {
		manifestReason = "runtime_receipt_invalid"
	}
	manifestPath, err := insideReceiptFile(root, profile.manifestRel)
	if err != nil {
		return nil, "", "", err
	}
	if manifestDoc, err := readStrictJSON(manifestPath, manifestReason); err != nil {
		return nil, "", "", err
	} else if !evidence.ValuesEqual(manifestDoc, profile.librariesAny) {
		return nil, "", "", provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	for rel, wantBytes := range profile.outputSizes {
		if fp, err := insideReceiptFile(root, rel); err != nil {
			return nil, "", "", err
		} else if info, err := os.Stat(fp); err != nil || info.Size() != wantBytes {
			return nil, "", "", provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
		}
	}
	engPath, err := insideReceiptFile(root, profile.engineBinary)
	return profile, engPath, manifestPath, err
}

func resolveReceiptEngine(receiptPath string) (string, string, error) {
	profile, engPath, _, err := verifyReceipt(receiptPath, "", false)
	if err != nil {
		return "", "", err
	}
	if resolvedEng, err := evidence.ResolvePathStrict(engPath); err == nil {
		return resolvedEng, profile.mode, nil
	}
	return "", "", provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
}
