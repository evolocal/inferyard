package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/text/cases"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

// ConfigAssetsOptions configures Linux x64 local model/engine asset hashing and template export.
type ConfigAssetsOptions struct {
	ModelPath  string
	EnginePath string
	OutDir     string
}

type statRecordDoc struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}
type fileRecordDoc struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type orderedKV struct{ key, val string }
type orderedStringMap []orderedKV

func (m orderedStringMap) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for i, item := range m {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := enc.Encode(item.key); err != nil {
			return nil, err
		}
		buf.Bytes()[buf.Len()-1] = ':'
		if err := enc.Encode(item.val); err != nil {
			return nil, err
		}
		buf.Truncate(buf.Len() - 1)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// ExportConfigAssets exports chat-template.jinja and engine-sha256.json
// on Linux x64, matching Python community_workspace.prepare_assets.
func ExportConfigAssets(ctx context.Context, opts ConfigAssetsOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if _, err := requirePlatformFn(PlatformPair{System: "Linux", Arch: "x64"}); err != nil {
		return nil, err
	}
	inputs := []string{opts.ModelPath, opts.EnginePath}
	if _, err := validateNewPath(opts.OutDir, inputs); err != nil {
		return nil, err
	}
	modelRec, err := statFileRecord(opts.ModelPath)
	if err != nil {
		return nil, err
	}
	engineRec, err := hashFileRecord(ctx, opts.EnginePath)
	if err != nil {
		return nil, err
	}
	templateBytes, err := extractModelTemplate(modelRec.Path)
	if err != nil {
		return nil, err
	}
	manifest, err := collectSharedLibrariesWithEngine(ctx, engineRec)
	if err != nil {
		return nil, err
	}

	out, err := createNewDir(opts.OutDir, inputs)
	if err != nil {
		return nil, err
	}
	defer out.close()

	templatePath, err := out.writeFile("chat-template.jinja", templateBytes)
	if err != nil {
		return nil, err
	}
	templateRec, err := hashFileRecord(ctx, templatePath)
	if err != nil {
		return nil, err
	}
	if templateRec.SHA256 != evidence.SHA256Bytes(templateBytes) {
		return nil, NewPrepError("serialization_mismatch", 4, nil)
	}
	manifestPath, err := out.writeJSON("engine-sha256.json", manifest)
	if err != nil {
		return nil, err
	}
	if err := out.verifyIdentity(); err != nil {
		return nil, err
	}
	libs := make(map[string]any, len(manifest))
	for _, kv := range manifest {
		libs[kv.key] = kv.val
	}
	return map[string]any{
		"out": out.path, "model_requests_sent": 0, "ready_to_run": false,
		"model":                    map[string]any{"path": modelRec.Path, "bytes": modelRec.Bytes},
		"engine":                   map[string]any{"path": engineRec.Path, "bytes": engineRec.Bytes, "sha256": engineRec.SHA256},
		"template":                 map[string]any{"path": templateRec.Path, "bytes": templateRec.Bytes, "sha256": templateRec.SHA256},
		"runtime_library_manifest": manifestPath,
		"libraries":                libs,
	}, nil
}

func statFileRecord(target string) (statRecordDoc, error) {
	info, err := os.Stat(target)
	if err != nil {
		return statRecordDoc{}, err
	}
	if !info.Mode().IsRegular() {
		return statRecordDoc{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	resolved, err := evidence.ResolvePathStrict(target)
	if err != nil {
		return statRecordDoc{}, err
	}
	return statRecordDoc{Path: resolved, Bytes: info.Size()}, nil
}

func hashFileRecord(ctx context.Context, target string) (fileRecordDoc, error) {
	if _, err := statFileRecord(target); err != nil {
		return fileRecordDoc{}, err
	}
	id, err := config.HashFile(ctx, target, "")
	return fileRecordDoc{Path: id.Path, Bytes: id.Size, SHA256: id.SHA256}, err
}

func extractModelTemplate(modelPath string) ([]byte, error) {
	metadata, err := config.ReadGGUFMetadata(modelPath)
	if err != nil {
		var pe *os.PathError
		var se *os.SyscallError
		if errors.As(err, &pe) || errors.As(err, &se) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return nil, err
		}
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	rawTpl := metadata["tokenizer.chat_template"]
	if rawTpl == nil || rawTpl == "" || rawTpl == false || rawTpl == int64(0) || rawTpl == uint64(0) || rawTpl == float64(0) {
		rawTpl = metadata["tokenizer.chat_template.default"]
	}
	if tpl, ok := rawTpl.(string); ok && strings.TrimSpace(tpl) != "" && utf8.ValidString(tpl) {
		return []byte(tpl), nil
	}
	return nil, NewPrepError("model_chat_template_required", 2, nil)
}

func collectSharedLibraries(ctx context.Context, enginePath string) (orderedStringMap, error) {
	engineResolved, err := evidence.ResolvePathStrict(enginePath)
	if err != nil {
		return nil, err
	}
	engineRec, err := hashFileRecord(ctx, engineResolved)
	if err != nil {
		return nil, err
	}
	return collectSharedLibrariesWithEngine(ctx, engineRec)
}

func collectSharedLibrariesWithEngine(ctx context.Context, engineRec fileRecordDoc) (orderedStringMap, error) {
	engineResolved, err := evidence.ResolvePathStrict(engineRec.Path)
	if err != nil {
		return nil, err
	}
	engineDir, engineName := filepath.Dir(engineResolved), filepath.Base(engineResolved)
	folder := cases.Fold()
	seenFold := map[string]bool{folder.String(engineName): true}
	result := orderedStringMap{{key: engineName, val: engineRec.SHA256}}

	entries, err := os.ReadDir(engineDir)
	if err != nil {
		return nil, err
	}
	var matched []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, ".so") || strings.Contains(name, ".so.") {
			matched = append(matched, name)
		}
	}
	sort.Strings(matched)
	for _, name := range matched {
		if err := checkCtx(ctx); err != nil {
			return nil, err
		}
		cand := filepath.Join(engineDir, name)
		resolved, info, rErr := resolveLibraryTarget(cand)
		if rErr != nil {
			return nil, rErr
		}
		folded := folder.String(name)
		if !isRelativeTo(resolved, engineDir) || !info.Mode().IsRegular() || seenFold[folded] {
			return nil, NewPrepError("invalid_library_manifest", 2, nil)
		}
		rec, hErr := hashFileRecord(ctx, cand)
		if hErr != nil {
			return nil, hErr
		}
		seenFold[folded] = true
		result = append(result, orderedKV{key: name, val: rec.SHA256})
	}
	return result, nil
}

func resolveLibraryTarget(cand string) (string, os.FileInfo, error) {
	resolved, err := evidence.ResolvePathStrict(cand)
	var info os.FileInfo
	if err == nil {
		info, err = os.Stat(resolved)
	}
	if err == nil {
		return resolved, info, nil
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "too many levels of symbolic links") {
		return "", nil, NewPrepError("invalid_library_manifest", 2, nil)
	}
	return "", nil, err
}

// --- Anchored exclusive output tree (mirrors preparation_io.NewDirectory & output_tree.anchored) ---

type outputDir struct {
	path     string
	root     *os.Root
	rootInfo os.FileInfo
	copyBuf  []byte
}

func (d *outputDir) buf() []byte {
	if d.copyBuf == nil {
		d.copyBuf = make([]byte, archiveCopyBuf)
	}
	return d.copyBuf
}

func openAnchoredDir(resolved string, create bool) (*outputDir, error) {
	if create {
		if err := os.Mkdir(resolved, 0o777); err != nil {
			return nil, mapOutputTreeErr(err)
		}
	}
	lInfo, err := os.Lstat(resolved)
	if err != nil {
		return nil, mapOutputTreeErr(err)
	}
	if isLinkedInfo(lInfo) || !lInfo.IsDir() {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, mapOutputTreeErr(err)
	}
	if rInfo, err := root.Stat("."); err != nil || !os.SameFile(lInfo, rInfo) {
		_ = root.Close()
		if err != nil {
			return nil, mapOutputTreeErr(err)
		}
		return nil, NewPrepError("output_exists", 2, nil)
	} else {
		return &outputDir{path: resolved, root: root, rootInfo: rInfo}, nil
	}
}

func (d *outputDir) close() {
	if d != nil && d.root != nil {
		_ = d.root.Close()
		d.root = nil
	}
}

func (d *outputDir) verifyIdentity() error {
	lInfo, err := os.Lstat(d.path)
	if err != nil {
		return mapOutputTreeErr(err)
	}
	if isLinkedInfo(lInfo) || !lInfo.IsDir() || !os.SameFile(lInfo, d.rootInfo) {
		return NewPrepError("output_exists", 2, nil)
	}
	return nil
}

func (d *outputDir) descend(parts []string) (*os.Root, func(), error) {
	if err := d.verifyIdentity(); err != nil {
		return nil, nil, err
	}
	cur := d.root
	var opened []*os.Root
	cleanup := func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}
	for _, part := range parts {
		if err := cur.Mkdir(part, 0o777); err != nil && !errors.Is(err, os.ErrExist) {
			cleanup()
			return nil, nil, mapOutputTreeErr(err)
		}
		info, err := cur.Lstat(part)
		if err != nil || isLinkedInfo(info) || !info.IsDir() {
			cleanup()
			if err != nil {
				return nil, nil, mapOutputTreeErr(err)
			}
			return nil, nil, NewPrepError("output_exists", 2, nil)
		}
		next, err := cur.OpenRoot(part)
		if err != nil {
			cleanup()
			return nil, nil, mapOutputTreeErr(err)
		}
		if nInfo, sErr := next.Stat("."); sErr != nil || !os.SameFile(info, nInfo) {
			_ = next.Close()
			cleanup()
			return nil, nil, NewPrepError("output_exists", 2, nil)
		}
		opened = append(opened, next)
		cur = next
	}
	return cur, cleanup, nil
}

func (d *outputDir) mkdir(rel string) (string, error) {
	parts, err := splitSafeRelParts(rel)
	if err != nil {
		return "", err
	}
	_, cleanup, err := d.descend(parts)
	if err != nil {
		return "", err
	}
	cleanup()
	return filepath.Join(d.path, filepath.FromSlash(rel)), d.verifyIdentity()
}

func (d *outputDir) writeFile(rel string, data []byte) (string, error) {
	parts, err := splitSafeRelParts(rel)
	if err != nil || len(parts) == 0 {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	parentRoot, cleanup, err := d.descend(parts[:len(parts)-1])
	if err != nil {
		return "", err
	}
	defer cleanup()
	f, err := parentRoot.OpenFile(parts[len(parts)-1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", mapOutputTreeErr(err)
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(d.path, filepath.FromSlash(rel)), d.verifyIdentity()
}

func (d *outputDir) writeJSON(rel string, value any) (string, error) {
	raw, err := marshalIndentedJSON(value)
	if err != nil {
		return "", err
	}
	return d.writeFile(rel, raw)
}

func splitSafeRelParts(rel string) ([]string, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, `\`) || strings.ContainsRune(rel, '\x00') {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	var parts []string
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return nil, NewPrepError("invalid_input", 2, nil)
		}
		if seg != "" && seg != "." {
			parts = append(parts, seg)
		}
	}
	return parts, nil
}
