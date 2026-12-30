package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPropStudioUpdaterFallbackTimeoutStickyFlagAndMetaCleanup(t *testing.T) {
	t.Parallel()
	t.Run("independent_fallback_timeout_on_primary_timeout", func(t *testing.T) {
		var primaryMode atomic.Int32
		var fallbackFail atomic.Bool
		releasePayload := func(ver string) map[string]any {
			return map[string]any{
				"tag_name": "v" + ver,
				"name":     "v" + ver,
				"html_url": "https://github.com/evolocal/inferyard/releases/tag/v" + ver,
				"assets":   []any{},
			}
		}
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if primaryMode.Load() == 0 {
				<-r.Context().Done()
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer primarySrv.Close()
		fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if fallbackFail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(releasePayload("9.9.9"))
		}))
		defer fallbackSrv.Close()

		rapid.Check(t, func(rt *rapid.T) {
			pMode := rapid.Int32Range(0, 1).Draw(rt, "primaryMode")
			fbFail := rapid.Bool().Draw(rt, "fbFail")
			primaryMode.Store(pMode)
			fallbackFail.Store(fbFail)

			um := newUpdateManager(nil, UpdateOptions{
				APIURL:            primarySrv.URL + "/latest.json",
				FallbackAPIURL:    fallbackSrv.URL + "/latest.json",
				CurrentVersion:    "1.0.0",
				CheckTimeout:      150 * time.Millisecond,
				AllowInsecureHTTP: true,
				InspectTarget:     func() updateInstallTarget { return updateInstallTarget{CanSelfUpdate: true} },
			})
			st, err := um.checkForUpdate(context.Background(), true)
			if fbFail {
				if err == nil {
					rt.Fatalf("expected error when both primary and fallback fail")
				}
				return
			}
			if err != nil || st.State != UpdateAvailable || st.Release == nil || st.Release.Version != "9.9.9" {
				rt.Fatalf("fallback failed after primary failure (mode=%d): st=%+v err=%v", pMode, st, err)
			}
		})
	})

	t.Run("fallback_checksum_and_part_cleanup_on_mismatch", func(t *testing.T) {
		assetName := "inferyard-studio-v2.0.0-linux-amd64.tar.gz"
		goodPayload := []byte("valid-update-binary-payload-v2")
		goodSumBytes := sha256.Sum256(goodPayload)
		goodHex := hex.EncodeToString(goodSumBytes[:])

		var primarySumsFail atomic.Bool
		var fbSumsOK atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/primary-sums":
				if primarySumsFail.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = fmt.Fprintf(w, "%s  %s\n", goodHex, assetName)
			case "/fallback-sums":
				if !fbSumsOK.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = fmt.Fprintf(w, "%s  %s\n", goodHex, assetName)
			case "/primary-asset":
				_, _ = w.Write([]byte("corrupt-primary-bytes"))
			case "/fallback-asset":
				_, _ = w.Write(goodPayload)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		rapid.Check(t, func(rt *rapid.T) {
			pFail := rapid.Bool().Draw(rt, "primarySumsFail")
			fOK := rapid.Bool().Draw(rt, "fbSumsOK")
			primarySumsFail.Store(pFail)
			fbSumsOK.Store(fOK)

			staging := t.TempDir()
			um := newUpdateManager(nil, UpdateOptions{
				APIURL:            srv.URL + "/latest.json",
				StagingRoot:       staging,
				AllowInsecureHTTP: true,
				HTTPClient:        srv.Client(),
			})
			um.state.State = UpdateAvailable
			um.state.Release = &UpdateRelease{
				Version:              "2.0.0",
				AssetName:            assetName,
				AssetURL:             srv.URL + "/primary-asset",
				FallbackAssetURL:     srv.URL + "/fallback-asset",
				ChecksumsURL:         srv.URL + "/primary-sums",
				FallbackChecksumsURL: srv.URL + "/fallback-sums",
			}

			st, dlErr := um.downloadUpdateWithSeq(context.Background(), true, 0)
			if pFail && !fOK {
				if dlErr == nil {
					rt.Fatalf("expected failure when both primary and fallback checksums fail")
				}
				return
			}
			if dlErr != nil || st.State != UpdateReadyToApply || um.stagedSHA256 != goodHex || st.TotalBytes == nil || *st.TotalBytes != int64(len(goodPayload)) {
				rt.Fatalf("fallback recovery failed (pFail=%v fOK=%v): st=%+v sha=%q err=%v", pFail, fOK, st, um.stagedSHA256, dlErr)
			}
			if _, err := os.Stat(filepath.Join(um.stagedDir, assetName+".part")); !os.IsNotExist(err) {
				rt.Fatalf("stale .part survived fallback recovery")
			}
		})
	})
}

func TestPropStudioUpdaterStagingDirSeqIsolation(t *testing.T) {
	assetName := "a.tar.gz"
	payload := []byte("staged-payload-content")
	sumBytes := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumBytes[:])

	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		ver := rapid.SampledFrom([]string{"1.2.3", "2.0.0-rc.1", "v3.1.4+meta/slash", "  ", "0.0.40"}).Draw(rt, "ver")
		shareDir := rapid.Bool().Draw(rt, "shareDir")
		failStale := rapid.Bool().Draw(rt, "failStale")

		var reqNum atomic.Int32
		req1Hit := make(chan struct{})
		release1 := make(chan struct{})
		var req1Once sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/sums":
				_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
			case "/asset":
				if reqNum.Add(1) == 1 {
					req1Once.Do(func() { close(req1Hit) })
					<-release1
					if failStale {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
				}
				_, _ = w.Write(payload)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		um := newUpdateManager(nil, UpdateOptions{
			APIURL:            srv.URL + "/latest.json",
			StagingRoot:       base,
			CurrentVersion:    "1.0.0",
			AllowInsecureHTTP: true,
			HTTPClient:        srv.Client(),
		})
		rel := &UpdateRelease{
			Version:      ver,
			AssetName:    assetName,
			AssetURL:     srv.URL + "/asset",
			ChecksumsURL: srv.URL + "/sums",
		}
		um.state.State = UpdateAvailable
		um.state.Release = rel

		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			_, _ = um.downloadUpdateWithSeq(context.Background(), true, 0)
		}()

		<-req1Hit
		um.mu.Lock()
		dir1 := um.stagedDir
		um.opSeq++
		seq2 := um.opSeq
		var dir2 string
		if shareDir {
			dir2 = dir1
		} else {
			dir2 = filepath.Join(base, fmt.Sprintf("update-active-%d", seq2))
			propUEMkdir(t, dir2)
		}
		um.stagedDir = dir2
		um.mu.Unlock()

		activeMarker := filepath.Join(dir2, "active.part")
		mustWriteFile(t, activeMarker, []byte("in-flight"), 0o600)

		close(release1)
		<-done1

		if _, err := os.Stat(activeMarker); err != nil {
			rt.Fatalf("stale seq1 deleted active seq2 staging file (shareDir=%v failStale=%v): %v", shareDir, failStale, err)
		}
		if !shareDir {
			if _, err := os.Stat(dir1); !os.IsNotExist(err) {
				rt.Fatalf("stale seq1 distinct dir %s was not cleaned up", dir1)
			}
		}
	})
}

func propUEWriteSyntheticTarGzWithHeader(t *testing.T, path string, hdr *tar.Header, body []byte) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if hdr.Size < 0 || hdr.Size > int64(len(body)) {
		var rawHdr [512]byte
		copy(rawHdr[0:100], hdr.Name)
		copy(rawHdr[100:108], "0000644\x00")
		copy(rawHdr[108:116], "0000000\x00")
		copy(rawHdr[116:124], "0000000\x00")
		if hdr.Size < 0 {
			for i := 124; i < 136; i++ {
				rawHdr[i] = 0xff
			}
			v := uint64(hdr.Size)
			for i := 135; i >= 128; i-- {
				rawHdr[i] = byte(v & 0xff)
				v >>= 8
			}
		} else {
			rawHdr[124] = 0x80
			v := uint64(hdr.Size)
			for i := 135; i >= 128; i-- {
				rawHdr[i] = byte(v & 0xff)
				v >>= 8
			}
		}
		copy(rawHdr[136:148], "00000000000\x00")
		rawHdr[156] = hdr.Typeflag
		copy(rawHdr[257:263], "ustar\x00")
		copy(rawHdr[263:265], "00")
		for i := 148; i < 156; i++ {
			rawHdr[i] = ' '
		}
		var sum int64
		for _, b := range rawHdr {
			sum += int64(b)
		}
		copy(rawHdr[148:156], fmt.Sprintf("%06o\x00 ", sum))
		_, _ = gz.Write(rawHdr[:])
		if len(body) > 0 {
			_, _ = gz.Write(body)
		}
		_, _ = gz.Write(make([]byte, 1024))
		_ = gz.Close()
		mustWriteFile(t, path, buf.Bytes(), 0o600)
		return
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if len(body) > 0 {
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("write tar body: %v", err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	mustWriteFile(t, path, buf.Bytes(), 0o600)
}

func TestPropStudioUpdateTarOverflowAndLinuxRollback(t *testing.T) {
	t.Parallel()
	const maxTarBytes int64 = 512 << 20

	t.Run("extract_tar_rejects_negative_oversize_and_overflow", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			archPath := filepath.Join(dir, "bad.tar.gz")
			badSize := rapid.SampledFrom([]int64{
				-1,
				-1024,
				maxTarBytes + 1,
				maxTarBytes + 1024*1024,
				math.MaxInt64 - 10,
				math.MaxInt64,
			}).Draw(rt, "badSize")

			propUEWriteSyntheticTarGzWithHeader(t, archPath, &tar.Header{
				Name:     "inferyard-studio",
				Typeflag: tar.TypeReg,
				Size:     badSize,
				Mode:     0o755,
			}, []byte("tiny"))

			dest := filepath.Join(dir, "out")
			if root, err := extractUpdateTarGz(archPath, dest); err == nil {
				rt.Fatalf("extractUpdateTarGz accepted dangerous size %d -> %q", badSize, root)
			}
		})
	})

	t.Run("apply_linux_extracted_atomic_rollback", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			extractDir := filepath.Join(dir, "extracted")
			targetDir := filepath.Join(dir, "install")
			propUEMkdir(t, extractDir, targetDir)

			origStudio := rapid.SliceOfN(rapid.Byte(), 16, 128).Draw(rt, "origStudio")
			newStudio := rapid.SliceOfN(rapid.Byte(), 16, 128).Draw(rt, "newStudio")
			newCLI := rapid.SliceOfN(rapid.Byte(), 16, 128).Draw(rt, "newCLI")
			if bytes.Equal(origStudio, newStudio) {
				newStudio = append(newStudio, 'X')
			}

			studioDst := filepath.Join(targetDir, "inferyard-studio")
			cliDst := filepath.Join(targetDir, "inferyard")
			mustWriteFile(t, studioDst, origStudio, 0o755)
			propUEMkdir(t, cliDst)
			mustWriteFile(t, filepath.Join(cliDst, "blocker"), []byte("block"), 0o600)

			mustWriteFile(t, filepath.Join(extractDir, "inferyard-studio"), newStudio, 0o755)
			mustWriteFile(t, filepath.Join(extractDir, "inferyard"), newCLI, 0o755)

			err := applyLinuxExtracted(extractDir, studioDst)
			if err == nil {
				rt.Fatalf("expected applyLinuxExtracted to fail when second target is a directory")
			}

			afterStudio, readErr := os.ReadFile(studioDst)
			if readErr != nil || !bytes.Equal(afterStudio, origStudio) {
				rt.Fatalf("first binary not rolled back: readErr=%v equal=%v", readErr, bytes.Equal(afterStudio, origStudio))
			}

			entries, err := os.ReadDir(targetDir)
			if err != nil {
				rt.Fatalf("readdir targetDir: %v", err)
			}
			for _, e := range entries {
				if strings.Contains(e.Name(), ".update-") {
					rt.Fatalf("leftover temp/backup file after rollback: %s", e.Name())
				}
			}
		})
	})
}

func TestPropUpdateBackgroundRetryBackoffAndCancelSuppression(t *testing.T) {
	assetName := "inferyard-studio-v2.0.0-linux-amd64.tar.gz"
	badHex := strings.Repeat("a", 64)

	var mode atomic.Int32
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sums":
			if mode.Load() == 1 {
				attempts.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", badHex, assetName)
		case "/asset":
			attempts.Add(1)
			if mode.Load() == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte("wrong-payload-causes-checksum-mismatch"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		disableAuto := rapid.Bool().Draw(rt, "disableAuto")
		maxRetries := rapid.IntRange(0, 3).Draw(rt, "maxRetries")
		failMode := rapid.Int32Range(0, 2).Draw(rt, "failMode")
		v1 := "1.2." + strconv.Itoa(rapid.IntRange(1, 20).Draw(rt, "v1"))
		v2 := "1.2." + strconv.Itoa(rapid.IntRange(21, 40).Draw(rt, "v2"))
		useCancelledVer := rapid.Bool().Draw(rt, "useCancelledVer")

		mode.Store(failMode)
		attempts.Store(0)

		targetVer := v2
		if useCancelledVer {
			targetVer = v1
		}
		um := newUpdateManager(nil, UpdateOptions{
			APIURL:                 srv.URL + "/latest.json",
			StagingRoot:            t.TempDir(),
			AutoDownloadRetryDelay: time.Millisecond,
			AutoDownloadMaxRetries: maxRetries,
			DisableAutoDownload:    disableAuto,
			AllowInsecureHTTP:      true,
			HTTPClient:             srv.Client(),
		})
		um.opts.AutoDownloadMaxRetries = maxRetries
		um.userCancelledVersion = v1
		um.state = UpdateState{
			Seq:           1,
			State:         UpdateAvailable,
			CanSelfUpdate: true,
			Release: &UpdateRelease{
				Version:      targetVer,
				AssetName:    assetName,
				AssetURL:     srv.URL + "/asset",
				ChecksumsURL: srv.URL + "/sums",
			},
		}

		um.maybeAutoDownload(context.Background(), um.state, false)
		gotAttempts := int(attempts.Load())

		var wantAttempts int
		switch {
		case disableAuto || useCancelledVer:
			wantAttempts = 0
		case failMode == 2:
			wantAttempts = 1
		default:
			wantAttempts = maxRetries + 1
		}
		if gotAttempts != wantAttempts {
			rt.Fatalf("maybeAutoDownload(disabled=%v cancelled=%v mode=%d maxR=%d) attempts=%d, want %d",
				disableAuto, useCancelledVer, failMode, maxRetries, gotAttempts, wantAttempts)
		}
	})
}
