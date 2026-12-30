package platforms

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
)

const (
	maxNinferDirectoryBytes uint64 = 16 * 1024 * 1024
	maxNinferTemplateBytes  int64  = 4 << 20
	ninferMagicPrefix              = "NINFER\x00"
	ninferV2HeaderBytes     int64  = 16
	ninferHeaderBytes       int64  = 32
	ninferPayloadAlignment  int64  = 4096
)

type (
	ninferContainer struct {
		version      byte
		dir          map[string]any
		payloadStart int64
		fileSize     int64
		file         *os.File
		files        []ninferFileRecord
		extents      []ninferExtent
	}
	ninferFileRecord struct {
		path         *string
		payloadBytes int64
	}
	ninferExtent struct {
		logical, physical, bytes uint64
		block, stride            uint32
	}
)

func openNinferContainer(path string) (*ninferContainer, bool) {
	st, ok := isRegFile(path)
	if !ok {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	fail := func() (*ninferContainer, bool) {
		_ = f.Close()
		return nil, false
	}
	var hdrBuf [32]byte
	n, err := io.ReadFull(f, hdrBuf[:])
	hdr := hdrBuf[:n]
	version, headerSize, dirLen, ok := parseNinferHeader(hdr, st.Size())
	if (err != nil && err != io.EOF && err != io.ErrUnexpectedEOF) || !ok {
		return fail()
	}
	rawDir := make([]byte, dirLen)
	if _, err := f.Seek(headerSize, io.SeekStart); err != nil {
		return fail()
	}
	if _, err := io.ReadFull(f, rawDir); err != nil {
		return fail()
	}
	out := &ninferContainer{version: version, file: f, fileSize: st.Size()}
	if version == 4 {
		pkg, ok := decodeNinferV4Package(rawDir, filepath.Base(path))
		if !ok {
			return fail()
		}
		out.dir, out.files, out.extents = pkg.directory, pkg.files, pkg.extents
	} else {
		dir, ok := decodeJSONObjectBytes(rawDir)
		if !ok {
			return fail()
		}
		out.dir = dir
	}
	out.payloadStart = headerSize + int64(dirLen)
	if version >= 3 {
		out.payloadStart = (out.payloadStart + ninferPayloadAlignment - 1) / ninferPayloadAlignment * ninferPayloadAlignment
	}
	if version == 4 && (len(out.files) == 0 || out.files[0].payloadBytes <= 0 ||
		out.files[0].payloadBytes > st.Size()-out.payloadStart ||
		out.payloadStart+out.files[0].payloadBytes != st.Size()) {
		return fail()
	}
	return out, true
}

func parseNinferHeader(hdr []byte, fileSize int64) (version byte, headerSize int64, dirLen uint64, ok bool) {
	if len(hdr) < 16 || string(hdr[:7]) != ninferMagicPrefix {
		return 0, 0, 0, false
	}
	version = hdr[7]
	if version != 2 && version != 3 && version != 4 {
		return 0, 0, 0, false
	}
	headerSize = ninferV2HeaderBytes
	if version >= 3 {
		headerSize = ninferHeaderBytes
	}
	if int64(len(hdr)) < headerSize {
		return 0, 0, 0, false
	}
	dirLen = binary.LittleEndian.Uint64(hdr[8:16])
	if dirLen == 0 || dirLen > maxNinferDirectoryBytes || fileSize < headerSize || uint64(fileSize-headerSize) < dirLen {
		return 0, 0, 0, false
	}
	return version, headerSize, dirLen, true
}

func (c *ninferContainer) readLogical(offset, size uint64) ([]byte, bool) {
	if c == nil || c.file == nil || size == 0 || size > uint64(maxNinferTemplateBytes) {
		return nil, false
	}
	if c.version == 4 {
		if len(c.files) != 1 || c.files[0].path != nil || offset > uint64(c.files[0].payloadBytes) || size > uint64(c.files[0].payloadBytes)-offset {
			return nil, false
		}
	} else {
		if c.fileSize < c.payloadStart {
			return nil, false
		}
		avail := uint64(c.fileSize - c.payloadStart)
		if offset > avail || size > avail-offset {
			return nil, false
		}
	}
	buf := make([]byte, size)
	if c.version != 4 || len(c.extents) == 0 {
		if _, err := c.file.ReadAt(buf, c.payloadStart+int64(offset)); err != nil {
			return nil, false
		}
		return buf, true
	}
	pos, done := offset, uint64(0)
	for done < size {
		ex := c.findExtent(pos)
		if ex == nil {
			return nil, false
		}
		local := pos - ex.logical
		n := min(size-done, ex.bytes-local)
		if ex.block != 0 {
			n = min(n, uint64(ex.block)-local%uint64(ex.block))
			local = local/uint64(ex.block)*uint64(ex.stride) + local%uint64(ex.block)
		}
		phys := ex.physical + local
		if phys > uint64(c.files[0].payloadBytes) || n > uint64(c.files[0].payloadBytes)-phys {
			return nil, false
		}
		if _, err := c.file.ReadAt(buf[done:done+n], c.payloadStart+int64(phys)); err != nil {
			return nil, false
		}
		done += n
		pos += n
	}
	return buf, true
}

func (c *ninferContainer) findExtent(pos uint64) *ninferExtent {
	for i := range c.extents {
		if pos >= c.extents[i].logical && pos-c.extents[i].logical < c.extents[i].bytes {
			return &c.extents[i]
		}
	}
	return nil
}
