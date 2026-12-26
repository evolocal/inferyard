package matrix

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"time"
)

func isTransientWindowsRenameErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "access is denied") || strings.Contains(msg, "being used by another process")
}

func renameReplaceFile(tmp, dst string) error {
	err := os.Rename(tmp, dst)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	for attempt := range 20 {
		if !isTransientWindowsRenameErr(err) {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
		if err = os.Rename(tmp, dst); err == nil {
			return nil
		}
	}
	return err
}
