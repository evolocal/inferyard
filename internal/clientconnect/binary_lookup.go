package clientconnect

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type binaryLookupDeps struct {
	goos        string
	lookPath    func(string) (string, error)
	userHomeDir func() (string, error)
	getenv      func(string) string
	stat        func(string) (os.FileInfo, error)
	readDir     func(string) ([]os.DirEntry, error)
}

func defaultBinaryLookupDeps() binaryLookupDeps {
	return binaryLookupDeps{
		goos:        runtime.GOOS,
		lookPath:    exec.LookPath,
		userHomeDir: os.UserHomeDir,
		getenv:      os.Getenv,
		stat:        os.Stat,
		readDir:     os.ReadDir,
	}
}

// resolveClientBinary finds name on PATH first, then falls back to common user
// and package-manager bin directories so macOS/Linux/Windows GUI apps launched
// without a login shell PATH still discover installed CLIs (e.g. Homebrew, mise,
// nvm, volta, npm global).
func resolveClientBinary(name string) (string, error) {
	return resolveClientBinaryWithDeps(name, defaultBinaryLookupDeps())
}

func resolveClientBinaryWithDeps(name string, deps binaryLookupDeps) (string, error) {
	bin := strings.TrimSpace(name)
	if bin == "" {
		return "", exec.ErrNotFound
	}
	if deps.lookPath != nil {
		if found, err := deps.lookPath(bin); err == nil && strings.TrimSpace(found) != "" {
			return found, nil
		}
	}
	if strings.ContainsAny(bin, `/\`) {
		return "", &exec.Error{Name: bin, Err: exec.ErrNotFound}
	}

	goos := deps.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	dirs := fallbackBinaryDirs(goos, deps)
	candidates := candidateBinaryNames(bin, goos, deps.getenv)
	for _, dir := range dirs {
		for _, cand := range candidates {
			full := filepath.Join(dir, cand)
			if isExecutableFile(full, goos, deps.stat) {
				return full, nil
			}
		}
	}
	return "", &exec.Error{Name: bin, Err: exec.ErrNotFound}
}

func fallbackBinaryDirs(goos string, deps binaryLookupDeps) []string {
	home := ""
	if deps.userHomeDir != nil {
		if h, err := deps.userHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	getenv := func(k string) string {
		if deps.getenv == nil {
			return ""
		}
		return strings.TrimSpace(deps.getenv(k))
	}

	var dirs []string
	add := func(p string) {
		if strings.TrimSpace(p) != "" && !slices.Contains(dirs, p) {
			dirs = append(dirs, p)
		}
	}
	addVersionedBins := func(parent, suffix string) {
		if parent == "" || deps.readDir == nil {
			return
		}
		entries, err := deps.readDir(parent)
		if err != nil || len(entries) == 0 {
			return
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
		slices.Sort(names)
		for i := len(names) - 1; i >= 0; i-- {
			add(filepath.Join(parent, names[i], suffix))
		}
	}

	switch goos {
	case "darwin":
		add("/opt/homebrew/bin")
		add("/usr/local/bin")
		add("/opt/local/bin")
		if home != "" {
			add(filepath.Join(home, ".local", "bin"))
			add(filepath.Join(home, ".local", "share", "mise", "shims"))
			addVersionedBins(filepath.Join(home, ".local", "share", "mise", "installs", "node"), "bin")
			add(filepath.Join(home, ".asdf", "shims"))
			add(filepath.Join(home, ".volta", "bin"))
			add(filepath.Join(home, ".bun", "bin"))
			add(filepath.Join(home, ".npm-global", "bin"))
			add(filepath.Join(home, "Library", "pnpm"))
			add(filepath.Join(home, ".pnpm"))
			addVersionedBins(filepath.Join(home, ".nvm", "versions", "node"), "bin")
			addVersionedBins(filepath.Join(home, ".fnm", "node-versions"), filepath.Join("installation", "bin"))
			add(filepath.Join(home, ".cargo", "bin"))
			add(filepath.Join(home, "go", "bin"))
		}
	case "windows":
		if appData := getenv("APPDATA"); appData != "" {
			add(filepath.Join(appData, "npm"))
		}
		if localAppData := getenv("LOCALAPPDATA"); localAppData != "" {
			add(filepath.Join(localAppData, "pnpm"))
			add(filepath.Join(localAppData, "Volta", "bin"))
		}
		if home != "" {
			add(filepath.Join(home, ".local", "bin"))
			add(filepath.Join(home, ".volta", "bin"))
			add(filepath.Join(home, ".bun", "bin"))
			add(filepath.Join(home, ".cargo", "bin"))
			add(filepath.Join(home, "go", "bin"))
		}
	default:
		add("/usr/local/bin")
		add("/home/linuxbrew/.linuxbrew/bin")
		if home != "" {
			add(filepath.Join(home, ".local", "bin"))
			add(filepath.Join(home, ".local", "share", "mise", "shims"))
			addVersionedBins(filepath.Join(home, ".local", "share", "mise", "installs", "node"), "bin")
			add(filepath.Join(home, ".asdf", "shims"))
			add(filepath.Join(home, ".volta", "bin"))
			add(filepath.Join(home, ".bun", "bin"))
			add(filepath.Join(home, ".npm-global", "bin"))
			add(filepath.Join(home, ".local", "share", "pnpm"))
			addVersionedBins(filepath.Join(home, ".nvm", "versions", "node"), "bin")
			add(filepath.Join(home, ".cargo", "bin"))
			add(filepath.Join(home, "go", "bin"))
		}
	}
	return dirs
}

func candidateBinaryNames(bin, goos string, getenv func(string) string) []string {
	if goos != "windows" {
		return []string{bin}
	}
	if filepath.Ext(bin) != "" {
		return []string{bin}
	}
	exts := []string{".exe", ".cmd", ".bat", ".com"}
	if getenv != nil {
		if raw := strings.TrimSpace(getenv("PATHEXT")); raw != "" {
			var parsed []string
			for _, part := range strings.Split(raw, ";") {
				if e := strings.ToLower(strings.TrimSpace(part)); e != "" && strings.HasPrefix(e, ".") {
					parsed = append(parsed, e)
				}
			}
			if len(parsed) > 0 {
				exts = parsed
			}
		}
	}
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		out = append(out, bin+e)
	}
	return out
}

func isExecutableFile(path, goos string, statFn func(string) (os.FileInfo, error)) bool {
	if statFn == nil {
		statFn = os.Stat
	}
	info, err := statFn(path)
	if err != nil || info.IsDir() {
		return false
	}
	if goos == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

// prependDirsToEnvPATH returns a copy of baseEnv with dirs prepended to PATH
// (deduplicating entries) so shebang scripts like #!/usr/bin/env node resolve
// sibling runtimes even inside minimal GUI app environments.
func prependDirsToEnvPATH(baseEnv []string, goos string, dirs ...string) []string {
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	out := make([]string, 0, len(baseEnv)+1)
	existingPATH := ""
	pathKey := "PATH"
	pathIdx := -1
	for _, entry := range baseEnv {
		k, v, ok := strings.Cut(entry, "=")
		if ok && ((goos == "windows" && strings.EqualFold(k, "PATH")) || k == "PATH") {
			pathKey = k
			existingPATH = v
			pathIdx = len(out)
		}
		out = append(out, entry)
	}
	var merged []string
	addPart := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		for _, prev := range merged {
			if (goos == "windows" && strings.EqualFold(prev, p)) || prev == p {
				return
			}
		}
		merged = append(merged, p)
	}
	for _, d := range dirs {
		addPart(d)
	}
	if existingPATH != "" {
		for _, p := range strings.Split(existingPATH, sep) {
			addPart(p)
		}
	}
	pathEntry := pathKey + "=" + strings.Join(merged, sep)
	if pathIdx >= 0 {
		out[pathIdx] = pathEntry
	} else {
		out = append(out, pathEntry)
	}
	return out
}

func defaultProbeVersion(ctx context.Context, binPath string, args []string) string {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(args) == 0 {
		args = []string{"--version"}
	}
	probeCtx, cancel := context.WithTimeout(ctx, versionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binPath, args...)
	extraDirs := []string{filepath.Dir(binPath)}
	if runtime.GOOS == "darwin" {
		extraDirs = append(extraDirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	cmd.Env = prependDirsToEnvPATH(os.Environ(), runtime.GOOS, extraDirs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return ""
	}
	raw := strings.TrimSpace(stdout.String())
	if raw == "" {
		raw = strings.TrimSpace(stderr.String())
	}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			if len(trimmed) > 64 {
				return trimmed[:64]
			}
			return trimmed
		}
	}
	return ""
}
