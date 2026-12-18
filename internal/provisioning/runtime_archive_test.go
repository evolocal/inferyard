package provisioning

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestArchiveSecurityRejection(t *testing.T) {
	for _, m := range []string{"", "/etc/passwd", "../evil", `a\b`, "C:evil", "CON", "sub/nul.txt", "COM1", "LPT\u00b9", "bad.", "bad ", "a\x00b"} {
		if _, err := SafeArchiveMember(m, false); err == nil {
			t.Fatalf("expected SafeArchiveMember(%q) to fail", m)
		}
	}
	bin := tarSpec{name: "llama-server", data: []byte("b")}
	smug := []byte(`{"definition":"inferyard-managed-engine.v1"}`)
	cases := []struct {
		name    string
		payload []byte
		reason  string
	}{
		{"not-engine.bin", []byte("x"), "engine_binary_missing"},
		{"no-bin.tar.gz", makeTestTarGz(t, []tarSpec{{name: "README.md", data: []byte("hi")}}), "engine_binary_missing"},
		{"no-bin.zip", makeTestZip(t, []zipSpec{{name: "README.md", data: []byte("hi")}}), "engine_binary_missing"},
		{"corrupt.tar.gz", []byte("bad"), "engine_unpack_failed"},
		{"corrupt.zip", []byte("bad"), "engine_unpack_failed"},
		{"traversal.tar.gz", makeTestTarGz(t, []tarSpec{{name: "../evil", data: []byte("x")}}), "unsafe_archive_entry"},
		{"abs.tar.gz", makeTestTarGz(t, []tarSpec{{name: "/etc/passwd", data: []byte("x")}}), "unsafe_archive_entry"},
		{"win-con.tar.gz", makeTestTarGz(t, []tarSpec{bin, {name: "sub/CON.txt", data: []byte("x")}}), "unsafe_archive_entry"},
		{"casefold.tar.gz", makeTestTarGz(t, []tarSpec{bin, {name: "Foo", data: []byte("1")}, {name: "foo", data: []byte("2")}}), "unsafe_archive_entry"},
		{"abs-link.tar.gz", makeTestTarGz(t, []tarSpec{bin, {kind: tar.TypeSymlink, name: "b", link: "/etc/passwd"}}), "unsafe_archive_entry"},
		{"escape-link.tar.gz", makeTestTarGz(t, []tarSpec{bin, {kind: tar.TypeSymlink, name: "s/b", link: "../../out"}}), "unsafe_archive_entry"},
		{"chain-link.tar.gz", makeTestTarGz(t, []tarSpec{bin, {kind: tar.TypeSymlink, name: "s/a", link: ".."}, {kind: tar.TypeSymlink, name: "s/b", link: "a/.."}}), "unsafe_archive_entry"},
		{"loop-link.tar.gz", makeTestTarGz(t, []tarSpec{bin, {kind: tar.TypeSymlink, name: "a", link: "b"}, {kind: tar.TypeSymlink, name: "b", link: "a"}}), "unsafe_archive_entry"},
		{"write-thru.tar.gz", makeTestTarGz(t, []tarSpec{bin, {kind: tar.TypeSymlink, name: "s", link: "in"}, {name: "s/e", data: []byte("x")}}), "unsafe_archive_entry"},
		{"hardlink.tar.gz", makeTestTarGz(t, []tarSpec{bin, {kind: tar.TypeLink, name: "b", link: "../../etc/passwd"}}), "unsafe_archive_entry"},
		{"fifo.tar.gz", makeTestTarGz(t, []tarSpec{{kind: tar.TypeFifo, name: "p"}}), "unsafe_archive_entry"},
		{"smuggle-rcpt.tar.gz", makeTestTarGz(t, []tarSpec{bin, {name: "w/" + ManagedEngineReceiptName, data: smug}}), "unsafe_archive_entry"},
		{"smuggle-prep.tar.gz", makeTestTarGz(t, []tarSpec{bin, {name: "engine-prepare.json", data: smug}}), "unsafe_archive_entry"},
		{"traversal.zip", makeTestZip(t, []zipSpec{{name: "../evil", data: []byte("x")}}), "unsafe_archive_entry"},
		{"symlink.zip", makeTestZip(t, []zipSpec{{name: "b", data: []byte("/etc/passwd"), attr: (0o120000 | 0o777) << 16}}), "unsafe_archive_entry"},
		{"encrypted.zip", makeTestZip(t, []zipSpec{{name: "llama-server", data: []byte("b"), flags: 1}}), "unsafe_archive_entry"},
		{"casefold.zip", makeTestZip(t, []zipSpec{{name: "llama-server", data: []byte("b")}, {name: "D/A", data: []byte("1")}, {name: "d/b", data: []byte("2")}}), "unsafe_archive_entry"},
		{"smuggle-rcpt.zip", makeTestZip(t, []zipSpec{{name: "w/llama-server", data: []byte("b")}, {name: "w/runtime-receipt.json", data: smug}}), "unsafe_archive_entry"},
	}
	routes := make(map[string][]byte, len(cases))
	for _, tc := range cases {
		routes["/"+tc.name] = tc.payload
	}
	_, client := newLocalTLSClient(t, routes)
	tmp := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(tmp, "out-"+tc.name)
			_, err := PrepareEngine(context.Background(), EnginePrepareOptions{Source: "https://example.test/" + tc.name, OutDir: out, Client: client})
			assertPrepReason(t, err, tc.reason)
			if _, statErr := os.Lstat(out); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("failed prepare left output %s", out)
			}
		})
	}
	entries, _ := os.ReadDir(tmp)
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".engine-prepare-") {
			t.Fatalf("leaked staging dir: %s", ent.Name())
		}
	}
}

func TestRuntimePrepareOfflineProfile(t *testing.T) {
	for _, name := range []string{pinnedWinRelease + "-win-cpu-x64", pinnedWinRelease + "-win-cuda-12.4-x64"} {
		if prof, digest, err := loadRuntimeProfile(name); err != nil || prof.profile != name || len(digest) != 64 {
			t.Fatalf("embedded profile %s failed: err=%v", name, err)
		}
	}
	tmp := t.TempDir()
	engBin, cudaDLL := []byte("FAKE_LLAMA_EXE"), []byte("FAKE_CUDART_DLL")
	engZip, rtZip := makeTestZip(t, []zipSpec{{name: "llama-server.exe", data: engBin}}), makeTestZip(t, []zipSpec{{name: "sub/cudart64_12.dll", data: cudaDLL}})
	engPath, rtPath := filepath.Join(tmp, "engine.zip"), filepath.Join(tmp, "runtime.zip")
	_ = os.WriteFile(engPath, engZip, 0o600)
	_ = os.WriteFile(rtPath, rtZip, 0o600)

	libs := map[string]string{"llama-server.exe": sha256HexBytes(engBin), "cudart64_12.dll": sha256HexBytes(cudaDLL)}
	archivesAny := []any{
		map[string]any{"role": "engine", "name": "engine.zip", "source_url": "https://example.test/engine.zip", "bytes": int64(len(engZip)), "sha256": sha256HexBytes(engZip)},
		map[string]any{"role": "runtime", "name": "runtime.zip", "source_url": "https://example.test/runtime.zip", "bytes": int64(len(rtZip)), "sha256": sha256HexBytes(rtZip)},
	}
	synth := &loadedRuntimeProfile{
		raw: map[string]any{
			"profile": "synth-win-cuda-x64", "platform": "Windows", "architecture": "x64", "mode": "cuda",
			"engine_release": pinnedWinRelease, "archives": archivesAny,
			"engine_binary": "engine/llama-server.exe", "runtime_library_manifest": "engine/engine-sha256.json", "libraries": libs,
		},
		profile: "synth-win-cuda-x64", mode: "cuda", engineRelease: pinnedWinRelease,
		engineBinary: "engine/llama-server.exe", runtimeLibraryManifest: "engine/engine-sha256.json",
		versionPattern: pinnedWinVersionPattern, versionTimeoutSeconds: 10,
		archives: []runtimeProfileArchive{
			{role: "engine", name: "engine.zip", bytes: int64(len(engZip)), sha256: sha256HexBytes(engZip)},
			{role: "runtime", name: "runtime.zip", bytes: int64(len(rtZip)), sha256: sha256HexBytes(rtZip)},
		},
		members: []runtimeProfileMember{
			{role: "engine", path: "llama-server.exe", bytes: int64(len(engBin)), sha256: libs["llama-server.exe"]},
			{role: "runtime", path: "sub/cudart64_12.dll", bytes: int64(len(cudaDLL)), sha256: libs["cudart64_12.dll"]},
		},
		libraries: libs,
	}

	origPlat, origLoad, origVer := requirePlatformFn, loadProfileFn, queryVersionFn
	t.Cleanup(func() { requirePlatformFn, loadProfileFn, queryVersionFn = origPlat, origLoad, origVer })
	requirePlatformFn = func(...PlatformPair) (PlatformPair, error) { return PlatformPair{System: "Windows", Arch: "x64"}, nil }
	loadProfileFn = func(name string) (*loadedRuntimeProfile, string, error) { return synth, strings.Repeat("b", 64), nil }
	queryVersionFn = func(context.Context, string, string, time.Duration) (map[string]any, error) {
		return map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": "version: 10743 (adfffbe)", "stderr": ""}, nil
	}

	_, err := PrepareRuntime(context.Background(), RuntimePrepareOptions{Profile: "synth-win-cuda-x64", Archive: engPath, OutDir: filepath.Join(tmp, "miss")})
	assertPrepReason(t, err, "runtime_archive_required")

	res, err := PrepareRuntime(context.Background(), RuntimePrepareOptions{
		Profile: "synth-win-cuda-x64", Archive: engPath, RuntimeArchive: rtPath, OutDir: filepath.Join(tmp, "win-cuda"),
	})
	if err != nil {
		t.Fatalf("PrepareRuntime failed: %v", err)
	}
	outDir := res["out"].(string)
	if got, err := os.ReadFile(filepath.Join(outDir, "engine", "cudart64_12.dll")); err != nil || string(got) != "FAKE_CUDART_DLL" {
		t.Fatalf("expected flattened DLL, got %q %v", string(got), err)
	}
	for _, f := range []string{"engine/engine-sha256.json", "runtime-receipt.json"} {
		if _, err := os.Stat(filepath.Join(outDir, filepath.FromSlash(f))); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
}

func makeTestTarGzWithPaxGlobalHeader(t *testing.T, specs []tarSpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag:   tar.TypeXGlobalHeader,
		Name:       "pax_global_header",
		Format:     tar.FormatPAX,
		PAXRecords: map[string]string{"comment": "0123456789abcdef0123456789abcdef01234567"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, s := range specs {
		kind := s.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		hdr := &tar.Header{Name: s.name, Mode: 0o644, Size: int64(len(s.data)), Typeflag: kind, Linkname: s.link}
		if kind == tar.TypeDir {
			hdr.Mode, hdr.Size = 0o755, 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if kind == tar.TypeReg || kind == tar.TypeRegA {
			if _, err := tw.Write(s.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTarPaxGlobalHeaderIgnored(t *testing.T) {
	tmp := t.TempDir()

	t.Run("polystrata_git_archive", func(t *testing.T) {
		archive := filepath.Join(tmp, "polystrata.tar.gz")
		payload := makeTestTarGzWithPaxGlobalHeader(t, []tarSpec{
			{kind: tar.TypeDir, name: "PolyStrata-0.2.20-poly.13/"},
			{kind: tar.TypeDir, name: "PolyStrata-0.2.20-poly.13/terminal/"},
			{kind: tar.TypeDir, name: "PolyStrata-0.2.20-poly.13/terminal/serve/"},
			{name: "PolyStrata-0.2.20-poly.13/terminal/setup.py", data: []byte("print('ok')\n")},
			{name: "PolyStrata-0.2.20-poly.13/terminal/serve/server.py", data: []byte("print('srv')\n")},
		})
		if err := os.WriteFile(archive, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(tmp, "polystrata-out")
		staging := filepath.Join(tmp, "polystrata-stage")
		if err := os.MkdirAll(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := psExtractAndPublishPolystrata(t.Context(), archive, outDir, "tar_gz", "https://example.test/poly.tar.gz", strings.Repeat("a", 64), staging); err != nil {
			t.Fatalf("psExtractAndPublishPolystrata failed on git-archive tarball: %v", err)
		}
		if _, err := os.Stat(filepath.Join(outDir, "terminal", "setup.py")); err != nil {
			t.Fatalf("expected stripped terminal/setup.py: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(outDir, "pax_global_header")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pax_global_header must not be extracted, stat err=%v", err)
		}
	})

	t.Run("engine_tar_archive", func(t *testing.T) {
		archive := filepath.Join(tmp, "engine.tar.gz")
		payload := makeTestTarGzWithPaxGlobalHeader(t, []tarSpec{
			{kind: tar.TypeDir, name: "bin/"},
			{name: "bin/llama-server", data: []byte("fake-bin")},
		})
		if err := os.WriteFile(archive, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(tmp, "engine-out")
		rel, err := ExtractEngineTar(t.Context(), archive, outDir)
		if err != nil {
			t.Fatalf("ExtractEngineTar failed on tarball with pax_global_header: %v", err)
		}
		if rel != "bin/llama-server" {
			t.Fatalf("selected binary = %q, want bin/llama-server", rel)
		}
		if _, err := os.Lstat(filepath.Join(outDir, "pax_global_header")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pax_global_header must not be extracted, stat err=%v", err)
		}
	})
}
