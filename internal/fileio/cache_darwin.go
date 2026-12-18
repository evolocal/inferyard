//go:build darwin

package fileio

import (
	"os"

	"golang.org/x/sys/unix"
)

func adviseNoCacheOS(f *os.File, _ int64) {
	_, _ = unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1)
}

func dropPageCacheOS(_ *os.File, _, _ int64) {}
