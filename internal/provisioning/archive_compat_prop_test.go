package provisioning

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPropProvisioningWalkTarGzDetectsCorruptTrailer(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		memberName := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "name") + ".bin"
		payload := rapid.SliceOfN(rapid.Byte(), 8, 256).Draw(rt, "payload")

		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		if err := tw.WriteHeader(&tar.Header{Name: memberName, Mode: 0o644, Size: int64(len(payload))}); err != nil {
			rt.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write(payload); err != nil {
			rt.Fatalf("write tar payload: %v", err)
		}
		if err := tw.Close(); err != nil {
			rt.Fatalf("close tar: %v", err)
		}
		if err := gw.Close(); err != nil {
			rt.Fatalf("close gzip: %v", err)
		}
		validBytes := buf.Bytes()

		validPath := filepath.Join(tmp, "valid.tar.gz")
		if err := os.WriteFile(validPath, validBytes, 0o600); err != nil {
			rt.Fatalf("write valid: %v", err)
		}
		var readBack []byte
		if err := walkTarGz(context.Background(), validPath, func(_ *tar.Header, tr *tar.Reader) error {
			var rErr error
			readBack, rErr = io.ReadAll(tr)
			return rErr
		}); err != nil || !bytes.Equal(readBack, payload) {
			rt.Fatalf("valid walkTarGz failed: err=%v len=%d want=%d", err, len(readBack), len(payload))
		}

		corruptKind := rapid.SampledFrom([]string{"flip_trailer", "truncate_trailer", "trailing_garbage"}).Draw(rt, "corruptKind")
		var mutated []byte
		switch corruptKind {
		case "flip_trailer":
			mutated = bytes.Clone(validBytes)
			idx := len(mutated) - rapid.IntRange(1, 8).Draw(rt, "trailerIdx")
			mask := byte(1 << rapid.IntRange(0, 7).Draw(rt, "trailerBit"))
			mutated[idx] ^= mask
		case "truncate_trailer":
			cut := rapid.IntRange(1, 7).Draw(rt, "cut")
			mutated = bytes.Clone(validBytes[:len(validBytes)-cut])
		case "trailing_garbage":
			garbage := rapid.SliceOfN(rapid.Byte(), 4, 32).Filter(func(b []byte) bool {
				return !(len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b)
			}).Draw(rt, "garbage")
			mutated = append(bytes.Clone(validBytes), garbage...)
		}

		badPath := filepath.Join(tmp, "bad.tar.gz")
		if err := os.WriteFile(badPath, mutated, 0o600); err != nil {
			rt.Fatalf("write bad: %v", err)
		}
		err := walkTarGz(context.Background(), badPath, func(_ *tar.Header, tr *tar.Reader) error {
			_, rErr := io.Copy(io.Discard, tr)
			return rErr
		})
		var pe *PreparationError
		if !errors.As(err, &pe) || pe.Reason != "engine_unpack_failed" {
			rt.Fatalf("walkTarGz(%s) = %v, want PreparationError(engine_unpack_failed)", corruptKind, err)
		}
	})
}

func TestPropProvisioningFinalizeNInferBundlePropagatesWriteErr(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		stagedOut := filepath.Join(tmp, "staged")
		cudaDir := filepath.Join(stagedOut, "runtime", "cuda")
		if err := os.MkdirAll(cudaDir, 0o755); err != nil {
			rt.Fatalf("mkdir cuda: %v", err)
		}
		libName := "lib" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "libName") + rapid.SampledFrom([]string{".so.12", ".dll"}).Draw(rt, "ext")
		libBody := rapid.SliceOfN(rapid.Byte(), 8, 64).Draw(rt, "libBody")
		if err := os.WriteFile(filepath.Join(cudaDir, libName), libBody, 0o644); err != nil {
			rt.Fatalf("write lib: %v", err)
		}

		useReadOnly := runtime.GOOS != "windows" && os.Geteuid() != 0 && rapid.Bool().Draw(rt, "useReadOnly")
		var stagedEngine string
		if useReadOnly {
			binDir := filepath.Join(stagedOut, "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				rt.Fatalf("mkdir bin: %v", err)
			}
			stagedEngine = filepath.Join(binDir, "ninfer-server")
			if err := os.WriteFile(stagedEngine, []byte("#!/bin/sh\n"), 0o755); err != nil {
				rt.Fatalf("write engine: %v", err)
			}
			if err := os.Chmod(binDir, 0o555); err != nil {
				rt.Fatalf("chmod 0555: %v", err)
			}
			defer func() { _ = os.Chmod(binDir, 0o755) }()
		} else {
			stagedEngine = filepath.Join(stagedOut, "missing-bin", "ninfer-server")
		}

		root, err := os.OpenRoot(stagedOut)
		if err != nil {
			rt.Fatalf("OpenRoot: %v", err)
		}
		defer root.Close()

		if err := finalizeNInferBundle(root, stagedOut, stagedEngine, filepath.Join(tmp, "final")); err == nil {
			rt.Fatalf("finalizeNInferBundle(%s, readonly=%v) returned nil, want write error", libName, useReadOnly)
		}
		if _, statErr := os.Stat(filepath.Join(stagedOut, "installation.json")); !os.IsNotExist(statErr) {
			rt.Fatalf("installation.json must not be created after write error, statErr=%v", statErr)
		}
	})
}

func TestPropProvisioningProbeHFMirrorRejectsNonJSONAndBroken(t *testing.T) {
	var (
		ct     string
		body   string
		hijack bool
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hijack {
			if hj, ok := w.(http.Hijacker); ok {
				conn, rw, err := hj.Hijack()
				if err == nil {
					_, _ = io.WriteString(rw, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n1f4\r\n")
					_ = rw.Flush()
					_ = conn.Close()
				}
			}
			return
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	hc, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{
			"html_portal", "html_with_json", "plain_text", "empty", "truncated_json", "scalar_json", "hijack_abort", "valid_obj", "valid_arr",
		}).Draw(rt, "kind")
		tok := rapid.StringMatching(`[a-z0-9]{3,12}`).Draw(rt, "tok")

		hijack = false
		wantStatus := HFMirrorProbeUnreachable
		wantCause := "unexpected_content"

		switch kind {
		case "html_portal":
			ct, body = "text/html; charset=utf-8", "<html><body>Sign in "+tok+"</body></html>"
		case "html_with_json":
			ct, body = "text/html", fmt.Sprintf(`{"id":%q}`, tok)
		case "plain_text":
			ct, body = "text/plain", "upstream error "+tok
		case "empty":
			ct, body = "application/json", "   "
		case "truncated_json":
			ct, body = "application/json", `{"id":"`+tok
		case "scalar_json":
			ct = "application/json"
			body = rapid.SampledFrom([]string{"null", "true", "42", `"` + tok + `"`}).Draw(rt, "scalar")
		case "hijack_abort":
			hijack = true
			wantCause = "transfer_error"
		case "valid_obj":
			ct, body = "application/json", fmt.Sprintf(`{"id":%q}`, tok)
			wantStatus, wantCause = HFMirrorProbeActive, ""
		case "valid_arr":
			ct, body = "application/json", fmt.Sprintf(`[{"id":%q}]`, tok)
			wantStatus, wantCause = HFMirrorProbeActive, ""
		}

		res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
			Endpoint: srv.URL,
			Client:   hc,
			Timeout:  5 * time.Second,
		})
		if res.Status != wantStatus || res.Cause != wantCause {
			rt.Fatalf("ProbeHFMirror(%s) = %+v, want status=%q cause=%q", kind, res, wantStatus, wantCause)
		}
	})
}

func TestPropProvisioningLoadRuntimeProfileTimeoutFloor(t *testing.T) {
	names := make([]string, 0, len(supportedRuntimeProfiles))
	for k := range supportedRuntimeProfiles {
		names = append(names, k)
	}
	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.SampledFrom(names).Draw(rt, "profile")
		prof, _, err := loadRuntimeProfile(name)
		if err != nil {
			rt.Fatalf("loadRuntimeProfile(%q) failed: %v", name, err)
		}
		if prof.versionTimeoutSeconds < 30 {
			rt.Fatalf("loadRuntimeProfile(%q).versionTimeoutSeconds = %d, want >= 30", name, prof.versionTimeoutSeconds)
		}
	})
}

func TestPropProvisioningLlamaCompatQwen4AndInkling2(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		buildNum := rapid.IntRange(1000, 20000).Draw(rt, "buildNum")
		verStr := fmt.Sprintf("b%d", buildNum)
		if got := LlamaVersionSupportsQwen4(verStr); got != (buildNum >= 12969) {
			rt.Fatalf("LlamaVersionSupportsQwen4(%q) = %v, want %v", verStr, got, buildNum >= 12969)
		}

		arch := rapid.SampledFrom([]string{"inkling2", "Inkling-2", "MuseGlimmer", "muse-glimmer"}).Draw(rt, "arch")
		quant := rapid.SampledFrom([]string{"UD-Q4_K_XL", "Q6_K", "Q8_0", "IQ4_XS"}).Draw(rt, "quant")
		winNormal := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "gguf", Architecture: arch, Name: "Muse-Glimmer-1.5-" + quant + ".gguf",
			GOOS: "windows", GOARCH: "amd64",
		})
		if winNormal.RequiresPrism || winNormal.Build.InstallMode != AutoEngineInstallManual {
			rt.Fatalf("normal %s/%s on windows/amd64 should require manual upstream llama.cpp: %+v", arch, quant, winNormal)
		}

		prismQuant := rapid.SampledFrom([]string{"PTQ1_0", "PQ2_0", "PTQ1-0", "PQ2-0"}).Draw(rt, "prismQuant")
		prismRes := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "gguf", Architecture: arch, Name: "Muse-Glimmer-" + prismQuant + ".gguf",
			GOOS: "darwin", GOARCH: "arm64",
		})
		if !prismRes.RequiresPrism || prismRes.Build.Distribution != "PrismML" {
			rt.Fatalf("prism %s/%s must select PrismML: %+v", arch, prismQuant, prismRes)
		}
	})
}

func TestPropProvisioningLlamaVersionSupportsInkling2Monotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		buildNum := rapid.IntRange(1000, 20000).Draw(rt, "buildNum")
		ver := fmt.Sprintf("b%d", buildNum)
		if got := LlamaVersionSupportsInkling2(ver); got != (buildNum >= inkling2MinLlamaBuild) {
			rt.Fatalf("LlamaVersionSupportsInkling2(%q) = %v, want %v", ver, got, buildNum >= inkling2MinLlamaBuild)
		}
		prismVer := fmt.Sprintf("prism-b%d-abcdef1", buildNum)
		if LlamaVersionSupportsInkling2(prismVer) {
			rt.Fatalf("LlamaVersionSupportsInkling2(%q) = true, want false for prism builds", prismVer)
		}
		maj := rapid.IntRange(0, 3).Draw(rt, "maj")
		minV := rapid.IntRange(0, 5).Draw(rt, "minV")
		sem := fmt.Sprintf("v%d.%d.0", maj, minV)
		wantSem := maj > 1 || (maj == 1 && minV >= 1)
		if got := LlamaVersionSupportsInkling2(sem); got != wantSem {
			rt.Fatalf("LlamaVersionSupportsInkling2(%q) = %v, want %v", sem, got, wantSem)
		}
	})
}

func TestPropProvisioningSevenZipCRCAndReservedPaths(t *testing.T) {
	validRaw := decodeTest7z(t, testValidNInferSevenZipB64)
	reservedRaw := decodeTest7z(t, testReservedSevenZipB64)
	payloadOff := bytes.Index(validRaw, []byte("MZ-FAKE-NINFER"))
	if payloadOff < 0 {
		t.Fatal("missing test 7z payload marker")
	}

	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		mode := rapid.SampledFrom([]string{"valid", "corrupt_crc", "reserved", "garbage"}).Draw(rt, "mode")
		switch mode {
		case "valid":
			ap := filepath.Join(tmp, "valid.7z")
			if err := os.WriteFile(ap, validRaw, 0o600); err != nil {
				rt.Fatalf("write valid 7z: %v", err)
			}
			out := filepath.Join(tmp, "out-valid")
			if err := extractArchive(context.Background(), ap, out, "sevenzip", archiveExtractOpts{
				isReserved: func(s string) bool { return engineReservedBasenames[foldCase(filepath.Base(s))] },
			}); err != nil {
				rt.Fatalf("extract valid 7z failed: %v", err)
			}
		case "corrupt_crc":
			mut := bytes.Clone(validRaw)
			idx := payloadOff + rapid.IntRange(0, 13).Draw(rt, "flipIdx")
			mut[idx] ^= byte(1 << rapid.IntRange(0, 7).Draw(rt, "flipBit"))
			ap := filepath.Join(tmp, "badcrc.7z")
			if err := os.WriteFile(ap, mut, 0o600); err != nil {
				rt.Fatalf("write badcrc 7z: %v", err)
			}
			out := filepath.Join(tmp, "out-badcrc")
			err := extractArchive(context.Background(), ap, out, "sevenzip", archiveExtractOpts{})
			var pe *PreparationError
			if !errors.As(err, &pe) || pe.Reason != "engine_unpack_failed" {
				rt.Fatalf("corrupt 7z err = %v, want engine_unpack_failed", err)
			}
			if _, sErr := os.Stat(out); !os.IsNotExist(sErr) {
				rt.Fatalf("corrupt 7z published out dir %s", out)
			}
		case "reserved":
			ap := filepath.Join(tmp, "reserved.7z")
			if err := os.WriteFile(ap, reservedRaw, 0o600); err != nil {
				rt.Fatalf("write reserved 7z: %v", err)
			}
			err := extractArchive(context.Background(), ap, filepath.Join(tmp, "out-res"), "sevenzip", archiveExtractOpts{
				isReserved: func(s string) bool { return engineReservedBasenames[foldCase(filepath.Base(s))] },
			})
			var pe *PreparationError
			if !errors.As(err, &pe) || pe.Reason != "unsafe_archive_entry" {
				rt.Fatalf("reserved 7z err = %v, want unsafe_archive_entry", err)
			}
		case "garbage":
			g := rapid.SliceOfN(rapid.Byte(), 1, 64).Filter(func(b []byte) bool {
				return !bytes.HasPrefix(b, []byte("7z\xbc\xaf\x27\x1c"))
			}).Draw(rt, "garbage")
			ap := filepath.Join(tmp, "garbage.7z")
			if err := os.WriteFile(ap, g, 0o600); err != nil {
				rt.Fatalf("write garbage 7z: %v", err)
			}
			err := extractArchive(context.Background(), ap, filepath.Join(tmp, "out-g"), "sevenzip", archiveExtractOpts{})
			var pe *PreparationError
			if !errors.As(err, &pe) || pe.Reason != "engine_unpack_failed" {
				rt.Fatalf("garbage 7z err = %v, want engine_unpack_failed", err)
			}
		}
	})
}

func TestPropProvisioningPathCollisionSetCaseModes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dirSeg := rapid.StringMatching(`[a-z]{2,6}`).Draw(rt, "dirSeg")
		leafLow := rapid.StringMatching(`[a-z]{2,8}`).Draw(rt, "leafLow")
		leafUp := strings.ToUpper(leafLow)
		pLow := dirSeg + "/" + leafLow
		pUp := dirSeg + "/" + leafUp

		cs := pathCollisionSet{dirs: map[string]string{}, files: map[string]string{}, caseSensitive: true}
		if err := cs.record(pLow, false); err != nil {
			rt.Fatalf("case-sensitive record(%q) failed: %v", pLow, err)
		}
		if err := cs.record(pUp, false); err != nil {
			rt.Fatalf("case-sensitive record(%q) after %q failed: %v", pUp, pLow, err)
		}
		if err := cs.record(pLow, false); err == nil {
			rt.Fatalf("case-sensitive exact duplicate %q must fail", pLow)
		}
		if err := cs.record(dirSeg, false); err == nil {
			rt.Fatalf("case-sensitive file/dir collision %q must fail", dirSeg)
		}

		ci := pathCollisionSet{dirs: map[string]string{}, files: map[string]string{}, caseSensitive: false}
		if err := ci.record(pLow, false); err != nil {
			rt.Fatalf("case-insensitive record(%q) failed: %v", pLow, err)
		}
		if err := ci.record(pUp, false); err == nil {
			rt.Fatalf("case-insensitive collision %q vs %q must fail", pLow, pUp)
		}
	})
}
