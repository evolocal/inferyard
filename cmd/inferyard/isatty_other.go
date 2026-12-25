//go:build !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !linux && !windows

package main

import "os"

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
