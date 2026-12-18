package mygol10n

import (
	"bytes"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	mygoi18n "github.com/egoist/mygo/i18n"
	_ "github.com/egoist/mygo/locales/zh-Hans"

	"inferyard/studio/internal/l10n"
)

var catalog *mygoi18n.Catalog

func init() {
	cat, err := mygoi18n.NewCatalog(lazyLocaleFS{}, l10n.LanguageEn)
	if err != nil {
		panic(fmt.Sprintf("mygol10n: new catalog: %v", err))
	}
	catalog = cat
	mygoi18n.Register(catalog)
	l10n.SetLocaleProvider(mygoi18n.Locale)
}

// Catalog returns the registered MyGo i18n catalog for GUI consumers and tests.
func Catalog() *mygoi18n.Catalog {
	return catalog
}

// lazyLocaleFS exposes "<lang>.json" entries to mygoi18n.NewCatalog without
// reading, parsing, or marshaling any embedded l10n JSON during package init.
// Each language payload is built on demand only if a caller formats through
// mygoi18n.Catalog.
type lazyLocaleFS struct{}

var (
	_ fs.FS         = lazyLocaleFS{}
	_ fs.ReadDirFS  = lazyLocaleFS{}
	_ fs.ReadFileFS = lazyLocaleFS{}
)

func (lazyLocaleFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	langs := l10n.SupportedLanguages()
	entries := make([]fs.DirEntry, 0, len(langs))
	for _, lang := range langs {
		entries = append(entries, lazyDirEntry{name: lang + ".json"})
	}
	return entries, nil
}

func (lazyLocaleFS) ReadFile(name string) ([]byte, error) {
	lang, ok := localeFromFilename(name)
	if !ok {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return l10n.BuildLocaleJSON(lang)
}

func (f lazyLocaleFS) Open(name string) (fs.File, error) {
	if name == "." {
		entries, err := f.ReadDir(".")
		if err != nil {
			return nil, err
		}
		return &lazyDirFile{entries: entries}, nil
	}
	data, err := f.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return &lazyMemFile{
		name:   name,
		reader: bytes.NewReader(data),
		size:   int64(len(data)),
	}, nil
}

func localeFromFilename(name string) (string, bool) {
	if !fs.ValidPath(name) || !strings.HasSuffix(name, ".json") {
		return "", false
	}
	lang := strings.TrimSuffix(name, ".json")
	if !slices.Contains(l10n.SupportedLanguages(), lang) {
		return "", false
	}
	return lang, true
}

type lazyDirEntry struct{ name string }

func (d lazyDirEntry) Name() string               { return d.name }
func (d lazyDirEntry) IsDir() bool                { return false }
func (d lazyDirEntry) Type() fs.FileMode          { return 0 }
func (d lazyDirEntry) Info() (fs.FileInfo, error) { return lazyFileInfo{name: d.name}, nil }

type lazyFileInfo struct {
	name string
	size int64
	dir  bool
}

func (i lazyFileInfo) Name() string { return i.name }
func (i lazyFileInfo) Size() int64  { return i.size }
func (i lazyFileInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (i lazyFileInfo) ModTime() time.Time { return time.Time{} }
func (i lazyFileInfo) IsDir() bool        { return i.dir }
func (i lazyFileInfo) Sys() any           { return nil }

type lazyMemFile struct {
	name   string
	reader *bytes.Reader
	size   int64
}

func (f *lazyMemFile) Stat() (fs.FileInfo, error) {
	return lazyFileInfo{name: f.name, size: f.size}, nil
}
func (f *lazyMemFile) Read(p []byte) (int, error) { return f.reader.Read(p) }
func (f *lazyMemFile) Close() error               { return nil }

type lazyDirFile struct {
	entries []fs.DirEntry
	offset  int
}

func (d *lazyDirFile) Stat() (fs.FileInfo, error) { return lazyFileInfo{name: ".", dir: true}, nil }
func (d *lazyDirFile) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: ".", Err: fs.ErrInvalid}
}
func (d *lazyDirFile) Close() error { return nil }
func (d *lazyDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		rem := d.entries[d.offset:]
		d.offset = len(d.entries)
		return rem, nil
	}
	if d.offset >= len(d.entries) {
		return nil, fs.ErrNotExist
	}
	end := min(d.offset+n, len(d.entries))
	out := d.entries[d.offset:end]
	d.offset = end
	return out, nil
}
