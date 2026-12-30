package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type tarEntrySpec struct {
	name     string
	typeflag byte
	body     []byte
	linkname string
	mode     int64
	pax      map[string]string
}

func writeTarGzFixture(t testing.TB, dst string, entries []tarEntrySpec, globalPAXCount int) {
	t.Helper()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create tar.gz %s: %v", dst, err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for i := 0; i < globalPAXCount; i++ {
		if err := tw.WriteHeader(&tar.Header{
			Name:       "pax_global_header",
			Typeflag:   tar.TypeXGlobalHeader,
			PAXRecords: map[string]string{"comment": "git-archive-rev-" + strconv.Itoa(i)},
		}); err != nil {
			t.Fatalf("write global pax: %v", err)
		}
	}
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			if e.typeflag == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:       e.name,
			Typeflag:   e.typeflag,
			Mode:       mode,
			Size:       int64(len(e.body)),
			Linkname:   e.linkname,
			PAXRecords: e.pax,
		}
		if e.typeflag == tar.TypeSymlink || e.typeflag == tar.TypeDir {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", e.name, err)
		}
		if e.typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("write tar body %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
}

func writeZipFixture(t testing.TB, dst string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create zip %s: %v", dst, err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", name, err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatalf("write zip entry %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
}

type cancelAfterKReader struct {
	reads  int
	k      int
	cancel context.CancelFunc
	r      io.Reader
}

func (c *cancelAfterKReader) Read(p []byte) (int, error) {
	c.reads++
	if c.reads >= c.k {
		c.cancel()
	}
	if len(p) > 4 {
		p = p[:4]
	}
	return c.r.Read(p)
}

func snapshotDirTree(t testing.TB, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root || d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(root, p)
		if rErr != nil {
			return rErr
		}
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return rErr
		}
		out[filepath.ToSlash(rel)] = raw
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func extractEngineTarWithSelect(ctx context.Context, archivePath, outDir string) (string, error) {
	var selected string
	err := extractArchive(ctx, archivePath, outDir, "tar_gz", archiveExtractOpts{
		isReserved: func(s string) bool { return engineReservedBasenames[foldCase(path.Base(s))] },
		validate: func(files map[string]bool) error {
			var selErr error
			selected, selErr = selectEngineBinary(slices.Collect(maps.Keys(files)))
			return selErr
		},
	})
	return selected, err
}

func TestPropArchiveExtractionHonorsCancellationAndNeverPublishes(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "cancel_"+strconv.Itoa(seq))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		for _, ctxErr := range []error{context.Canceled, context.DeadlineExceeded} {
			got := mapArchiveErr(ctxErr)
			if !errors.Is(got, ctxErr) {
				rt.Fatalf("mapArchiveErr masked %v as %v", ctxErr, got)
			}
		}
		prep := NewPrepError("unsafe_archive_entry", 2, nil)
		if got := mapArchiveErr(prep); got != prep {
			rt.Fatalf("mapArchiveErr masked PreparationError as %v", got)
		}
		var gotPrep *PreparationError
		if got := mapArchiveErr(errors.New("corrupt")); !errors.As(got, &gotPrep) || gotPrep.Reason != "engine_unpack_failed" {
			rt.Fatalf("mapArchiveErr on non-ctx error = %v, want engine_unpack_failed", got)
		}

		k := rapid.IntRange(1, 5).Draw(rt, "cancelAfterK")
		payload := bytes.Repeat([]byte("abcd"), k+3)
		rCtx, rCancel := context.WithCancel(context.Background())
		defer rCancel()
		cr := ctxReader{
			ctx: rCtx,
			r:   &cancelAfterKReader{k: k, cancel: rCancel, r: bytes.NewReader(payload)},
		}
		buf := make([]byte, 4)
		var gotReadErr error
		for i := 0; i < k+5; i++ {
			_, gotReadErr = cr.Read(buf)
			if gotReadErr != nil {
				break
			}
		}
		if !errors.Is(gotReadErr, context.Canceled) {
			rt.Fatalf("ctxReader after %d reads returned %v, want context.Canceled", k, gotReadErr)
		}

		nFiles := rapid.IntRange(1, 6).Draw(rt, "nFiles")
		tarEntries := []tarEntrySpec{{
			name:     "llama-server",
			typeflag: tar.TypeReg,
			body:     []byte("#!/bin/sh\n"),
			mode:     0o755,
		}}
		zipFiles := map[string][]byte{
			"llama-server": []byte("#!/bin/sh\n"),
		}
		for i := 0; i < nFiles; i++ {
			name := "file_" + strconv.Itoa(i) + ".txt"
			body := rapid.SliceOfN(rapid.Byte(), 1, 256).Draw(rt, "body_"+strconv.Itoa(i))
			tarEntries = append(tarEntries, tarEntrySpec{name: name, typeflag: tar.TypeReg, body: body})
			zipFiles[name] = body
		}

		tarPath := filepath.Join(caseDir, "pkg.tar.gz")
		zipPath := filepath.Join(caseDir, "pkg.zip")
		writeTarGzFixture(t, tarPath, tarEntries, 0)
		writeZipFixture(t, zipPath, zipFiles)

		useDeadline := rapid.Bool().Draw(rt, "useDeadline")
		var ctx context.Context
		var cancel context.CancelFunc
		var wantErr error
		if useDeadline {
			ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			wantErr = context.DeadlineExceeded
		} else {
			ctx, cancel = context.WithCancel(context.Background())
			cancel()
			wantErr = context.Canceled
		}
		defer cancel()

		outTar := filepath.Join(caseDir, "out_tar")
		if err := extractArchive(ctx, tarPath, outTar, "tar_gz", archiveExtractOpts{}); !errors.Is(err, wantErr) {
			rt.Fatalf("extractArchive(tar_gz) got %v, want %v", err, wantErr)
		}
		if _, err := os.Lstat(outTar); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("extractArchive(tar_gz) published outDir after cancellation")
		}

		outZip := filepath.Join(caseDir, "out_zip")
		if err := extractArchive(ctx, zipPath, outZip, "zip", archiveExtractOpts{}); !errors.Is(err, wantErr) {
			rt.Fatalf("extractArchive(zip) got %v, want %v", err, wantErr)
		}
		if _, err := os.Lstat(outZip); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("extractArchive(zip) published outDir after cancellation")
		}

		outEng := filepath.Join(caseDir, "out_eng")
		if _, err := extractEngineTarWithSelect(ctx, tarPath, outEng); !errors.Is(err, wantErr) {
			rt.Fatalf("extractEngineTarWithSelect got %v, want %v", err, wantErr)
		}
		if _, err := os.Lstat(outEng); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("extractEngineTarWithSelect published outDir after cancellation")
		}

		midCtx, midCancel := context.WithCancel(context.Background())
		outMid := filepath.Join(caseDir, "out_mid")
		errMid := extractArchive(midCtx, tarPath, outMid, "tar_gz", archiveExtractOpts{
			validate: func(map[string]bool) error {
				midCancel()
				return nil
			},
		})
		if !errors.Is(errMid, context.Canceled) {
			rt.Fatalf("mid-extraction tar cancel got %v, want context.Canceled", errMid)
		}
		if _, err := os.Lstat(outMid); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("mid-extraction tar cancel published outDir")
		}

		midZipCtx, midZipCancel := context.WithCancel(context.Background())
		outMidZip := filepath.Join(caseDir, "out_mid_zip")
		errMidZip := extractArchive(midZipCtx, zipPath, outMidZip, "zip", archiveExtractOpts{
			validate: func(map[string]bool) error {
				midZipCancel()
				return nil
			},
		})
		if !errors.Is(errMidZip, context.Canceled) {
			rt.Fatalf("mid-extraction zip cancel got %v, want context.Canceled", errMidZip)
		}
		if _, err := os.Lstat(outMidZip); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("mid-extraction zip cancel published outDir")
		}
	})
}

func TestPropTarExtractionPAXHeaderInvarianceAndSafety(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "pax_"+strconv.Itoa(seq))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		binName := "llama-server"
		if runtime.GOOS == "windows" {
			binName = "llama-server.exe"
		}
		nSiblings := rapid.IntRange(0, 4).Draw(rt, "nSiblings")
		plainEntries := []tarEntrySpec{{
			name:     binName,
			typeflag: tar.TypeReg,
			body:     []byte("binary-payload"),
			mode:     0o755,
		}}
		paxEntries := []tarEntrySpec{{
			name:     binName,
			typeflag: tar.TypeReg,
			body:     []byte("binary-payload"),
			mode:     0o755,
			pax:      map[string]string{"SCHILY.xattr.user.test": "val"},
		}}
		for i := 0; i < nSiblings; i++ {
			sub := "sub_" + strconv.Itoa(i) + "/data_" + strconv.Itoa(i) + ".txt"
			body := rapid.SliceOfN(rapid.Byte(), 1, 128).Draw(rt, "sib_"+strconv.Itoa(i))
			plainEntries = append(plainEntries, tarEntrySpec{name: sub, typeflag: tar.TypeReg, body: body})
			paxEntries = append(paxEntries, tarEntrySpec{
				name:     sub,
				typeflag: tar.TypeReg,
				body:     body,
				pax:      map[string]string{"comment": "entry-" + strconv.Itoa(i)},
			})
		}

		globalPAXCount := rapid.IntRange(1, 3).Draw(rt, "globalPAXCount")
		plainTar := filepath.Join(caseDir, "plain.tar.gz")
		paxTar := filepath.Join(caseDir, "pax.tar.gz")
		writeTarGzFixture(t, plainTar, plainEntries, 0)
		writeTarGzFixture(t, paxTar, paxEntries, globalPAXCount)

		var walkedNames []string
		if err := walkTarGz(context.Background(), paxTar, func(h *tar.Header, tr *tar.Reader) error {
			if h.Typeflag == tar.TypeXGlobalHeader || h.Typeflag == tar.TypeXHeader {
				rt.Fatalf("walkTarGz yielded PAX meta header type %q", h.Typeflag)
			}
			walkedNames = append(walkedNames, h.Name)
			_, rErr := io.Copy(io.Discard, tr)
			return rErr
		}); err != nil {
			rt.Fatalf("walkTarGz(paxTar) failed: %v", err)
		}
		if len(walkedNames) != len(plainEntries) {
			rt.Fatalf("walkTarGz visited %d entries, want %d", len(walkedNames), len(plainEntries))
		}

		outPlain := filepath.Join(caseDir, "out_plain")
		outPAX := filepath.Join(caseDir, "out_pax")
		binPlain, err1 := extractEngineTarWithSelect(context.Background(), plainTar, outPlain)
		binPAX, err2 := extractEngineTarWithSelect(context.Background(), paxTar, outPAX)
		if err1 != nil || err2 != nil {
			rt.Fatalf("extractEngineTarWithSelect failed: plain=%v pax=%v", err1, err2)
		}
		if binPlain != binPAX {
			rt.Fatalf("engine binary mismatch under PAX headers: plain=%q pax=%q", binPlain, binPAX)
		}

		treePlain := snapshotDirTree(t, outPlain)
		treePAX := snapshotDirTree(t, outPAX)
		if len(treePlain) != len(treePAX) {
			rt.Fatalf("extracted file count mismatch: plain=%d pax=%d", len(treePlain), len(treePAX))
		}
		for k, v := range treePlain {
			if !slices.Equal(treePAX[k], v) {
				rt.Fatalf("extracted file %q bytes differ under PAX headers", k)
			}
		}

		psPlain := filepath.Join(caseDir, "ps_plain")
		psPAX := filepath.Join(caseDir, "ps_pax")
		if err := extractArchive(context.Background(), plainTar, psPlain, "tar_gz", archiveExtractOpts{}); err != nil {
			rt.Fatalf("extractArchive plain failed: %v", err)
		}
		if err := extractArchive(context.Background(), paxTar, psPAX, "tar_gz", archiveExtractOpts{}); err != nil {
			rt.Fatalf("extractArchive pax failed: %v", err)
		}
		if len(snapshotDirTree(t, psPlain)) != len(snapshotDirTree(t, psPAX)) {
			rt.Fatalf("extractArchive tree mismatch under PAX headers")
		}

		attack := rapid.SampledFrom([]string{"traversal", "reserved_name", "case_collision", "escaping_symlink"}).Draw(rt, "attack")
		var badEntries []tarEntrySpec
		switch attack {
		case "traversal":
			badEntries = []tarEntrySpec{
				{name: binName, typeflag: tar.TypeReg, body: []byte("b"), mode: 0o755},
				{name: "../escape.txt", typeflag: tar.TypeReg, body: []byte("evil")},
			}
		case "reserved_name":
			badEntries = []tarEntrySpec{
				{name: binName, typeflag: tar.TypeReg, body: []byte("b"), mode: 0o755},
				{name: "runtime-receipt.json", typeflag: tar.TypeReg, body: []byte("{}")},
			}
		case "case_collision":
			badEntries = []tarEntrySpec{
				{name: binName, typeflag: tar.TypeReg, body: []byte("b"), mode: 0o755},
				{name: "lib.txt", typeflag: tar.TypeReg, body: []byte("1")},
				{name: "LIB.txt", typeflag: tar.TypeReg, body: []byte("2")},
			}
		case "escaping_symlink":
			badEntries = []tarEntrySpec{
				{name: binName, typeflag: tar.TypeReg, body: []byte("b"), mode: 0o755},
				{name: "sub/link", typeflag: tar.TypeSymlink, linkname: "../../outside"},
			}
		}
		badTar := filepath.Join(caseDir, "bad.tar.gz")
		writeTarGzFixture(t, badTar, badEntries, globalPAXCount)
		_, badErr := extractEngineTarWithSelect(context.Background(), badTar, filepath.Join(caseDir, "out_bad"))
		var pe *PreparationError
		if !errors.As(badErr, &pe) || pe.Reason != "unsafe_archive_entry" {
			rt.Fatalf("attack=%s with PAX headers got %v, want unsafe_archive_entry", attack, badErr)
		}
	})
}
