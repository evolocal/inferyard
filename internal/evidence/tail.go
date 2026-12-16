package evidence

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

var ErrTruncated = errors.New("evidence stream truncated; restart with an empty cursor")

type Cursor struct {
	Offset int64
	Seq    int64
}
type Record struct {
	Seq       int64           `json:"seq"`
	Phase     string          `json:"phase"`
	EventType string          `json:"event_type,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

func Tail(path string, cursor Cursor) ([]Record, Cursor, error) {
	if cursor.Offset < 0 || cursor.Seq < 0 {
		return nil, cursor, errors.New("negative cursor")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, cursor, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, cursor, err
	}
	if info.Size() < cursor.Offset {
		return nil, cursor, ErrTruncated
	}
	if cursor.Offset > 0 {
		var last [1]byte
		if _, err = f.ReadAt(last[:], cursor.Offset-1); err != nil {
			return nil, cursor, err
		}
		if last[0] != '\n' {
			return nil, cursor, errors.New("cursor is not at a line boundary")
		}
	}
	if _, err = f.Seek(cursor.Offset, io.SeekStart); err != nil {
		return nil, cursor, err
	}
	return tailStream(f, cursor)
}

// TailLog reads records from logicalName under dir starting at cursor, transparently handling
// both plain *.jsonl (via seek) and gzip-compressed *.jsonl.gz logs.
func TailLog(dir, logicalName string, cursor Cursor) ([]Record, Cursor, error) {
	if cursor.Offset < 0 || cursor.Seq < 0 {
		return nil, cursor, errors.New("negative cursor")
	}
	phys, compressed, exists, err := ResolveLogName(dir, logicalName)
	if err != nil {
		return nil, cursor, err
	}
	if !exists {
		return nil, cursor, &os.PathError{
			Op:   "open",
			Path: filepath.Join(dir, CanonicalLogName(logicalName)),
			Err:  os.ErrNotExist,
		}
	}
	if !compressed {
		return Tail(filepath.Join(dir, phys), cursor)
	}
	rc, _, err := OpenLog(dir, phys)
	if err != nil {
		return nil, cursor, err
	}
	if cursor.Offset > 0 {
		if cursor.Offset > 1 {
			if _, err := io.CopyN(io.Discard, rc, cursor.Offset-1); err != nil {
				_ = rc.Close()
				if errors.Is(err, io.EOF) {
					return nil, cursor, ErrTruncated
				}
				return nil, cursor, err
			}
		}
		var last [1]byte
		if _, err := io.ReadFull(rc, last[:]); err != nil {
			_ = rc.Close()
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, cursor, ErrTruncated
			}
			return nil, cursor, err
		}
		if last[0] != '\n' {
			_ = rc.Close()
			return nil, cursor, errors.New("cursor is not at a line boundary")
		}
	}
	records, nextCursor, readErr := tailStream(rc, cursor)
	closeErr := rc.Close()
	if readErr != nil {
		return records, nextCursor, readErr
	}
	if closeErr != nil {
		return records, nextCursor, closeErr
	}
	return records, nextCursor, nil
}

func tailStream(r io.Reader, cursor Cursor) ([]Record, Cursor, error) {
	reader := bufio.NewReader(r)
	var records []Record
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			return records, cursor, nil
		}
		if err != nil {
			return records, cursor, err
		}
		var record Record
		trimmed := bytes.TrimSpace(line)
		if !utf8.Valid(trimmed) || len(trimmed) == 0 || trimmed[0] != '{' {
			return records, cursor, fmt.Errorf("invalid JSONL at offset %d", cursor.Offset)
		}
		if err = json.Unmarshal(trimmed, &record); err != nil {
			return records, cursor, fmt.Errorf("offset %d: %w", cursor.Offset, err)
		}
		if record.Seq <= cursor.Seq {
			return records, cursor, fmt.Errorf("non-increasing seq %d at offset %d", record.Seq, cursor.Offset)
		}
		record.Raw = append(json.RawMessage(nil), trimmed...)
		records = append(records, record)
		cursor.Offset += int64(len(line))
		cursor.Seq = record.Seq
	}
}
