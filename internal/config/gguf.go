package config

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	ggufMetadataLimit           int64  = 64 * 1024 * 1024
	ggufMaxStringBytes          uint64 = 16 * 1024 * 1024
	ggufMaxKVCount              uint64 = 100_000
	ggufMaxArrayItems           uint64 = 10_000_000
	ggufMaxKeptScalarArrayItems uint64 = 4096
	ggufMaxSourceBytes          int64  = 64 * 1024
	ggufReadBufferSize                 = 64 * 1024
)

var (
	ggufKeepSuffixes = []string{".context_length", ".block_count", ".embedding_length", ".full_attention_interval", ".attention.head_count", ".attention.head_count_kv", ".attention.key_length", ".attention.value_length"}
	ggufKeepKeys     = wordSet("general.name general.type general.architecture general.file_type split.no split.count split.tensors.count tokenizer.chat_template tokenizer.chat_template.default tokenizer.ggml.pre")
	ggufScalarSizes  = [13]uint8{1, 1, 2, 2, 4, 4, 4, 1, 0, 0, 8, 8, 8}
)

func ggufScalarSize(k uint32) uint64 {
	if k < uint32(len(ggufScalarSizes)) {
		return uint64(ggufScalarSizes[k])
	}
	return 0
}

type ggufReader struct {
	ctx        context.Context
	f          *os.File
	br         *bufio.Reader
	pos, bound int64
	scratch    [8]byte
	err        error
}

func (r *ggufReader) fail(msg string) any {
	if r.err == nil {
		r.err = errors.New(msg)
	}
	return nil
}

func (r *ggufReader) checkCanceled() bool {
	if r.err == nil && r.ctx != nil {
		r.err = r.ctx.Err()
	}
	return r.err != nil
}

func (r *ggufReader) checkBounds(n uint64) bool {
	if r.err == nil && (n > uint64(r.bound) || r.pos > r.bound-int64(n)) {
		r.err = errors.New("gguf_metadata_bounds")
	}
	return r.err == nil
}

func (r *ggufReader) readInto(buf []byte) {
	if !r.checkBounds(uint64(len(buf))) {
		return
	}
	if _, err := io.ReadFull(r.br, buf); err != nil {
		r.fail("truncated_gguf_metadata")
		return
	}
	r.pos += int64(len(buf))
}

func (r *ggufReader) skipBytes(n uint64) {
	if !r.checkBounds(n) || n == 0 {
		return
	}
	target := r.pos + int64(n)
	if n <= uint64(r.br.Buffered()) || n <= ggufReadBufferSize {
		if _, err := r.br.Discard(int(n)); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				err = errors.New("truncated_gguf_metadata")
			}
			r.err = err
			return
		}
	} else if _, err := r.f.Seek(target, io.SeekStart); err != nil {
		r.err = err
		return
	} else {
		r.br.Reset(r.f)
	}
	r.pos = target
}

func (r *ggufReader) u32() uint32 {
	r.readInto(r.scratch[:4])
	return binary.LittleEndian.Uint32(r.scratch[:4])
}
func (r *ggufReader) u64() uint64 {
	r.readInto(r.scratch[:8])
	return binary.LittleEndian.Uint64(r.scratch[:8])
}

func (r *ggufReader) readScalar(kind uint32, keep bool) any {
	sz := ggufScalarSize(kind)
	if sz == 0 {
		return r.fail("unsupported_gguf_value_type")
	}
	if !keep {
		r.skipBytes(sz)
		return nil
	}
	b := r.scratch[:sz]
	if r.readInto(b); r.err != nil {
		return nil
	}
	var u uint64
	for i := range sz {
		u |= uint64(b[i]) << (8 * i)
	}
	switch kind {
	case 0, 2, 4:
		return int64(u)
	case 1, 3, 5, 11:
		return int64(u<<(64-sz*8)) >> (64 - sz*8)
	case 6:
		return float64(math.Float32frombits(uint32(u)))
	case 7:
		return u != 0
	case 10:
		if u <= math.MaxInt64 {
			return int64(u)
		}
		return u
	default:
		return math.Float64frombits(u)
	}
}

func (r *ggufReader) readString(keep bool) string {
	n := r.u64()
	if r.err != nil {
		return ""
	}
	if n > ggufMaxStringBytes {
		r.fail("gguf_string_too_large")
		return ""
	}
	if !keep {
		r.skipBytes(n)
		return ""
	}
	raw := make([]byte, n)
	if r.readInto(raw); r.err != nil {
		return ""
	}
	if !utf8.Valid(raw) {
		r.fail("invalid_gguf_utf8")
		return ""
	}
	return string(raw)
}

func (r *ggufReader) readValue(kind uint32, keep bool) any {
	if ggufScalarSize(kind) > 0 {
		return r.readScalar(kind, keep)
	}
	if kind == 8 {
		if s := r.readString(keep); r.err == nil && keep {
			return s
		}
		return nil
	}
	if kind != 9 {
		return r.fail("unsupported_gguf_value_type")
	}
	itemKind, count := r.u32(), r.u64()
	if r.err != nil {
		return nil
	}
	if count > ggufMaxArrayItems || itemKind == 9 {
		return r.fail("unsupported_gguf_array")
	}
	if elemSize := ggufScalarSize(itemKind); elemSize > 0 {
		if count > 0 && elemSize > uint64(r.bound)/count {
			return r.fail("gguf_metadata_bounds")
		}
		if !keep || count > ggufMaxKeptScalarArrayItems {
			r.skipBytes(count * elemSize)
			return nil
		}
		items := make([]any, count)
		for i := range count {
			if i&255 == 0 && r.checkCanceled() {
				return nil
			}
			if items[i] = r.readScalar(itemKind, true); r.err != nil {
				return nil
			}
		}
		return items
	}
	if itemKind != 8 {
		return r.fail("unsupported_gguf_value_type")
	}
	for i := range count {
		if (i&255 == 0 && r.checkCanceled()) || (r.readString(false) == "" && r.err != nil) {
			return nil
		}
	}
	return nil
}

func openAndScanGGUF(ctx context.Context, path string, full bool, extraKeys []string) (r *ggufReader, meta map[string]any, tensors uint64, err error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, 0, ctx.Err()
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, 0, err
	}
	r = &ggufReader{ctx: ctx, f: f, br: bufio.NewReaderSize(f, ggufReadBufferSize), bound: min(info.Size(), ggufMetadataLimit)}
	if r.readInto(r.scratch[:8]); r.err != nil {
		return nil, nil, 0, r.err
	}
	if ver := binary.LittleEndian.Uint32(r.scratch[4:8]); string(r.scratch[:4]) != "GGUF" || (ver != 2 && ver != 3) {
		return nil, nil, 0, errors.New("unsupported_gguf_header")
	}
	var kvCount uint64
	if tensors, kvCount = r.u64(), r.u64(); r.err != nil {
		return nil, nil, 0, r.err
	}
	if kvCount > ggufMaxKVCount {
		return nil, nil, 0, errors.New("invalid_gguf_header")
	}
	extraSet := make(map[string]bool, len(extraKeys))
	for _, k := range extraKeys {
		extraSet[k] = true
	}
	meta, seen, readKeys := map[string]any{}, map[string]bool{}, full || tensors == 0
	for i := range kvCount {
		if (full || i&255 == 0) && r.checkCanceled() {
			return nil, nil, 0, r.err
		}
		key, kind := r.readString(readKeys), r.u32()
		if r.err != nil {
			return nil, nil, 0, r.err
		}
		keep := readKeys && (key == "split.count" || key == "split.no" || key == "split.tensors.count")
		if full {
			if seen[key] {
				return nil, nil, 0, errors.New("duplicate_gguf_metadata_key")
			}
			seen[key] = true
			if extraSet[key] && kind == 9 {
				return nil, nil, 0, errors.New("unsupported_gguf_metadata_array")
			}
			keep = ggufKeepKeys[key] || extraSet[key] || slices.ContainsFunc(ggufKeepSuffixes, func(s string) bool { return strings.HasSuffix(key, s) })
		}
		if val := r.readValue(kind, keep); r.err != nil {
			return nil, nil, 0, r.err
		} else if keep && val != nil {
			meta[key] = val
		}
	}
	if tensors == 0 && !isMetadataOnlyPrimarySplitGGUF(meta) {
		return nil, nil, 0, errors.New("invalid_gguf_header")
	}
	return r, meta, tensors, nil
}

func ReadGGUFMetadata(path string, extraKeys ...string) (map[string]any, error) {
	return ReadGGUFMetadataContext(context.Background(), path, extraKeys...)
}
func ReadGGUFMetadataContext(ctx context.Context, path string, extraKeys ...string) (map[string]any, error) {
	meta, _, _, err := ReadGGUFMetadataWithTensorCount(ctx, path, extraKeys...)
	return meta, err
}

func ReadGGUFMetadataWithTensorCount(ctx context.Context, path string, extraKeys ...string) (map[string]any, int64, bool, error) {
	r, metadata, tensors, err := openAndScanGGUF(ctx, path, true, extraKeys)
	if err != nil {
		return nil, 0, false, err
	}
	_ = r.f.Close()
	if tensors > 0 && tensors <= math.MaxInt64 {
		return metadata, int64(tensors), true, nil
	}
	return metadata, 0, false, nil
}

func GGUFHasTensor(ctx context.Context, path, tensorName string) (bool, error) {
	r, _, tensors, err := openAndScanGGUF(ctx, path, false, nil)
	if err != nil {
		return false, err
	}
	defer r.f.Close()
	for i := range tensors {
		if i&255 == 0 && r.checkCanceled() {
			return false, r.err
		}
		if name := r.readString(true); r.err != nil || name == tensorName {
			return name == tensorName && r.err == nil, r.err
		}
		if r.skipBytes(uint64(r.u32())*8 + 12); r.err != nil {
			return false, r.err
		}
	}
	return false, nil
}

func isMetadataOnlyPrimarySplitGGUF(metadata map[string]any) bool {
	sc, okC := asInt64(metadata["split.count"])
	stc, okT := asInt64(metadata["split.tensors.count"])
	sn, okN := asInt64(metadata["split.no"])
	_, hasNo := metadata["split.no"]
	return okC && sc > 1 && okT && stc > 0 && (!hasNo || (okN && sn == 0))
}

func ReadGGUFTensorCount(path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var hdr [16]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[:4]) != "GGUF" {
		return 0, false
	}
	ver, tensors := binary.LittleEndian.Uint32(hdr[4:8]), binary.LittleEndian.Uint64(hdr[8:16])
	return int64(tensors), (ver == 2 || ver == 3) && tensors > 0 && tensors <= math.MaxInt64
}

func IsPrismGGUFFileType(fileType any) bool {
	iv, ok := asInt64(fileType)
	return ok && (iv == 141 || iv == 143)
}

func readSiblingSourceJSON(modelPath string, strictRegular bool, dst any) bool {
	sourcePath := filepath.Join(filepath.Dir(modelPath), "source.json")
	info, err := os.Lstat(sourcePath)
	if err != nil || info.Size() > ggufMaxSourceBytes || (strictRegular && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() == 0)) {
		return false
	}
	raw, err := os.ReadFile(sourcePath)
	return err == nil && json.Unmarshal(raw, dst) == nil
}

func isAuxiliaryGGUFPath(rawPath string) bool {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(rawPath)), func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 {
		return false
	}
	if slices.Contains(parts[:len(parts)-1], "mtp") {
		return true
	}
	stem := strings.TrimSuffix(parts[len(parts)-1], ".gguf")
	if idx := strings.Index(stem, "-of-"); idx > 6 {
		if pre := stem[:idx]; len(pre) > 6 && pre[len(pre)-6] == '-' {
			allDigits := true
			for _, ch := range pre[len(pre)-5:] {
				if ch < '0' || ch > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				stem = pre[:len(pre)-6]
			}
		}
	}
	if stem == "mmproj" || stem == "imatrix" || stem == "lora-adapter" {
		return true
	}
	for _, pfx := range []string{"mtp-", "mmproj-", "eagle3-", "dspark-", "dflash-", "draft-", "lora-adapter-"} {
		if strings.HasPrefix(stem, pfx) {
			return true
		}
	}
	for _, sfx := range []string{"-mmproj", "-eagle3", "-draft", "-lora"} {
		if strings.HasSuffix(stem, sfx) {
			return true
		}
	}
	for _, mid := range []string{"-mmproj-", "-eagle3-", "-draft-", "-lora-"} {
		if strings.Contains(stem, mid) {
			return true
		}
	}
	return (strings.HasPrefix(stem, "imatrix-") || strings.HasSuffix(stem, "-imatrix") || strings.Contains(stem, "-imatrix-")) && !hasGGUFQuantToken(stem)
}

func hasGGUFQuantToken(stem string) bool {
	for _, tok := range strings.FieldsFunc(stem, func(r rune) bool { return r == '-' || r == '.' }) {
		switch tok {
		case "f16", "bf16", "f32", "fp16", "fp32", "mxfp4", "nvfp4":
			return true
		}
		if len(tok) >= 3 && tok[0] == 'q' && tok[1] >= '1' && tok[1] <= '8' && tok[2] == '_' {
			return true
		}
		if len(tok) >= 4 && (tok[:2] == "iq" || tok[:2] == "tq") && tok[2] >= '1' && tok[2] <= '8' && tok[3] == '_' {
			return true
		}
	}
	return false
}

func IsAuxiliaryGGUF(ggufPath string, metadata map[string]any, tensorCount *int64) bool {
	if isAuxiliaryGGUFPath(ggufPath) {
		return true
	}
	var doc struct {
		Path string `json:"path"`
	}
	if readSiblingSourceJSON(ggufPath, false, &doc) && isAuxiliaryGGUFPath(doc.Path) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(strAt(metadata, "general.type"))) {
	case "projector", "adapter", "imatrix":
		return true
	}
	arch := strings.ToLower(strings.TrimSpace(strAt(metadata, "general.architecture")))
	if arch == "clip" || strings.HasSuffix(arch, "-mtp") {
		return true
	}
	if sc, ok := asInt64(metadata["split.count"]); ok && sc > 1 || arch == "" || tensorCount == nil {
		return false
	}
	bc, ok := asInt64(metadata[strAt(metadata, "general.architecture")+".block_count"])
	return ok && bc >= 4 && *tensorCount > 0 && *tensorCount < bc
}

func IsSecondarySplitGGUFMetadata(metadata map[string]any) bool {
	sc, okC := asInt64(metadata["split.count"])
	sn, okN := asInt64(metadata["split.no"])
	return okC && sc > 1 && okN && sn > 0
}

func HasGGUFMagic(path string) bool {
	p := strings.TrimSpace(path)
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 8 {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [8]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[:4]) != "GGUF" {
		return false
	}
	ver := binary.LittleEndian.Uint32(hdr[4:8])
	return ver == 2 || ver == 3
}

func IsGGUFPath(raw string) bool {
	if pathSuffixLower(raw, false) == ".gguf" {
		return true
	}
	return HasGGUFMagic(raw)
}
