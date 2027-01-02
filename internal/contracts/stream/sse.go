package stream

import (
	"bytes"
	"errors"
	"strings"
	"unicode/utf8"
)

var ErrInvalidUTF8 = errors.New("invalid utf-8 sequence")

type IncrementalUTF8Decoder struct {
	carry []byte
}

func (d *IncrementalUTF8Decoder) PendingLen() int {
	return len(d.carry)
}

func (d *IncrementalUTF8Decoder) Decode(raw []byte, final bool) (string, error) {
	if len(d.carry) == 0 && len(raw) == 0 {
		return "", nil
	}
	buf := raw
	if len(d.carry) > 0 {
		buf = make([]byte, len(d.carry)+len(raw))
		copy(buf, d.carry)
		copy(buf[len(d.carry):], raw)
		d.carry = nil
	}
	var out strings.Builder
	out.Grow(len(buf))
	for i := 0; i < len(buf); {
		if buf[i] < utf8.RuneSelf {
			out.WriteByte(buf[i])
			i++
			continue
		}
		if !utf8.FullRune(buf[i:]) {
			if final {
				return "", ErrInvalidUTF8
			}
			d.carry = append([]byte(nil), buf[i:]...)
			return out.String(), nil
		}
		r, sz := utf8.DecodeRune(buf[i:])
		if r == utf8.RuneError && sz == 1 {
			return "", ErrInvalidUTF8
		}
		out.WriteRune(r)
		i += sz
	}
	return out.String(), nil
}

type SSEEvent struct {
	Event string
	Data  string
}

type SSEOptions struct {
	ValidateUTF8       bool
	MaxBufferBytes     int
	StrictEOF          bool
	DropEmptyData      bool
	ErrorFactory       func(reason string) error
	TooLargeReason     string
	IncompleteReason   string
	InvalidFieldReason string
	AllowedPrefixes    []string
	UTF8Reason         string
}

type SSEDecoder struct {
	utf8          IncrementalUTF8Decoder
	buf           []byte
	eventName     string
	dataLines     []string
	frameBytes    int
	validateUTF8  bool
	maxBytes      int
	strictEOF     bool
	dropEmptyData bool
	errFactory    func(string) error
	tooLarge      string
	incomplete    string
	invalidField  string
	allowed       []string
	utf8Reason    string
}

func NewSSEDecoder(opts SSEOptions) *SSEDecoder {
	factory := opts.ErrorFactory
	if factory == nil {
		factory = func(reason string) error { return errors.New(reason) }
	}
	tooLarge := opts.TooLargeReason
	if tooLarge == "" {
		tooLarge = "sse_event_too_large"
	}
	incomplete := opts.IncompleteReason
	if incomplete == "" {
		incomplete = "incomplete_sse_event"
	}
	return &SSEDecoder{
		validateUTF8:  opts.ValidateUTF8,
		maxBytes:      opts.MaxBufferBytes,
		strictEOF:     opts.StrictEOF,
		dropEmptyData: opts.DropEmptyData,
		errFactory:    factory,
		tooLarge:      tooLarge,
		incomplete:    incomplete,
		invalidField:  opts.InvalidFieldReason,
		allowed:       append([]string(nil), opts.AllowedPrefixes...),
		utf8Reason:    opts.UTF8Reason,
	}
}

func (d *SSEDecoder) decodeUTF8(raw []byte, final bool) (string, error) {
	s, err := d.utf8.Decode(raw, final)
	if err != nil {
		if d.utf8Reason != "" {
			return "", d.errFactory(d.utf8Reason)
		}
		return "", err
	}
	return s, nil
}

func (d *SSEDecoder) Feed(raw []byte) ([]SSEEvent, error) {
	if d.validateUTF8 {
		decoded, err := d.decodeUTF8(raw, false)
		if err != nil {
			return nil, err
		}
		d.buf = append(d.buf, decoded...)
	} else {
		d.buf = append(d.buf, raw...)
	}
	var events []SSEEvent
	for {
		idx := bytes.IndexByte(d.buf, '\n')
		if idx < 0 {
			break
		}
		rawLine := d.buf[:idx]
		d.buf = d.buf[idx+1:]
		if len(d.buf) == 0 {
			d.buf = nil
		}
		if d.maxBytes > 0 {
			d.frameBytes += len(rawLine) + 1
			if d.frameBytes > d.maxBytes {
				return nil, d.errFactory(d.tooLarge)
			}
		}
		line := strings.TrimSuffix(string(rawLine), "\r")
		ev, ok, err := d.acceptLine(line)
		if err != nil {
			return nil, err
		}
		if ok {
			events = append(events, ev)
		}
	}
	if d.maxBytes > 0 {
		pending := len(d.buf)
		if d.validateUTF8 {
			pending += d.utf8.PendingLen()
		}
		if d.frameBytes+pending > d.maxBytes {
			return nil, d.errFactory(d.tooLarge)
		}
	}
	return events, nil
}

func (d *SSEDecoder) Finish() ([]SSEEvent, error) {
	if d.validateUTF8 {
		tail, err := d.decodeUTF8(nil, true)
		if err != nil {
			return nil, err
		}
		if tail != "" {
			d.buf = append(d.buf, tail...)
		}
	}
	if d.strictEOF {
		if len(d.buf) > 0 || len(d.dataLines) > 0 || d.eventName != "" {
			return nil, d.errFactory(d.incomplete)
		}
		return nil, nil
	}
	var out []SSEEvent
	if len(d.buf) > 0 {
		line := strings.TrimSuffix(string(d.buf), "\r")
		d.buf = nil
		ev, ok, err := d.acceptLine(line)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, ev)
		}
	}
	if ev, ok := d.flushEvent(); ok {
		out = append(out, ev)
	}
	d.frameBytes = 0
	return out, nil
}

func (d *SSEDecoder) acceptLine(line string) (SSEEvent, bool, error) {
	if line == "" {
		ev, ok := d.flushEvent()
		d.frameBytes = 0
		return ev, ok, nil
	}
	if strings.HasPrefix(line, "data:") {
		d.dataLines = append(d.dataLines, strings.TrimPrefix(line[5:], " "))
		return SSEEvent{}, false, nil
	}
	if d.invalidField != "" && !hasAnyPrefix(line, d.allowed) {
		return SSEEvent{}, false, d.errFactory(d.invalidField)
	}
	if strings.HasPrefix(line, ":") {
		return SSEEvent{}, false, nil
	}
	if strings.HasPrefix(line, "event:") {
		d.eventName = strings.TrimPrefix(line[6:], " ")
		return SSEEvent{}, false, nil
	}
	if !d.strictEOF && d.invalidField == "" {
		if line == "data" {
			d.dataLines = append(d.dataLines, "")
		} else if line == "event" {
			d.eventName = ""
		}
	}
	return SSEEvent{}, false, nil
}

func (d *SSEDecoder) flushEvent() (SSEEvent, bool) {
	if len(d.dataLines) == 0 {
		d.eventName = ""
		return SSEEvent{}, false
	}
	ev := SSEEvent{
		Event: d.eventName,
		Data:  strings.Join(d.dataLines, "\n"),
	}
	d.eventName = ""
	d.dataLines = d.dataLines[:0]
	if d.dropEmptyData && ev.Data == "" {
		return SSEEvent{}, false
	}
	return ev, true
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
