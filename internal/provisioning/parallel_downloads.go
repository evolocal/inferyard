package provisioning

import (
	"context"
	"crypto/sha256"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sync"

	"inferyard/internal/fileio"
)

const (
	probeOptionalSizeConcurrency  = 6
	directorySmallFileThreshold   = 16 << 20
	directorySmallFileConcurrency = 4
	engineArchiveConcurrency      = 4
)

type multiFileProgressAggregator struct {
	mu            sync.Mutex
	emitter       *ProgressEmitter
	combinedTotal *int64
	baseOffset    int64
	completed     int64
	inFlight      map[int]int64
	maxEmitted    int64
}

func newMultiFileProgressAggregator(emitter *ProgressEmitter, baseOffset int64, combinedTotal *int64) *multiFileProgressAggregator {
	return &multiFileProgressAggregator{
		emitter:       emitter,
		combinedTotal: combinedTotal,
		baseOffset:    baseOffset,
		inFlight:      make(map[int]int64),
		maxEmitted:    baseOffset,
	}
}

func (a *multiFileProgressAggregator) workerEmitter(slot int) *ProgressEmitter {
	if a == nil || a.emitter == nil {
		return nil
	}
	sub := NewProgressEmitter(nil, func(ev TransferProgress) {
		a.update(slot, ev.Stage, ev.DownloadedBytes)
	})
	return sub
}

func (a *multiFileProgressAggregator) update(slot int, stage string, bytes int64) {
	if a == nil || a.emitter == nil {
		return
	}
	a.mu.Lock()
	a.inFlight[slot] = max(int64(0), bytes)
	raw := a.baseOffset + a.completed
	for _, n := range a.inFlight {
		raw += n
	}
	if a.combinedTotal != nil && *a.combinedTotal > 0 && raw > *a.combinedTotal {
		raw = *a.combinedTotal
	}
	a.maxEmitted = max(a.maxEmitted, raw)
	emitted := a.maxEmitted
	a.mu.Unlock()
	a.emitter.Emit(stage, emitted, a.combinedTotal, nil, nil, nil, "", false)
}

func (a *multiFileProgressAggregator) finish(slot int, finalBytes int64) {
	if a == nil {
		return
	}
	a.mu.Lock()
	delete(a.inFlight, slot)
	a.completed += max(int64(0), finalBytes)
	raw := a.baseOffset + a.completed
	for _, n := range a.inFlight {
		raw += n
	}
	if a.combinedTotal != nil && *a.combinedTotal > 0 && raw > *a.combinedTotal {
		raw = *a.combinedTotal
	}
	a.maxEmitted = max(a.maxEmitted, raw)
	a.mu.Unlock()
}

func (a *multiFileProgressAggregator) totalCompleted() int64 {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.baseOffset + a.completed
}

func runBoundedConcurrent(ctx context.Context, limit, count int, fn func(ctx context.Context, idx int) error) error {
	if count <= 0 {
		return nil
	}
	if limit <= 1 || count == 1 {
		for i := 0; i < count; i++ {
			if err := fn(ctx, i); err != nil {
				return err
			}
		}
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	workers := min(limit, count)
	jobs := make(chan int, count)
	for i := 0; i < count; i++ {
		jobs <- i
	}
	close(jobs)

	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		mu.Unlock()
		cancel()
	}

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if runCtx.Err() != nil {
					if ctx.Err() != nil {
						recordErr(context.Canceled)
					}
					return
				}
				if err := fn(runCtx, idx); err != nil {
					recordErr(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		if ctx.Err() != nil && isContextCanceled(ctx, ctx.Err()) {
			return context.Canceled
		}
		return firstErr
	}
	return nil
}

func probeBundleItemSizes(ctx context.Context, client *HTTPClient, items []stagedBundleItem, token string, defaultAuth *URLOrigin) error {
	if isContextCanceled(ctx, nil) {
		return context.Canceled
	}
	var pending []int
	for i := range items {
		if items[i].expectedSize == nil {
			pending = append(pending, i)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	workers := min(probeOptionalSizeConcurrency, len(pending))
	jobs := make(chan int, len(pending))
	for _, idx := range pending {
		jobs <- idx
	}
	close(jobs)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if isContextCanceled(ctx, nil) {
					return
				}
				itemTok, itemAuth := itemTokenAndAuth(items[idx], token, defaultAuth)
				items[idx].expectedSize = probeOptionalSize(ctx, itemHTTPClient(items[idx], client), items[idx].url, itemTok, itemAuth)
			}
		}()
	}
	wg.Wait()
	if isContextCanceled(ctx, nil) {
		return context.Canceled
	}
	return nil
}

type downloadedBundleItem struct {
	relPath, partName, sha256 string
	size                      int64
}

func downloadBundleItems(
	ctx context.Context, client *HTTPClient, outPath string, items []stagedBundleItem,
	opts ModelAcquireOptions, token string, authOrigin *URLOrigin,
	emitter *ProgressEmitter, combinedTotal *int64, isDirModel bool,
) ([]downloadedBundleItem, int64, error) {
	useFileTotal := len(items) == 1
	downloaded := make([]downloadedBundleItem, len(items))
	var offset int64
	downloadOne := func(dlCtx context.Context, idx int, baseOffset int64, itemEmitter *ProgressEmitter) (DownloadFileResult, error) {
		it := items[idx]
		itemTok, itemAuth := itemTokenAndAuth(it, token, authOrigin)
		return DownloadFile(dlCtx, DownloadFileOptions{
			URL: it.url, DestPath: filepath.Join(outPath, it.partName),
			ExpectedSize: it.expectedSize, ExpectedSHA256: it.expectedSHA256,
			Token: itemTok, ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: opts.Timeout,
			Emitter: itemEmitter, Client: itemHTTPClient(it, client), AuthOrigin: itemAuth,
			IncompleteReason: modelAcquireIncomplete, ChecksumMismatchReason: "checksum_mismatch",
			RequireNonEmpty: true, BaseOffset: baseOffset, CombinedTotal: combinedTotal, UseFileTotal: &useFileTotal,
		})
	}
	var smallIdx, seqIdx []int
	if isDirModel {
		for idx, it := range items {
			if it.expectedSize != nil && *it.expectedSize > 0 && *it.expectedSize < directorySmallFileThreshold {
				smallIdx = append(smallIdx, idx)
			} else {
				seqIdx = append(seqIdx, idx)
			}
		}
	} else {
		seqIdx = make([]int, len(items))
		for i := range items {
			seqIdx[i] = i
		}
	}
	if len(smallIdx) > 1 {
		agg := newMultiFileProgressAggregator(emitter, 0, combinedTotal)
		if err := runBoundedConcurrent(ctx, directorySmallFileConcurrency, len(smallIdx), func(dlCtx context.Context, pos int) error {
			idx := smallIdx[pos]
			dlRes, dErr := downloadOne(dlCtx, idx, 0, agg.workerEmitter(idx))
			if dErr != nil {
				return wrapDownloadOriginError(items[idx].url, dErr)
			}
			agg.finish(idx, dlRes.Bytes)
			downloaded[idx] = downloadedBundleItem{items[idx].relPath, items[idx].partName, dlRes.SHA256, dlRes.Bytes}
			return nil
		}); err != nil {
			return nil, 0, err
		}
		offset = agg.totalCompleted()
	} else {
		seqIdx = append(smallIdx, seqIdx...)
	}
	for _, idx := range seqIdx {
		dlRes, err := downloadOne(ctx, idx, offset, emitter)
		if err != nil {
			return nil, 0, wrapDownloadOriginError(items[idx].url, err)
		}
		offset += dlRes.Bytes
		downloaded[idx] = downloadedBundleItem{items[idx].relPath, items[idx].partName, dlRes.SHA256, dlRes.Bytes}
	}
	return downloaded, offset, nil
}

func openPartFileWriter(destPath string, appendMode bool) (io.WriteCloser, error) {
	info, err := os.Lstat(destPath)
	if err != nil {
		f, oErr := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if oErr != nil {
			return nil, diskErr(oErr)
		}
		return &syncingFileWriter{f: f}, nil
	}
	if isSymlinkOrNonRegular(info) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	f, err := os.OpenFile(destPath, os.O_RDWR, 0o600)
	if err != nil {
		return nil, diskErr(err)
	}
	if appendMode {
		_, err = f.Seek(0, io.SeekEnd)
	} else if err = f.Truncate(0); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, diskErr(err)
	}
	return &syncingFileWriter{f: f}, nil
}

func hashFilePrefix(ctx context.Context, path string, offset int64) (hash.Hash, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if isSymlinkOrNonRegular(info) || info.Size() != offset {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := fileio.CopyHashFileLimit(ctx, h, f, info.Size(), offset)
	if err != nil {
		return nil, err
	}
	if n != offset {
		return nil, nil
	}
	return h, nil
}
