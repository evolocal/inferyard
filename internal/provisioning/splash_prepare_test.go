package provisioning

import (
	"archive/tar"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/enginecatalog"
)

func TestPrepareEngineSplashArchiveGeneratesWrapperAndReceipts(t *testing.T) {
	dir := t.TempDir()

	// Synthetic Splash 1.9.1 tarball with single root dir, python3 symlink to python3.13,
	// install/launcher.py, internal engine/splash + engine/splash.metallib, and release.json.
	splashTar := writeTestTarGz(t, filepath.Join(dir, "splash-1.9.1-arm64-macos26.tar.gz"), []tarSpec{
		{name: "splash-1.9.1-arm64-macos26/python/bin/python3.13", body: "#!/bin/sh\necho py313\n", mode: 0o755},
		{name: "splash-1.9.1-arm64-macos26/python/bin/python3", typeflag: tar.TypeSymlink, link: "python3.13"},
		{name: "splash-1.9.1-arm64-macos26/install/launcher.py", body: "print('Splash 1.9.1')\n", mode: 0o644},
		{name: "splash-1.9.1-arm64-macos26/engine/splash", body: "METAL-BIN", mode: 0o755},
		{name: "splash-1.9.1-arm64-macos26/engine/splash.metallib", body: "METALLIB", mode: 0o644},
		{name: "splash-1.9.1-arm64-macos26/server/server.py", body: "# server\n", mode: 0o644},
		{name: "splash-1.9.1-arm64-macos26/release.json", body: `{"version":"1.9.1"}`, mode: 0o644},
	})
	tarBytes, err := os.ReadFile(splashTar)
	if err != nil {
		t.Fatal(err)
	}

	// Rootless Splash archive variant to verify wrapper generation works without a top-level folder too.
	rootlessTar := writeTestTarGz(t, filepath.Join(dir, "splash-rootless.tar.gz"), []tarSpec{
		{name: "python/bin/python3", body: "#!/bin/sh\necho py\n", mode: 0o755},
		{name: "install/launcher.py", body: "print('Splash 1.9.1')\n", mode: 0o644},
		{name: "engine/splash", body: "METAL-BIN", mode: 0o755},
		{name: "release.json", body: `{"version":"1.9.1"}`, mode: 0o644},
	})
	rootlessBytes, err := os.ReadFile(rootlessTar)
	if err != nil {
		t.Fatal(err)
	}

	blobs := map[string][]byte{
		"/splash-1.9.1-arm64-macos26.tar.gz": tarBytes,
		"/splash-rootless.tar.gz":            rootlessBytes,
	}
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		if b, ok := blobs[r.URL.Path]; ok {
			return httpResp(r, 200, string(b), map[string]string{"Content-Length": fmt.Sprint(len(b))}), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})

	for _, tc := range []struct {
		name string
		path string
		sha  string
	}{
		{"single_root", "/splash-1.9.1-arm64-macos26.tar.gz", sha256Hex(tarBytes)},
		{"rootless", "/splash-rootless.tar.gz", sha256Hex(rootlessBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outDir := filepath.Join(dir, "out-"+tc.name)
			res, err := PrepareEngine(context.Background(), EnginePrepareOptions{
				Source:         "https://dl.example" + tc.path,
				OutDir:         outDir,
				ExpectedSHA256: tc.sha,
				Client:         hc,
			})
			if err != nil {
				t.Fatalf("PrepareEngine(%s): %v", tc.name, err)
			}

			outReal, err := filepath.EvalSymlinks(outDir)
			if err != nil {
				t.Fatalf("EvalSymlinks(%s): %v", outDir, err)
			}
			wantWrapper := filepath.Join(outReal, "splash")
			gotEngine, _ := res["engine"].(string)
			if gotEngine != wantWrapper {
				t.Fatalf("res[engine] = %q, want root wrapper %q (must NOT select engine/splash)", gotEngine, wantWrapper)
			}

			// Verify root-stripping placed runtime files directly under outDir.
			for _, rel := range []string{
				filepath.Join("install", "launcher.py"),
				filepath.Join("engine", "splash"),
				filepath.Join("python", "bin", "python3"),
				"release.json",
			} {
				if _, err := os.Stat(filepath.Join(outDir, rel)); err != nil {
					t.Fatalf("expected root-stripped member %s: %v", rel, err)
				}
			}

			// Verify synthesized splash wrapper script content and 0755 permissions.
			st, err := os.Stat(wantWrapper)
			if err != nil {
				t.Fatalf("stat wrapper: %v", err)
			}
			if runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
				t.Fatalf("wrapper mode = %#o, expected executable", st.Mode().Perm())
			}
			body, err := os.ReadFile(wantWrapper)
			if err != nil {
				t.Fatal(err)
			}
			s := string(body)
			if !strings.Contains(s, "export PYTHONDONTWRITEBYTECODE=1") ||
				!strings.Contains(s, `exec "$ROOT/python/bin/python3" -s -u "$ROOT/install/launcher.py" "$@"`) {
				t.Fatalf("unexpected splash wrapper body:\n%s", s)
			}

			// Verify engine-prepare.json and managed receipt.
			prepJSON := readJSONMap(filepath.Join(outDir, "engine-prepare.json"), false)
			if prepJSON == nil || prepJSON["family"] != "splash" || prepJSON["engine"] != wantWrapper {
				t.Fatalf("engine-prepare.json = %+v", prepJSON)
			}
			rcpt := ReadManagedEngineReceipt(outDir)
			if rcpt == nil || rcpt["family"] != "splash" || rcpt["version"] != "1.9.1" {
				t.Fatalf("managed receipt = %+v, want family=splash version=1.9.1", rcpt)
			}
		})
	}
}

func TestResolveAutoInstallEngineSplash(t *testing.T) {
	_, splashRel, ok := enginecatalog.Embedded().Track("splash")
	if !ok || splashRel.Version == "" {
		t.Fatalf("expected embedded verified splash release, got ok=%v rel=%+v", ok, splashRel)
	}
	// GGUF + directory both resolve to engine-splash-macos-arm64 on Apple M3+ darwin/arm64.
	for _, format := range []string{"gguf", "directory"} {
		got := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format:          format,
			PreferredEngine: "splash",
			GOOS:            "darwin",
			GOARCH:          "arm64",
			GPUName:         "Apple M4 Max",
		})
		if got.Family != "splash" || got.Build.InstallMode != AutoEngineInstallDirect ||
			got.Build.BuildID != "engine-splash-macos-arm64" || got.Build.Version != splashRel.Version {
			t.Fatalf("ResolveAutoInstallEngine(splash, %s) = %+v (want version %q)", format, got, splashRel.Version)
		}
	}

	// Apple M2 is rejected to manual mode.
	m2 := ResolveAutoInstallEngine(AutoEngineResolveRequest{
		Format:          "gguf",
		PreferredEngine: "splash",
		GOOS:            "darwin",
		GOARCH:          "arm64",
		GPUName:         "Apple M2 Ultra",
	})
	if m2.Family != "splash" || m2.Build.InstallMode != AutoEngineInstallManual || m2.Build.BuildID != "" {
		t.Fatalf("expected M2 splash resolution to fall back to manual, got %+v", m2)
	}

	// Linux is rejected to manual mode.
	linux := ResolveAutoInstallEngine(AutoEngineResolveRequest{
		Format:          "gguf",
		PreferredEngine: "splash",
		GOOS:            "linux",
		GOARCH:          "amd64",
		HasCUDA:         true,
	})
	if linux.Family != "splash" || linux.Build.InstallMode != AutoEngineInstallManual {
		t.Fatalf("expected linux splash resolution to fall back to manual, got %+v", linux)
	}
}
