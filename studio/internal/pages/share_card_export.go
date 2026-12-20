package pages

import (
	"cmp"
	"errors"
	"inferyard/studio/internal/design"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"

	"inferyard/studio/internal/l10n"
)

type shareCardSink interface {
	CopyPNG(pngBytes []byte) error
	SavePNG(win *mygo.Window, title, defaultName string, pngBytes []byte) (savedPath string, cancelled bool, err error)
}

type osShareCardSink struct{}

func (osShareCardSink) CopyPNG(pngBytes []byte) error {
	if len(pngBytes) == 0 {
		return errors.New("empty image")
	}
	return mygo.Clipboard.WriteImage(pngBytes)
}

func (osShareCardSink) SavePNG(win *mygo.Window, title, defaultName string, pngBytes []byte) (string, bool, error) {
	if len(pngBytes) == 0 {
		return "", false, errors.New("empty image")
	}
	dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent: win, Title: title, DefaultPath: defaultName,
		Filters: []mygo.FileFilter{{Name: "PNG", Extensions: []string{"png"}}},
	})
	if err != nil || dest == "" {
		return "", err == nil, err
	}
	if filepath.Ext(dest) == "" {
		dest += ".png"
	}
	if err := writeFileAtomic(dest, pngBytes, 0o644); err != nil {
		return "", false, err
	}
	return dest, false, nil
}

func writeFileAtomic(dest string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".inferyard-card-*.tmp")
	if err != nil {
		return err
	}
	tmpPath, cleanup := tmp.Name(), true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *viewState) activeShareCardSink() shareCardSink {
	if s.shareCardSink != nil {
		return s.shareCardSink
	}
	return osShareCardSink{}
}

func (s *viewState) runShareCardExport(work func(sink shareCardSink, data []byte, loc string) (statusToast, errToast string)) {
	st := s.shareCard
	if !st.canExport() {
		return
	}
	loc := l10n.CurrentLocale()
	if currentUIContext() != nil {
		loc = design.ContextLocale()
	}
	sink, data := s.activeShareCardSink(), st.pngBytes
	st.exporting = true
	s.runShareCardAsync(func() func() {
		statusMsg, errMsg := work(sink, data, loc)
		return func() {
			if s.shareCard == st {
				st.exporting = false
			}
			if errMsg != "" {
				s.enqueueErrorToast(errMsg)
			} else if statusMsg != "" {
				s.enqueueStatusToast(statusMsg)
			}
		}
	})
}

func (s *viewState) copyShareCardImage() {
	s.runShareCardExport(func(sink shareCardSink, data []byte, loc string) (string, string) {
		if err := sink.CopyPNG(data); err != nil {
			return "", l10n.T(loc, "share_card.toast.copy_failed")
		}
		return l10n.T(loc, "share_card.toast.copied"), ""
	})
}

func (s *viewState) saveShareCardImage() {
	st := s.shareCard
	if st == nil {
		return
	}
	defaultName, win := cmp.Or(st.spec.SuggestedFilename, "inferyard-benchmark.png"), s.win
	if st.opts.Template == shareTemplateSingle && st.spec.SelectedRun != nil {
		defaultName = shareCardFilename("inferyard", st.spec.SelectedRun.Name)
	}
	s.runShareCardExport(func(sink shareCardSink, data []byte, loc string) (string, string) {
		saved, cancelled, err := sink.SavePNG(win, l10n.T(loc, "share_card.dialog.save_title"), defaultName, data)
		if err != nil {
			return "", l10n.T(loc, "share_card.toast.save_failed")
		}
		if cancelled {
			return "", ""
		}
		return l10n.Tf(loc, "share_card.toast.saved", "name", filepath.Base(saved)), ""
	})
}
