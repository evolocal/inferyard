package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpdateAdmissionFreezeCancelGuardPreApplyVerifyAndWindowsRecovery(t *testing.T) {
	payload := buildTestTarGz(t, map[string][]byte{
		"inferyard-studio-v0.10.0-linux-amd64/inferyard-studio": []byte("new-bin"),
	}, nil)
	m := newMockUpdateServer(t, payload)

	stagingRoot := filepath.Join(t.TempDir(), "staging")
	tamperSvc := newLinuxUpdateSvc(t, m.srv.URL+"/latest", func(o *UpdateOptions) {
		o.StagingRoot, o.DisableAutoDownload = stagingRoot, true
	})
	_, err := tamperSvc.CheckForUpdate(context.Background())
	must(t, err)
	_, err = tamperSvc.updater.downloadUpdate(context.Background(), true)
	must(t, err)
	tamperSvc.updater.mu.Lock()
	artifactPath := tamperSvc.updater.stagedArtifact
	tamperSvc.updater.mu.Unlock()
	mustWriteFile(t, artifactPath, []byte("tampered"), 0o600)
	st, err := tamperSvc.ApplyUpdate(context.Background(), false)
	if err == nil || st.State != UpdateError || st.ErrorCode != "update_checksum_mismatch" || st.FallbackPath != "" {
		t.Fatalf("tampered pre-apply file was not rejected: state=%+v err=%v", st, err)
	}
	if entries, _ := os.ReadDir(stagingRoot); len(entries) != 0 {
		t.Fatalf("tampered staging dir not deleted: %v", entries)
	}

	enteredApply, releaseApply := make(chan struct{}), make(chan struct{})
	applySvc := newLinuxUpdateSvc(t, m.srv.URL+"/latest", func(o *UpdateOptions) {
		o.StagingRoot, o.DisableAutoDownload = filepath.Join(t.TempDir(), "staging2"), true
		o.ApplyFunc = func(_ context.Context, plan platformApplyPlan) error {
			close(enteredApply)
			<-releaseApply
			if _, statErr := os.Stat(plan.ArtifactPath); statErr != nil {
				return statErr
			}
			return &updateCheckError{code: "update_apply_failed", message: "simulated fail"}
		}
	})
	configureTestService(applySvc, t.TempDir())
	_, err = applySvc.CheckForUpdate(context.Background())
	must(t, err)
	_, err = applySvc.updater.downloadUpdate(context.Background(), true)
	must(t, err)
	applyDone := make(chan error, 1)
	go func() { _, applyErr := applySvc.ApplyUpdate(context.Background(), false); applyDone <- applyErr }()
	<-enteredApply

	if cancelled := applySvc.CancelUpdate(); cancelled.State != UpdateApplying {
		t.Fatalf("late CancelUpdate altered applying state: %+v", cancelled)
	}
	if _, apiErr := applySvc.CreateModelDownload(CreateDownloadRequest{SourceUrl: DefaultModelURL()}, ""); apiErr == nil || apiErr.Code != "conflict" || apiErr.Details["reason"] != "update_applying" {
		t.Fatalf("expected download blocked with update_applying, got %+v", apiErr)
	}
	applySvc.mu.Lock()
	runErr := applySvc.admitRunLocked()
	applySvc.mu.Unlock()
	if runErr == nil || runErr.Details["reason"] != "update_applying" {
		t.Fatalf("expected run admission blocked with update_applying, got %+v", runErr)
	}

	close(releaseApply)
	if err := <-applyDone; err == nil {
		t.Fatal("expected simulated apply failure")
	}
	applySvc.mu.Lock()
	restoredErr := applySvc.admitRunLocked()
	applySvc.mu.Unlock()
	mustAPI(t, restoredErr)

	winStaging := filepath.Join(t.TempDir(), "win-staging")
	errFile := filepath.Join(winStaging, updateErrorRecordFile)
	errPayload := append([]byte("\xEF\xBB\xBF"), []byte(`{"version":"0.10.0","release_url":"`+m.srv.URL+`/releases/v0.10.0","exit_code":1}`)...)
	mustWriteFile(t, errFile, errPayload, 0o600)
	winSvc := newUpdateTestService(t, UpdateOptions{APIURL: m.srv.URL + "/latest", CurrentVersion: "0.9.9", StagingRoot: winStaging})
	winSvc.StartBackgroundUpdateCheck()
	if got := winSvc.UpdateStatus(); got.State != UpdateError || got.ErrorCode != "update_windows_install_failed" || got.Release == nil || got.Release.ReleaseURL == "" {
		t.Fatalf("expected pending Windows apply error surfaced, got %+v", got)
	}
	mustNotExist(t, errFile)
}

func TestUpdateActiveWorkloadGuardAndUnwritableFallback(t *testing.T) {
	payload := buildTestTarGz(t, map[string][]byte{
		"inferyard-studio-v0.10.0-linux-amd64/inferyard-studio": []byte("new-binary"),
	}, nil)
	m := newMockUpdateServer(t, payload)

	var allowWrite, applied atomic.Bool
	s := newLinuxUpdateSvc(t, m.srv.URL+"/latest", func(o *UpdateOptions) {
		o.DisableAutoDownload = true
		o.InspectTarget = func() updateInstallTarget {
			if !allowWrite.Load() {
				return updateInstallTarget{ExePath: "/readonly/inferyard-studio", InstallDir: "/readonly", BlockCode: "update_path_unwritable", BlockMessage: "安装目录不可写"}
			}
			return updateInstallTarget{ExePath: "/writable/inferyard-studio", InstallDir: "/writable", CanSelfUpdate: true}
		}
		o.ApplyFunc = func(_ context.Context, _ platformApplyPlan) error { applied.Store(true); return nil }
	})

	_, err := s.CheckForUpdate(context.Background())
	must(t, err)
	_, err = s.updater.downloadUpdate(context.Background(), true)
	must(t, err)

	s.mu.Lock()
	s.runs = append(s.runs, &runEntry{Task: RunTask{TaskId: "r1", State: "running"}})
	s.downloads = append(s.downloads, &downloadEntry{Task: DownloadTask{TaskId: "d1", State: "downloading"}})
	s.mu.Unlock()

	st, err := s.ApplyUpdate(context.Background(), false)
	if !errors.Is(err, ErrUpdateWorkloadActive) || st.State != UpdateReadyToApply || !st.Workloads.Any() || applied.Load() {
		t.Fatalf("expected active workload guard, got state=%+v err=%v applied=%v", st, err, applied.Load())
	}

	st, err = s.ApplyUpdate(context.Background(), true)
	if err == nil || st.State != UpdateError || st.ErrorCode != "update_path_unwritable" || st.FallbackPath == "" || applied.Load() {
		t.Fatalf("expected unwritable fallback error, got state=%+v err=%v applied=%v", st, err, applied.Load())
	}
	mustExist(t, st.FallbackPath)

	allowWrite.Store(true)
	_, err = s.updater.downloadUpdate(context.Background(), true)
	must(t, err)
	st, err = s.ApplyUpdate(context.Background(), true)
	if err != nil || st.State != UpdateApplying || !applied.Load() {
		t.Fatalf("confirmed writable apply failed: state=%+v err=%v applied=%v", st, err, applied.Load())
	}
}

func TestUpdatePlatformHelpersAndSecurityGuards(t *testing.T) {
	tmp := t.TempDir()
	exePath := filepath.Join(tmp, "InferYard Studio.app", "Contents", "MacOS", "inferyard-studio")
	mustWriteFile(t, exePath, []byte("exe"), 0o755)
	if gotApp, code, _ := resolveDarwinAppBundle(exePath); code != "" || filepath.Base(gotApp) != "InferYard Studio.app" {
		t.Fatalf("resolveDarwinAppBundle failed: app=%q code=%q", gotApp, code)
	}
	for _, tc := range []struct{ path, want string }{
		{"/private/var/folders/x/AppTranslocation/ABC/d/InferYard Studio.app/Contents/MacOS/inferyard-studio", "update_app_translocated"},
		{filepath.Join(tmp, "plain-binary"), "update_not_app_bundle"},
	} {
		if _, code, _ := resolveDarwinAppBundle(tc.path); code != tc.want {
			t.Fatalf("resolveDarwinAppBundle(%q) code = %q, want %q", tc.path, code, tc.want)
		}
	}

	goodArchive := filepath.Join(tmp, "good.tar.gz")
	mustWriteFile(t, goodArchive, buildTestTarGz(t, map[string][]byte{
		"inferyard-studio-v0.10.0-linux-amd64/inferyard-studio": []byte("v2-binary"),
		"inferyard-studio-v0.10.0-linux-amd64/LICENSE":          []byte("MIT"),
	}, nil), 0o600)
	extracted, err := extractUpdateTarGz(goodArchive, filepath.Join(tmp, "extract"))
	must(t, err)
	linuxExe := filepath.Join(tmp, "linux-install", "inferyard-studio")
	mustWriteFile(t, linuxExe, []byte("v1-binary"), 0o755)
	must(t, applyLinuxExtracted(extracted, linuxExe))
	if raw, _ := os.ReadFile(linuxExe); string(raw) != "v2-binary" {
		t.Fatalf("linux binary not replaced: %q", string(raw))
	}

	for name, data := range map[string][]byte{
		"evil.tar.gz":    buildTestTarGz(t, map[string][]byte{"../escape": []byte("bad")}, nil),
		"symlink.tar.gz": buildTestTarGz(t, nil, map[string]string{"link": "/etc/passwd"}),
	} {
		p := filepath.Join(tmp, name)
		mustWriteFile(t, p, data, 0o600)
		if _, err := extractUpdateTarGz(p, filepath.Join(tmp, "extract-"+name)); err == nil {
			t.Fatalf("expected %s to fail", name)
		}
	}
	if script := windowsUpdateScriptContent(); !strings.Contains(script, "[string]$InstallDir") || !strings.Contains(script, "/VERYSILENT") {
		t.Fatalf("unexpected Windows helper script: %s", script)
	}
}

func TestExtractUpdateTarGzRejectsSizeOverflow(t *testing.T) {
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	payload := []byte("ok")
	must(t, tw.WriteHeader(&tar.Header{
		Name:     "inferyard-studio",
		Mode:     0o755,
		Size:     int64(len(payload)),
		Typeflag: tar.TypeReg,
	}))
	_, err := tw.Write(payload)
	must(t, err)
	must(t, tw.Flush())
	// Append a crafted tar header whose Size would overflow totalBytes+hdr.Size.
	var hdr [512]byte
	copy(hdr[0:100], "huge")
	copy(hdr[100:108], "0000644\x00")
	copy(hdr[108:116], "0000000\x00")
	copy(hdr[116:124], "0000000\x00")
	// Encode math.MaxInt64 in base-256 GNU tar format (high bit set).
	hdr[124] = 0x80
	size := uint64(math.MaxInt64)
	for i := 11; i >= 1; i-- {
		hdr[124+i] = byte(size & 0xff)
		size >>= 8
	}
	copy(hdr[136:148], "00000000000\x00")
	copy(hdr[148:156], "        ")
	hdr[156] = tar.TypeReg
	var sum int64
	for _, b := range hdr {
		sum += int64(b)
	}
	chksum := []byte("000000\x00 ")
	for i := 5; i >= 0; i-- {
		chksum[i] = byte('0' + (sum & 7))
		sum >>= 3
	}
	copy(hdr[148:156], chksum)
	_, err = gz.Write(hdr[:])
	must(t, err)
	must(t, gz.Close())

	archive := filepath.Join(t.TempDir(), "overflow.tar.gz")
	mustWriteFile(t, archive, raw.Bytes(), 0o600)
	if _, err := extractUpdateTarGz(archive, filepath.Join(t.TempDir(), "out")); err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("expected max size rejection on int64 overflow header, got %v", err)
	}
}
