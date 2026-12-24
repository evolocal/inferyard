package provisioning

import (
	"cmp"
	"context"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/bodgit/sevenzip"

	"inferyard/internal/supervisor/proctree"
)

type sevenZipFileEntry struct {
	file *sevenzip.File
	name string
	rel  string
	mode fs.FileMode
}

func openSevenZipEntries(archivePath, openErrReason string) (*sevenzip.ReadCloser, []sevenZipFileEntry, []string, error) {
	zr, err := sevenzip.OpenReader(archivePath)
	if err != nil {
		return nil, nil, nil, prepErr(openErrReason)
	}
	seen := pathCollisionSet{dirs: map[string]string{}, files: map[string]string{}}
	entries := make([]sevenZipFileEntry, 0, len(zr.File))
	dirs := make([]string, 0)
	for _, f := range zr.File {
		info := f.FileInfo()
		mode := info.Mode()
		isDir := info.IsDir()
		name, sErr := SafeArchiveMember(f.Name, isDir)
		if sErr != nil || mode&os.ModeSymlink != 0 || (!isDir && !mode.IsRegular()) || seen.record(name, isDir) != nil {
			_ = zr.Close()
			return nil, nil, nil, cmp.Or(sErr, error(prepErr("unsafe_archive_entry")))
		}
		if isDir {
			dirs = append(dirs, name)
		} else {
			entries = append(entries, sevenZipFileEntry{file: f, name: name, mode: mode})
		}
	}
	return zr, entries, dirs, nil
}

func extractSevenZipFile(ctx context.Context, item sevenZipFileEntry, root *os.Root, rawDir string, forceExec map[string]bool) error {
	rc, err := item.file.Open()
	if err != nil {
		return prepErr("engine_unpack_failed")
	}
	var src io.Reader = ctxReader{ctx, rc}
	var crcHash hash.Hash32
	if item.file.CRC32 != 0 {
		crcHash = crc32.NewIEEE()
		src = io.TeeReader(src, crcHash)
	}
	dst, wErr := rootWriteStream(root, rawDir, item.rel, src)
	cErr := rc.Close()
	if wErr != nil {
		return mapArchiveErr(wErr)
	}
	if cErr != nil {
		return mapArchiveErr(cErr)
	}
	if crcHash != nil && crcHash.Sum32() != item.file.CRC32 {
		return prepErr("engine_unpack_failed")
	}
	if (item.mode&0o111) != 0 || forceExec[strings.ToLower(path.Base(item.rel))] {
		chmodPosix(dst, 0o755)
	}
	return nil
}

func extractSevenZipInto(ctx context.Context, archivePath string, root *os.Root, rawDir string, opts archiveExtractOpts) error {
	zr, entries, dirs, err := openSevenZipEntries(archivePath, "engine_unpack_failed")
	if err != nil {
		return err
	}
	defer zr.Close()

	prefix := ""
	if opts.stripRoot != nil {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.name
		}
		prefix = opts.stripRoot(names)
	}
	rootSeg := strings.TrimSuffix(prefix, "/")
	for _, d := range dirs {
		if prefix != "" && d == rootSeg {
			continue
		}
		if opts.isReserved != nil && opts.isReserved(strings.TrimPrefix(d, prefix)) {
			return prepErr("unsafe_archive_entry")
		}
	}

	fileSet := make(map[string]bool, len(entries))
	for i := range entries {
		rel := strings.TrimPrefix(entries[i].name, prefix)
		if opts.isReserved != nil && opts.isReserved(rel) {
			return prepErr("unsafe_archive_entry")
		}
		entries[i].rel, fileSet[rel] = rel, true
	}
	if opts.validate != nil {
		if err := opts.validate(fileSet); err != nil {
			return err
		}
	}
	// Extract in archive order and close each file reader before opening the next so solid 7z streams stay linear.
	for _, item := range entries {
		if err := proctree.ContextErr(ctx); err != nil {
			return err
		}
		if err := extractSevenZipFile(ctx, item, root, rawDir, opts.forceExec); err != nil {
			return err
		}
	}
	return nil
}
