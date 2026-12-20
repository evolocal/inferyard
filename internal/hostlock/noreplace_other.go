//go:build !windows && !darwin && !linux

package hostlock

func renameNoReplace(_, _ string) error {
	return errNoReplaceUnsupported
}
