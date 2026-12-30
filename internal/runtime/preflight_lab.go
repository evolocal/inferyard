package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
)

const labMaxDirectoryBytes = 16 * 1024 * 1024

var (
	labNInferMagic  = []byte("NINFER\x00")
	labRequiredKeys = []string{"components", "objects", "bindings", "uses", "files"}
	labAllowedKeys  = map[string]bool{"components": true, "objects": true, "bindings": true, "uses": true, "files": true, "metadata": true, "provenance": true}
	labRoleOrder    = map[string]int{"model": 0, "engine": 1, "template": 2, "component_ledger": 3, "library": 4}
)

func inspectLabAsset(ctx context.Context, cfg M) (M, error) {
	model := asMap(cfg["model"])
	localPath := asString(model["local_path"])
	if asString(model["kind"]) == "gguf" {
		md, err := config.ReadGGUFMetadataContext(ctx, localPath, "split.count")
		if err != nil {
			return nil, pick(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded), err, preflightErr("lab_asset_invalid"))
		}
		if rawSplit, exists := md["split.count"]; exists {
			if v, ok := strictInt64(rawSplit); !ok || v != 1 {
				return nil, preflightErr("lab_split_model_unsupported")
			}
		}
		return M{"kind": "gguf", "source": "GGUF:metadata", "metadata": md}, nil
	}
	f, err := os.Open(localPath)
	if err != nil {
		return nil, preflightErr("lab_asset_invalid")
	}
	defer closeReadOnlyFile(f, localPath)
	header := make([]byte, 32)
	_, hErr := io.ReadFull(f, header)
	dirLen := binary.LittleEndian.Uint64(header[8:16])
	switch {
	case hErr != nil || !bytes.Equal(header[:7], labNInferMagic) || (header[7] != 3 && header[7] != 4):
		return nil, preflightErr("lab_native_container_header_invalid")
	case dirLen == 0 || dirLen > labMaxDirectoryBytes:
		return nil, preflightErr("lab_native_directory_bounds")
	}
	dirRaw := make([]byte, dirLen)
	_, dErr := io.ReadFull(f, dirRaw)
	info, sErr := f.Stat()
	if dErr != nil || sErr != nil {
		return nil, preflightErr("lab_asset_invalid")
	}
	var parsed any
	if header[7] == 4 {
		dir, ok := platforms.DecodeNinferV4Directory(dirRaw, filepath.Base(localPath))
		if !ok {
			return nil, preflightErr("lab_asset_invalid")
		}
		parsed = dir
	} else {
		if !utf8.Valid(dirRaw) {
			return nil, preflightErr("lab_asset_invalid")
		}
		var pErr error
		parsed, pErr = canonicaljson.ParseStrict(dirRaw)
		if pErr != nil {
			return nil, preflightErr("lab_asset_invalid")
		}
	}
	dir, artifactID := asMap(parsed), hex.EncodeToString(header[16:32])
	components := asMap(dir["components"])
	files, fOK := dir["files"].([]any)
	_, hasText := components["text"]
	switch {
	case dir == nil || slices.ContainsFunc(labRequiredKeys, func(req string) bool { _, ok := dir[req]; return !ok }) || slices.ContainsFunc(slices.Collect(maps.Keys(dir)), func(k string) bool { return !labAllowedKeys[k] }):
		return nil, preflightErr("lab_native_directory_invalid")
	case components == nil || !hasText || slices.ContainsFunc(slices.Collect(maps.Values(components)), func(v any) bool { return asMap(asMap(v)["config"]) == nil }):
		return nil, preflightErr("lab_native_components_invalid")
	case !fOK || len(files) != 1:
		return nil, preflightErr("lab_split_model_unsupported")
	}
	entry := asMap(files[0])
	pathVal, hasPath := entry["path"]
	payloadBytes, payloadOK := strictInt64(entry["payload_bytes"])
	modelBytes, mOK := strictInt64(model["bytes"])
	objects, oOK := dir["objects"].([]any)
	switch {
	case entry == nil || len(entry) != 2 || !hasPath || pathVal != nil || !payloadOK || payloadBytes <= 0:
		return nil, preflightErr("lab_native_directory_invalid")
	case info.Size() != ((32+int64(dirLen)+4095)/4096*4096)+payloadBytes || !mOK || info.Size() != modelBytes:
		return nil, preflightErr("lab_native_directory_bounds")
	case !oOK || len(objects) == 0 || len(objects) > 100_000:
		return nil, preflightErr("lab_native_objects_invalid")
	}
	var prevEnd int64
	seen := make(map[string]bool, len(objects))
	for _, rawObj := range objects {
		obj := asMap(rawObj)
		offset, offOK := strictInt64(obj["offset"])
		count, cntOK := strictInt64(obj["bytes"])
		id, idOK := obj["id"].(string)
		if obj == nil || !offOK || !cntOK || count <= 0 || offset < prevEnd || offset > payloadBytes-count || !idOK || id == "" || seen[id] {
			return nil, preflightErr("lab_native_objects_invalid")
		}
		prevEnd, seen[id] = offset+count, true
	}
	if _, uOK := dir["uses"].([]any); asMap(dir["bindings"]) == nil || !uOK {
		return nil, preflightErr("lab_native_directory_invalid")
	}
	ledgerPath := asString(model["component_ledger_path"])
	lf, lErr := os.Open(ledgerPath)
	if ledgerPath == "" || lErr != nil {
		return nil, preflightErr("lab_asset_invalid")
	}
	defer closeReadOnlyFile(lf, ledgerPath)
	lRaw, lErr := io.ReadAll(io.LimitReader(lf, labMaxDirectoryBytes+1))
	if lErr != nil || !utf8.Valid(lRaw) {
		return nil, preflightErr("lab_asset_invalid")
	}
	if len(lRaw) > labMaxDirectoryBytes {
		return nil, preflightErr("lab_component_ledger_invalid")
	}
	lParsed, e1 := canonicaljson.ParseStrict(lRaw)
	compBytes, e2 := canonicaljson.MarshalCompact(components)
	ledger := asMap(lParsed)
	switch {
	case e1 != nil || e2 != nil:
		return nil, preflightErr("lab_asset_invalid")
	case ledger == nil || !evidence.ValuesEqual(ledger, M{"artifact_id": artifactID, "model_sha256": asString(model["sha256"]), "components_sha256": evidence.SHA256Bytes(compBytes)}):
		return nil, preflightErr("lab_component_ledger_mismatch")
	}
	source := "NINFER:v3:single_file"
	if header[7] == 4 {
		source = "NINFER:v4:single_file"
	}
	return M{"kind": "ninfer", "version": int64(header[7]), "artifact_id": artifactID, "components": slices.Sorted(maps.Keys(components)), "component_ledger": ledger, "source": source}, nil
}

func bindLabFiles(ctx context.Context, cfg M) (modelID, engineID config.FileIdentity, identities []config.FileIdentity, libHashes M, err error) {
	entries := asMapSlice(asMap(cfg["engine"])["asset_manifest"])
	if len(entries) == 0 {
		return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
	}
	type boundFile struct {
		role string
		id   config.FileIdentity
	}
	bound, manifestLibs := make([]boundFile, 0, len(entries)), M{}
	for _, row := range entries {
		role, pathStr, sha := asString(row["role"]), asString(row["path"]), asString(row["sha256"])
		wantBytes, bytesOK := strictInt64(row["bytes"])
		if _, roleOK := labRoleOrder[role]; !roleOK || pathStr == "" || !store.IsValidHexSHA256(sha) || !bytesOK || wantBytes <= 0 {
			return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
		}
		fid, hErr := config.HashFileCached(ctx, pathStr, sha)
		switch {
		case hErr != nil:
			return modelID, engineID, nil, nil, hErr
		case fid.Size != wantBytes:
			return modelID, engineID, nil, nil, preflightErr("identity_file_changed")
		}
		bound = append(bound, boundFile{role, fid})
		switch {
		case role == "model" && modelID.Path == "":
			modelID = fid
		case role == "engine" && engineID.Path == "":
			engineID = fid
		case role == "model" || role == "engine":
			return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
		case role == "library":
			manifestLibs[filepath.Base(pathStr)] = sha
		}
	}
	if modelID.Path == "" || engineID.Path == "" {
		return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
	}
	slices.SortStableFunc(bound, func(a, b boundFile) int { return cmp.Compare(labRoleOrder[a.role], labRoleOrder[b.role]) })
	if libHashes, err = parseLibraryManifest(cfg); err != nil {
		return modelID, engineID, nil, nil, err
	}
	if !evidence.ValuesEqual(libHashes, manifestLibs) {
		return modelID, engineID, nil, nil, preflightErr("lab_library_manifest_mismatch")
	}
	if _, err = inspectLabAsset(ctx, cfg); err != nil {
		return modelID, engineID, nil, nil, err
	}
	identities = make([]config.FileIdentity, len(bound))
	for i, b := range bound {
		if !b.id.Unchanged() {
			return modelID, engineID, nil, nil, preflightErr("identity_file_changed")
		}
		identities[i] = b.id
	}
	return modelID, engineID, identities, libHashes, nil
}

func verifyLabProcess(cfg M, modelID, engineID config.FileIdentity, origin, address string, port int, opts PreflightOptions) (M, error) {
	eng := asMap(cfg["engine"])
	workDir := asString(eng["working_directory"])
	vp, err := verifyLiveServiceProcess(cfg, modelID, engineID, address, port, opts, func(_ int, snap platforms.LiveProcessSnapshot, args []string) error {
		if args == nil {
			return pick(!snap.SameUser, preflightErr("lab_windows_account_mismatch"), error(nil))
		}
		if workDir != "" && snap.CWD != "" && !strings.EqualFold(strings.ReplaceAll(workDir, "/", "\\"), strings.ReplaceAll(snap.CWD, "/", "\\")) {
			li, lErr := os.Stat(workDir)
			ri, rErr := os.Stat(snap.CWD)
			if lErr != nil || rErr != nil || !os.SameFile(li, ri) {
				return preflightErr("lab_windows_hash_mismatch")
			}
		}
		workDir = cmp.Or(workDir, snap.CWD)
		var models []string
		if det, ok := engine.DetectionOf(asString(eng["adapter"])); ok && det.AllowsPositionalModel && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			models = append(models, args[0])
		}
		for i := 0; i < len(args); i++ {
			if (args[i] == "-m" || args[i] == "--model") && i+1 < len(args) {
				models, i = append(models, args[i+1]), i+1
			} else if v, ok := strings.CutPrefix(args[i], "--model="); ok {
				models = append(models, v)
			} else if v, ok := strings.CutPrefix(args[i], "-m="); ok {
				models = append(models, v)
			}
		}
		if len(models) != 1 {
			return preflightErr("service_model_mapping_unverified")
		}
		candID, err := statFile(pick(!filepath.IsAbs(models[0]) && workDir != "", evidence.JoinRaw(workDir, models[0]), models[0]))
		switch {
		case err != nil:
			return preflightErr("lab_windows_identity_incomplete")
		case candID.Device != modelID.Device || candID.Inode != modelID.Inode || !modelID.Unchanged():
			return preflightErr("service_model_argument_mismatch")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := M{
		"pid": vp.pid64, "start_ticks": vp.expectedTicks, "creation_filetime": vp.expectedTicks,
		"origin": origin, "executable_path": engineID.Path, "executable_sha256": engineID.SHA256,
		"binary": "verified", "model_mapping": "not_observed", "model_binding": "verified_startup_native_file_identity",
		"endpoint": "verified", "startup_args": vp.sanitized, "engine_environment": "verified_cuda_device_cache_overrides",
		"argv_sha256": engines.CanonicalArgvSHA256(append([]string{engineID.Path}, toStringSlice(eng["startup_args"])...)),
		"cwd_sha256":  engines.CanonicalPathSHA256(workDir),
	}
	attachPlatformProcessFields(out, "Windows", address, port, vp.pid, vp.rawListenerID)
	return out, nil
}
