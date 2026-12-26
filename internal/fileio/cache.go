package fileio

import (
	"context"
	"io"
	"os"
	"sync"
)

const (
	LargeFileCacheThreshold int64 = 16 << 20

	SmallHashBufSize = 256 << 10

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

func AdviseNoCache(f *os.File, size int64) {
	if f == nil || size <= LargeFileCacheThreshold {
		return
	}
	adviseNoCacheOS(f, size)
}

func DropPageCache(f *os.File, offset, length int64) {
	if f == nil || length <= 0 {
		return
	}
	dropPageCacheOS(f, offset, length)
}

func AcquireHashBuffer(fileSize int64) ([]byte, func()) {
	if fileSize > LargeFileCacheThreshold || fileSize < 0 {
		bp := largeHashBufPool.Get().(*[]byte)
		return *bp, func() { largeHashBufPool.Put(bp) }
	}
	bp := smallHashBufPool.Get().(*[]byte)
	return *bp, func() { smallHashBufPool.Put(bp) }
}

func CopyHashFile(ctx context.Context, dst io.Writer, f *os.File, fileSize int64) (int64, error) {
	return CopyHashFileLimit(ctx, dst, f, fileSize, -1)
}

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
