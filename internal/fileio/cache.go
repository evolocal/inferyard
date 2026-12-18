package fileio

import (
	"context"
	"io"
	"os"
	"sync"
)

const (
	// LargeFileCacheThreshold is the minimum file size (16 MiB) above which read-only
	// sequential hashing advises the OS not to pollute the page cache.
	LargeFileCacheThreshold int64 = 16 << 20

	// SmallHashBufSize is the pooled read buffer size used for files <= 16 MiB.
	SmallHashBufSize = 256 << 10

	// LargeHashBufSize is the pooled read buffer size (2 MiB) used for files > 16 MiB.
	LargeHashBufSize = 2 << 20
)

var (
	smallHashBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, SmallHashBufSize)
			return &b
		},
	}
	largeHashBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, LargeHashBufSize)
			return &b
		},
	}
)

// AdviseNoCache hints to the OS that sequential reads on f (when size > 16 MiB)
// should not displace warm working memory from the page cache.
func AdviseNoCache(f *os.File, size int64) {
	if f == nil || size <= LargeFileCacheThreshold {
		return
	}
	adviseNoCacheOS(f, size)
}

// DropPageCache advises the OS (on Linux via POSIX_FADV_DONTNEED) to evict already-read
// byte range [offset, offset+length) from the page cache.
func DropPageCache(f *os.File, offset, length int64) {
	if f == nil || length <= 0 {
		return
	}
	dropPageCacheOS(f, offset, length)
}

// AcquireHashBuffer returns a pooled byte slice sized appropriately for fileSize and
// a release function that returns it to the pool.
func AcquireHashBuffer(fileSize int64) ([]byte, func()) {
	if fileSize > LargeFileCacheThreshold || fileSize < 0 {
		bp := largeHashBufPool.Get().(*[]byte)
		return *bp, func() { largeHashBufPool.Put(bp) }
	}
	bp := smallHashBufPool.Get().(*[]byte)
	return *bp, func() { smallHashBufPool.Put(bp) }
}

// CopyHashFile streams f into dst using a pooled buffer and OS page-cache protection
// when fileSize > 16 MiB, honoring ctx cancellation between reads.
func CopyHashFile(ctx context.Context, dst io.Writer, f *os.File, fileSize int64) (int64, error) {
	return CopyHashFileLimit(ctx, dst, f, fileSize, -1)
}

// CopyHashFileLimit streams up to limit bytes (or until EOF when limit < 0) from f into dst
// using a pooled buffer and OS page-cache protection when the read size > 16 MiB.
func CopyHashFileLimit(ctx context.Context, dst io.Writer, f *os.File, fileSize, limit int64) (int64, error) {
	effectiveSize := fileSize
	if limit >= 0 && (effectiveSize < 0 || limit < effectiveSize) {
		effectiveSize = limit
	}
	noCache := effectiveSize > LargeFileCacheThreshold
	if noCache {
		AdviseNoCache(f, effectiveSize)
	}
	buf, release := AcquireHashBuffer(effectiveSize)
	defer release()

	var total int64
	for {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return total, err
			}
		}
		chunk := buf
		if limit >= 0 {
			rem := limit - total
			if rem <= 0 {
				return total, nil
			}
			if int64(len(chunk)) > rem {
				chunk = buf[:rem]
			}
		}
		readOff := total
		n, rErr := f.Read(chunk)
		if n > 0 {
			if _, wErr := dst.Write(chunk[:n]); wErr != nil {
				return total, wErr
			}
			total += int64(n)
			if noCache {
				DropPageCache(f, readOff, int64(n))
			}
		}
		if rErr == io.EOF {
			return total, nil
		}
		if rErr != nil {
			return total, rErr
		}
	}
}
