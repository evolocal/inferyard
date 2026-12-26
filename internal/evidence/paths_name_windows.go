package evidence

import (
	"path/filepath"
	"syscall"
)

func withOnDiskNames(p string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	root, segs := splitRootAndSegments(p)
	out := root
	for i, seg := range segs {
		name, ok := onDiskName(filepath.Join(out, seg))
		if !ok {
			return filepath.Join(append([]string{out}, segs[i:]...)...), nil
		}
		out = filepath.Join(out, name)
	}
	return out, nil
}

func onDiskName(path string) (string, bool) {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}
	var data syscall.Win32finddata
	h, err := syscall.FindFirstFile(ptr, &data)
	if err != nil {
		return "", false
	}
	_ = syscall.FindClose(h)
	name := syscall.UTF16ToString(data.FileName[:])
	return name, name != ""
}
