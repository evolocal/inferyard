package provisioning

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type testTarItem struct {
	name string
	body []byte
	exec bool
}

func writeTestTarGz(t *testing.T, dst string, items []testTarItem) string {
	t.Helper()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create tar: %v", err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, it := range items {
		mode := int64(0o644)
		if it.exec {
			mode = 0o755
		}
		hdr := &tar.Header{Name: it.name, Mode: mode, Size: int64(len(it.body)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar hdr: %v", err)
		}
		if _, err := tw.Write(it.body); err != nil {
			t.Fatalf("tar write: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tw close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gz close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("f close: %v", err)
	}
	return dst
}

func writeTestZip(t *testing.T, dst string, items []testTarItem) string {
	t.Helper()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, it := range items {
		fh := &zip.FileHeader{Name: it.name, Method: zip.Deflate}
		mode := uint32(0o100644)
		if it.exec {
			mode = 0o100755
		}
		fh.ExternalAttrs = mode << 16
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatalf("zip create: %v", err)
		}
		if _, err := w.Write(it.body); err != nil {
			t.Fatalf("zip write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zw close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("f close: %v", err)
	}
	return dst
}

func fakeStrataTerminalArchive(t *testing.T, dst string, strataExit int, pyScript string) string {
	t.Helper()
	if pyScript == "" {
		pyScript = "#!/bin/sh\nexit 0\n"
	}
	strataSh := "#!/bin/sh\nexit " + string(rune('0'+strataExit)) + "\n"
	strataCmd := "@exit /b " + string(rune('0'+strataExit)) + "\r\n"
	return writeTestTarGz(t, dst, []testTarItem{
		{name: "bin/strata", body: []byte(strataSh), exec: true},
		{name: "bin/strata.cmd", body: []byte(strataCmd), exec: true},
		{name: "serve/server.py", body: []byte("print('serve')\n")},
		{name: "setup.py", body: []byte("print('setup')\n")},
		{name: "VERSION", body: []byte("0.1.74\n")},
		{name: "python/bin/python", body: []byte(pyScript), exec: true},
		{name: "python/lib/site.py", body: []byte("")},
	})
}

func readJSONFileMap(t *testing.T, p string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", p, err)
	}
	return m
}

func requirePrepReason(t *testing.T, err error, want string) *PreparationError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected PreparationError(%q), got nil", want)
	}
	var pe *PreparationError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *PreparationError, got %T: %v", err, err)
	}
	if pe.Reason != want {
		t.Fatalf("reason=%q, want %q (details=%v)", pe.Reason, want, pe.Details)
	}
	return pe
}

func TestStrataRejectsInvalidInputsAndLowDisk(t *testing.T) {
	tmp := t.TempDir()
	arch := fakeStrataTerminalArchive(t, filepath.Join(tmp, "strata-control-0.1.74-macos-arm64.tar.gz"), 0, "")
	mac := [2]string{"Darwin", "arm64"}
	diskOK := func(string) (int64, error) { return 50 * 1024 * 1024 * 1024, nil }

	_, err := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: filepath.Join(tmp, "o1"), TerminalSource: "https://example.invalid/strata-control-0.1.74-macos-arm64.tar.gz",
		SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskOK,
	})
	requirePrepReason(t, err, "invalid_input")

	_, err = PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: filepath.Join(tmp, "o2"), TerminalSource: arch, ExpectedSHA256: strings.Repeat("0", 64),
		SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskOK,
	})
	requirePrepReason(t, err, "engine_checksum_mismatch")

	badPlat := [2]string{"Darwin", "x86_64"}
	_, err = PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: filepath.Join(tmp, "o3"), TerminalSource: arch, SkipEngine: true, PlatformInfo: &badPlat, DiskFreeFn: diskOK,
	})
	requirePrepReason(t, err, "local_engine_platform_unsupported")

	diskLow := func(string) (int64, error) { return 100 * 1024 * 1024, nil }
	pe := requirePrepReason(t, func() error {
		_, e := PrepareStrata(context.Background(), StrataPrepareOptions{
			OutDir: filepath.Join(tmp, "o4"), TerminalSource: arch, SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskLow,
		})
		return e
	}(), "polystrata_disk_insufficient")
	if _, ok := pe.Details["blockers"]; !ok {
		t.Fatalf("expected blockers in details: %v", pe.Details)
	}
}

func TestStrataEndToEndWithEngineAndSkipEngine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake python/strata shell wrappers")
	}
	tmp := t.TempDir()
	mac := [2]string{"Darwin", "arm64"}
	diskOK := func(string) (int64, error) { return 100 * 1024 * 1024 * 1024, nil }

	// Full PrepareStrata with mock shape_engine installer
	pyFake := `#!/bin/sh
comp="$5"
eng="$comp/shapes/q4_lite/engine/0.1.74-macos-arm64-metal"
mkdir -p "$eng"
printf '#!/bin/sh\nexit 0\n' > "$eng/strata"
printf '#!/bin/sh\nexit 0\n' > "$eng/strata-q4-lite"
chmod 755 "$eng/strata" "$eng/strata-q4-lite"
echo "$eng/strata"
`
	arch := fakeStrataTerminalArchive(t, filepath.Join(tmp, "strata-control-0.1.74-macos-arm64.tar.gz"), 0, pyFake)
	outFull := filepath.Join(tmp, "engines", "strata-v0.2.26")
	dataFull := filepath.Join(tmp, "Strata-data")
	var events []TransferProgress
	res, err := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: outFull, DataDir: dataFull, TerminalSource: arch, ReleaseVersion: "v0.2.26",
		PlatformInfo: &mac, DiskFreeFn: diskOK, Emitter: NewProgressEmitter(nil, func(ev TransferProgress) { events = append(events, ev) }),
	})
	if err != nil {
		t.Fatalf("PrepareStrata full failed: %v", err)
	}
	if res["version"] != "v0.2.26" || res["terminal_version"] != "0.1.74" || res["ready_to_run"] != true {
		t.Fatalf("unexpected result: %+v", res)
	}
	if comp, _ := res["engine_component"].(string); !strings.Contains(comp, "q4_lite") {
		t.Fatalf("expected engine_component path, got %v", res["engine_component"])
	}
	linkTarget, err := os.Readlink(filepath.Join(outFull, "terminal", "current"))
	if err != nil || linkTarget != "0.1.74" {
		t.Fatalf("current symlink = %q, err=%v", linkTarget, err)
	}
	receipt := readJSONFileMap(t, filepath.Join(outFull, RuntimeReceiptName))
	if receipt["definition"] != StrataRuntimeReceiptDefinition || receipt["terminal_version"] != "0.1.74" {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	inst := readJSONFileMap(t, res["installation_path"].(string))
	if inst["family"] != "strata" {
		t.Fatalf("unexpected installation family: %+v", inst)
	}
	envMap, _ := inst["environment"].(map[string]any)
	wantComp, _ := filepath.EvalSymlinks(filepath.Join(outFull, "components"))
	if wantComp == "" {
		wantComp = filepath.Join(outFull, "components")
	}
	if envMap["STRATA_COMPONENTS_DIR"] != wantComp {
		t.Fatalf("expected STRATA_COMPONENTS_DIR=%q in installation environment, got %+v", wantComp, envMap)
	}
	if len(events) < 4 {
		t.Fatalf("expected progress events across 4 steps, got %d", len(events))
	}

	// --skip-engine + resume reuse + version upgrade
	outSkip := filepath.Join(tmp, "engines", "strata-skip")
	first, err := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: outSkip, TerminalSource: arch, ReleaseVersion: "v0.2.26",
		SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskOK,
	})
	if err != nil {
		t.Fatalf("PrepareStrata skip-engine failed: %v", err)
	}
	if first["ready_to_run"] != false || first["engine_component"] != nil || first["resumed"] != false {
		t.Fatalf("unexpected skip-engine result: %+v", first)
	}
	_, err = PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: outSkip, TerminalSource: arch, SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskOK,
	})
	requirePrepReason(t, err, "output_exists")

	again, err := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: outSkip, TerminalSource: arch, Resume: true, SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskOK,
	})
	if err != nil || again["resumed"] != true || again["version"] != "v0.2.26" {
		t.Fatalf("resume failed: err=%v res=%+v", err, again)
	}

	newer := fakeStrataTerminalArchive(t, filepath.Join(tmp, "strata-control-0.1.74.2-macos-arm64.tar.gz"), 0, "")
	upgraded, err := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: outSkip, TerminalSource: newer, Resume: true, SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskOK,
	})
	if err != nil || upgraded["resumed"] != false || upgraded["terminal_version"] != "0.1.74.2" || upgraded["version"] != nil {
		t.Fatalf("upgrade failed: err=%v res=%+v", err, upgraded)
	}
}

func TestStrataFeedFailurePreventsPublish(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake strata wrapper")
	}
	tmp := t.TempDir()
	mac := [2]string{"Darwin", "arm64"}
	diskOK := func(string) (int64, error) { return 100 * 1024 * 1024 * 1024, nil }
	badArch := fakeStrataTerminalArchive(t, filepath.Join(tmp, "strata-control-0.1.74-macos-arm64.tar.gz"), 3, "")
	out := filepath.Join(tmp, "engines", "strata-bad-feed")

	_, err := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: out, TerminalSource: badArch, SkipEngine: true, PlatformInfo: &mac, DiskFreeFn: diskOK,
	})
	pe := requirePrepReason(t, err, "strata_feed_signature_invalid")
	if pe.Details["failure_stage"] != "verifying" {
		t.Fatalf("expected verifying stage, got %+v", pe.Details)
	}
	for _, p := range []string{
		filepath.Join(out, "terminal", "0.1.74"),
		filepath.Join(out, InstallationFileName),
		filepath.Join(out, RuntimeReceiptName),
	} {
		if psExistsLstat(p) {
			t.Fatalf("path should not exist after failed feed check: %s", p)
		}
	}
}
