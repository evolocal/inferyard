//go:build !darwin && !linux

package evidence

func publishNoReplace(tmp, dst string) error {
	return linkPublishNoReplace(tmp, dst)
}
