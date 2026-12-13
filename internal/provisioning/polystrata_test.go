package provisioning

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func makeFakeMachO(cpu uint32) []byte {
	b := make([]byte, 24)
	binary.LittleEndian.PutUint32(b[0:4], 0xFEEDFACF)
	binary.LittleEndian.PutUint32(b[4:8], cpu)
	return b
}

func makeFakeMachOFat(cpus ...uint32) []byte {
	b := make([]byte, 8+20*len(cpus))
	b[0], b[1], b[2], b[3] = 0xCA, 0xFE, 0xBA, 0xBE
	binary.BigEndian.PutUint32(b[4:8], uint32(len(cpus)))
	for i, c := range cpus {
		binary.BigEndian.PutUint32(b[8+20*i:12+20*i], c)
	}
	return b
}

func makeFakeELF(mach uint16, bigEnd bool) []byte {
	b := make([]byte, 32)
	copy(b[0:4], "\x7fELF")
	b[4], b[6] = 2, 1
	if bigEnd {
		b[5] = 2
		binary.BigEndian.PutUint16(b[18:20], mach)
	} else {
		b[5] = 1
		binary.LittleEndian.PutUint16(b[18:20], mach)
	}
	return b
}

func makeFakePE(mach uint16) []byte {
	b := make([]byte, 70)
	b[0], b[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(b[60:64], 64)
	copy(b[64:68], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[68:70], mach)
	return b
}

func makeFakePolystrataVenv(t *testing.T, outDir, system string) string {
	t.Helper()
	venv := filepath.Join(outDir, ".venv")
	if err := os.MkdirAll(filepath.Join(venv, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(venv, "pyvenv.cfg"), []byte("version = 3.12.0\n"), 0o644)
	realPy, _ := exec.LookPath("python3")
	if realPy == "" {
		realPy, _ = exec.LookPath("python")
	}
	pyBin := filepath.Join(venv, "bin", "python")
	if system == "Windows" {
		_ = os.MkdirAll(filepath.Join(venv, "Scripts"), 0o755)
		pyBin = filepath.Join(venv, "Scripts", "python.exe")
	}
	body := "#!/bin/sh\nexec \"" + realPy + "\" \"$@\"\n"
	if realPy == "" {
		body = "#!/bin/sh\necho '3.12'\n"
	}
	if err := os.WriteFile(pyBin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return pyBin
}

func makePolystrataSourceTar(t *testing.T, dst, setupPy string) string {
	t.Helper()
	if setupPy == "" {
		setupPy = "print('ok')\n"
	}
	return writeTestTarGz(t, dst, []testTarItem{
		{name: "PolyStrata-v0.2.20-poly.9/terminal/setup.py", body: []byte(setupPy)},
		{name: "PolyStrata-v0.2.20-poly.9/terminal/serve/server.py", body: []byte("print('srv')\n")},
		{name: "PolyStrata-v0.2.20-poly.9/terminal/requirements.txt", body: []byte("numpy==2.5.3\n")},
	})
}

func TestPolystrataBinaryArchValidator(t *testing.T) {
	tmp := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, b, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mArm := write("macho-arm", makeFakeMachO(0x0100000C))
	mX64 := write("macho-x64", makeFakeMachO(0x01000007))
	mFat := write("macho-fat", makeFakeMachOFat(0x01000007, 0x0100000C))
	eX64 := write("elf-x64", makeFakeELF(62, false))
	eArmBE := write("elf-arm-be", makeFakeELF(183, true))
	pX64 := write("pe-x64", makeFakePE(0x8664))
	pArm := write("pe-arm", makeFakePE(0xAA64))
	bad := write("junk", []byte("not-a-binary"))

	cases := []struct {
		path, sys, arch string
		want            bool
	}{
		{mArm, "Darwin", "arm64", true}, {mArm, "Darwin", "x64", false},
		{mX64, "Darwin", "x64", true}, {mFat, "Darwin", "arm64", true}, {mFat, "Darwin", "x64", true},
		{eX64, "Linux", "x64", true}, {eX64, "Linux", "arm64", false}, {eX64, "Darwin", "arm64", false},
		{eArmBE, "Linux", "arm64", true},
		{pX64, "Windows", "x64", true}, {pX64, "Windows", "arm64", false},
		{pArm, "Windows", "arm64", true}, {bad, "Darwin", "arm64", false}, {bad, "Linux", "x64", false}, {bad, "Windows", "x64", false},
	}
	for _, tc := range cases {
		if got := IsCompatiblePolystrataBinary(tc.path, tc.sys, tc.arch); got != tc.want {
			t.Errorf("IsCompatiblePolystrataBinary(%s,%s,%s)=%v want %v", filepath.Base(tc.path), tc.sys, tc.arch, got, tc.want)
		}
	}
}

func TestPolystrataPreflightBlockers(t *testing.T) {
	tmp := t.TempDir()
	diskOK := func(string) (int64, error) { return 500 * 1024 * 1024 * 1024, nil }
	mac := [2]string{"Darwin", "arm64"}
	lin := [2]string{"Linux", "x64"}
	mac15, mac14 := "15.4", "14.7"

	// 1. Credentialed env URL
	_, err := RunPolystrataPreflight(context.Background(), PolystrataPreflightOptions{
		OutDir: filepath.Join(tmp, "p1", "ps"), DataDir: filepath.Join(tmp, "p1", "data"),
		EngineOnly: true, PrebuiltSource: "https://example.com/a.tar.gz",
		PlatformInfo: &mac, MacOSVersion: &mac15, DiskFreeFn: diskOK,
		Env: map[string]string{"HF_ENDPOINT": "https://user:secret@hf.example.com", "PATH": ""},
	})
	requirePrepReason(t, err, "polystrata_credentialed_env_url")

	// 2. Python 3.15 rejection
	if runtime.GOOS != "windows" {
		binDir := filepath.Join(tmp, "py315bin")
		_ = os.MkdirAll(binDir, 0o755)
		py315 := filepath.Join(binDir, "python3")
		_ = os.WriteFile(py315, []byte("#!/bin/sh\nprintf '3.15\\n"+py315+"\\n'\n"), 0o755)
		creator, blockers := ResolvePolystrataVenvCreator(context.Background(), PolystrataPythonOptions{
			System: "Linux", Env: map[string]string{"PATH": binDir},
		})
		if creator != nil || len(blockers) != 1 || blockers[0]["code"] != "polystrata_python_unsupported" {
			t.Fatalf("expected python 3.15 rejection, got creator=%+v blockers=%+v", creator, blockers)
		}
		if !strings.Contains(blockers[0]["message"].(string), "3.15") {
			t.Fatalf("expected 3.15 mentioned in blocker: %+v", blockers[0])
		}
	}

	// 3. Sibling migration risk
	sibParent := filepath.Join(tmp, "shared")
	sib := filepath.Join(sibParent, "PolyStrata-old")
	_ = os.MkdirAll(filepath.Join(sib, "models", "m1"), 0o755)
	_ = os.WriteFile(filepath.Join(sib, "setup.py"), []byte("pass\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sib, "models", "m1", "w.gguf"), []byte("x"), 0o644)
	_, err = RunPolystrataPreflight(context.Background(), PolystrataPreflightOptions{
		OutDir: filepath.Join(sibParent, "ps-new"), DataDir: filepath.Join(sibParent, "ps-data"),
		PlatformInfo: &mac, MacOSVersion: &mac15, XcodeCLTCheck: func() bool { return true },
		DiskFreeFn: diskOK, Env: map[string]string{"PATH": ""},
	})
	requirePrepReason(t, err, "polystrata_sibling_migration_risk")

	// 4. macOS too old + Xcode CLT missing
	_, err = RunPolystrataPreflight(context.Background(), PolystrataPreflightOptions{
		OutDir: filepath.Join(tmp, "iso1", "ps"), DataDir: filepath.Join(tmp, "iso1", "data"),
		PlatformInfo: &mac, MacOSVersion: &mac14, XcodeCLTCheck: func() bool { return false },
		DiskFreeFn: diskOK, Env: map[string]string{"PATH": ""},
	})
	pe := requirePrepReason(t, err, "polystrata_macos_too_old")
	codes := map[string]bool{}
	for _, b := range pe.Details["blockers"].([]map[string]any) {
		codes[b["code"].(string)] = true
	}
	if !codes["polystrata_xcode_clt_missing"] {
		t.Fatalf("expected xcode_clt_missing blocker too, got %+v", codes)
	}

	// 5. Linux NVIDIA driver < 580
	_, err = RunPolystrataPreflight(context.Background(), PolystrataPreflightOptions{
		OutDir: filepath.Join(tmp, "iso2", "ps"), DataDir: filepath.Join(tmp, "iso2", "data"),
		EngineOnly: true, PrebuiltSource: "https://example.com/a.tar.gz", Backend: "cuda",
		PlatformInfo: &lin, DiskFreeFn: diskOK, Env: map[string]string{"PATH": ""},
		GPUProbe: func(context.Context, string) map[string]any {
			return map[string]any{"devices": []map[string]any{{"vendor": "nvidia", "driver_version": "570.12"}}}
		},
	})
	pe = requirePrepReason(t, err, "polystrata_python_unsupported")
	foundOldDriver := false
	for _, b := range pe.Details["blockers"].([]map[string]any) {
		if b["code"] == "polystrata_nvidia_driver_too_old" {
			foundOldDriver = true
		}
	}
	if !foundOldDriver {
		t.Fatalf("expected polystrata_nvidia_driver_too_old in %+v", pe.Details["blockers"])
	}
}

func TestPolystrataProcessGroupCancelKillsDescendants(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process-group kill test")
	}
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "grandchild.pid")
	setupScript := filepath.Join(tmp, "setup.py")
	pyBody := "import os, subprocess, sys, time\n" +
		"p = subprocess.Popen(['sleep', '60'])\n" +
		"open(" + strconv.Quote(pidFile) + ", 'w').write(str(p.pid))\n" +
		"print('READY', flush=True)\n" +
		"time.sleep(60)\n"
	if err := os.WriteFile(setupScript, []byte(pyBody), 0o644); err != nil {
		t.Fatal(err)
	}
	pyExec, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if raw, rErr := os.ReadFile(pidFile); rErr == nil && strings.TrimSpace(string(raw)) != "" {
				time.Sleep(50 * time.Millisecond)
				cancel()
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		cancel()
	}()
	_, runErr := psRunSetupProcess(ctx, psSetupRequest{
		root: tmp, venvPy: pyExec, dataDir: tmp, logPath: filepath.Join(tmp, SetupLogName),
		mode: "text", system: "Darwin", timeout: 30 * time.Second,
	})
	pe := requirePrepReason(t, runErr, "polystrata_setup_cancelled")
	if pe.Code != 130 {
		t.Fatalf("expected exit code 130, got %d", pe.Code)
	}
	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("grandchild pid not written: %v", err)
	}
	gcPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || gcPID <= 0 {
		t.Fatalf("bad grandchild pid %q", string(rawPID))
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && psPIDAlive(gcPID) {
		time.Sleep(50 * time.Millisecond)
	}
	if psPIDAlive(gcPID) {
		t.Fatalf("grandchild process %d is still alive after process-group cancellation", gcPID)
	}
}
