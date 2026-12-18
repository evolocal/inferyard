//go:build linux

package fileio

import (
	"os"

	"golang.org/x/sys/unix"
)

func adviseNoCacheOS(f *os.File, _ int64) {
	_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_SEQUENTIAL)
}

func dropPageCacheOS(f *os.File, offset, length int64) {
	_ = unix.Fadvise(int(f.Fd()), offset, length, unix.FADV_DONTNEED)
}
