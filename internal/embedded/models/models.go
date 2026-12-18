package models

import (
	_ "embed"
	"io/fs"
	"sync"

	"inferyard/internal/embedded/zipfs"
)

//go:embed assets.zip
var rawZip []byte

var (
	once sync.Once
	fsys fs.FS
)

// FS returns the read-only filesystem containing models/catalog.json and models/evidence/*.json.
func FS() fs.FS {
	once.Do(func() {
		fsys = zipfs.MustOpen(rawZip)
	})
	return fsys
}
