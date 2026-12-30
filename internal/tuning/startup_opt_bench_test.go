package tuning

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
)

var (
	benchPLESink   bool
	benchReadySink int64
)

func buildBenchSplitShardGGUF(shardIdx, shardCount, vocabCount, mergeCount int, tensorNames []string) []byte {
	var buf bytes.Buffer
	buf.Grow((vocabCount+mergeCount)*24 + 2048)

	writeStr := func(s string) {
		var lb [8]byte
		binary.LittleEndian.PutUint64(lb[:], uint64(len(s)))
		buf.Write(lb[:])
		buf.WriteString(s)
	}
	writeStrBytes := func(b []byte) {
		var lb [8]byte
		binary.LittleEndian.PutUint64(lb[:], uint64(len(b)))
		buf.Write(lb[:])
		buf.Write(b)
	}

	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(tensorNames)))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(5))

	writeStr("general.architecture")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr("qwen4exp")

	writeStr("split.no")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(shardIdx))

	writeStr("split.count")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(shardCount))

	var scratch [32]byte
	writeStr("tokenizer.ggml.tokens")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(vocabCount))
	for i := range vocabCount {
		b := append(scratch[:0], "tok_"...)
		b = strconv.AppendInt(b, int64(i), 10)
		writeStrBytes(b)
	}

	writeStr("tokenizer.ggml.merges")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(mergeCount))
	for i := range mergeCount {
		b := append(scratch[:0], "a_"...)
		b = strconv.AppendInt(b, int64(i), 10)
		b = append(b, " b_"...)
		b = strconv.AppendInt(b, int64(i), 10)
		writeStrBytes(b)
	}

	for i, name := range tensorNames {
		writeStr(name)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(4096))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(i*4096))
	}
	return buf.Bytes()
}

func writeBench8ShardGGUF(tb testing.TB, dir string, vocabCount, mergeCount, pleShard int) string {
	tb.Helper()
	const total = 8
	var shard1 string
	for i := 1; i <= total; i++ {
		tensors := []string{"token_embd.weight", "blk.0.attn_q.weight", "blk.0.attn_k.weight", "blk.0.attn_v.weight"}
		if i == pleShard {
			tensors = append(tensors, SplashPLETensorName)
		}
		p := filepath.Join(dir, fmt.Sprintf("Qwen4-35B-A3B-Q4_K_M-%05d-of-%05d.gguf", i, total))
		if err := os.WriteFile(p, buildBenchSplitShardGGUF(i-1, total, vocabCount, mergeCount, tensors), 0o644); err != nil {
			tb.Fatalf("write shard %d: %v", i, err)
		}
		if i == 1 {
			shard1 = p
		}
	}
	return shard1
}

func BenchmarkSplashGGUFHasEmbeddedPLE8Shards(b *testing.B) {
	shard1 := writeBench8ShardGGUF(b, b.TempDir(), 30_000, 30_000, 8)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		has, err := SplashGGUFHasEmbeddedPLE(ctx, shard1)
		if err != nil {
			b.Fatalf("SplashGGUFHasEmbeddedPLE: %v", err)
		}
		if !has {
			b.Fatal("SplashGGUFHasEmbeddedPLE = false, want true")
		}
		benchPLESink = has
	}
}

func BenchmarkWaitForAnyReadyLatency(b *testing.B) {
	var readyAt atomic.Int64
	var probes atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		if time.Now().UnixNano() >= readyAt.Load() {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := srv.Client()
	waitCh := make(chan error)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		var stderrBuf proctree.BoundedOutput
		exited := false
		beforeProbes := probes.Load()
		readyAt.Store(time.Now().Add(15 * time.Millisecond).UnixNano())
		if err := waitForAnyReady(ctx, client, srv.URL, []string{"/health"}, 2*time.Second, waitCh, &exited, &stderrBuf, "bench"); err != nil {
			b.Fatalf("waitForAnyReady: %v", err)
		}
		if exited {
			b.Fatal("unexpected exited=true")
		}
		if probes.Load()-beforeProbes < 2 {
			b.Fatalf("expected at least 2 probe requests, got %d", probes.Load()-beforeProbes)
		}
		benchReadySink = probes.Load()
	}
}

func TestSplashGGUFHasEmbeddedPLEOrderingAndEdgeCases(t *testing.T) {
	lastShardDir := filepath.Join(t.TempDir(), "last")
	if err := os.MkdirAll(lastShardDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shard1Last := writeBench8ShardGGUF(t, lastShardDir, 100, 100, 8)
	if has, err := SplashGGUFHasEmbeddedPLE(context.Background(), shard1Last); err != nil || !has {
		t.Fatalf("last-shard PLE = (%v, %v), want (true, nil)", has, err)
	}

	firstShardDir := filepath.Join(t.TempDir(), "first")
	if err := os.MkdirAll(firstShardDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shard1First := writeBench8ShardGGUF(t, firstShardDir, 100, 100, 1)
	if has, err := SplashGGUFHasEmbeddedPLE(context.Background(), shard1First); err != nil || !has {
		t.Fatalf("first-shard PLE = (%v, %v), want (true, nil)", has, err)
	}

	noneDir := filepath.Join(t.TempDir(), "none")
	if err := os.MkdirAll(noneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shard1None := writeBench8ShardGGUF(t, noneDir, 100, 100, 0)
	if has, err := SplashGGUFHasEmbeddedPLE(context.Background(), shard1None); err != nil || has {
		t.Fatalf("no-PLE shards = (%v, %v), want (false, nil)", has, err)
	}

	singlePath := filepath.Join(t.TempDir(), "single.gguf")
	if err := os.WriteFile(singlePath, buildBenchSplitShardGGUF(0, 1, 50, 50, []string{"token_embd.weight", SplashPLETensorName}), 0o644); err != nil {
		t.Fatal(err)
	}
	if has, err := SplashGGUFHasEmbeddedPLE(context.Background(), singlePath); err != nil || !has {
		t.Fatalf("single with PLE = (%v, %v), want (true, nil)", has, err)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := SplashGGUFHasEmbeddedPLE(cctx, shard1Last); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}

func TestWaitForAnyReadyBackoffAndErrorPaths(t *testing.T) {
	var ready atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ready.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	ready.Store(true)
	var stderrBuf proctree.BoundedOutput
	exited := false
	if err := waitForAnyReady(context.Background(), srv.Client(), srv.URL, []string{"/health"}, time.Second, make(chan error), &exited, &stderrBuf, "test"); err != nil || exited {
		t.Fatalf("immediate ready failed: err=%v exited=%v", err, exited)
	}

	ready.Store(false)
	go func() {
		time.Sleep(15 * time.Millisecond)
		ready.Store(true)
	}()
	if err := waitForAnyReady(context.Background(), srv.Client(), srv.URL, []string{"/health"}, 2*time.Second, make(chan error), &exited, &stderrBuf, "test"); err != nil || exited {
		t.Fatalf("delayed ready failed: err=%v exited=%v", err, exited)
	}

	ready.Store(false)
	exitCh := make(chan error, 1)
	_, _ = stderrBuf.Write([]byte("fatal boot error"))
	exitCh <- errors.New("exit status 1")
	err := waitForAnyReady(context.Background(), srv.Client(), srv.URL, []string{"/health"}, time.Second, exitCh, &exited, &stderrBuf, "test")
	if err == nil || !exited || !strings.Contains(err.Error(), "fatal boot error") {
		t.Fatalf("exit path unexpected: err=%v exited=%v", err, exited)
	}

	exited = false
	err = waitForAnyReady(context.Background(), srv.Client(), srv.URL, []string{"/health"}, 30*time.Millisecond, make(chan error), &exited, &stderrBuf, "test")
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("timeout path unexpected: err=%v", err)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = waitForAnyReady(cctx, srv.Client(), srv.URL, []string{"/health"}, time.Second, make(chan error), &exited, &stderrBuf, "test")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel path unexpected: err=%v", err)
	}
}
