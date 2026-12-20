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
	ggufKeepKeys     = map[string]bool{"general.name": true, "general.architecture": true, "general.file_type": true, "split.no": true, "split.count": true, "split.tensors.count": true, "tokenizer.chat_template": true, "tokenizer.chat_template.default": true}
	ggufScalarSizes  = map[uint32]uint64{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}
)

type ggufReader struct {
	ctx     context.Context
	f       *os.File
	br      *bufio.Reader
	pos     int64
	bound   int64
	scratch [8]byte
}

func (r *ggufReader) checkCanceled() error {
	if r.ctx != nil {
		return r.ctx.Err()
	}
	return nil
}

func (r *ggufReader) readInto(buf []byte) error {
	n := uint64(len(buf))
	if n > uint64(r.bound) || r.pos > r.bound-int64(n) {
		return errors.New("gguf_metadata_bounds")
	}
	if _, err := io.ReadFull(r.br, buf); err != nil {
		return errors.New("truncated_gguf_metadata")
	}
	r.pos += int64(n)
	return nil
}

func (r *ggufReader) skipBytes(n uint64) error {
	if n > uint64(r.bound) || r.pos > r.bound-int64(n) {
		return errors.New("gguf_metadata_bounds")
	}
	if n == 0 {
		return nil
	}
	target := r.pos + int64(n)
	if n <= uint64(r.br.Buffered()) || n <= ggufReadBufferSize {
		if _, err := r.br.Discard(int(n)); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return errors.New("truncated_gguf_metadata")
			}
			return err
		}
		r.pos = target
		return nil
	}
	if _, err := r.f.Seek(target, io.SeekStart); err != nil {
		return err
	}
	r.br.Reset(r.f)
	r.pos = target
	return nil
}

func (r *ggufReader) readU32() (uint32, error) {
	b := r.scratch[:4]
	if err := r.readInto(b); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func (r *ggufReader) readU64() (uint64, error) {
	b := r.scratch[:8]
	if err := r.readInto(b); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(b), nil
}

func (r *ggufReader) readScalar(kind uint32, keep bool) (any, error) {
	sz, ok := ggufScalarSizes[kind]
	if !ok {
		return nil, errors.New("unsupported_gguf_value_type")
	}
	if !keep {
		return nil, r.skipBytes(sz)
	}
	b := r.scratch[:sz]
	if err := r.readInto(b); err != nil {
		return nil, err
	}
	switch kind {
	case 0:
		return int64(b[0]), nil
	case 1:
		return int64(int8(b[0])), nil
	case 2:
		return int64(binary.LittleEndian.Uint16(b)), nil
	case 3:
		return int64(int16(binary.LittleEndian.Uint16(b))), nil
	case 4:
		return int64(binary.LittleEndian.Uint32(b)), nil
	case 5:
		return int64(int32(binary.LittleEndian.Uint32(b))), nil
	case 6:
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(b))), nil
	case 7:
		return b[0] != 0, nil
	case 10:
		if u := binary.LittleEndian.Uint64(b); u <= math.MaxInt64 {
			return int64(u), nil
		} else {
			return u, nil
		}
	case 11:
		return int64(binary.LittleEndian.Uint64(b)), nil
	case 12:
		return math.Float64frombits(binary.LittleEndian.Uint64(b)), nil
	}
	return nil, errors.New("unsupported_gguf_value_type")
}

func (r *ggufReader) readString(keep bool) (string, error) {
	n, err := r.readU64()
	if err != nil {
		return "", err
	}
	if n > ggufMaxStringBytes {
		return "", errors.New("gguf_string_too_large")
	}
	if !keep {
		return "", r.skipBytes(n)
	}
	raw := make([]byte, n)
	if err := r.readInto(raw); err != nil {
		return "", err
	}
	if !utf8.Valid(raw) {
		return "", errors.New("invalid_gguf_utf8")
	}
	return string(raw), nil
}

func (r *ggufReader) readValue(kind uint32, keep bool) (any, error) {
	if _, ok := ggufScalarSizes[kind]; ok {
		return r.readScalar(kind, keep)
	}
	if kind == 8 {
		s, err := r.readString(keep)
		if err != nil || !keep {
			return nil, err
		}
		return s, nil
	}
	if kind != 9 {
		return nil, errors.New("unsupported_gguf_value_type")
	}
	itemKind, err := r.readU32()
	if err != nil {
		return nil, err
	}
	count, err := r.readU64()
	if err != nil {
		return nil, err
	}
	if count > ggufMaxArrayItems || itemKind == 9 {
		return nil, errors.New("unsupported_gguf_array")
	}
	if elemSize, ok := ggufScalarSizes[itemKind]; ok {
		if count > 0 && elemSize > uint64(r.bound)/count {
			return nil, errors.New("gguf_metadata_bounds")
		}
		if !keep || count > ggufMaxKeptScalarArrayItems {
			return nil, r.skipBytes(count * elemSize)
		}
		items := make([]any, 0, count)
		for i := uint64(0); i < count; i++ {
			if i&255 == 0 {
				if err := r.checkCanceled(); err != nil {
					return nil, err
				}
			}
			val, err := r.readScalar(itemKind, true)
			if err != nil {
				return nil, err
			}
			items = append(items, val)
		}
		return items, nil
	}
	if itemKind == 8 {
		for i := uint64(0); i < count; i++ {
			if i&255 == 0 {
				if err := r.checkCanceled(); err != nil {
					return nil, err
				}
			}
			if _, err := r.readString(false); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	return nil, errors.New("unsupported_gguf_value_type")
}

func openGGUFHeader(ctx context.Context, path string) (r *ggufReader, tensors, kvCount uint64, err error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, 0, 0, ctx.Err()
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, 0, err
	}
	r = &ggufReader{ctx: ctx, f: f, br: bufio.NewReaderSize(f, ggufReadBufferSize), bound: min(info.Size(), ggufMetadataLimit)}
	var magic [4]byte
	if err = r.readInto(magic[:]); err != nil {
		return nil, 0, 0, err
	}
	ver, err := r.readU32()
	if err != nil {
		return nil, 0, 0, err
	}
	if string(magic[:]) != "GGUF" || (ver != 2 && ver != 3) {
		return nil, 0, 0, errors.New("unsupported_gguf_header")
	}
	if tensors, err = r.readU64(); err != nil {
		return nil, 0, 0, err
	}
	if kvCount, err = r.readU64(); err != nil {
		return nil, 0, 0, err
	}
	if kvCount > ggufMaxKVCount {
		return nil, 0, 0, errors.New("invalid_gguf_header")
	}
	return r, tensors, kvCount, nil
}

// ReadGGUFMetadata reads bounded GGUF v2/v3 metadata matching platforms/gguf_metadata.py.
func ReadGGUFMetadata(path string, extraKeys ...string) (map[string]any, error) {
	return ReadGGUFMetadataContext(context.Background(), path, extraKeys...)
}

// ReadGGUFMetadataContext reads bounded GGUF v2/v3 metadata while honoring ctx cancellation.
func ReadGGUFMetadataContext(ctx context.Context, path string, extraKeys ...string) (map[string]any, error) {
	meta, _, _, err := ReadGGUFMetadataWithTensorCount(ctx, path, extraKeys...)
	return meta, err
}

// ReadGGUFMetadataWithTensorCount reads bounded GGUF v2/v3 metadata and header tensor count in one open.
func ReadGGUFMetadataWithTensorCount(ctx context.Context, path string, extraKeys ...string) (map[string]any, int64, bool, error) {
	r, tensors, count, err := openGGUFHeader(ctx, path)
	if err != nil {
		return nil, 0, false, err
	}
	defer r.f.Close()

	extraSet := make(map[string]bool, len(extraKeys))
	for _, k := range extraKeys {
		extraSet[k] = true
	}
	metadata, seen := map[string]any{}, make(map[string]bool, int(min(count, 1024)))
	for i := uint64(0); i < count; i++ {
		if err := r.checkCanceled(); err != nil {
			return nil, 0, false, err
		}
		key, err := r.readString(true)
		if err != nil {
			return nil, 0, false, err
		}
		kind, err := r.readU32()
		if err != nil {
			return nil, 0, false, err
		}
		if seen[key] {
			return nil, 0, false, errors.New("duplicate_gguf_metadata_key")
		}
		seen[key] = true
		if extraSet[key] && kind == 9 {
			return nil, 0, false, errors.New("unsupported_gguf_metadata_array")
		}
		keep := ggufKeepKeys[key] || extraSet[key]
		for _, suf := range ggufKeepSuffixes {
			if keep || strings.HasSuffix(key, suf) {
				keep = true
				break
			}
		}
		val, err := r.readValue(kind, keep)
		if err != nil {
			return nil, 0, false, err
		}
		if keep && val != nil {
			metadata[key] = val
		}
	}
	if tensors == 0 && !isMetadataOnlyPrimarySplitGGUF(metadata) {
		return nil, 0, false, errors.New("invalid_gguf_header")
	}
	if tensors > 0 && tensors <= math.MaxInt64 {
		return metadata, int64(tensors), true, nil
	}
	return metadata, 0, false, nil
}

// GGUFHasTensor checks whether a GGUF v2/v3 file's tensor table contains tensorName.
func GGUFHasTensor(ctx context.Context, path, tensorName string) (bool, error) {
	r, tensors, kvCount, err := openGGUFHeader(ctx, path)
	if err != nil {
		return false, err
	}
	defer r.f.Close()

	meta := map[string]any{}
	for i := uint64(0); i < kvCount; i++ {
		if i&255 == 0 {
			if err := r.checkCanceled(); err != nil {
				return false, err
			}
		}
		key, err := r.readString(tensors == 0)
		if err != nil {
			return false, err
		}
		kind, err := r.readU32()
		if err != nil {
			return false, err
		}
		keep := tensors == 0 && (key == "split.count" || key == "split.no" || key == "split.tensors.count")
		val, err := r.readValue(kind, keep)
		if err != nil {
			return false, err
		}
		if keep && val != nil {
			meta[key] = val
		}
	}
	if tensors == 0 {
		if !isMetadataOnlyPrimarySplitGGUF(meta) {
			return false, errors.New("invalid_gguf_header")
		}
		return false, nil
	}
	for i := uint64(0); i < tensors; i++ {
		if i&255 == 0 {
			if err := r.checkCanceled(); err != nil {
				return false, err
			}
		}
		name, err := r.readString(true)
		if err != nil {
			return false, err
		}
		if name == tensorName {
			return true, nil
		}
		nDims, err := r.readU32()
		if err != nil {
			return false, err
		}
		if err := r.skipBytes(uint64(nDims)*8 + 12); err != nil {
			return false, err
		}
	}
	return false, nil
}

func isMetadataOnlyPrimarySplitGGUF(metadata map[string]any) bool {
	sc, okC := asInt64(metadata["split.count"])
	stc, okT := asInt64(metadata["split.tensors.count"])
	if !isStrictInt(metadata["split.count"]) || !okC || sc <= 1 || !isStrictInt(metadata["split.tensors.count"]) || !okT || stc <= 0 {
		return false
	}
	if snVal, hasNo := metadata["split.no"]; hasNo {
		sn, okN := asInt64(snVal)
		return isStrictInt(snVal) && okN && sn == 0
	}
	return true
}

// ReadGGUFTensorCount reads the 16-byte GGUF header prefix to obtain declared tensor count.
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
	if (ver != 2 && ver != 3) || tensors == 0 || tensors > math.MaxInt64 {
		return 0, false
	}
	return int64(tensors), true
}

// IsPrismGGUFFileType reports whether fileType is a PrismML-specific GGUF type (141 or 143).
func IsPrismGGUFFileType(fileType any) bool {
	iv, ok := asInt64(fileType)
	return isStrictInt(fileType) && ok && (iv == 141 || iv == 143)
}

func sourceJSONHasMTPPath(ggufPath string) bool {
	sourcePath := filepath.Join(filepath.Dir(ggufPath), "source.json")
	info, err := os.Lstat(sourcePath)
	if err != nil || info.Size() > ggufMaxSourceBytes {
		return false
	}
	raw, err := os.ReadFile(sourcePath)
	var doc struct {
		Path string `json:"path"`
	}
	if err != nil || json.Unmarshal(raw, &doc) != nil || doc.Path == "" {
		return false
	}
	var parts []string
	for _, seg := range strings.Split(strings.ReplaceAll(doc.Path, `\`, "/"), "/") {
		if seg != "" {
			parts = append(parts, strings.ToLower(seg))
		}
	}
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts[:len(parts)-1] {
		if p == "mtp" {
			return true
		}
	}
	return strings.HasPrefix(parts[len(parts)-1], "mtp-")
}

// IsAuxiliaryGGUF reports whether ggufPath is an MTP draft/sidecar weight rather than a standalone model.
func IsAuxiliaryGGUF(ggufPath string, metadata map[string]any, tensorCount *int64) bool {
	if strings.HasPrefix(strings.ToLower(filepath.Base(ggufPath)), "mtp-") || sourceJSONHasMTPPath(ggufPath) {
		return true
	}
	arch := stringVal(metadata["general.architecture"])
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(arch)), "-mtp") {
		return true
	}
	if sc, ok := asInt64(metadata["split.count"]); ok && isStrictInt(metadata["split.count"]) && sc > 1 {
		return false
	}
	if arch == "" || tensorCount == nil {
		return false
	}
	bc, ok := asInt64(metadata[arch+".block_count"])
	return ok && isStrictInt(metadata[arch+".block_count"]) && bc >= 4 && *tensorCount > 0 && *tensorCount < bc
}

// IsSecondarySplitGGUFMetadata reports whether GGUF metadata indicates a non-primary split shard.
func IsSecondarySplitGGUFMetadata(metadata map[string]any) bool {
	sc, okC := asInt64(metadata["split.count"])
	sn, okN := asInt64(metadata["split.no"])
	return okC && isStrictInt(metadata["split.count"]) && sc > 1 && okN && isStrictInt(metadata["split.no"]) && sn > 0
}
