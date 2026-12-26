package modelguard

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxOllamaLayerBytes     = 256 * 1024
	ollamaTemplateMediaType = "application/vnd.ollama.image.template"
	ollamaSystemMediaType   = "application/vnd.ollama.image.system"
	ollamaModelMediaType    = "application/vnd.ollama.image.model"
)

type ollamaManifestLite struct {
	Layers []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
	} `json:"layers"`
}

func deriveOllamaBlobsDir(manifestPath string) string {
	slash := filepath.ToSlash(manifestPath)
	parts := strings.Split(slash, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == "manifests" {
			prefix := strings.Join(parts[:i], "/")
			if strings.HasPrefix(slash, "/") && !strings.HasPrefix(prefix, "/") {
				prefix = "/" + prefix
			}
			return filepath.Join(filepath.FromSlash(prefix), "blobs")
		}
	}
	return ""
}

func readOllamaLayerBlob(blobsDir, hexDigest string) []byte {
	for _, candName := range []string{"sha256-" + hexDigest, "sha256:" + hexDigest} {
		bp := filepath.Join(blobsDir, candName)
		st, err := os.Stat(bp)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				guardLogger().Warn("stat_ollama_blob_failed", slog.String("path", bp), slog.String("error", err.Error()))
			}
			continue
		}
		if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxOllamaLayerBytes {
			continue
		}
		data, rErr := os.ReadFile(bp)
		if rErr != nil {
			if !errors.Is(rErr, os.ErrNotExist) {
				guardLogger().Warn("read_ollama_blob_failed", slog.String("path", bp), slog.String("error", rErr.Error()))
			}
			continue
		}
		return data
	}
	return nil
}

func AuditOllamaManifest(manifestPath, displayName, familyHint string, policy Policy) (templateSHA string, findings []Finding) {
	return AuditOllamaBlob(manifestPath, "", displayName, familyHint, policy)
}

func AuditOllamaBlob(manifestPath, blobsDir, displayName, familyHint string, policy Policy) (templateSHA string, findings []Finding) {
	clean := filepath.Clean(strings.TrimSpace(manifestPath))
	if clean == "" || clean == "." {
		return "", nil
	}
	info, err := os.Stat(clean)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			guardLogger().Warn("stat_ollama_manifest_failed", slog.String("path", clean), slog.String("error", err.Error()))
		}
		return "", nil
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxOllamaLayerBytes {
		return "", nil
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			guardLogger().Warn("read_ollama_manifest_failed", slog.String("path", clean), slog.String("error", err.Error()))
		}
		return "", nil
	}
	var doc ollamaManifestLite
	if err := json.Unmarshal(raw, &doc); err != nil {
		guardLogger().Warn("parse_ollama_manifest_failed", slog.String("path", clean), slog.String("error", err.Error()))
		return "", nil
	}

	resolvedBlobs := strings.TrimSpace(blobsDir)
	if resolvedBlobs == "" {
		resolvedBlobs = deriveOllamaBlobsDir(clean)
	}

	var blobSHAs []string
	for _, layer := range doc.Layers {
		mt := strings.TrimSpace(layer.MediaType)
		hexPart, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(layer.Digest)), "sha256:")
		if !ok || !sha256HexRE.MatchString(hexPart) {
			continue
		}
		if mt == ollamaModelMediaType {
			blobSHAs = append(blobSHAs, hexPart)
			continue
		}
		if (mt != ollamaTemplateMediaType && mt != ollamaSystemMediaType) || resolvedBlobs == "" {
			continue
		}
		layerData := readOllamaLayerBlob(resolvedBlobs, hexPart)
		if len(layerData) == 0 {
			continue
		}
		subj := "ollama.layer.template"
		if mt == ollamaSystemMediaType {
			subj = "ollama.layer.system"
		}
		sha, _, lf := AuditTemplateBytes(layerData, subj, familyHint, policy)
		if mt == ollamaTemplateMediaType && sha != "" {
			templateSHA = sha
		}
		findings = append(findings, lf...)
	}

	if adv := MatchAdvisory(SourceIdentity{
		Platform:    "ollama",
		ModelName:   displayName,
		FileSHA256s: blobSHAs,
	}, policy); len(adv) > 0 {
		findings = append(adv, findings...)
	}
	return templateSHA, findings
}
