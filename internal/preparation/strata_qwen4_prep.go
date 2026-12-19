package preparation

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"inferyard/internal/provisioning"
)

const (
	strataQwen4ProfileVersion   = 1
	strataQwen4ProfileSlots     = strataQwen4TrunkBlocks * strataQwen4ExpertCount
	strataQwen4ProfileSize      = 24 + 2*strataQwen4ProfileSlots*4 // 81944 bytes
	strataQwen4PrepStampName    = "inferyard-qwen4-prep.json"
	strataQwen4PrepStampVersion = 1
	strataQwen4DigestChunkBytes = 64 * 1024
)

var strataPrepTmpSeq atomic.Uint64

type strataQwen4PrepStamp struct {
	Version      int    `json:"version"`
	SourceDigest string `json:"source_digest"`
	SourceSize   int64  `json:"source_size"`
}

func strataQwen4SourceDigest(modelPath string) (string, int64, error) {
	canon := canonicalizeExistingPath(modelPath)
	f, err := os.Open(canon)
	if err != nil {
		return "", 0, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", 0, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	size := st.Size()
	h := sha256.New()
	_, _ = h.Write([]byte(canon))
	_, _ = h.Write([]byte{0})
	var sizeBuf [8]byte
	binary.LittleEndian.PutUint64(sizeBuf[:], uint64(size))
	_, _ = h.Write(sizeBuf[:])

	headLen := min(size, int64(strataQwen4DigestChunkBytes))
	if headLen > 0 {
		if _, err := io.CopyN(h, f, headLen); err != nil {
			return "", 0, provisioning.NewPrepError("io_error", 4, nil)
		}
	}
	if size > strataQwen4DigestChunkBytes {
		if _, err := f.Seek(size-strataQwen4DigestChunkBytes, io.SeekStart); err != nil {
			return "", 0, provisioning.NewPrepError("io_error", 4, nil)
		}
		if _, err := io.CopyN(h, f, strataQwen4DigestChunkBytes); err != nil {
			return "", 0, provisioning.NewPrepError("io_error", 4, nil)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

func strataQwen4CacheKey(modelPath, sourceDigest string) string {
	stem := slugName(pathStem(modelPath))
	if len(stem) > 64 {
		stem = strings.TrimRight(stem[:64], "-")
	}
	if stem == "" {
		stem = "qwen4"
	}
	return stem + "-" + sourceDigest[:12]
}

func strataQwen4PrepDir(opts PolystrataResolveOptions, root, cacheKey string) (string, error) {
	if dataDir := strings.TrimSpace(strVal(opts.Installation["data_dir"])); dataDir != "" {
		return filepath.Join(dataDir, "packs", "inferyard-gguf", cacheKey), nil
	}
	if root != "" {
		return filepath.Join(root, "Strata-data", "packs", "inferyard-gguf", cacheKey), nil
	}
	if opts.OutDir != "" {
		return filepath.Join(opts.OutDir, "strata-qwen4-prep", cacheKey), nil
	}
	return "", provisioning.NewPrepError("invalid_input", 2, nil)
}

func strataQwen4PrepCacheValid(prepDir, sourceDigest string, sourceSize int64) bool {
	raw, err := os.ReadFile(filepath.Join(prepDir, strataQwen4PrepStampName))
	if err != nil {
		return false
	}
	var stamp strataQwen4PrepStamp
	if err := json.Unmarshal(raw, &stamp); err != nil {
		return false
	}
	if stamp.Version != strataQwen4PrepStampVersion || stamp.SourceDigest != sourceDigest || stamp.SourceSize != sourceSize {
		return false
	}
	trunkInfo, err := os.Stat(filepath.Join(prepDir, "trunk40.gguf"))
	if err != nil || !trunkInfo.Mode().IsRegular() || trunkInfo.Size() <= 0 {
		return false
	}
	if !isRegularFile(filepath.Join(prepDir, "pack", "native_experts.txt")) {
		return false
	}
	if !isRegularFile(filepath.Join(prepDir, "pack", "tokenizer", "vocab.json")) {
		return false
	}
	profInfo, err := os.Stat(filepath.Join(prepDir, "expert-profile-40x256.bin"))
	return err == nil && profInfo.Mode().IsRegular() && profInfo.Size() == strataQwen4ProfileSize
}

// MatchesStrataQwen4PrepTrunk reports whether candidateTrunkPath is the
// prepared trunk40.gguf derived from sourceModelPath with an intact stamp.
func MatchesStrataQwen4PrepTrunk(sourceModelPath, candidateTrunkPath string) bool {
	if strings.TrimSpace(sourceModelPath) == "" || !filepath.IsAbs(candidateTrunkPath) || filepath.Base(candidateTrunkPath) != "trunk40.gguf" {
		return false
	}
	sourceDigest, sourceSize, err := strataQwen4SourceDigest(sourceModelPath)
	if err != nil {
		return false
	}
	return strataQwen4PrepCacheValid(filepath.Dir(candidateTrunkPath), sourceDigest, sourceSize)
}

func buildUniformStrataQwen4Profile() []byte {
	buf := make([]byte, strataQwen4ProfileSize)
	copy(buf[0:4], "STRP")
	binary.LittleEndian.PutUint32(buf[4:8], strataQwen4ProfileVersion)
	binary.LittleEndian.PutUint32(buf[8:12], strataQwen4TrunkBlocks)
	binary.LittleEndian.PutUint32(buf[12:16], strataQwen4ExpertCount)
	binary.LittleEndian.PutUint32(buf[16:20], strataQwen4ProfileSlots)
	binary.LittleEndian.PutUint32(buf[20:24], strataQwen4ProfileSlots)
	off := 24
	for e := uint32(0); e < strataQwen4ExpertCount; e++ {
		for l := uint32(0); l < strataQwen4TrunkBlocks; l++ {
			binary.LittleEndian.PutUint32(buf[off:off+4], (e<<16)|l)
			off += 4
		}
	}
	for l := uint32(0); l < strataQwen4TrunkBlocks; l++ {
		for e := uint32(0); e < strataQwen4ExpertCount; e++ {
			binary.LittleEndian.PutUint32(buf[off:off+4], e*strataQwen4TrunkBlocks+l)
			off += 4
		}
	}
	return buf
}

func writeAtomicBytes(dir, finalName string, data []byte) error {
	tmp, err := os.CreateTemp(dir, "."+finalName+".*.tmp")
	if err != nil {
		return provisioning.NewPrepError("io_error", 4, nil)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return provisioning.NewPrepError("io_error", 4, nil)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return provisioning.NewPrepError("io_error", 4, nil)
	}
	if err := tmp.Close(); err != nil {
		return provisioning.NewPrepError("io_error", 4, nil)
	}
	finalPath := filepath.Join(dir, finalName)
	if runtime.GOOS == "windows" {
		_ = os.Remove(finalPath)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return provisioning.NewPrepError("io_error", 4, nil)
	}
	_ = provisioning.SyncDirectory(dir)
	cleanup = false
	return nil
}

func buildStrataPrepEnv(installation map[string]any, terminalDir string) []string {
	envMap := make(map[string]string)
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			envMap[k] = v
		}
	}
	if rawEnv, ok := installation["environment"].(map[string]any); ok {
		for k, v := range rawEnv {
			envMap[k] = anyToString(v)
		}
	} else if rawEnvStr, ok := installation["environment"].(map[string]string); ok {
		for k, v := range rawEnvStr {
			envMap[k] = v
		}
	}
	sep := string(os.PathListSeparator)
	pyPrefix := terminalDir + sep + filepath.Join(terminalDir, "tools")
	if existing := strings.TrimSpace(envMap["PYTHONPATH"]); existing != "" {
		envMap["PYTHONPATH"] = pyPrefix + sep + existing
	} else {
		envMap["PYTHONPATH"] = pyPrefix
	}
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

func runStrataPrepTool(ctx context.Context, stage, pythonExe, terminalDir string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, pythonExe, args...)
	cmd.Dir = terminalDir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		if isContextErr(ctx, err) {
			return unwrapContextErr(ctx, err)
		}
		detail := strings.TrimSpace(string(out))
		if len(detail) > 2048 {
			detail = detail[len(detail)-2048:]
		}
		return &provisioning.PreparationError{
			Reason: "strata_qwen4_prep_failed",
			Code:   4,
			Details: map[string]any{
				"stage":  stage,
				"detail": detail,
			},
			Err: err,
		}
	}
	return nil
}

func prepareStrataQwen4Cache(
	ctx context.Context, opts PolystrataResolveOptions,
	prepDir string, tools strataQwen4Tools, sourceDigest string, sourceSize int64,
) (string, error) {
	if isDir(prepDir) {
		prepDir = canonicalizeExistingPath(prepDir)
		if strataQwen4PrepCacheValid(prepDir, sourceDigest, sourceSize) {
			return prepDir, nil
		}
	}
	if err := os.MkdirAll(prepDir, 0o755); err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	prepDir = canonicalizeExistingPath(prepDir)

	if err := writeAtomicBytes(prepDir, "expert-profile-40x256.bin", buildUniformStrataQwen4Profile()); err != nil {
		return "", err
	}

	env := buildStrataPrepEnv(opts.Installation, tools.terminalDir)
	nonce := fmt.Sprintf("%d-%d-%d", os.Getpid(), time.Now().UnixNano(), strataPrepTmpSeq.Add(1))

	trunkPath := filepath.Join(prepDir, "trunk40.gguf")
	trunkTmp := filepath.Join(prepDir, ".trunk40-"+nonce+".tmp.gguf")
	cleanupTrunk := true
	defer func() {
		if cleanupTrunk {
			_ = os.Remove(trunkTmp)
		}
	}()
	if err := runStrataPrepTool(
		ctx, "split", tools.pythonExe, tools.terminalDir, env,
		tools.splitTool, "--gguf", opts.ModelInput, "--out", trunkTmp, "--iq1s-as-iq1m",
	); err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(trunkPath)
	}
	if err := os.Rename(trunkTmp, trunkPath); err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	cleanupTrunk = false

	packDir := filepath.Join(prepDir, "pack")
	packTmp := filepath.Join(prepDir, ".pack-"+nonce+".tmp")
	cleanupPack := true
	defer func() {
		if cleanupPack {
			_ = os.RemoveAll(packTmp)
		}
	}()
	if err := runStrataPrepTool(
		ctx, "pack", tools.pythonExe, tools.terminalDir, env,
		tools.packTool, "--gguf", trunkPath, "--out", packTmp, "--compat-bf16",
	); err != nil {
		return "", err
	}
	if err := os.RemoveAll(packDir); err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	if err := os.Rename(packTmp, packDir); err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	cleanupPack = false

	trunkInfo, err := os.Stat(trunkPath)
	tokDir := filepath.Join(packDir, "tokenizer")
	if err != nil || !trunkInfo.Mode().IsRegular() || trunkInfo.Size() <= 0 ||
		(!isRegularFile(filepath.Join(tokDir, "vocab.json")) && !isDir(tokDir)) {
		return "", provisioning.NewPrepError("strata_qwen4_prep_failed", 4, map[string]any{"stage": "verify"})
	}

	stamp := strataQwen4PrepStamp{
		Version:      strataQwen4PrepStampVersion,
		SourceDigest: sourceDigest,
		SourceSize:   sourceSize,
	}
	if _, err := writeAtomicJSON(ctx, prepDir, strataQwen4PrepStampName, stamp); err != nil {
		return "", err
	}
	return prepDir, nil
}
