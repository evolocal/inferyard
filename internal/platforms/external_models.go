package platforms

import (
	"cmp"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	ollamaManifestMaxBytes  = 256 * 1024
	ollamaManifestMaxDepth  = 8
	ollamaModelMediaType    = "application/vnd.ollama.image.model"
	ollamaProjMediaType     = "application/vnd.ollama.image.projector"
	ollamaDefaultRegistry   = "registry.ollama.ai"
	ollamaDefaultNamespace  = "library"
)

// OllamaModelCandidate represents a validated GGUF model discovered from an Ollama models root.
type OllamaModelCandidate struct {
	DisplayName   string
	BlobPath      string
	ProjectorPath string
	ManifestPath  string
}

type ollamaManifestDoc struct {
	Layers []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
	} `json:"layers"`
}

// IsOllamaModelsDir reports whether root matches Ollama's manifests/ + blobs/ storage layout.
func IsOllamaModelsDir(root string) bool {
	resolved, err := evidence.ResolvePathStrict(strings.TrimSpace(root))
	if err != nil || !fileio.IsDir(resolved) {
		return false
	}
	return fileio.IsDir(filepath.Join(resolved, "manifests")) && fileio.IsDir(filepath.Join(resolved, "blobs"))
}

// IsOllamaBlobPath reports whether path looks like a content-addressed blob under an Ollama blobs directory.
func IsOllamaBlobPath(path string) bool {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" {
		return false
	}
	base := pathBaseName(clean)
	if !strings.HasPrefix(base, "sha256-") || len(base) != len("sha256-")+64 {
		return false
	}
	if !isLowerHex(base[len("sha256-"):]) {
		return false
	}
	return strings.EqualFold(pathBaseName(filepath.Dir(clean)), "blobs")
}

func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func resolveOllamaDigestBlob(blobsReal, digest string) (string, bool) {
	hexPart, ok := strings.CutPrefix(strings.TrimSpace(strings.ToLower(digest)), "sha256:")
	if !ok || len(hexPart) != 64 || !isLowerHex(hexPart) {
		return "", false
	}
	for _, name := range []string{"sha256-" + hexPart, "sha256:" + hexPart} {
		cand := filepath.Join(blobsReal, name)
		resolved, err := evidence.ResolvePathStrict(cand)
		if err == nil && fileio.IsWithinRoot(resolved, blobsReal) && fileio.IsRegularFile(resolved) {
			return resolved, true
		}
	}
	return "", false
}

func ollamaDisplayNameFromManifestRel(rel string) string {
	parts := strings.FieldsFunc(filepath.ToSlash(rel), func(r rune) bool { return r == '/' })
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	case 2:
		return parts[0] + ":" + parts[1]
	case 3:
		if parts[0] == ollamaDefaultNamespace {
			return parts[1] + ":" + parts[2]
		}
		return parts[0] + "/" + parts[1] + ":" + parts[2]
	default:
		reg, ns, model, tag := parts[0], parts[1], strings.Join(parts[2:len(parts)-1], "/"), parts[len(parts)-1]
		if reg == ollamaDefaultRegistry {
			if ns == ollamaDefaultNamespace {
				return model + ":" + tag
			}
			return ns + "/" + model + ":" + tag
		}
		return reg + "/" + ns + "/" + model + ":" + tag
	}
}

func preferOllamaDisplayName(a, b string) bool {
	aLatest := strings.HasSuffix(strings.ToLower(a), ":latest")
	bLatest := strings.HasSuffix(strings.ToLower(b), ":latest")
	if aLatest != bLatest {
		return !aLatest
	}
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// DiscoverOllamaModels parses Ollama OCI manifests under root/manifests and resolves validated GGUF blobs.
// Multiple tags pointing to the same blob are deduplicated, preferring specific non-latest tags.
func DiscoverOllamaModels(ctx context.Context, root string) []OllamaModelCandidate {
	rootReal, err := evidence.ResolvePathStrict(strings.TrimSpace(root))
	if err != nil || !fileio.IsDir(rootReal) {
		return nil
	}
	manifestsReal, err := evidence.ResolvePathStrict(filepath.Join(rootReal, "manifests"))
	if err != nil || !fileio.IsDir(manifestsReal) || !fileio.IsWithinRoot(manifestsReal, rootReal) {
		return nil
	}
	blobsReal, err := evidence.ResolvePathStrict(filepath.Join(rootReal, "blobs"))
	if err != nil || !fileio.IsDir(blobsReal) || !fileio.IsWithinRoot(blobsReal, rootReal) {
		return nil
	}

	byBlob := map[string]OllamaModelCandidate{}
	_ = walkBounded(ctx, manifestsReal, ollamaManifestMaxDepth, func(w walkedDir) error {
		for _, ent := range w.files {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			name := ent.Name()
			if strings.HasPrefix(name, ".") || ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			mPath := evidence.JoinRaw(w.currentDir, name)
			info, ok := isRegFile(mPath)
			if !ok || info.Size() <= 0 || info.Size() > ollamaManifestMaxBytes {
				continue
			}
			raw, err := os.ReadFile(mPath)
			if err != nil {
				continue
			}
			var doc ollamaManifestDoc
			if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Layers) == 0 {
				continue
			}
			var modelBlob, projBlob string
			for _, layer := range doc.Layers {
				switch strings.TrimSpace(layer.MediaType) {
				case ollamaModelMediaType:
					if modelBlob == "" {
						if bp, ok := resolveOllamaDigestBlob(blobsReal, layer.Digest); ok {
							modelBlob = bp
						}
					}
				case ollamaProjMediaType:
					if projBlob == "" {
						if pp, ok := resolveOllamaDigestBlob(blobsReal, layer.Digest); ok {
							projBlob = pp
						}
					}
				}
			}
			if modelBlob == "" || !config.HasGGUFMagic(modelBlob) {
				continue
			}
			rel, err := filepath.Rel(manifestsReal, mPath)
			if err != nil {
				continue
			}
			display := ollamaDisplayNameFromManifestRel(rel)
			if display == "" {
				continue
			}
			cand := OllamaModelCandidate{
				DisplayName:   display,
				BlobPath:      modelBlob,
				ProjectorPath: projBlob,
				ManifestPath:  mPath,
			}
			if prev, exists := byBlob[modelBlob]; !exists || preferOllamaDisplayName(cand.DisplayName, prev.DisplayName) {
				byBlob[modelBlob] = cand
			}
		}
		return nil
	})

	out := make([]OllamaModelCandidate, 0, len(byBlob))
	for _, c := range byBlob {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b OllamaModelCandidate) int {
		return cmp.Or(cmp.Compare(a.DisplayName, b.DisplayName), cmp.Compare(a.BlobPath, b.BlobPath))
	})
	return out
}

// HFSnapshotDisplayName returns a human-readable "org/repo" name when dir is a Hugging Face Hub snapshot directory
// (e.g. .../models--Qwen--Qwen3-8B/snapshots/<rev>). When multiple snapshots exist under the same repo,
// a short revision suffix is appended for disambiguation.
func HFSnapshotDisplayName(dir string) (string, bool) {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." || clean == string(os.PathSeparator) {
		return "", false
	}
	rev := pathBaseName(clean)
	snapsDir := filepath.Dir(clean)
	if !strings.EqualFold(pathBaseName(snapsDir), "snapshots") {
		return "", false
	}
	repoDir := filepath.Dir(snapsDir)
	repoBase := pathBaseName(repoDir)
	rest, ok := strings.CutPrefix(repoBase, "models--")
	if !ok || strings.TrimSpace(rest) == "" {
		return "", false
	}
	var label string
	if org, repo, hasSep := strings.Cut(rest, "--"); hasSep && org != "" && repo != "" {
		label = org + "/" + repo
	} else {
		label = rest
	}
	if entries, err := os.ReadDir(snapsDir); err == nil {
		snapDirs := 0
		for _, ent := range entries {
			if !strings.HasPrefix(ent.Name(), ".") && (ent.IsDir() || ent.Type()&fs.ModeSymlink != 0) {
				snapDirs++
			}
		}
		if snapDirs > 1 && len(rev) > 0 {
			shortRev := rev
			if len(shortRev) > 8 {
				shortRev = shortRev[:8]
			}
			label += " (" + shortRev + ")"
		}
	}
	return label, true
}

// CountModelsInDir performs a fast, read-only count of discoverable models under root without parsing full GGUF metadata.
func CountModelsInDir(ctx context.Context, root string) int {
	if ctx == nil {
		ctx = context.Background()
	}
	rootReal, err := evidence.ResolvePathStrict(strings.TrimSpace(root))
	if err != nil || !fileio.IsDir(rootReal) {
		return 0
	}
	count := 0
	isOllama := IsOllamaModelsDir(rootReal)
	if isOllama {
		count += len(DiscoverOllamaModels(ctx, rootReal))
	}
	hubRoots := hfHubCacheRoots()
	seenShards := map[string]bool{}
	_ = walkBounded(ctx, rootReal, ModelScanDepth, func(w walkedDir) error {
		if isOllama && (w.currentDir == filepath.Join(rootReal, "manifests") || w.currentDir == filepath.Join(rootReal, "blobs") ||
			fileio.IsWithinRoot(w.currentDir, filepath.Join(rootReal, "manifests")) ||
			fileio.IsWithinRoot(w.currentDir, filepath.Join(rootReal, "blobs"))) {
			return nil
		}
		allowed := allowedRootsForDir(w.currentDir, w.rootReal, hubRoots)
		var hasConfig, hasTok, hasWeights bool
		for _, ent := range w.files {
			name, entryPath := ent.Name(), evidence.JoinRaw(w.currentDir, ent.Name())
			resolved, ok := resolveControlledFile(entryPath, allowed)
			if !ok {
				continue
			}
			lower := strings.ToLower(name)
			switch {
			case strings.HasSuffix(lower, ".gguf"):
				if IsPolystrataAuxiliaryGGUF(entryPath) || IsPolystrataAuxiliaryGGUF(resolved) {
					continue
				}
				if prefix, _, total, isShard := ParseGGUFShardFilename(name); isShard {
					key := w.currentDir + "|" + prefix + "|" + strconv.Itoa(total)
					if !seenShards[key] {
						seenShards[key] = true
						count++
					}
				} else {
					count++
				}
			case strings.HasSuffix(lower, ".ninfer"):
				count++
			case !strings.HasPrefix(name, "."):
				switch lower {
				case "config.json":
					hasConfig = true
				case "tokenizer.json", "tokenizer.model", "tiktoken.model", "tokenizer_config.json":
					hasTok = true
				default:
					if strings.HasSuffix(lower, ".safetensors") || (strings.HasPrefix(lower, "pytorch_model") && strings.HasSuffix(lower, ".bin")) {
						hasWeights = true
					}
				}
			}
		}
		if hasConfig && hasTok && hasWeights {
			count++
		}
		return nil
	})
	return count
}
