package provisioning

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Bug ID: INF-696-provisioning-02
// Property: model_publish_failure_rolls_back_created_files_and_dirs_only
func TestPropModelPublishFailureRollsBackCreatedFilesAndDirsOnly(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := []byte("payload-" + r.URL.Path)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}))
	defer srv.Close()
	client := newMockClientForServer(t, srv)

	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		outDir := filepath.Join(baseTmp, "pub_"+strconv.Itoa(seq))
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			rt.Fatalf("mkdir outDir: %v", err)
		}

		// Populate pre-existing unrelated files and directories in outDir.
		preFile := filepath.Join(outDir, "keep_root.txt")
		preDir := filepath.Join(outDir, "keep_dir")
		preNested := filepath.Join(preDir, "keep_inner.txt")
		if err := os.MkdirAll(preDir, 0o755); err != nil {
			rt.Fatalf("mkdir preDir: %v", err)
		}
		if err := os.WriteFile(preFile, []byte("pre-root"), 0o600); err != nil {
			rt.Fatalf("write preFile: %v", err)
		}
		if err := os.WriteFile(preNested, []byte("pre-inner"), 0o600); err != nil {
			rt.Fatalf("write preNested: %v", err)
		}

		// Generate nested relative directory path of depth 1..4 for published item(s).
		depth := rapid.IntRange(1, 4).Draw(rt, "depth")
		segs := make([]string, depth)
		for i := 0; i < depth; i++ {
			segs[i] = "d" + strconv.Itoa(i) + "_" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "seg_"+strconv.Itoa(i))
		}
		useExistingPrefix := rapid.Bool().Draw(rt, "useExistingPrefix")
		var createdRelDirs []string
		var item0Rel string
		if useExistingPrefix {
			cur := "keep_dir"
			for _, s := range segs {
				cur = cur + "/" + s
				createdRelDirs = append(createdRelDirs, cur)
			}
			item0Rel = cur + "/first.safetensors"
		} else {
			cur := ""
			for _, s := range segs {
				if cur == "" {
					cur = s
				} else {
					cur = cur + "/" + s
				}
				createdRelDirs = append(createdRelDirs, cur)
			}
			item0Rel = cur + "/first.safetensors"
		}

		failKind := rapid.SampledFrom([]string{"file_collision", "symlink_collision", "source_json_collision"}).Draw(rt, "failKind")
		resume := rapid.Bool().Draw(rt, "resume")

		items := []stagedBundleItem{
			{relPath: item0Rel, url: "https://huggingface.co/first_" + strconv.Itoa(seq), partName: "part_0.part"},
		}
		allowedParts := map[string]bool{
			"part_0.part":      true,
			"source.json.part": true,
		}
		var extraCreated []string
		var extraPreexisting string

		switch failKind {
		case "file_collision":
			// Item 1 publishes a regular file "blocker"; item 2 attempts ensureSafeSubdirs("blocker/sub").
			items = append(items,
				stagedBundleItem{relPath: "blocker", url: "https://huggingface.co/blocker", partName: "part_1.part"},
				stagedBundleItem{relPath: "blocker/sub/second.safetensors", url: "https://huggingface.co/second", partName: "part_2.part"},
			)
			allowedParts["part_1.part"] = true
			allowedParts["part_2.part"] = true
			extraCreated = append(extraCreated, "blocker")
		case "symlink_collision":
			if runtime.GOOS == "windows" {
				// Fallback to file collision on Windows hosts without symlink privilege.
				items = append(items,
					stagedBundleItem{relPath: "blocker", url: "https://huggingface.co/blocker", partName: "part_1.part"},
					stagedBundleItem{relPath: "blocker/sub/second.safetensors", url: "https://huggingface.co/second", partName: "part_2.part"},
				)
				allowedParts["part_1.part"] = true
				allowedParts["part_2.part"] = true
				extraCreated = append(extraCreated, "blocker")
			} else {
				target := filepath.Join(baseTmp, "ext_target_"+strconv.Itoa(seq))
				_ = os.MkdirAll(target, 0o755)
				symDir := filepath.Join(outDir, "sym_dir")
				if err := os.Symlink(target, symDir); err != nil {
					rt.Fatalf("symlink: %v", err)
				}
				extraPreexisting = symDir
				items = append(items,
					stagedBundleItem{relPath: "sym_dir/sub/second.safetensors", url: "https://huggingface.co/second", partName: "part_1.part"},
				)
				allowedParts["part_1.part"] = true
			}
		case "source_json_collision":
			// Pre-create source.json as a non-empty directory so final rename fails AFTER publishing item0.
			sjDir := filepath.Join(outDir, "source.json")
			if err := os.MkdirAll(filepath.Join(sjDir, "hold"), 0o755); err != nil {
				rt.Fatalf("mkdir source.json blocker: %v", err)
			}
			extraPreexisting = sjDir
		}

		_, _, _, err := finalizeBundleDownloadWithCompanions(
			context.Background(), client, outDir, items, allowedParts,
			ModelAcquireOptions{Resume: resume}, "", nil, NewProgressEmitter(nil, nil),
			map[string]any{"kind": "directory"}, false, nil, "",
		)
		if err == nil {
			rt.Fatalf("failKind=%s: expected publish failure, got nil", failKind)
		}

		// 1. Every file published and every newly created subdirectory must be rolled back.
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

		// 2. Every pre-existing file and directory must remain completely untouched.
		if raw, rErr := os.ReadFile(preFile); rErr != nil || string(raw) != "pre-root" {
			rt.Fatalf("pre-existing root file damaged: err=%v raw=%q", rErr, string(raw))
		}
		if raw, rErr := os.ReadFile(preNested); rErr != nil || string(raw) != "pre-inner" {
			rt.Fatalf("pre-existing nested file damaged: err=%v raw=%q", rErr, string(raw))
		}
		if extraPreexisting != "" {
			if _, lErr := os.Lstat(extraPreexisting); lErr != nil {
				rt.Fatalf("pre-existing %q was removed by rollback: %v", extraPreexisting, lErr)
			}
		}

		// 3. Direct ensureSafeSubdirs check: returns only newly created segments and fails on non-dir collision.
		probeOut := filepath.Join(baseTmp, "sub_"+strconv.Itoa(seq))
		_ = os.MkdirAll(filepath.Join(probeOut, "pre"), 0o755)
		_ = os.WriteFile(filepath.Join(probeOut, "pre", "file_blocker"), []byte("x"), 0o600)
		created1, err1 := ensureSafeSubdirs(probeOut, "pre/a/b")
		if err1 != nil {
			rt.Fatalf("ensureSafeSubdirs(pre/a/b) failed: %v", err1)
		}
		if len(created1) != 2 || created1[0] != "pre/a" || created1[1] != "pre/a/b" {
			rt.Fatalf("ensureSafeSubdirs returned created=%v, want [pre/a pre/a/b]", created1)
		}
		created2, err2 := ensureSafeSubdirs(probeOut, path.Join("pre", "file_blocker", "leaf"))
		var pe *PreparationError
		if !errors.As(err2, &pe) || pe.Reason != "output_exists" || len(created2) != 0 {
			rt.Fatalf("ensureSafeSubdirs on file blocker got created=%v err=%v, want [] output_exists", created2, err2)
		}
	})
}

// Bug ID: INF-CORE-07ef6ad5-01
// Property: rename_path_with_retry_state_machine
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
		seqLen := rapid.IntRange(1, len(renameRetryDelays)+5).Draw(rt, "seqLen")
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

		// Compute reference model outcome step-by-step.
		maxAttempts := len(renameRetryDelays) + 1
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
			if attempt >= len(renameRetryDelays) {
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

// Bug ID: INF-CORE-761abad8-01
// Property: modelscope_tree_items_accept_older_file_revisions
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
			// Ensure older/distinct per-file revisions are exercised alongside matching revisions.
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

		payload := map[string]any{
			"Code": 200,
			"Data": map[string]any{
				"Revision": pinnedRev,
				"Files":    files,
			},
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
			if _, shaErr := extractModelScopeSHA(payload, targetFile, false); shaErr == nil {
				rt.Fatalf("extractModelScopeSHA with Success=false must fail")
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

		// Verify extractModelScopeSHA accepts matching file with older/distinct Revision.
		if targetFile != "" {
			gotSHA, shaErr := extractModelScopeSHA(payload, targetFile, false)
			if shaErr != nil || gotSHA != targetFileRev {
				rt.Fatalf("extractModelScopeSHA(%q) = (%q, %v), want (%q, nil)", targetFile, gotSHA, shaErr, targetFileRev)
			}
		}
	})
}
