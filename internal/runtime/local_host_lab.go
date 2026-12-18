package runtime

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const (
	labMaxDirectoryBytes = 16 * 1024 * 1024
	labMaxNativeObjects  = 100_000
)

var (
	labNInferMagic  = []byte("NINFER\x00\x03")
	labRequiredKeys = []string{"components", "objects", "bindings", "uses", "files"}
	labAllowedKeys  = map[string]bool{
		"components": true, "objects": true, "bindings": true, "uses": true, "files": true,
		"metadata": true, "provenance": true,
	}
	labRoleOrder = map[string]int{
		"model": 0, "engine": 1, "template": 2, "component_ledger": 3, "library": 4,
	}
)

func inspectLabAsset(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	model := asMap(cfg["model"])
	kind := asString(model["kind"])
	localPath := asString(model["local_path"])
	if kind == "gguf" {
		md, err := config.ReadGGUFMetadataContext(ctx, localPath, "split.count")
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
		}
		if rawSplit, exists := md["split.count"]; exists {
			if v, ok := strictInt64(rawSplit); !ok || v != 1 {
				return nil, &evidence.PreflightError{Code: "lab_split_model_unsupported"}
			}
		}
		return map[string]any{"kind": "gguf", "source": "GGUF:metadata", "metadata": md}, nil
	}
	f, err := os.Open(localPath)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	defer f.Close()
	header := make([]byte, 32)
	if _, err := io.ReadFull(f, header); err != nil || !bytes.Equal(header[:8], labNInferMagic) {
		return nil, &evidence.PreflightError{Code: "lab_native_container_header_invalid"}
	}
	dirLen := binary.LittleEndian.Uint64(header[8:16])
	if dirLen == 0 || dirLen > labMaxDirectoryBytes {
		return nil, &evidence.PreflightError{Code: "lab_native_directory_bounds"}
	}
	dirRaw := make([]byte, dirLen)
	if _, err := io.ReadFull(f, dirRaw); err != nil || !utf8.Valid(dirRaw) {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	parsed, err := canonicaljson.ParseStrict(dirRaw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	info, err := f.Stat()
	if err != nil {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	return inspectLabNative(parsed, hex.EncodeToString(header[16:32]), int64(dirLen), info.Size(), model)
}

func inspectLabNative(parsed any, artifactID string, dirLen, fileSize int64, model map[string]any) (map[string]any, error) {
	dir, ok := parsed.(map[string]any)
	if !ok || dir == nil {
		return nil, &evidence.PreflightError{Code: "lab_native_directory_invalid"}
	}
	for _, req := range labRequiredKeys {
		if _, exists := dir[req]; !exists {
			return nil, &evidence.PreflightError{Code: "lab_native_directory_invalid"}
		}
	}
	for k := range dir {
		if !labAllowedKeys[k] {
			return nil, &evidence.PreflightError{Code: "lab_native_directory_invalid"}
		}
	}
	components, ok := dir["components"].(map[string]any)
	if !ok || components == nil {
		return nil, &evidence.PreflightError{Code: "lab_native_components_invalid"}
	}
	if _, hasText := components["text"]; !hasText {
		return nil, &evidence.PreflightError{Code: "lab_native_components_invalid"}
	}
	for _, rawComp := range components {
		comp, cOK := rawComp.(map[string]any)
		if !cOK || comp == nil {
			return nil, &evidence.PreflightError{Code: "lab_native_components_invalid"}
		}
		if cfgVal, cfgOK := comp["config"].(map[string]any); !cfgOK || cfgVal == nil {
			return nil, &evidence.PreflightError{Code: "lab_native_components_invalid"}
		}
	}
	files, ok := dir["files"].([]any)
	if !ok || len(files) != 1 {
		return nil, &evidence.PreflightError{Code: "lab_split_model_unsupported"}
	}
	entry, ok := files[0].(map[string]any)
	if !ok || len(entry) != 2 {
		return nil, &evidence.PreflightError{Code: "lab_native_directory_invalid"}
	}
	pathVal, hasPath := entry["path"]
	payloadBytes, payloadOK := strictInt64(entry["payload_bytes"])
	if !hasPath || pathVal != nil || !payloadOK || payloadBytes <= 0 {
		return nil, &evidence.PreflightError{Code: "lab_native_directory_invalid"}
	}
	expectedSize := ((32 + dirLen + 4095) / 4096 * 4096) + payloadBytes
	modelBytes, modelBytesOK := strictInt64(model["bytes"])
	if fileSize != expectedSize || !modelBytesOK || fileSize != modelBytes {
		return nil, &evidence.PreflightError{Code: "lab_native_directory_bounds"}
	}
	if err := validateLabNativeObjects(dir["objects"], payloadBytes); err != nil {
		return nil, err
	}
	if _, bOK := dir["bindings"].(map[string]any); !bOK {
		return nil, &evidence.PreflightError{Code: "lab_native_directory_invalid"}
	}
	if _, uOK := dir["uses"].([]any); !uOK {
		return nil, &evidence.PreflightError{Code: "lab_native_directory_invalid"}
	}
	ledger, err := verifyLabComponentLedger(asString(model["component_ledger_path"]), artifactID, asString(model["sha256"]), components)
	if err != nil {
		return nil, err
	}
	compNames := make([]string, 0, len(components))
	for name := range components {
		compNames = append(compNames, name)
	}
	sort.Strings(compNames)
	return map[string]any{
		"kind": "ninfer", "version": int64(3), "artifact_id": artifactID,
		"components": compNames, "component_ledger": ledger, "source": "NINFER:v3:single_file",
	}, nil
}

func validateLabNativeObjects(raw any, payloadBytes int64) error {
	objects, ok := raw.([]any)
	if !ok || len(objects) == 0 || len(objects) > labMaxNativeObjects {
		return &evidence.PreflightError{Code: "lab_native_objects_invalid"}
	}
	var prevEnd int64
	seen := make(map[string]bool, len(objects))
	for _, rawObj := range objects {
		obj, oOK := rawObj.(map[string]any)
		if !oOK || obj == nil {
			return &evidence.PreflightError{Code: "lab_native_objects_invalid"}
		}
		offset, offOK := strictInt64(obj["offset"])
		count, cntOK := strictInt64(obj["bytes"])
		id, idOK := obj["id"].(string)
		if !offOK || !cntOK || count <= 0 || offset < prevEnd || offset > payloadBytes-count || !idOK || id == "" || seen[id] {
			return &evidence.PreflightError{Code: "lab_native_objects_invalid"}
		}
		prevEnd = offset + count
		seen[id] = true
	}
	return nil
}

func verifyLabComponentLedger(ledgerPath, artifactID, modelSHA string, components map[string]any) (map[string]any, error) {
	if ledgerPath == "" {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	f, err := os.Open(ledgerPath)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, labMaxDirectoryBytes+1))
	if err != nil || !utf8.Valid(raw) {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	if len(raw) > labMaxDirectoryBytes {
		return nil, &evidence.PreflightError{Code: "lab_component_ledger_invalid"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	ledger, ok := parsed.(map[string]any)
	if !ok || ledger == nil {
		return nil, &evidence.PreflightError{Code: "lab_component_ledger_mismatch"}
	}
	compBytes, err := canonicaljson.MarshalCompact(components)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	expected := map[string]any{
		"artifact_id":       artifactID,
		"model_sha256":      modelSHA,
		"components_sha256": evidence.SHA256Bytes(compBytes),
	}
	if !evidence.ValuesEqual(ledger, expected) {
		return nil, &evidence.PreflightError{Code: "lab_component_ledger_mismatch"}
	}
	return ledger, nil
}

type labBoundFile struct {
	role string
	id   config.FileIdentity
}

func labManifestEntries(raw any) []map[string]any {
	switch list := raw.(type) {
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if m := asMap(item); m != nil {
				out = append(out, m)
			}
		}
		return out
	case []map[string]any:
		return list
	default:
		return nil
	}
}

func bindLabFiles(ctx context.Context, cfg map[string]any) (config.FileIdentity, config.FileIdentity, []config.FileIdentity, map[string]any, error) {
	eng := asMap(cfg["engine"])
	entries := labManifestEntries(eng["asset_manifest"])
	if len(entries) == 0 {
		return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	bound := make([]labBoundFile, 0, len(entries))
	manifestLibs := map[string]any{}
	var modelID, engineID config.FileIdentity
	hasModel, hasEngine := false, false
	for _, row := range entries {
		role := asString(row["role"])
		pathStr := asString(row["path"])
		sha := asString(row["sha256"])
		wantBytes, bytesOK := strictInt64(row["bytes"])
		if _, roleOK := labRoleOrder[role]; !roleOK || pathStr == "" || !isHex64String(sha) || !bytesOK || wantBytes <= 0 {
			return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
		}
		fid, err := config.HashFileCached(ctx, pathStr, sha)
		if err != nil {
			return config.FileIdentity{}, config.FileIdentity{}, nil, nil, err
		}
		if fid.Size != wantBytes {
			return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "identity_file_changed"}
		}
		bound = append(bound, labBoundFile{role: role, id: fid})
		switch role {
		case "model":
			if hasModel {
				return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
			}
			hasModel, modelID = true, fid
		case "engine":
			if hasEngine {
				return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
			}
			hasEngine, engineID = true, fid
		case "library":
			manifestLibs[filepath.Base(pathStr)] = sha
		}
	}
	if !hasModel || !hasEngine {
		return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "lab_asset_invalid"}
	}
	sort.SliceStable(bound, func(i, j int) bool {
		return labRoleOrder[bound[i].role] < labRoleOrder[bound[j].role]
	})
	libHashes, err := parseLibraryManifest(cfg)
	if err != nil {
		return config.FileIdentity{}, config.FileIdentity{}, nil, nil, err
	}
	if !evidence.ValuesEqual(libHashes, manifestLibs) {
		return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "lab_library_manifest_mismatch"}
	}
	if _, err := inspectLabAsset(ctx, cfg); err != nil {
		return config.FileIdentity{}, config.FileIdentity{}, nil, nil, err
	}
	identities := make([]config.FileIdentity, len(bound))
	for i, b := range bound {
		if !b.id.Unchanged() {
			return config.FileIdentity{}, config.FileIdentity{}, nil, nil, &evidence.PreflightError{Code: "identity_file_changed"}
		}
		identities[i] = b.id
	}
	return modelID, engineID, identities, libHashes, nil
}

func verifyLabModelArgument(adapter string, args []string, workingDir string, modelID config.FileIdentity) error {
	var models []string
	if adapter == "ninfer" && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		models = append(models, args[0])
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-m" || arg == "--model" {
			if i+1 < len(args) {
				models = append(models, args[i+1])
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--model=") {
			models = append(models, strings.TrimPrefix(arg, "--model="))
		} else if strings.HasPrefix(arg, "-m=") {
			models = append(models, strings.TrimPrefix(arg, "-m="))
		}
	}
	if len(models) != 1 {
		return &evidence.PreflightError{Code: "service_model_mapping_unverified"}
	}
	candidate := models[0]
	if !filepath.IsAbs(candidate) && workingDir != "" {
		candidate = evidence.JoinRaw(workingDir, candidate)
	}
	candID, err := StatFile(candidate)
	if err != nil {
		return &evidence.PreflightError{Code: "lab_windows_identity_incomplete"}
	}
	if candID.Device != modelID.Device || candID.Inode != modelID.Inode || !modelID.Unchanged() {
		return &evidence.PreflightError{Code: "service_model_argument_mismatch"}
	}
	return nil
}

func sameLabPath(left, right string) bool {
	if strings.EqualFold(strings.ReplaceAll(left, "/", "\\"), strings.ReplaceAll(right, "/", "\\")) {
		return true
	}
	li, lErr := os.Stat(left)
	ri, rErr := os.Stat(right)
	return lErr == nil && rErr == nil && os.SameFile(li, ri)
}

func verifyLabProcess(
	cfg map[string]any,
	modelID, engineID config.FileIdentity,
	origin, address string,
	port int,
	opts PreflightOptions,
) (map[string]any, error) {
	ep := asMap(cfg["endpoint"])
	eng := asMap(cfg["engine"])
	pid64, _ := strictInt64(ep["server_pid"])
	expectedTicks, _ := strictInt64(ep["process_start_ticks"])
	pid := int(pid64)

	ticksFn := opts.ProcessStartTicks
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	inspectFn := opts.InspectLiveProcess
	if inspectFn == nil {
		inspectFn = platforms.InspectLiveProcess
	}
	listenerFn := opts.VerifyListener
	if listenerFn == nil {
		listenerFn = platforms.VerifyTCPListenerOwner
	}

	curTicks, err := mapProcessStartTicks(ticksFn, pid)
	if err != nil {
		return nil, err
	}
	if curTicks != expectedTicks {
		return nil, &evidence.PreflightError{Code: "service_process_identity_changed"}
	}
	snap, err := inspectFn(pid)
	if err != nil {
		return nil, mapLiveIdentityErr(err)
	}
	if !snap.SameUser {
		return nil, &evidence.PreflightError{Code: "lab_windows_account_mismatch"}
	}
	if !executableMatchesIdentity(snap.Executable, engineID) {
		return nil, &evidence.PreflightError{Code: "service_binary_mismatch"}
	}
	if len(snap.Argv) == 0 {
		return nil, &evidence.PreflightError{Code: "service_identity_unreadable"}
	}
	args := snap.Argv[1:]
	sanitized := engines.SanitizedStartupArguments(args)
	if !slices.Equal(sanitized, toStringSlice(eng["startup_args"])) {
		return nil, &evidence.PreflightError{Code: "service_startup_arguments_mismatch"}
	}
	workDir := asString(eng["working_directory"])
	if workDir != "" && snap.CWD != "" && !sameLabPath(workDir, snap.CWD) {
		return nil, &evidence.PreflightError{Code: "lab_windows_hash_mismatch"}
	}
	if workDir == "" {
		workDir = snap.CWD
	}
	if err := verifyLabModelArgument(asString(eng["adapter"]), args, workDir, modelID); err != nil {
		return nil, err
	}
	ownerPID, rawListenerID, lErr := listenerFn(address, port, pid, false)
	if lErr != nil {
		var pe *evidence.PreflightError
		if errors.As(lErr, &pe) && pe.Code == "local_engine_listener_mismatch" {
			return nil, &evidence.PreflightError{Code: "endpoint_pid_mismatch"}
		}
		if errors.As(lErr, &pe) && pe.Code == "service_process_identity_changed" {
			return nil, lErr
		}
		return nil, &evidence.PreflightError{Code: "listener_identity_unavailable", Message: lErr.Error()}
	}
	if ownerPID != pid {
		return nil, &evidence.PreflightError{Code: "endpoint_pid_mismatch"}
	}
	afterTicks, err := mapProcessStartTicks(ticksFn, pid)
	if err != nil {
		return nil, err
	}
	if afterTicks != expectedTicks {
		return nil, &evidence.PreflightError{Code: "service_process_identity_changed"}
	}
	if !engineID.Unchanged() || !modelID.Unchanged() {
		return nil, &evidence.PreflightError{Code: "identity_file_changed"}
	}
	out := map[string]any{
		"pid":                pid64,
		"start_ticks":        expectedTicks,
		"creation_filetime":  expectedTicks,
		"origin":             origin,
		"executable_path":    engineID.Path,
		"executable_sha256":  engineID.SHA256,
		"binary":             "verified",
		"model_mapping":      "not_observed",
		"model_binding":      "verified_startup_native_file_identity",
		"endpoint":           "verified",
		"startup_args":       sanitized,
		"engine_environment": "verified_cuda_device_cache_overrides",
		"argv_sha256":        engines.CanonicalArgvSHA256(append([]string{engineID.Path}, toStringSlice(eng["startup_args"])...)),
		"cwd_sha256":         engines.CanonicalPathSHA256(workDir),
	}
	attachPlatformProcessFields(out, "Windows", address, port, pid, rawListenerID)
	return out, nil
}
