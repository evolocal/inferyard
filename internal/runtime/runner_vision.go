package runtime

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

func resolveVisionBundleDir(cfg M) string {
	rawPath := strings.TrimSpace(asString(asMap(cfg["bundle"])["path"]))
	if rawPath == "" {
		return ""
	}
	info, err := os.Stat(rawPath)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return filepath.Dir(rawPath)
}

func applyVisionAttachments(rawBody, caseDoc, bundle, cfg M, prompt string) (M, error) {
	if caseDoc == nil {
		return rawBody, nil
	}
	atts, ok := caseDoc["attachments"].([]any)
	if !ok || len(atts) == 0 {
		return rawBody, nil
	}
	bundleDir := resolveVisionBundleDir(cfg)
	parts := make([]any, 0, len(atts)+1)
	for _, rawAtt := range atts {
		am, ok := rawAtt.(M)
		if !ok {
			return nil, evidence.NewEvidenceError("invalid_vision_attachment")
		}
		aid := strings.TrimSpace(asString(am["asset_id"]))
		if aid == "" {
			return nil, evidence.NewEvidenceError("invalid_vision_attachment")
		}
		asset, imgBytes, err := bundles.LoadBundleAsset(bundle, bundleDir, aid)
		if err != nil {
			return nil, err
		}
		dataURI := "data:" + asset.MIME + ";base64," + base64.StdEncoding.EncodeToString(imgBytes)
		parts = append(parts, M{
			"type":      "image_url",
			"image_url": M{"url": dataURI},
		})
	}
	parts = append(parts, M{
		"type": "text",
		"text": prompt,
	})
	msgs, _ := rawBody["messages"].([]any)
	replaced := false
	for i := len(msgs) - 1; i >= 0; i-- {
		if m, ok := msgs[i].(M); ok && asString(m["role"]) == "user" {
			m["content"] = parts
			replaced = true
			break
		}
	}
	if !replaced {
		rawBody["messages"] = []any{M{"role": "user", "content": parts}}
	}
	return rawBody, nil
}
