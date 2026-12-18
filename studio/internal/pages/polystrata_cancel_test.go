package pages

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestPolystrataCancelDialogSurvivesProgressRebuildsAndShowsCancellingState(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	enteredExtract := make(chan struct{})
	ctxCancelled := make(chan struct{})
	releaseCancel := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseCancel:
		default:
			close(releaseCancel)
		}
	})
	t.Cleanup(core.SetTestPreparePolystrata(func(ctx context.Context, opts provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		step, stepTotal, total, pct := 2, 4, int64(55_380_000), 100.0
		if opts.Emitter != nil {
			opts.Emitter.Emit("downloading_runtime", total, &total, &step, &stepTotal, &pct, "extracting PolyStrata runtime", true)
		}
		close(enteredExtract)
		<-ctx.Done()
		close(ctxCancelled)
		<-releaseCancel
		return nil, ctx.Err()
	}))

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc, err := core.New(t.Context(), core.Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		Paths: &core.BoundPaths{
			Workspace: dir,
			Engines:   filepath.Join(dir, "engines"),
			Models:    filepath.Join(dir, "models"),
			Results:   filepath.Join(dir, "results"),
			Reports:   filepath.Join(dir, "reports"),
			Settings:  filepath.Join(dir, "settings.json"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Shutdown(t.Context()) })

	realTask, apiErr := svc.CreatePolystrataSetup(core.PolystrataSetupRequest{
		EngineOnly:     true,
		DisplayVersion: "v0.2.20-poly.16",
	})
	if apiErr != nil {
		t.Fatalf("CreatePolystrataSetup failed: %v", apiErr)
	}
	select {
	case <-enteredExtract:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PolyStrata setup to enter extracting phase")
	}

	s := readyState("engines")
	s.ctx = t.Context()
	s.service = svc
	s.downloads = svc.Downloads()
	pending := make(chan func(), 8)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// Open cancel confirmation dialog.
	click(t, tt, l10n.TR("downloads.polystrata.cancel_install"))
	settleFrames(tt)
	requireTexts(t, tt,
		l10n.TR("downloads.polystrata.cancel_install_prompt"),
		l10n.TR("downloads.polystrata.cancel_install_confirm"),
	)

	// Simulate repeated live progress rebuilds while the confirm dialog is open:
	// hosted alert dialog must remain open and clickable.
	for range 3 {
		s.downloads[0].DownloadedBytes -= 1024
		s.notify()
		settleFrames(tt)
	}
	requireTexts(t, tt, l10n.TR("downloads.polystrata.cancel_install_confirm"))

	// Confirm cancel: real CancelDownload cancels ctx, badge immediately switches to "取消中",
	// and the cancel button disables while the installer winds down.
	click(t, tt, l10n.TR("downloads.polystrata.cancel_install_confirm"))
	settleFrames(tt)

	select {
	case <-ctxCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected CancelDownload to cancel PolyStrata provisioning context")
	}
	select {
	case fn := <-pending:
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for workDownload UI callback")
	}
	settleFrames(tt)

	requireTexts(t, tt, l10n.TR("common.state.cancelling"))
	cancelBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.cancel_install"))
	if !cancelBtn.Disabled {
		t.Fatal("expected cancel install button to be disabled while cancellation winds down")
	}

	// Let provisioning finish unwinding and verify the task settles cleanly to "cancelled".
	close(releaseCancel)
	deadline := time.Now().Add(5 * time.Second)
	cancelled := false
	for time.Now().Before(deadline) {
		for _, dl := range svc.Downloads() {
			if dl.TaskId == realTask.TaskId && dl.State == "cancelled" {
				cancelled = true
				break
			}
		}
		if cancelled {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !cancelled {
		t.Fatalf("expected core.Service task %s to transition to cancelled, got %+v", realTask.TaskId, svc.Downloads())
	}

	s.downloads = svc.Downloads()
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("common.state.cancelled"))
}

func TestModelDownloadCancelDialogSurvivesProgressRebuildsAndShowsCancellingState(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	enteredDownload := make(chan struct{})
	ctxCancelled := make(chan struct{})
	releaseCancel := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseCancel:
		default:
			close(releaseCancel)
		}
	})
	t.Cleanup(core.SetTestAcquireModel(func(ctx context.Context, _ provisioning.ModelAcquireOptions) (map[string]any, error) {
		close(enteredDownload)
		<-ctx.Done()
		close(ctxCancelled)
		<-releaseCancel
		return nil, ctx.Err()
	}))

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc, err := core.New(t.Context(), core.Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		Paths: &core.BoundPaths{
			Workspace: dir,
			Engines:   filepath.Join(dir, "engines"),
			Models:    filepath.Join(dir, "models"),
			Results:   filepath.Join(dir, "results"),
			Reports:   filepath.Join(dir, "reports"),
			Settings:  filepath.Join(dir, "settings.json"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Shutdown(t.Context()) })

	realTask, apiErr := svc.CreateModelDownload(core.CreateDownloadRequest{
		SourceUrl: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/0123456789abcdef0123456789abcdef01234567/Qwen3-0.6B-Q8_0.gguf",
		OutName:   "qwen-cancel-test",
	}, "")
	if apiErr != nil {
		t.Fatalf("CreateModelDownload failed: %v", apiErr)
	}
	select {
	case <-enteredDownload:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for model download to start")
	}

	s := readyState("models")
	s.ctx = t.Context()
	s.service = svc
	s.downloads = svc.Downloads()
	pending := make(chan func(), 8)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("common.action.cancel_download"))
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("downloads.action.cancel_confirm"))

	for range 3 {
		s.downloads[0].DownloadedBytes += 4096
		s.notify()
		settleFrames(tt)
	}
	requireTexts(t, tt, l10n.TR("downloads.action.cancel_confirm"))

	click(t, tt, l10n.TR("downloads.action.cancel_confirm"))
	settleFrames(tt)

	select {
	case <-ctxCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected CancelDownload to cancel model download context")
	}
	select {
	case fn := <-pending:
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for workDownload UI callback")
	}
	settleFrames(tt)

	requireTexts(t, tt, l10n.TR("common.state.cancelling"))
	cancelBtn := requireRole(t, tt, ui.RoleButton, l10n.TR("common.action.cancel_download"))
	if !cancelBtn.Disabled {
		t.Fatal("expected cancel download button to be disabled while cancellation winds down")
	}

	close(releaseCancel)
	deadline := time.Now().Add(5 * time.Second)
	cancelled := false
	for time.Now().Before(deadline) {
		for _, dl := range svc.Downloads() {
			if dl.TaskId == realTask.TaskId && dl.State == "cancelled" {
				cancelled = true
				break
			}
		}
		if cancelled {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !cancelled {
		t.Fatalf("expected model download task %s to transition to cancelled, got %+v", realTask.TaskId, svc.Downloads())
	}

	s.downloads = svc.Downloads()
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("common.state.cancelled"))
}
