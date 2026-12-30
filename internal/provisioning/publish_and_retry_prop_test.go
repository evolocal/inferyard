package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func newPropMockClientForServer(t testing.TB, srv *httptest.Server) *HTTPClient {
	t.Helper()
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	hc, err := NewHTTPClientWithTransport("", 10*time.Second, rtFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = parsed.Scheme
		clone.URL.Host = parsed.Host
		clone.Host = parsed.Host
		return srv.Client().Transport.RoundTrip(clone)
	}))
	if err != nil {
		t.Fatalf("NewHTTPClientWithTransport: %v", err)
	}
	return hc
}

func TestPropModelPublishFailureRollsBackCreatedFilesAndDirsOnly(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := []byte("payload-" + r.URL.Path)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}))
	defer srv.Close()
	client := newPropMockClientForServer(t, srv)

	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		outDir := filepath.Join(baseTmp, "pub_"+strconv.Itoa(seq))

		depth := rapid.IntRange(1, 4).Draw(rt, "depth")
		segs := make([]string, depth)
		for i := 0; i < depth; i++ {
			segs[i] = "d" + strconv.Itoa(i) + "_" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "seg_"+strconv.Itoa(i))
		}
		var createdRelDirs []string
		cur := ""
		for _, s := range segs {
			if cur == "" {
				cur = s
			} else {
				cur = cur + "/" + s
			}
			createdRelDirs = append(createdRelDirs, cur)
		}
		item0Rel := cur + "/first.safetensors"

		failKind := rapid.SampledFrom([]string{"file_collision", "symlink_collision", "source_json_collision"}).Draw(rt, "failKind")
		resume := rapid.Bool().Draw(rt, "resume")

		items := []stagedBundleItem{
			{relPath: item0Rel, url: "https://huggingface.co/first_" + strconv.Itoa(seq)},
		}
		var extraCreated []string
		var sabotageFn func()
		var sabotagePath string

		switch failKind {
		case "file_collision":
			items = append(items,
				stagedBundleItem{relPath: "blocker", url: "https://huggingface.co/blocker"},
				stagedBundleItem{relPath: "blocker/sub/second.safetensors", url: "https://huggingface.co/second"},
			)
			extraCreated = append(extraCreated, "blocker")
		case "symlink_collision":
			if runtime.GOOS == "windows" {
				items = append(items,
					stagedBundleItem{relPath: "blocker", url: "https://huggingface.co/blocker"},
					stagedBundleItem{relPath: "blocker/sub/second.safetensors", url: "https://huggingface.co/second"},
				)
				extraCreated = append(extraCreated, "blocker")
			} else {
				target := filepath.Join(baseTmp, "ext_target_"+strconv.Itoa(seq))
				_ = os.MkdirAll(target, 0o755)
				symDir := filepath.Join(outDir, "sym_dir")
				sabotagePath = symDir
				sabotageFn = func() { _ = os.Symlink(target, symDir) }
				items = append(items,
					stagedBundleItem{relPath: "sym_dir/sub/second.safetensors", url: "https://huggingface.co/second"},
				)
			}
		case "source_json_collision":
			sjDir := filepath.Join(outDir, "source.json")
			sabotagePath = sjDir
			sabotageFn = func() { _ = os.MkdirAll(filepath.Join(sjDir, "hold"), 0o755) }
		}

		sabotaged := false
		emitter := NewProgressEmitter(nil, func(ev TransferProgress) {
			if ev.Stage == "preparing" && !sabotaged && sabotageFn != nil {
				sabotaged = true
				sabotageFn()
			}
		})

		_, _, _, _, err := executeModelBundle(
			context.Background(), client, items,
			ModelAcquireOptions{OutDir: outDir, Resume: resume}, "", nil, emitter,
			map[string]any{"kind": "directory"}, false, false, false, nil, "",
		)
		if err == nil {
			rt.Fatalf("failKind=%s: expected publish failure, got nil", failKind)
		}

		if _, statErr := os.Lstat(filepath.Join(outDir, filepath.FromSlash(item0Rel))); !os.IsNotExist(statErr) {
			rt.Fatalf("failKind=%s: published file %q survived rollback (err=%v)", failKind, item0Rel, statErr)
		}
		for _, relDir := range createdRelDirs {
			if _, statErr := os.Lstat(filepath.Join(outDir, filepath.FromSlash(relDir))); !os.IsNotExist(statErr) {
				rt.Fatalf("failKind=%s: created subdir %q survived rollback (err=%v)", failKind, relDir, statErr)
			}
		}
		for _, ex := range extraCreated {
			if _, statErr := os.Lstat(filepath.Join(outDir, filepath.FromSlash(ex))); !os.IsNotExist(statErr) {
				rt.Fatalf("failKind=%s: extra published %q survived rollback (err=%v)", failKind, ex, statErr)
			}
		}
		if sabotagePath != "" {
			if _, lErr := os.Lstat(sabotagePath); lErr != nil {
				rt.Fatalf("pre-existing %q was removed by rollback: %v", sabotagePath, lErr)
			}
		}
	})
}

func TestPropRenamePathWithRetryStateMachine(t *testing.T) {
	origRename := renamePathFn
	origLstat := lstatPathFn
	origSleep := retrySleepFn
	origTransient := isTransientRenameErrFn
	t.Cleanup(func() {
		renamePathFn = origRename
		lstatPathFn = origLstat
		retrySleepFn = origSleep
		isTransientRenameErrFn = origTransient
	})

	errTransient := errors.New("transient_sharing_violation")
	errPermanent := errors.New("permanent_io_error")

	rapid.Check(t, func(rt *rapid.T) {
		seqLen := rapid.IntRange(1, maxRenameRetries+5).Draw(rt, "seqLen")
		outcomes := make([]string, seqLen)
		for i := 0; i < seqLen; i++ {
			outcomes[i] = rapid.SampledFrom([]string{"transient", "permanent", "ok"}).Draw(rt, "out_"+strconv.Itoa(i))
		}
		noOverwrite := rapid.Bool().Draw(rt, "noOverwrite")
		destExists := rapid.Bool().Draw(rt, "destExists")

		attempts := 0
		sleeps := 0
		renamePathFn = func(_, _ string) error {
			idx := attempts
			attempts++
			if idx >= len(outcomes) {
				return errTransient
			}
			switch outcomes[idx] {
			case "ok":
				return nil
			case "permanent":
				return errPermanent
			default:
				return errTransient
			}
		}
		lstatPathFn = func(string) (os.FileInfo, error) {
			if destExists {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}
		retrySleepFn = func(time.Duration) { sleeps++ }
		isTransientRenameErrFn = func(err error) bool { return errors.Is(err, errTransient) }

		gotErr := renamePathWithRetry("src", "dst", noOverwrite)

		maxAttempts := maxRenameRetries + 1
		var wantErr error
		wantAttempts := 0
		wantSleeps := 0
		for attempt := 0; attempt < maxAttempts; attempt++ {
			wantAttempts++
			cur := "transient"
			if attempt < len(outcomes) {
				cur = outcomes[attempt]
			}
			if cur == "ok" {
				wantErr = nil
				break
			}
			if noOverwrite && destExists {
				wantErr = os.ErrExist
				break
			}
			if cur == "permanent" {
				wantErr = errPermanent
				break
			}
			if attempt >= maxRenameRetries {
				wantErr = errTransient
				break
			}
			wantSleeps++
		}

		if !errors.Is(gotErr, wantErr) {
			rt.Fatalf("outcomes=%v noOverwrite=%v destExists=%v: gotErr=%v, want=%v",
				outcomes, noOverwrite, destExists, gotErr, wantErr)
		}
		if attempts != wantAttempts || sleeps != wantSleeps {
			rt.Fatalf("outcomes=%v noOverwrite=%v destExists=%v: attempts=%d/%d sleeps=%d/%d",
				outcomes, noOverwrite, destExists, attempts, wantAttempts, sleeps, wantSleeps)
		}
		if attempts > maxAttempts {
			rt.Fatalf("exceeded retry budget: attempts=%d > max=%d", attempts, maxAttempts)
		}
	})
}

func TestPropModelScopeTreeItemsAcceptOlderFileRevisions(t *testing.T) {
	hexRevGen := rapid.StringMatching(`[0-9a-f]{40}`)

	rapid.Check(t, func(rt *rapid.T) {
		pinnedRev := hexRevGen.Draw(rt, "pinnedRev")
		successFlag := rapid.SampledFrom([]string{"true", "false", "omitted"}).Draw(rt, "successFlag")
		nItems := rapid.IntRange(0, 12).Draw(rt, "nItems")

		files := make([]any, 0, nItems)
		wantPaths := make([]string, 0, nItems)
		var targetFile string
		var targetFileRev string

		for i := 0; i < nItems; i++ {
			typ := rapid.SampledFrom([]string{"blob", "file", "nil", "tree", "symlink"}).Draw(rt, "type_"+strconv.Itoa(i))
			fileRev := hexRevGen.Draw(rt, "rev_"+strconv.Itoa(i))
			if fileRev == pinnedRev && rapid.Bool().Draw(rt, "forceDistinct_"+strconv.Itoa(i)) {
				if strings.HasPrefix(fileRev, "0") {
					fileRev = "1" + fileRev[1:]
				} else {
					fileRev = "0" + fileRev[1:]
				}
			}
			p := "dir/file_" + strconv.Itoa(i) + ".gguf"
			item := map[string]any{
				"Path":     p,
				"Revision": fileRev,
				"Size":     int64(1024 + i),
			}
			if typ != "nil" {
				item["Type"] = typ
			}
			files = append(files, item)
			if typ == "nil" || typ == "blob" || typ == "file" {
				wantPaths = append(wantPaths, p)
				if targetFile == "" {
					targetFile = p
					targetFileRev = fileRev
				}
			}
		}

		dataObj := map[string]any{
			"Revision": pinnedRev,
			"Files":    files,
		}
		payload := map[string]any{
			"Code": 200,
			"Data": dataObj,
		}
		switch successFlag {
		case "true":
			payload["Success"] = true
		case "false":
			payload["Success"] = false
		}

		gotItems, gotOK := extractRawTreeItems(payload, "modelscope")
		if successFlag == "false" {
			if gotOK || gotItems != nil {
				rt.Fatalf("Success=false must fail closed, got (%v, %v)", gotItems, gotOK)
			}
			rawJSON, mErr := json.Marshal(payload)
			if mErr != nil {
				rt.Fatalf("marshal payload: %v", mErr)
			}
			hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
				return httpResp(r, http.StatusOK, string(rawJSON), map[string]string{"Content-Type": "application/json"}), nil
			})
			if _, revErr := resolveRemoteRevision(context.Background(), hc, ResolvableModelSource{
				Platform: "modelscope", Repository: "org/repo", Ref: "master", Path: targetFile, Kind: "gguf",
			}, nil, nil, ""); revErr == nil {
				rt.Fatalf("resolveRemoteRevision with Success=false must fail")
			}
			return
		}

		if !gotOK {
			rt.Fatalf("extractRawTreeItems returned ok=false on valid ModelScope payload")
		}
		if len(gotItems) != len(wantPaths) {
			rt.Fatalf("extractRawTreeItems len=%d, want %d (items=%+v)", len(gotItems), len(wantPaths), gotItems)
		}
		for i, item := range gotItems {
			if item["Path"] != wantPaths[i] {
				rt.Fatalf("item[%d] Path=%v, want %q", i, item["Path"], wantPaths[i])
			}
		}

		if targetFile != "" {
			gotSHA, shaErr := resolveModelScopeRevision(payload, dataObj, ResolvableModelSource{
				Platform: "modelscope", Repository: "org/repo", Ref: "master", Path: targetFile, Kind: "gguf",
			})
			if shaErr != nil || gotSHA != targetFileRev {
				rt.Fatalf("resolveModelScopeRevision(%q) = (%q, %v), want (%q, nil)", targetFile, gotSHA, shaErr, targetFileRev)
			}
		}
	})
}
