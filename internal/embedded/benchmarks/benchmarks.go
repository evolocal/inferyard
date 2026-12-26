package benchmarks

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

func FS() fs.FS {
	once.Do(func() {
		fsys = zipfs.MustOpen(rawZip)
	})
	return fsys
}
