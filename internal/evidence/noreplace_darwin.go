//go:build darwin

package evidence

import (
	"errors"

	"golang.org/x/sys/unix"
)

func publishNoReplace(tmp, dst string) error {
	err := unix.RenamexNp(tmp, dst, unix.RENAME_EXCL)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) {
		return linkPublishNoReplace(tmp, dst)
	}
	return err
}
