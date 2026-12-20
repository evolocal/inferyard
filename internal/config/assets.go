package config

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func readVerifiedJSON(ctx context.Context, targetPath string, id FileIdentity) ([]byte, any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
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
	psSHA := stringVal(eng["polystrata_config_sha256"])

	psFile, err := HashFile(ctx, psPath, psSHA)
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
	var (
		assetPath string
		ctxPtr    *int64
	)
	if stringVal(eng["family"]) == "strata" {
		assetPath, ctxPtr, _, _, err = InspectStrataPayload(payload, bases, true)
	} else {
		assetPath, ctxPtr, _, _, err = InspectPolystrataPayload(payload, bases, true)
	}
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
		tc, err1 := os.Stat(filepath.Join(parent, "tokenizer_config.json"))
		ct, err2 := os.Stat(filepath.Join(parent, "chat_template.jinja"))
		if (err1 == nil && tc.Mode().IsRegular()) || (err2 == nil && ct.Mode().IsRegular()) {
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

func verifyModelPath(model map[string]any) error {
	p := stringVal(model["local_path"])
	info, err := os.Stat(p)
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
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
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
	files := append([]FileIdentity{runtimeFile, templateFile}, extraFiles...)
	return runtimeDoc, runtimeFiles, files, nil
}
