package config

import (
	"bufio"
	"context"
	"errors"
	"os"
)

// GGUFHasTensor checks whether a GGUF v2/v3 file's tensor table contains tensorName.
// It skips KV metadata bounded by ggufMetadataLimit without loading tensor payloads.
func GGUFHasTensor(ctx context.Context, path, tensorName string) (bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	bound := info.Size()
	if bound > ggufMetadataLimit {
		bound = ggufMetadataLimit
	}
	r := &ggufReader{ctx: ctx, f: f, br: bufio.NewReaderSize(f, ggufReadBufferSize), bound: bound}

	magic := r.scratch[:4]
	if err := r.readInto(magic); err != nil {
		return false, err
	}
	isGGUF := magic[0] == 'G' && magic[1] == 'G' && magic[2] == 'U' && magic[3] == 'F'
	version, err := r.readU32()
	if err != nil {
		return false, err
	}
	if !isGGUF || (version != 2 && version != 3) {
		return false, errors.New("unsupported_gguf_header")
	}
	tensors, err := r.readU64()
	if err != nil {
		return false, err
	}
	kvCount, err := r.readU64()
	if err != nil {
		return false, err
	}
	if kvCount > ggufMaxKVCount {
		return false, errors.New("invalid_gguf_header")
	}

	if tensors == 0 {
		meta := map[string]any{}
		for i := uint64(0); i < kvCount; i++ {
			if i&255 == 0 {
				if err := r.checkCanceled(); err != nil {
					return false, err
				}
			}
			key, err := r.readString(true)
			if err != nil {
				return false, err
			}
			kind, err := r.readU32()
			if err != nil {
				return false, err
			}
			keep := key == "split.count" || key == "split.no" || key == "split.tensors.count"
			val, err := r.readValue(kind, keep)
			if err != nil {
				return false, err
			}
			if keep && val != nil {
				meta[key] = val
			}
		}
		if !isMetadataOnlyPrimarySplitGGUF(meta) {
			return false, errors.New("invalid_gguf_header")
		}
		return false, nil
	}

	for i := uint64(0); i < kvCount; i++ {
		if i&255 == 0 {
			if err := r.checkCanceled(); err != nil {
				return false, err
			}
		}
		if _, err := r.readString(false); err != nil {
			return false, err
		}
		kind, err := r.readU32()
		if err != nil {
			return false, err
		}
		if _, err := r.readValue(kind, false); err != nil {
			return false, err
		}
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
		// Skip n_dims * uint64 dimensions + uint32 ggml_type + uint64 offset.
		if err := r.skipBytes(uint64(nDims)*8 + 4 + 8); err != nil {
			return false, err
		}
	}
	return false, nil
}
