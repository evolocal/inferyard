package data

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

// FS returns the read-only filesystem rooted at the runtime data assets
// (engine_fit/, local_engine/, methods.json, metrics.json, community/).
func FS() fs.FS {
	once.Do(func() {
		fsys = zipfs.MustOpen(rawZip)
	})
	return fsys
}
