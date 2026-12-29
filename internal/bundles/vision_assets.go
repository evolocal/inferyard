package bundles

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type BundleAsset struct {
	AssetID string
	File    string
	MIME    string
	Bytes   int64
	Width   int64
	Height  int64
	SHA256  string
}

var (
	assetSHA256Re    = regexp.MustCompile(`^[a-f0-9]{64}$`)
	validAssetMIMEs  = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true}
	validVisionDiffs = map[string]bool{"L1": true, "L2": true, "L3": true}
)

func parseBundleAssets(doc map[string]any) (map[string]BundleAsset, error) {
	rawAssets, exists := doc["assets"]
	if !exists || rawAssets == nil {
		return nil, nil
	}
	items, ok := asSlice(rawAssets)
	if !ok {
		return nil, &ContractError{Field: "bundle.assets", Reason: "invalid type or non-finite number"}
	}
	out := make(map[string]BundleAsset, len(items))
	for i, raw := range items {
		prefix := fmt.Sprintf("bundle.assets[%d]", i)
		am, ok := raw.(map[string]any)
		if !ok {
			return nil, &ContractError{Field: prefix, Reason: "invalid type or non-finite number"}
		}
		aid, _ := am["asset_id"].(string)
		if !validNameRe.MatchString(aid) {
			return nil, &ContractError{Field: prefix + ".asset_id", Reason: "invalid format"}
		}
		if _, dup := out[aid]; dup {
			return nil, &ContractError{Field: "bundle.assets", Reason: "duplicate asset_id"}
		}
		fileRel, _ := am["file"].(string)
		cleanRel, err := safeRelPath(fileRel)
		if err != nil {
			return nil, &ContractError{Field: prefix + ".file", Reason: "invalid relative asset path"}
		}
		mime, _ := am["mime"].(string)
		if !validAssetMIMEs[mime] {
			return nil, &ContractError{Field: prefix + ".mime", Reason: "unsupported enum value"}
		}
		size, okB := asInt64(am["bytes"])
		width, okW := asInt64(am["width"])
		height, okH := asInt64(am["height"])
		if !okB || size <= 0 || !okW || width <= 0 || !okH || height <= 0 {
			return nil, &ContractError{Field: prefix, Reason: "asset dimensions and bytes must be positive integers"}
		}
		sha, _ := am["sha256"].(string)
		if !assetSHA256Re.MatchString(sha) {
			return nil, &ContractError{Field: prefix + ".sha256", Reason: "invalid format"}
		}
		out[aid] = BundleAsset{
			AssetID: aid,
			File:    cleanRel,
			MIME:    mime,
			Bytes:   size,
			Width:   width,
			Height:  height,
			SHA256:  sha,
		}
	}
	return out, nil
}

func validateVisionCase(path string, cm map[string]any, rules map[string]any, assets map[string]BundleAsset) error {
	diff, _ := cm["difficulty"].(string)
	if !validVisionDiffs[diff] {
		return &ContractError{Field: path + ".difficulty", Reason: "unsupported enum value"}
	}
	atts, ok := asSlice(cm["attachments"])
	if !ok || len(atts) == 0 {
		return &ContractError{Field: path + ".attachments", Reason: "too few items"}
	}
	for i, rawAtt := range atts {
		am, ok := rawAtt.(map[string]any)
		if !ok {
			return &ContractError{Field: fmt.Sprintf("%s.attachments[%d]", path, i), Reason: "invalid type or non-finite number"}
		}
		aid, _ := am["asset_id"].(string)
		if aid == "" {
			return &ContractError{Field: fmt.Sprintf("%s.attachments[%d].asset_id", path, i), Reason: "required field missing"}
		}
		if _, exists := assets[aid]; !exists {
			return &ContractError{Field: fmt.Sprintf("%s.attachments[%d].asset_id", path, i), Reason: "unknown asset_id"}
		}
	}
	st, _ := cm["scoring_type"].(string)
	switch st {
	case "qa":
		return nil
	case "instruction":
		return validateInstructionCase(path, rules)
	case "extraction":
		return validateExtractionCase(path, rules)
	case "math":
		return validateMathCase(rules)
	case "classification":
		return validateClassificationCase(rules)
	case "structured":
		return validateStructuredCase(rules)
	default:
		return &ContractError{Field: path + ".scoring_type", Reason: "unsupported enum value"}
	}
}

func LoadBundleAsset(doc map[string]any, bundleDir, assetID string) (BundleAsset, []byte, error) {
	assets, err := parseBundleAssets(doc)
	if err != nil {
		return BundleAsset{}, nil, err
	}
	asset, ok := assets[assetID]
	if !ok {
		return BundleAsset{}, nil, &ContractError{Field: "bundle.assets", Reason: fmt.Sprintf("unknown asset_id %q", assetID)}
	}
	raw, err := readBundleAssetBytes(bundleDir, asset.File)
	if err != nil {
		return BundleAsset{}, nil, err
	}
	if int64(len(raw)) != asset.Bytes {
		return BundleAsset{}, nil, &ContractError{Field: "bundle.assets." + asset.AssetID, Reason: "asset byte length mismatch"}
	}
	if sha256Hex(raw) != asset.SHA256 {
		return BundleAsset{}, nil, &ContractError{Field: "bundle.assets." + asset.AssetID, Reason: "asset sha256 mismatch"}
	}
	return asset, raw, nil
}

func VerifyBundleAssets(doc map[string]any, source string) error {
	assets, err := parseBundleAssets(doc)
	if err != nil || len(assets) == 0 {
		return err
	}
	bundleDir := ""
	if source != "" && filepath.IsAbs(source) {
		if info, statErr := os.Stat(source); statErr == nil && info.Mode().IsRegular() {
			bundleDir = filepath.Dir(source)
		}
	}
	for aid := range assets {
		if _, _, err := LoadBundleAsset(doc, bundleDir, aid); err != nil {
			return err
		}
	}
	return nil
}

func readBundleAssetBytes(bundleDir, relFile string) ([]byte, error) {
	cleanRel, err := safeRelPath(relFile)
	if err != nil {
		return nil, &ContractError{Field: "bundle.assets", Reason: "invalid relative asset path"}
	}
	if dir := strings.TrimSpace(bundleDir); dir != "" {
		diskPath := filepath.Join(dir, filepath.FromSlash(cleanRel))
		if raw, readErr := os.ReadFile(diskPath); readErr == nil {
			return raw, nil
		}
	}
	raw, err := readEmbeddedResource("bundles/" + cleanRel)
	if err != nil {
		return nil, &ContractError{Field: "bundle.assets", Reason: fmt.Sprintf("missing bundle asset %q", cleanRel)}
	}
	return raw, nil
}
