package config

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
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

var ggufKeepSuffixes = []string{
	".context_length",
	".block_count",
	".embedding_length",
	".full_attention_interval",
	".attention.head_count",
	".attention.head_count_kv",
	".attention.key_length",
	".attention.value_length",
}

func hasGGUFKeepSuffix(key string) bool {
	for _, suf := range ggufKeepSuffixes {
		if strings.HasSuffix(key, suf) {
			return true
		}
	}
	return false
}

var ggufKeepKeys = map[string]bool{
	"general.name":                    true,
	"general.architecture":            true,
	"general.file_type":               true,
	"split.no":                        true,
	"split.count":                     true,
	"split.tensors.count":             true,
	"tokenizer.chat_template":         true,
	"tokenizer.chat_template.default": true,
}

var ggufScalarSizes = map[uint32]uint64{
	0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8,
}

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
	count := uint64(len(buf))
	if count > uint64(r.bound) || r.pos > r.bound-int64(count) {
		return errors.New("gguf_metadata_bounds")
	}
	if _, err := io.ReadFull(r.br, buf); err != nil {
		return errors.New("truncated_gguf_metadata")
	}
	r.pos += int64(count)
	return nil
}

func (r *ggufReader) readBytes(count uint64) ([]byte, error) {
	if count > uint64(r.bound) || r.pos > r.bound-int64(count) {
		return nil, errors.New("gguf_metadata_bounds")
	}
	buf := make([]byte, count)
	if _, err := io.ReadFull(r.br, buf); err != nil {
		return nil, errors.New("truncated_gguf_metadata")
	}
	r.pos += int64(count)
	return buf, nil
}

func (r *ggufReader) skipBytes(count uint64) error {
	if count > uint64(r.bound) || r.pos > r.bound-int64(count) {
		return errors.New("gguf_metadata_bounds")
	}
	if count == 0 {
		return nil
	}
	target := r.pos + int64(count)
	if count <= uint64(r.br.Buffered()) || count <= ggufReadBufferSize {
		if _, err := r.br.Discard(int(count)); err != nil {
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
		u := binary.LittleEndian.Uint64(b)
		if u <= math.MaxInt64 {
			return int64(u), nil
		}
		return u, nil
	case 11:
		return int64(binary.LittleEndian.Uint64(b)), nil
	case 12:
		return math.Float64frombits(binary.LittleEndian.Uint64(b)), nil
	default:
		return nil, errors.New("unsupported_gguf_value_type")
	}
}

func (r *ggufReader) readString(keep bool) (string, error) {
	count, err := r.readU64()
	if err != nil {
		return "", err
	}
	if count > ggufMaxStringBytes {
		return "", errors.New("gguf_string_too_large")
	}
	if !keep {
		return "", r.skipBytes(count)
	}
	raw, err := r.readBytes(count)
	if err != nil {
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
	if kind == 9 {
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
			return r.readScalarArray(itemKind, count)
		}
		if itemKind == 8 {
			return nil, r.skipStringArray(count)
		}
		return nil, errors.New("unsupported_gguf_value_type")
	}
	return nil, errors.New("unsupported_gguf_value_type")
}

func (r *ggufReader) readScalarArray(itemKind uint32, count uint64) ([]any, error) {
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

func (r *ggufReader) skipStringArray(count uint64) error {
	for i := uint64(0); i < count; i++ {
		if i&255 == 0 {
			if err := r.checkCanceled(); err != nil {
				return err
			}
		}
		// Fast path: consume consecutive length-prefixed strings directly from bufio's buffer.
		if buffered := r.br.Buffered(); buffered >= 8 {
			peek, err := r.br.Peek(buffered)
			if err == nil {
				consumed := 0
				for i < count && len(peek)-consumed >= 8 {
					if i&255 == 0 && consumed > 0 {
						if err := r.checkCanceled(); err != nil {
							return err
						}
					}
					if 8 > uint64(r.bound) || r.pos+int64(consumed) > r.bound-8 {
						r.pos += int64(consumed)
						_, _ = r.br.Discard(consumed)
						return errors.New("gguf_metadata_bounds")
					}
					strLen := binary.LittleEndian.Uint64(peek[consumed : consumed+8])
					if strLen > ggufMaxStringBytes {
						r.pos += int64(consumed + 8)
						_, _ = r.br.Discard(consumed + 8)
						return errors.New("gguf_string_too_large")
					}
					if strLen > uint64(r.bound) || r.pos+int64(consumed)+8 > r.bound-int64(strLen) {
						r.pos += int64(consumed + 8)
						_, _ = r.br.Discard(consumed + 8)
						return errors.New("gguf_metadata_bounds")
					}
					step := uint64(8) + strLen
					if step > uint64(len(peek)-consumed) {
						break
					}
					consumed += int(step)
					i++
				}
				if consumed > 0 {
					if _, err := r.br.Discard(consumed); err != nil {
						return errors.New("truncated_gguf_metadata")
					}
					r.pos += int64(consumed)
					i-- // loop increment will advance i
					continue
				}
			}
		}
		if _, err := r.readString(false); err != nil {
			return err
		}
	}
	return nil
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

// ReadGGUFMetadataWithTensorCount reads bounded GGUF v2/v3 metadata and the header tensor count in one open.
func ReadGGUFMetadataWithTensorCount(ctx context.Context, path string, extraKeys ...string) (map[string]any, int64, bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	bound := info.Size()
	if bound > ggufMetadataLimit {
		bound = ggufMetadataLimit
	}
	r := &ggufReader{ctx: ctx, f: f, br: bufio.NewReaderSize(f, ggufReadBufferSize), bound: bound}

	magic := r.scratch[:4]
	if err := r.readInto(magic); err != nil {
		return nil, 0, false, err
	}
	isGGUF := magic[0] == 'G' && magic[1] == 'G' && magic[2] == 'U' && magic[3] == 'F'
	version, err := r.readU32()
	if err != nil {
		return nil, 0, false, err
	}
	if !isGGUF || (version != 2 && version != 3) {
		return nil, 0, false, errors.New("unsupported_gguf_header")
	}
	tensors, err := r.readU64()
	if err != nil {
		return nil, 0, false, err
	}
	count, err := r.readU64()
	if err != nil {
		return nil, 0, false, err
	}
	if count > ggufMaxKVCount {
		return nil, 0, false, errors.New("invalid_gguf_header")
	}

	extraSet := make(map[string]bool, len(extraKeys))
	wanted := make(map[string]bool, len(ggufKeepKeys)+len(extraKeys))
	for k := range ggufKeepKeys {
		wanted[k] = true
	}
	for _, k := range extraKeys {
		extraSet[k] = true
		wanted[k] = true
	}

	metadata := map[string]any{}
	seen := make(map[string]bool, int(min(count, 1024)))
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
		keep := wanted[key] || hasGGUFKeepSuffix(key)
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

func isMetadataOnlyPrimarySplitGGUF(metadata map[string]any) bool {
	scVal, hasCount := metadata["split.count"]
	sc, okCount := asInt64(scVal)
	if !hasCount || !isStrictInt(scVal) || !okCount || sc <= 1 {
		return false
	}
	if snVal, hasNo := metadata["split.no"]; hasNo {
		sn, okNo := asInt64(snVal)
		if !isStrictInt(snVal) || !okNo || sn != 0 {
			return false
		}
	}
	stcVal, hasTotal := metadata["split.tensors.count"]
	stc, okTotal := asInt64(stcVal)
	return hasTotal && isStrictInt(stcVal) && okTotal && stc > 0
}

// ReadGGUFTensorCount reads the 16-byte GGUF header prefix to obtain declared tensor count.
func ReadGGUFTensorCount(path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	var hdr [16]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return 0, false
	}
	if string(hdr[:4]) != "GGUF" {
		return 0, false
	}
	version := binary.LittleEndian.Uint32(hdr[4:8])
	tensors := binary.LittleEndian.Uint64(hdr[8:16])
	if (version != 2 && version != 3) || tensors == 0 || tensors > math.MaxInt64 {
		return 0, false
	}
	return int64(tensors), true
}
