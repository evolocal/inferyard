package provisioning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/catalog"
	"inferyard/internal/embedded"
	"inferyard/internal/enginecatalog"
)

func TestPropProvisioningResume206UnknownTotalEnforcesRangeLen(t *testing.T) {
	var (
		contentRange  string
		contentLength string
		body          []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", contentRange)
		w.Header().Set("Content-Encoding", "identity")
		if contentLength != "" {
			w.Header().Set("Content-Length", contentLength)
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	hc, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		prefixLen := rapid.IntRange(16, 256).Draw(rt, "prefixLen")
		rangeLen := rapid.IntRange(32, 256).Draw(rt, "rangeLen")
		kind := rapid.SampledFrom([]string{"short_chunked", "over_chunked", "cl_mismatch", "maxint64_overflow", "exact_chunked", "exact_cl"}).Draw(rt, "kind")

		prefix := bytes.Repeat([]byte("A"), prefixLen)
		suffix := bytes.Repeat([]byte("B"), rangeLen)
		start := int64(prefixLen)
		end := start + int64(rangeLen) - 1
		contentRange = fmt.Sprintf("bytes %d-%d/*", start, end)
		contentLength = ""
		body = suffix
		wantErr := true

		switch kind {
		case "short_chunked":
			cut := rapid.IntRange(1, rangeLen-1).Draw(rt, "cut")
			body = suffix[:rangeLen-cut]
		case "over_chunked":
			extra := rapid.IntRange(1, 64).Draw(rt, "extra")
			body = append(bytes.Clone(suffix), bytes.Repeat([]byte("C"), extra)...)
		case "cl_mismatch":
			badLen := rapid.IntRange(1, rangeLen-1).Draw(rt, "badLen")
			contentLength = fmt.Sprint(badLen)
			body = suffix[:badLen]
		case "maxint64_overflow":
			contentRange = fmt.Sprintf("bytes %d-%d/*", start, int64(math.MaxInt64))
			body = suffix
		case "exact_chunked":
			wantErr = false
		case "exact_cl":
			contentLength = fmt.Sprint(rangeLen)
			wantErr = false
		}

		dest := filepath.Join(t.TempDir(), "model.bin.part")
		if err := os.WriteFile(dest, prefix, 0o600); err != nil {
			rt.Fatalf("write prefix: %v", err)
		}
		retries := 0
		res, dlErr := downloadFile(context.Background(), downloadFileOpts{
			URL:             srv.URL + "/model.bin",
			DestPath:        dest,
			Resume:          true,
			Concurrency:     1,
			MaxChunkRetries: &retries,
			Client:          hc,
			Timeout:         5 * time.Second,
		})
		if wantErr {
			var pe *PreparationError
			if !errors.As(dlErr, &pe) || pe.Reason != "download_incomplete" {
				rt.Fatalf("resume(%s, range=%q cl=%q) err = %v, want download_incomplete", kind, contentRange, contentLength, dlErr)
			}
			return
		}
		fullSum := sha256.Sum256(append(bytes.Clone(prefix), suffix...))
		wantSHA := hex.EncodeToString(fullSum[:])
		if dlErr != nil || res.Bytes != int64(prefixLen+rangeLen) || res.SHA256 != wantSHA {
			rt.Fatalf("resume(%s) = %+v err=%v, want bytes=%d sha=%s", kind, res, dlErr, prefixLen+rangeLen, wantSHA)
		}
	})
}

func TestPropProvisioningResumeDiskPreflightDeductsPartBytes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		totalBytes := rapid.Int64Range(1<<20, 32*(1<<30)).Draw(rt, "totalBytes")
		offset := rapid.Int64Range(0, totalBytes+(16<<20)).Draw(rt, "offset")

		req := requiredModelDiskBytes(totalBytes, offset)
		fullReq := catalog.DefaultMinDiskBytes(totalBytes)
		if req < 0 {
			rt.Fatalf("requiredModelDiskBytes(%d, %d) = %d < 0", totalBytes, offset, req)
		}
		switch {
		case offset <= 0:
			if req != fullReq {
				rt.Fatalf("offset=0 req=%d, want fullReq=%d", req, fullReq)
			}
		case offset >= totalBytes:
			if req != 0 {
				rt.Fatalf("offset>=total req=%d, want 0", req)
			}
		default:
			want := catalog.DefaultMinDiskBytes(totalBytes - offset)
			if req != want || req > fullReq {
				rt.Fatalf("partial offset req=%d, want %d (<= %d)", req, want, fullReq)
			}
		}

		if offset > 0 && offset < totalBytes {
			dest := filepath.Join(t.TempDir(), "m.gguf.part")
			okOpts := downloadFileOpts{
				DestPath:       dest,
				Resume:         true,
				EnforceMinDisk: true,
				DiskFreeFn:     func(string) (int64, error) { return req, nil },
			}
			if err := checkDownloadHeaderDiskSpace(okOpts, &totalBytes, offset); err != nil {
				rt.Fatalf("exact free=%d should pass disk preflight, got %v", req, err)
			}
			if req > 0 {
				lowOpts := okOpts
				lowOpts.DiskFreeFn = func(string) (int64, error) { return req - 1, nil }
				err := checkDownloadHeaderDiskSpace(lowOpts, &totalBytes, offset)
				var pe *PreparationError
				if !errors.As(err, &pe) || pe.Reason != "insufficient_disk_space" {
					rt.Fatalf("free=%d < req=%d got err=%v, want insufficient_disk_space", req-1, req, err)
				}
			}
		}

		partDir := t.TempDir()
		partSz := int64(rapid.IntRange(16, 512).Draw(rt, "partSz"))
		expSz := partSz + int64(rapid.IntRange(0, 512).Draw(rt, "remSz"))
		overSz := expSz + 10
		if err := os.WriteFile(filepath.Join(partDir, "ok.part"), make([]byte, partSz), 0o600); err != nil {
			rt.Fatalf("write ok.part: %v", err)
		}
		if err := os.WriteFile(filepath.Join(partDir, "over.part"), make([]byte, overSz), 0o600); err != nil {
			rt.Fatalf("write over.part: %v", err)
		}
		items := []stagedBundleItem{
			{partName: "ok.part", expectedSize: &expSz},
			{partName: "over.part", expectedSize: &expSz},
			{partName: "missing.part", expectedSize: &expSz},
		}
		if got := existingResumePartBytes(partDir, items, nil); got != partSz {
			rt.Fatalf("existingResumePartBytes = %d, want %d", got, partSz)
		}
	})
}

func TestPropProvisioningHostCanonAndModelScopeHeadRev(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hfAlias := rapid.SampledFrom([]string{"hf.co", "HF.CO", "www.hf.co", "www.huggingface.co", "huggingface.co", "HuggingFace.CO"}).Draw(rt, "hfAlias")
		if got := canonicalModelHost(hfAlias); got != "huggingface.co" {
			rt.Fatalf("canonicalModelHost(%q) = %q, want huggingface.co", hfAlias, got)
		}
		if got := canonicalModelHost("WWW." + HFMirrorHost); got != HFMirrorHost {
			rt.Fatalf("canonicalModelHost mirror = %q, want %q", got, HFMirrorHost)
		}
		if got := canonicalModelHost("WWW.ModelScope.CN"); got != "modelscope.cn" {
			rt.Fatalf("canonicalModelHost modelscope = %q, want modelscope.cn", got)
		}

		oldRev := strings.Repeat(rapid.SampledFrom([]string{"1", "2", "3", "4"}).Draw(rt, "oldHex"), 40)
		headRev := strings.Repeat(rapid.SampledFrom([]string{"a", "b", "c", "d", "e", "f"}).Draw(rt, "headHex"), 40)
		subDir := "sub-" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "subDir")
		obj := map[string]any{
			"Data": map[string]any{
				"Files": []any{
					map[string]any{"Path": ".gitattributes", "Revision": oldRev, "CommittedDate": int64(100)},
					map[string]any{"Path": subDir + "/weights.safetensors", "Revision": oldRev, "CommittedDate": int64(200)},
				},
			},
		}
		payload := map[string]any{
			"LatestCommitter": map[string]any{"Id": headRev, "ShortId": headRev[:8]},
		}
		rev, err := resolveModelScopeRevision(obj, payload, ResolvableModelSource{Kind: "directory", Path: subDir})
		if err != nil || rev != headRev {
			rt.Fatalf("resolveModelScopeRevision = (%q, %v), want HEAD %q (not stale %q)", rev, err, headRev, oldRev)
		}
		if _, missErr := resolveModelScopeRevision(obj, payload, ResolvableModelSource{Kind: "directory", Path: "nonexistent-" + subDir}); missErr == nil {
			rt.Fatal("missing directory prefix should fail with not_found")
		}
	})
}

func TestPropProvisioningPrepareStrataRecordsPromotedRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("macOS fixture uses POSIX executables")
	}
	t.Setenv(EngineMirrorBaseEnvVar, "off")
	_, baseRel := enginecatalog.Embedded().MustTrack("strata")
	build, ok := baseRel.FindBuild("darwin/arm64", "")
	if !ok {
		t.Fatal("missing embedded strata darwin/arm64 build")
	}
	artifact, ok := build.PrimaryArtifact()
	if !ok {
		t.Fatal("missing embedded strata primary artifact")
	}
	tarPath := writeTestTarGz(t, filepath.Join(t.TempDir(), artifact.Filename), []tarSpec{
		{name: "bin/strata", body: "#!/bin/sh\nexit 0\n", mode: 0o755},
		{name: "serve/server.py", body: "# serve"},
		{name: "python/bin/python3", body: "#!/bin/sh\nexit 0\n", mode: 0o755},
	})
	archiveBytes, err := os.ReadFile(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	wantSHA := sha256Hex(archiveBytes)
	baseJSON := embedded.VerifiedEnginesJSON()
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	rapid.Check(t, func(rt *rapid.T) {
		maj := rapid.IntRange(5, 19).Draw(rt, "maj")
		minV := rapid.IntRange(0, 99).Draw(rt, "minV")
		pat := rapid.IntRange(0, 99).Draw(rt, "pat")
		promoted := fmt.Sprintf("v%d.%d.%d", maj, minV, pat)
		wantURL := strings.Replace(artifact.URL, "/"+baseRel.Version+"/", "/"+promoted+"/", 1)
		raw := bytes.ReplaceAll(baseJSON, []byte(artifact.URL), []byte(wantURL))
		raw = bytes.ReplaceAll(raw, []byte(artifact.SHA256), []byte(wantSHA))
		raw = bytes.ReplaceAll(raw, []byte(`"version": "`+baseRel.Version+`"`), []byte(`"version": "`+promoted+`"`))
		live, pErr := enginecatalog.Parse(raw)
		if pErr != nil {
			rt.Fatalf("enginecatalog.Parse: %v", pErr)
		}
		enginecatalog.SetLive(live)

		out := filepath.Join(t.TempDir(), "install")
		_, err := PrepareStrata(context.Background(), StrataPrepareOptions{
			OutDir:         out,
			TerminalSource: wantURL,
			ExpectedSHA256: wantSHA,
			SkipEngine:     true,
			PlatformInfo:   &[2]string{"Darwin", "arm64"},
			DiskFreeFn:     func(string) (int64, error) { return 200 << 30, nil },
			SignRunner:     func(context.Context, []string) (int, string, error) { return 0, "", nil },
			Client: newMockClient(t, func(req *http.Request) (*http.Response, error) {
				return httpResp(req, http.StatusOK, string(archiveBytes), nil), nil
			}),
		})
		if err != nil {
			rt.Fatalf("PrepareStrata(%s) failed: %v", promoted, err)
		}
		receipt := readStrictJSONMap(filepath.Join(out, RuntimeReceiptName))
		if receipt == nil || receipt["release_version"] != promoted {
			rt.Fatalf("receipt release_version = %v, want promoted %q", receipt, promoted)
		}
	})
}

func TestPropProvisioningArchiveCacheIntegrityAndSymlinks(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cacheRoot := t.TempDir()
		t.Setenv(engineArchiveCacheDirEnv, cacheRoot)

		payload := rapid.SliceOfN(rapid.Byte(), 16, 512).Draw(rt, "payload")
		fileName := rapid.StringMatching(`[a-z0-9_-]{3,10}`).Draw(rt, "fname") + ".tar.gz"
		digest := sha256Hex(payload)
		srcPath := filepath.Join(t.TempDir(), fileName)
		if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
			rt.Fatalf("write src: %v", err)
		}

		if _, hit := loadCachedEngineArchive("https://dl.example/"+fileName, "", fileName, filepath.Join(t.TempDir(), "d1"), nil); hit {
			rt.Fatal("empty expected SHA must never hit archive cache")
		}
		badName := rapid.SampledFrom([]string{"", ".", "..", "../escape.tar.gz", "a/b.tar.gz"}).Draw(rt, "badName")
		if _, ok := safeCacheArchivePath(cacheRoot, digest, badName); ok && (badName == "" || badName == "." || badName == "..") {
			rt.Fatalf("unsafe filename %q accepted by safeCacheArchivePath", badName)
		}

		storeCachedEngineArchive("", fileName, srcPath)
		if ents, _ := os.ReadDir(cacheRoot); len(ents) != 0 {
			rt.Fatalf("storeCachedEngineArchive wrote without SHA: %v", ents)
		}

		storeCachedEngineArchive(digest, fileName, srcPath)
		destOK := filepath.Join(t.TempDir(), "dest-ok")
		res, hit := loadCachedEngineArchive("https://dl.example/"+fileName, digest, fileName, destOK, nil)
		if !hit || res.SHA256 != digest || res.Bytes != int64(len(payload)) {
			rt.Fatalf("valid cache hit failed: hit=%v res=%+v", hit, res)
		}

		cachedPath, _ := safeCacheArchivePath(cacheRoot, digest, fileName)
		corrupt := bytes.Clone(payload)
		corrupt[0] ^= 0xff
		if err := os.WriteFile(cachedPath, corrupt, 0o600); err != nil {
			rt.Fatalf("corrupt cache: %v", err)
		}
		existingDest := filepath.Join(t.TempDir(), "existing.part")
		if err := os.WriteFile(existingDest, []byte("keep-me"), 0o600); err != nil {
			rt.Fatalf("write existing dest: %v", err)
		}
		if _, hit := loadCachedEngineArchive("https://dl.example/"+fileName, digest, fileName, existingDest, nil); hit {
			rt.Fatal("corrupted cached archive must not hit")
		}
		if _, sErr := os.Lstat(cachedPath); !os.IsNotExist(sErr) {
			rt.Fatalf("corrupted cache file was not removed: %v", sErr)
		}
		if raw, err := os.ReadFile(existingDest); err != nil || string(raw) != "keep-me" {
			rt.Fatalf("corrupt cache miss clobbered existing dest: %q err=%v", string(raw), err)
		}

		if err := os.Symlink(srcPath, cachedPath); err == nil {
			if _, hit := loadCachedEngineArchive("https://dl.example/"+fileName, digest, fileName, filepath.Join(t.TempDir(), "sym-dest"), nil); hit {
				rt.Fatal("symlinked cached archive must be rejected")
			}
		}
	})
}

func TestPropProvisioningStrataCleanupAndFeedClassification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("macOS fixture uses POSIX executables")
	}
	baseTmp := t.TempDir()
	strataTar := writeTestTarGz(t, filepath.Join(baseTmp, "strata-control-0.1.74-macos-arm64.tar.gz"), []tarSpec{
		{name: "bin/strata", body: "#!/bin/sh\nexit 0\n", mode: 0o755},
		{name: "serve/server.py", body: "# serve"},
		{name: "python/bin/python3", body: "#!/bin/sh\nexit 0\n", mode: 0o755},
	})
	termDir := filepath.Join(baseTmp, "term")
	if err := os.MkdirAll(filepath.Join(termDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(termDir, "bin", "strata"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		noise := rapid.StringMatching(`[a-z0-9 ]{0,16}`).Draw(rt, "noise")
		kind := rapid.SampledFrom([]string{"replayed", "sig", "transient"}).Draw(rt, "kind")
		var msg, wantReason string
		switch kind {
		case "replayed":
			msg = noise + " refusing a replayed feed sequence " + noise
			wantReason = "strata_feed_replayed"
		case "sig":
			tok := rapid.SampledFrom([]string{"signature", "ed25519", "public key", "untrusted"}).Draw(rt, "sigTok")
			msg = noise + " invalid " + tok + " check " + noise
			wantReason = "strata_feed_signature_invalid"
		case "transient":
			tok := rapid.SampledFrom([]string{"http 503", "connection reset", "i/o timeout", "temporary dns error"}).Draw(rt, "trTok")
			msg = noise + " " + tok + " " + noise
			wantReason = "strata_feed_check_failed"
		}

		err := strataCheckFeed(context.Background(), termDir, "https://feed.example/v1", 5*time.Second, "", func(context.Context, []string) (int, string, error) {
			return 1, msg, nil
		})
		var pe *PreparationError
		if !errors.As(err, &pe) || pe.Reason != wantReason {
			rt.Fatalf("strataCheckFeed(%s, %q) = %v, want reason=%q", kind, msg, err, wantReason)
		}
		if pe.Details["failure_stage"] != "downloading_runtime" {
			rt.Fatalf("strataCheckFeed(%s) failure_stage = %v, want downloading_runtime", kind, pe.Details["failure_stage"])
		}

		outDir := filepath.Join(t.TempDir(), "fresh-strata")
		_, prepErr := PrepareStrata(context.Background(), StrataPrepareOptions{
			OutDir:         outDir,
			TerminalSource: strataTar,
			SkipEngine:     true,
			PlatformInfo:   &[2]string{"Darwin", "arm64"},
			DiskFreeFn:     func(string) (int64, error) { return 200 << 30, nil },
			SignRunner:     func(context.Context, []string) (int, string, error) { return 1, msg, nil },
		})
		if !errors.As(prepErr, &pe) || pe.Reason != wantReason {
			rt.Fatalf("PrepareStrata(%s) = %v, want %q", kind, prepErr, wantReason)
		}
		if _, statErr := os.Lstat(outDir); !os.IsNotExist(statErr) {
			rt.Fatalf("failed fresh PrepareStrata left empty outDir %s behind (statErr=%v)", outDir, statErr)
		}
	})
}

func TestPropProvisioningCleanupEmptyCreatedDirs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		outDir := filepath.Join(root, "strata-install")
		extractParent := filepath.Join(outDir, "terminal", "nested")
		if err := os.MkdirAll(extractParent, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		outExisted := rapid.Bool().Draw(rt, "outExisted")
		parentExisted := rapid.Bool().Draw(rt, "parentExisted")
		hasKeepFile := rapid.Bool().Draw(rt, "hasKeepFile")
		if hasKeepFile {
			if err := os.WriteFile(filepath.Join(extractParent, "keep.txt"), []byte("x"), 0o600); err != nil {
				rt.Fatalf("write keep: %v", err)
			}
		}

		cleanupEmptyCreatedDirs(extractParent, outDir, parentExisted, outExisted)

		_, parentStat := os.Lstat(extractParent)
		_, outStat := os.Lstat(outDir)
		if hasKeepFile || parentExisted {
			if parentStat != nil {
				rt.Fatalf("extractParent must be preserved (hasKeep=%v parentExisted=%v), stat=%v", hasKeepFile, parentExisted, parentStat)
			}
		} else if !os.IsNotExist(parentStat) {
			rt.Fatalf("newly created empty extractParent should be removed, stat=%v", parentStat)
		}
		if outExisted || hasKeepFile || parentExisted {
			if outStat != nil {
				rt.Fatalf("outDir must be preserved (outExisted=%v hasKeep=%v parentExisted=%v), stat=%v", outExisted, hasKeepFile, parentExisted, outStat)
			}
		} else if !os.IsNotExist(outStat) {
			rt.Fatalf("newly created empty outDir should be removed, stat=%v", outStat)
		}
	})
}
