package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func httpBody(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func stubInstall(t *testing.T) {
	t.Helper()
	look, stat, httpDo, cmdOut := installLookPath, installStat, installHTTPDo, installCommandOutput
	t.Cleanup(func() {
		installLookPath, installStat, installHTTPDo, installCommandOutput = look, stat, httpDo, cmdOut
	})
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MISE_DATA_DIR", "")
	t.Setenv("LOCALAPPDATA", "")
}

func stubFakeUV(t *testing.T, onCmd func(path string, args ...string) ([]byte, error)) {
	t.Helper()
	stubInstall(t)
	installLookPath = func(name string) (string, error) {
		if name == uvBinaryName() {
			return "/opt/uv/uv", nil
		}
		return "", errors.New("not found")
	}
	installStat = func(p string) (os.FileInfo, error) {
		if p == "/opt/uv/uv" {
			return fakeInfo{}, nil
		}
		return os.Stat(p)
	}
	installCommandOutput = func(_ context.Context, path string, args ...string) ([]byte, error) {
		if len(args) == 1 && args[0] == "--version" {
			return []byte("uv " + uvRelease + "\n"), nil
		}
		return onCmd(path, args...)
	}
}

type fakeInfo struct{}

func (fakeInfo) Name() string       { return "fake" }
func (fakeInfo) Size() int64        { return 1 }
func (fakeInfo) Mode() os.FileMode  { return 0o755 }
func (fakeInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (fakeInfo) IsDir() bool        { return false }
func (fakeInfo) Sys() any           { return nil }

func TestFindCompatibleUVAndParseVersion(t *testing.T) {
	if ver, ok := parseUVVersion("uv 0.13.6+abc123\n"); !ok || ver.Major != 0 || ver.Minor != 13 || ver.Patch != 6 {
		t.Fatalf("parseUVVersion failed: ver=%+v ok=%v", ver, ok)
	}
	if _, ok := parseUVVersion("python 3.15.0"); ok {
		t.Fatal("expected non-uv binary output rejected")
	}

	stubInstall(t)
	toolsDir := t.TempDir()
	oldUV := filepath.Join(t.TempDir(), uvBinaryName())
	newUV := filepath.Join(toolsDir, uvBinaryName())
	mustWriteFile(t, oldUV, []byte("old"), 0o755)
	mustWriteFile(t, newUV, []byte("new"), 0o755)
	installLookPath = func(name string) (string, error) {
		if name == uvBinaryName() {
			return oldUV, nil
		}
		return "", errors.New("not found")
	}
	installStat = os.Stat
	installCommandOutput = func(_ context.Context, path string, _ ...string) ([]byte, error) {
		if path == oldUV {
			return []byte("uv 0.4.0\n"), nil
		}
		return []byte("uv " + uvRelease + "\n"), nil
	}
	if got := FindUV(toolsDir); got != oldUV {
		t.Fatalf("FindUV = %q, want %q", got, oldUV)
	}
	got, sawIncompat := findCompatibleUV(context.Background(), toolsDir)
	if got != newUV || !sawIncompat {
		t.Fatalf("findCompatibleUV = (%q, %v), want (%q, true)", got, sawIncompat, newUV)
	}
}

func TestDownloadUVChecksumMismatch(t *testing.T) {
	stubInstall(t)
	installHTTPDo = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, ".sha256") {
			return httpBody(200, strings.Repeat("0", 64)+"  uv.tar.gz"), nil
		}
		return httpBody(200, "payload"), nil
	}).Do
	if _, e := downloadUV(context.Background(), t.TempDir()); e == nil || e.Code != "install_checksum_failed" {
		t.Fatalf("err = %+v", e)
	}
}

func TestStripInstallColorEnv(t *testing.T) {
	got := sysproxy.StripInstallColorEnv([]string{
		"PATH=/usr/bin", "FORCE_COLOR=1", "CLICOLOR_FORCE=1", "CLICOLOR=1", "UV_COLOR=always", "NO_COLOR=0", "HOME=/tmp/test",
	})
	env := map[string]string{}
	for _, entry := range got {
		if k, v, ok := strings.Cut(entry, "="); ok {
			env[k] = v
		}
	}
	for _, forbidden := range []string{"FORCE_COLOR", "CLICOLOR_FORCE", "CLICOLOR", "UV_COLOR"} {
		if _, exists := env[forbidden]; exists {
			t.Fatalf("expected %s to be stripped, got %v", forbidden, got)
		}
	}
	if env["NO_COLOR"] != "1" || env["PATH"] != "/usr/bin" || env["HOME"] != "/tmp/test" {
		t.Fatalf("unexpected env: %v", got)
	}
}

func TestFindCompatibleUVMiseShimsAndBrokenShimFallback(t *testing.T) {
	stubInstall(t)
	home := os.Getenv("HOME")
	customMiseDir := t.TempDir()
	toolsDir := t.TempDir()
	miseUV := filepath.Join(home, ".local", "share", "mise", "shims", uvBinaryName())
	mustWriteFile(t, miseUV, []byte("mise-uv"), 0o755)
	installLookPath = func(string) (string, error) { return "", errors.New("not found") }
	installStat = func(p string) (os.FileInfo, error) {
		for _, root := range []string{home, customMiseDir, toolsDir} {
			if withinCanonicalDir(root, p) {
				return os.Stat(p)
			}
		}
		return nil, os.ErrNotExist
	}
	installCommandOutput = func(_ context.Context, path string, args ...string) ([]byte, error) {
		if path == miseUV && len(args) == 1 && args[0] == "--version" {
			return []byte("uv " + uvRelease + "\n"), nil
		}
		return nil, errors.New("shim inactive")
	}

	cands := uvCandidatePaths("")
	if len(cands) != 1 || cands[0] != miseUV {
		t.Fatalf("uvCandidatePaths = %v, want [%q]", cands, miseUV)
	}
	if got, sawIncompat := findCompatibleUV(context.Background(), ""); got != miseUV || sawIncompat {
		t.Fatalf("findCompatibleUV(mise) = (%q, %v), want (%q, false)", got, sawIncompat, miseUV)
	}

	// Custom MISE_DATA_DIR takes precedence over default ~/.local/share/mise/shims.
	t.Setenv("MISE_DATA_DIR", customMiseDir)
	brokenShim := filepath.Join(customMiseDir, "shims", uvBinaryName())
	mustWriteFile(t, brokenShim, []byte("broken-shim"), 0o755)
	toolsUV := filepath.Join(toolsDir, uvBinaryName())
	mustWriteFile(t, toolsUV, []byte("tools-uv"), 0o755)
	installCommandOutput = func(_ context.Context, path string, _ ...string) ([]byte, error) {
		if path == brokenShim {
			return []byte("mise: no uv configured"), errors.New("exit status 1")
		}
		if path == toolsUV {
			return []byte("uv " + uvRelease + "\n"), nil
		}
		return nil, errors.New("unexpected path: " + path)
	}
	// When only the broken mise shim exists (no toolsDir uv), findCompatibleUV rejects it.
	if got, sawIncompat := findCompatibleUV(context.Background(), ""); got != "" || !sawIncompat {
		t.Fatalf("findCompatibleUV(broken shim) = (%q, %v), want (\"\", true)", got, sawIncompat)
	}
	// When PATH has a broken shim and toolsDir has a good uv, findCompatibleUV skips the broken shim.
	installLookPath = func(string) (string, error) { return brokenShim, nil }
	if got, sawIncompat := findCompatibleUV(context.Background(), toolsDir); got != toolsUV || !sawIncompat {
		t.Fatalf("findCompatibleUV(broken PATH + toolsDir) = (%q, %v), want (%q, true)", got, sawIncompat, toolsUV)
	}
}

func TestPolystrataSetupUVBootstrapAutoDownloadAndOfflineFallback(t *testing.T) {
	origFindUV, origDownloadUV, origAllow := managedEngineFindUV, managedEngineDownloadUV, polystrataAllowUVDownload
	t.Cleanup(func() {
		managedEngineFindUV, managedEngineDownloadUV, polystrataAllowUVDownload = origFindUV, origDownloadUV, origAllow
	})

	t.Run("auto-downloads uv and prepends toolsDir to PATH", func(t *testing.T) {
		s, _, _, dataDir := newPolystrataTestEnv(t)
		wantToolsDir := filepath.Join(filepath.Dir(s.settingsPath), "tools")
		downloadedUV := filepath.Join(wantToolsDir, uvBinaryName())
		var dlCalls int
		var gotEnv map[string]string

		managedEngineFindUV = func(context.Context, string) (string, bool) { return "", false }
		managedEngineDownloadUV = func(_ context.Context, toolsDir string) (string, *ApiError) {
			dlCalls++
			if toolsDir != wantToolsDir {
				t.Errorf("downloadUV toolsDir = %q, want %q", toolsDir, wantToolsDir)
			}
			mustWriteFile(t, downloadedUV, []byte("uv"), 0o755)
			return downloadedUV, nil
		}
		polystrataAllowUVDownload = func() bool { return true }
		t.Cleanup(SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
			return mockEngineCheckExecution("polystrata", nil), nil
		}))
		t.Cleanup(SetTestPreparePolystrata(func(_ context.Context, opts provisioning.PolystrataPrepareOptions) (map[string]any, error) {
			gotEnv = opts.Env
			instPath := setupPolystrataV0220InstallFixture(t, opts.OutDir, dataDir, "0.2.20", polystrataDefaultSourceURL, polystrataDefaultSourceSHA256)
			return map[string]any{"installation_path": instPath, "engine_only": true}, nil
		}))

		task, apiErr := s.CreatePolystrataSetup(PolystrataSetupRequest{EngineOnly: true})
		mustAPI(t, apiErr)
		done := waitDownloadState(t, s, func(d DownloadTask) bool {
			return d.TaskId == task.TaskId && (d.State == "done" || d.State == "failed")
		})
		if done.State != "done" {
			t.Fatalf("expected setup done, got %+v err=%+v", done, done.Error)
		}
		if dlCalls != 1 {
			t.Fatalf("downloadUV calls = %d, want 1", dlCalls)
		}
		pathKey, _ := findEnvKey(gotEnv, "PATH")
		if gotPath := gotEnv[pathKey]; !strings.HasPrefix(gotPath, wantToolsDir) {
			t.Fatalf("preparePolystrata PATH = %q, want prefix %q", gotPath, wantToolsDir)
		}
	})

	t.Run("offline fallback proceeds into preparePolystrata when uv download fails", func(t *testing.T) {
		s, _, _, dataDir := newPolystrataTestEnv(t)
		var dlCalls, prepCalls int

		managedEngineFindUV = func(context.Context, string) (string, bool) { return "", false }
		managedEngineDownloadUV = func(context.Context, string) (string, *ApiError) {
			dlCalls++
			return "", Err("download_failed")
		}
		polystrataAllowUVDownload = func() bool { return true }
		t.Cleanup(SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
			return mockEngineCheckExecution("polystrata", nil), nil
		}))
		t.Cleanup(SetTestPreparePolystrata(func(_ context.Context, opts provisioning.PolystrataPrepareOptions) (map[string]any, error) {
			prepCalls++
			instPath := setupPolystrataV0220InstallFixture(t, opts.OutDir, dataDir, "0.2.20", polystrataDefaultSourceURL, polystrataDefaultSourceSHA256)
			return map[string]any{"installation_path": instPath, "engine_only": true}, nil
		}))

		task, apiErr := s.CreatePolystrataSetup(PolystrataSetupRequest{EngineOnly: true})
		mustAPI(t, apiErr)
		done := waitDownloadState(t, s, func(d DownloadTask) bool {
			return d.TaskId == task.TaskId && (d.State == "done" || d.State == "failed")
		})
		if done.State != "done" || dlCalls != 1 || prepCalls != 1 {
			t.Fatalf("offline fallback failed: state=%q dlCalls=%d prepCalls=%d err=%+v", done.State, dlCalls, prepCalls, done.Error)
		}
	})

	t.Run("mocked preparePolystrata skips uv download by default", func(t *testing.T) {
		s, _, _, _ := newPolystrataTestEnv(t)
		var dlCalls int
		managedEngineFindUV = func(context.Context, string) (string, bool) { return "", false }
		managedEngineDownloadUV = func(context.Context, string) (string, *ApiError) {
			dlCalls++
			return "", Err("download_failed")
		}
		polystrataAllowUVDownload = origAllow
		t.Cleanup(SetTestPreparePolystrata(func(_ context.Context, _ provisioning.PolystrataPrepareOptions) (map[string]any, error) {
			return nil, provisioning.NewPrepError("polystrata_setup_failed", 2, nil)
		}))

		task, apiErr := s.CreatePolystrataSetup(PolystrataSetupRequest{EngineOnly: true})
		mustAPI(t, apiErr)
		waitDownloadState(t, s, func(d DownloadTask) bool { return d.TaskId == task.TaskId && d.State == "failed" })
		if dlCalls != 0 {
			t.Fatalf("mocked preparePolystrata must not trigger uv download, got %d calls", dlCalls)
		}
	})

	t.Run("keeps older working local uv when standalone download fails", func(t *testing.T) {
		stubInstall(t)
		s, _, _, _ := newPolystrataTestEnv(t)
		home := os.Getenv("HOME")
		oldLocalUV := filepath.Join(home, ".local", "bin", uvBinaryName())
		mustWriteFile(t, oldLocalUV, []byte("old-uv"), 0o755)
		installLookPath = func(string) (string, error) { return "", errors.New("not found") }
		installStat = func(p string) (os.FileInfo, error) {
			if p == oldLocalUV {
				return os.Stat(p)
			}
			return nil, os.ErrNotExist
		}
		installCommandOutput = func(_ context.Context, path string, args ...string) ([]byte, error) {
			if path == oldLocalUV && len(args) == 1 && args[0] == "--version" {
				return []byte("uv 0.13.5\n"), nil
			}
			return nil, errors.New("unexpected command")
		}
		var dlCalls int
		managedEngineFindUV = findCompatibleUV
		managedEngineDownloadUV = func(context.Context, string) (string, *ApiError) {
			dlCalls++
			return "", Err("download_failed")
		}

		wantDir := filepath.Dir(oldLocalUV)
		if got := s.polystrataUVDir(context.Background(), true); got != wantDir || dlCalls != 1 {
			t.Fatalf("polystrataUVDir(allowDownload=true) = %q (dlCalls=%d), want %q (1)", got, dlCalls, wantDir)
		}
		if got := s.polystrataUVDir(context.Background(), false); got != wantDir {
			t.Fatalf("polystrataUVDir(allowDownload=false) = %q, want %q", got, wantDir)
		}

		// Broken uv must not be returned by fallback.
		installCommandOutput = func(context.Context, string, ...string) ([]byte, error) {
			return []byte("mise: no uv configured"), errors.New("exit status 1")
		}
		if got := s.polystrataUVDir(context.Background(), false); got != "" {
			t.Fatalf("polystrataUVDir(broken uv) = %q, want empty", got)
		}
	})
}
