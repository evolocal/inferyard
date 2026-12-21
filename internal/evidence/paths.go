package evidence

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const maxSymlinkHops = 40

func isASCIIAlpha(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }
func isWinSep(b byte) bool     { return b == '\\' || b == '/' }

// JoinRaw joins base and rel without lexically collapsing ".." segments.
func JoinRaw(base, rel string) string {
	if rel == "" {
		return base
	}
	if runtime.GOOS == "windows" {
		return joinRawWindows(base, rel)
	}
	if strings.HasPrefix(rel, "/") || base == "" {
		return rel
	}
	return strings.TrimSuffix(base, "/") + "/" + rel
}

func joinRawWindows(base, rel string) string {
	if relVol := filepath.VolumeName(rel); relVol != "" {
		rest := rel[len(relVol):]
		if (len(rest) > 0 && isWinSep(rest[0])) || len(relVol) > 2 {
			return rel
		}
		if strings.EqualFold(filepath.VolumeName(base), relVol) {
			if rest == "" {
				return base
			}
			if strings.HasSuffix(base, `\`) || strings.HasSuffix(base, "/") {
				return base + rest
			}
			return base + `\` + rest
		}
		return rel
	}
	if isWinSep(rel[0]) && !(len(rel) >= 2 && isWinSep(rel[1])) {
		return filepath.VolumeName(base) + rel
	}
	if base == "" {
		return rel
	}
	if strings.HasSuffix(base, `\`) || strings.HasSuffix(base, "/") {
		return base + rel
	}
	return base + `\` + rel
}

func AbsolutePreserveLinks(p string) (string, error) {
	if p == "" {
		return os.Getwd()
	}
	if filepath.IsAbs(p) {
		return p, nil
	}
	if runtime.GOOS == "windows" {
		if vol := filepath.VolumeName(p); len(vol) == 2 && (len(p) == 2 || !isWinSep(p[2])) {
			driveCWD, err := filepath.Abs(vol + ".")
			if err != nil {
				return "", err
			}
			return joinRawWindows(driveCWD, p), nil
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return JoinRaw(cwd, p), nil
}

func ResolvePath(p string) (string, error)       { return withOnDiskNames(resolvePathMode(p, false)) }
func ResolvePathStrict(p string) (string, error) { return withOnDiskNames(resolvePathMode(p, true)) }

func resolvePathMode(p string, strict bool) (string, error) {
	if p == "" {
		if strict {
			return "", errors.New("empty path")
		}
		var err error
		if p, err = os.Getwd(); err != nil {
			return "", err
		}
	}
	raw, err := AbsolutePreserveLinks(p)
	if err != nil {
		return "", err
	}
	resolved, queue := splitRootAndSegments(raw)
	for hops := 0; len(queue) > 0; {
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if strict {
				if _, err := os.Lstat(resolved); err != nil {
					return "", err
				}
			}
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, seg)
		info, err := os.Lstat(next)
		if err != nil {
			if strict {
				return "", err
			}
			resolved = next
			continue
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if hops++; hops > maxSymlinkHops {
			return "", fmt.Errorf("too many levels of symbolic links: %s", p)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		tRoot, tSegs := splitRootAndSegments(target)
		if filepath.IsAbs(target) {
			resolved = tRoot
		} else if runtime.GOOS == "windows" && len(target) > 0 && isWinSep(target[0]) {
			resolved = filepath.VolumeName(resolved) + string(os.PathSeparator)
		}
		queue = append(tSegs, queue...)
	}
	if strict {
		if _, err := os.Lstat(resolved); err != nil {
			return "", err
		}
	}
	return filepath.Clean(resolved), nil
}

func splitRootAndSegments(raw string) (string, []string) {
	vol := filepath.VolumeName(raw)
	rest, root := raw[len(vol):], vol
	if len(rest) > 0 && os.IsPathSeparator(rest[0]) {
		root = vol + string(os.PathSeparator)
		rest = strings.TrimLeft(rest, `/\`)
	}
	return root, strings.FieldsFunc(rest, func(r rune) bool { return os.IsPathSeparator(uint8(r)) })
}
