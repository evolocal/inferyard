package config

import (
	"encoding/binary"
	"errors"
	"io"
)

func (r *ggufReader) skipStringArray(count uint64) {
	var i uint64
	for i < count {
		if r.checkCanceled() {
			return
		}
		avail := r.br.Buffered()
		if avail < 8 {
			if r.readString(false); r.err != nil {
				return
			}
			i++
			continue
		}
		buf, pErr := r.br.Peek(avail)
		if (pErr != nil && !errors.Is(pErr, io.EOF)) || len(buf) < 8 {
			if r.readString(false); r.err != nil {
				return
			}
			i++
			continue
		}
		remBound := r.bound - r.pos
		if remBound <= 0 {
			r.fail("gguf_metadata_bounds")
			return
		}
		safeLimit := len(buf)
		if remBound < int64(safeLimit) {
			safeLimit = int(remBound)
		}
		if uint64(safeLimit) > ggufMaxStringBytes {
			safeLimit = int(ggufMaxStringBytes)
		}
		win := buf[:safeLimit]
		off := 0
		for i < count {
			if r.checkCanceled() {
				break
			}
			batchEnd := min(count, i+256)
			stopped := false
			for i < batchEnd {
				if off+8 > len(win) {
					stopped = true
					break
				}
				n := binary.LittleEndian.Uint64(win[off : off+8])
				if n > uint64(len(win)-off-8) {
					stopped = true
					break
				}
				off += 8 + int(n)
				i++
			}
			if stopped {
				break
			}
		}
		if off > 0 {
			if _, dErr := r.br.Discard(off); dErr != nil {
				r.fail("truncated_gguf_metadata")
				return
			}
			r.pos += int64(off)
		}
		if r.err != nil {
			return
		}
		if i < count {
			if r.readString(false); r.err != nil {
				return
			}
			i++
		}
	}
}
