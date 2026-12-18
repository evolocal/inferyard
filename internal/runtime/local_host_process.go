package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func bindNonLocalFiles(ctx context.Context, cfg map[string]any) ([]config.FileIdentity, map[string]any, error) {
	model := asMap(cfg["model"])
	eng := asMap(cfg["engine"])
	modelID, err := StatFile(asString(model["local_path"]))
	if err != nil {
		return nil, nil, err
	}
	engineID, err := config.HashFileCached(ctx, asString(eng["binary_path"]), asString(eng["binary_sha256"]))
	if err != nil {
		return nil, nil, err
	}
	templateID, err := config.HashFileCached(ctx, asString(model["template_path"]), asString(model["template_sha256"]))
	if err != nil {
		return nil, nil, err
	}
	identities := []config.FileIdentity{modelID, engineID, templateID}
	libHashes, extra, err := loadLibraryManifest(cfg, engineID)
	if err != nil {
		return nil, nil, err
	}
	identities = append(identities, extra...)
	return identities, libHashes, nil
}

func parseLibraryManifest(cfg map[string]any) (map[string]any, error) {
	eng := asMap(cfg["engine"])
	manifestRaw := asString(eng["runtime_library_manifest"])
	if manifestRaw == "" {
		return map[string]any{}, nil
	}
	raw, err := os.ReadFile(manifestRaw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "library_manifest_unreadable"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "library_manifest_unreadable"}
	}
	manifestObj, ok := parsed.(map[string]any)
	if !ok || len(manifestObj) == 0 {
		return nil, &evidence.PreflightError{Code: "invalid_library_manifest"}
	}
	// Support both flat engine-sha256.json ({filename: sha256}) and Windows runtime-receipt.json
	// envelope ({..., "libraries": {filename: sha256}}).
	libMap := manifestObj
	if libs := asMap(manifestObj["libraries"]); libs != nil {
		if _, hasBin := manifestObj["engine_binary"]; hasBin {
			libMap = libs
		}
	}
	if len(libMap) == 0 {
		return nil, &evidence.PreflightError{Code: "invalid_library_manifest"}
	}
	for filename, rawDigest := range libMap {
		digest, ok := rawDigest.(string)
		if filename == "" || filepath.Base(filename) != filename || strings.ContainsAny(filename, `/\`) || !isHex64String(digest) || !ok {
			return nil, &evidence.PreflightError{Code: "invalid_library_manifest"}
		}
	}
	return libMap, nil
}

func loadLibraryManifest(cfg map[string]any, engineID config.FileIdentity) (map[string]any, []config.FileIdentity, error) {
	eng := asMap(cfg["engine"])
	libMap, err := parseLibraryManifest(cfg)
	if err != nil || len(libMap) == 0 {
		return libMap, nil, err
	}
	keys := make([]string, 0, len(libMap))
	for k := range libMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	engineDir := filepath.Dir(asString(eng["binary_path"]))
	extra := make([]config.FileIdentity, 0, len(keys))
	for _, filename := range keys {
		digest, _ := libMap[filename].(string)
		libPath := evidence.JoinRaw(engineDir, filename)
		libRes, rErr := evidence.ResolvePath(libPath)
		if rErr == nil && samePathForOS(libRes, engineID.Path) {
			if digest != engineID.SHA256 {
				return nil, nil, &evidence.PreflightError{Code: "identity_hash_mismatch"}
			}
			continue
		}
		libID, sErr := StatFile(libPath)
		if sErr != nil {
			return nil, nil, sErr
		}
		extra = append(extra, libID)
	}
	return libMap, extra, nil
}

func verifyNonLocalProcess(
	cfg map[string]any,
	modelID, engineID config.FileIdentity,
	address string,
	port int,
	system string,
	boundFiles []config.FileIdentity,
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
	envVarFn := opts.ReadProcessEnvVar
	if envVarFn == nil {
		envVarFn = platforms.ReadProcessEnvVar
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
	requireSlotsDebug := asBool(eng["slots_debug"]) || asString(eng["adapter"]) == llamaCppSlotsDebugAdapter
	if requireSlotsDebug {
		val, found, eErr := envVarFn(pid, "LLAMA_SERVER_SLOTS_DEBUG")
		if eErr != nil {
			return nil, mapLiveIdentityErr(eErr)
		}
		if !found || val != "1" {
			return nil, &evidence.PreflightError{Code: "service_slots_debug_environment_mismatch"}
		}
	}
	if err := verifyModelArgument(args, snap.CWD, modelID); err != nil {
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

	modelBinding := "verified_startup_file_inode"
	if system == "Windows" {
		modelBinding = "verified_startup_file_identity"
	}
	out := map[string]any{
		"pid":           pid64,
		"start_ticks":   expectedTicks,
		"binary":        "verified",
		"model_mapping": "not_observed",
		"model_binding": modelBinding,
		"endpoint":      "verified",
		"startup_args":  sanitized,
	}
	attachPlatformProcessFields(out, system, address, port, pid, rawListenerID)
	if requireSlotsDebug {
		out["slots_debug_environment_verified"] = true
	}
	if system == "Darwin" && asString(eng["backend"]) == "metal" {
		metal, mErr := verifyDarwinMetalBinding(cfg, engineID, pid, boundFiles, opts.HasMappedInodeFn)
		if mErr != nil {
			return nil, mErr
		}
		out["gpu_backend"] = metal
	}
	return out, nil
}
