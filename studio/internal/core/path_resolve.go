package core

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
)

const (
	ReplayCapacity    = 2048
	HeartbeatInterval = 15 * time.Second
	ProgressInterval  = 500 * time.Millisecond
)

type Event struct {
	ID   uint64
	Type string
	Data json.RawMessage
}

type EventBus struct {
	mu     sync.Mutex
	next   uint64
	baseID uint64
	ring   []Event
	wake   map[chan struct{}]struct{}
}

func isCoalescableEventKind(kind string) bool {
	switch kind {
	case "run.progress", "run.resources", "services.memory", "device.memory", "chat.updated", "download.progress":
		return true
	default:
		return false
	}
}

func NewEventBus() *EventBus {
	return &EventBus{next: uint64(time.Now().UnixNano()), wake: map[chan struct{}]struct{}{}}
}

func (b *EventBus) Publish(kind string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	if b.baseID == 0 {
		b.baseID = b.next
	}
	if isCoalescableEventKind(kind) {
		for i := len(b.ring) - 1; i >= 0; i-- {
			if b.ring[i].Type == kind {
				copy(b.ring[i:], b.ring[i+1:])
				last := len(b.ring) - 1
				b.ring[last] = Event{}
				b.ring = b.ring[:last]
				break
			}
		}
	}
	b.ring = append(b.ring, Event{b.next, kind, data})
	if len(b.ring) > ReplayCapacity {
		excess := len(b.ring) - ReplayCapacity
		copy(b.ring, b.ring[excess:])
		clear(b.ring[ReplayCapacity:])
		b.ring = b.ring[:ReplayCapacity]
		b.baseID = b.ring[0].ID
	}
	for ch := range b.wake {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

func (b *EventBus) Subscribe() (<-chan struct{}, func(), uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan struct{}, 1)
	b.wake[ch] = struct{}{}
	return ch, func() { b.mu.Lock(); delete(b.wake, ch); b.mu.Unlock() }, b.next
}

func (b *EventBus) Since(id uint64) ([]Event, bool, uint64) { return b.since(id, true) }
func (b *EventBus) After(id uint64) ([]Event, bool, uint64) { return b.since(id, false) }

func (b *EventBus) since(id uint64, strict bool) ([]Event, bool, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	minID := b.baseID
	if minID == 0 && len(b.ring) > 0 {
		minID = b.ring[0].ID
	}
	if id > b.next || (minID > 0 && id < minID && (strict || id+1 < minID)) || (len(b.ring) == 0 && id != b.next) {
		return nil, true, b.next
	}
	out := []Event{}
	for _, e := range b.ring {
		if e.ID > id {
			out = append(out, e)
		}
	}
	return out, false, b.next
}

// Recent returns up to limit most recent buffered events along with the latest sequence ID.
func (b *EventBus) Recent(limit int) ([]Event, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if limit <= 0 || len(b.ring) == 0 {
		return []Event{}, b.next
	}
	start := 0
	if len(b.ring) > limit {
		start = len(b.ring) - limit
	}
	out := make([]Event, len(b.ring)-start)
	copy(out, b.ring[start:])
	return out, b.next
}

func ptr[T any](v T) *T { return &v }

func cloneValPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6], b[8] = (b[6]&15)|64, (b[8]&63)|128
	return hex.EncodeToString(b[:])
}

func clone[T any](v T) T {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return v
	}
	return deepCloneValue(rv).Interface().(T)
}

func needsDeepClone(k reflect.Kind) bool {
	switch k {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Struct, reflect.Interface, reflect.Array:
		return true
	default:
		return false
	}
}

func deepCloneValue(v reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		dst := reflect.New(v.Type().Elem())
		dst.Elem().Set(deepCloneValue(v.Elem()))
		return dst
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		dst := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		if !needsDeepClone(v.Type().Elem().Kind()) {
			reflect.Copy(dst, v)
		} else {
			for i := range v.Len() {
				dst.Index(i).Set(deepCloneValue(v.Index(i)))
			}
		}
		return dst
	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		dst := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			dst.SetMapIndex(deepCloneValue(it.Key()), deepCloneValue(it.Value()))
		}
		return dst
	case reflect.Struct:
		dst := reflect.New(v.Type()).Elem()
		dst.Set(v)
		for i := range v.NumField() {
			if f := dst.Field(i); f.CanSet() && needsDeepClone(f.Kind()) {
				f.Set(deepCloneValue(v.Field(i)))
			}
		}
		return dst
	case reflect.Array:
		dst := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			dst.Index(i).Set(deepCloneValue(v.Index(i)))
		}
		return dst
	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		return deepCloneValue(v.Elem())
	default:
		return v
	}
}

func writeFileAtomic(dir, destPath string, payload []byte, mode os.FileMode) error {
	return writeFileTempCommit(dir, destPath, payload, mode, true, false)
}

func writeFileAtomicPath(destPath string, payload []byte, dirMode, fileMode os.FileMode) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	return writeFileTempCommit(dir, destPath, payload, fileMode, true, false)
}

func writeFileExclusive(destPath string, payload []byte, dirMode, fileMode os.FileMode) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	return writeFileTempCommit(dir, destPath, payload, fileMode, true, true)
}

func writeFileTempCommit(dir, destPath string, payload []byte, mode os.FileMode, syncFile, exclusive bool) error {
	tmp, err := os.CreateTemp(dir, ".inferyard-atomic-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpPath) }
	if mode != 0 {
		if err := tmp.Chmod(mode); err != nil {
			cleanup()
			return err
		}
	}
	if _, err := tmp.Write(payload); err != nil {
		cleanup()
		return err
	}
	if syncFile {
		if err := tmp.Sync(); err != nil {
			cleanup()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if exclusive {
		err = os.Link(tmpPath, destPath)
		_ = os.Remove(tmpPath)
		return err
	}
	if err := renameRetryWindows(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func Resolve(root, path string) (string, error) {
	if root == "" || path == "" || strings.ContainsRune(path, 0) {
		return "", errors.New("invalid path")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	root, e := canonical(root)
	if e != nil {
		return "", e
	}
	path, e = canonical(path)
	if e != nil {
		return "", e
	}
	if rel, err := filepath.Rel(root, path); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("outside root")
	}
	return path, nil
}

func canonical(p string) (string, error) {
	p = filepath.Clean(p)
	if resolved, e := filepath.EvalSymlinks(p); e == nil {
		return resolved, nil
	} else if !os.IsNotExist(e) {
		return "", e
	} else if parent := filepath.Dir(p); parent == p {
		return "", e
	} else if r, pe := canonical(parent); pe != nil {
		return "", pe
	} else {
		return filepath.Join(r, filepath.Base(p)), nil
	}
}
