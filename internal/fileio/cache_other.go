//go:build !darwin && !linux

package fileio

import "os"

func adviseNoCacheOS(_ *os.File, _ int64) {}

func dropPageCacheOS(_ *os.File, _, _ int64) {}
