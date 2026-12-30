package evidence

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"pgregory.net/rapid"
)

func propHex64(rt *rapid.T, label string) string {
	return rapid.StringMatching(`[0-9a-f]{64}`).Draw(rt, label)
}

func gzipBytesForProp(rt *rapid.T, data []byte) []byte {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		rt.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		rt.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func writeJSONDocProp(rt *rapid.T, path string, doc any) {
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		rt.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		rt.Fatalf("write %s: %v", path, err)
	}
}

func assertPreflightCodeProp(rt *rapid.T, err error, want string) {
	pe, ok := errors.AsType[*PreflightError](err)
	if !ok || pe.Code != want {
		rt.Fatalf("got err=%T(%v), want PreflightError(%q)", err, err, want)
	}
}

func TestPropB845_25_AtomicNoOverwriteRace(t *testing.T) {
	baseDir := t.TempDir()
	var round atomic.Int64
	rapid.Check(t, func(rt *rapid.T) {
		r := round.Add(1)
		dir := filepath.Join(baseDir, fmt.Sprintf("r-%d", r))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		contenders := rapid.IntRange(6, 12).Draw(rt, "contenders")
		payloads := make([][]byte, contenders)
		for i := range contenders {
			body := rapid.SliceOfN(rapid.Byte(), 4, 48).Draw(rt, fmt.Sprintf("payload_%d", i))
			payloads[i] = append([]byte(fmt.Sprintf("w%02d:", i)), body...)
		}
		extra := rapid.SliceOfN(rapid.Byte(), 1, 32).Draw(rt, "extra")
		target := filepath.Join(dir, fmt.Sprintf("immutable-%d.bin", r))

		start := make(chan struct{})
		var successes, winner atomic.Int32
		winner.Store(-1)
		errCh := make(chan error, contenders)
		var wg sync.WaitGroup
		for i := range contenders {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				err := atomicBytesWithOptions(target, payloads[id], false, false)
				if err == nil {
					successes.Add(1)
					winner.Store(int32(id))
				} else if !IsEvidenceCode(err, "atomic_write_failed") {
					errCh <- fmt.Errorf("contender %d unexpected err: %v", id, err)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			rt.Fatal(err)
		}
		if got := successes.Load(); got != 1 {
			rt.Fatalf("expected 1 winner among %d contenders, got %d", contenders, got)
		}
		winID := int(winner.Load())
		if gotBytes, err := os.ReadFile(target); err != nil || !bytes.Equal(gotBytes, payloads[winID]) {
			rt.Fatalf("target bytes mismatch winner %d: err=%v", winID, err)
		}
		if err := atomicBytesWithOptions(target, extra, false, false); !IsEvidenceCode(err, "atomic_write_failed") {
			rt.Fatalf("overwrite=false on existing file = %v, want atomic_write_failed", err)
		}
		if after, err := os.ReadFile(target); err != nil || !bytes.Equal(after, payloads[winID]) {
			rt.Fatalf("existing file changed after rejected write: err=%v", err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			rt.Fatalf("readdir: %v", err)
		}
		for _, ent := range entries {
			if strings.HasSuffix(ent.Name(), ".tmp") {
				rt.Fatalf("leaked temp file: %s", ent.Name())
			}
		}
	})
}

func TestPropB845_26_ManifestAndPresentationSeal(t *testing.T) {
	baseKeys := slices.Sorted(maps.Keys(BaseFiles))
	var jsonlBases []string
	for _, name := range baseKeys {
		if strings.HasSuffix(name, ".jsonl") {
			jsonlBases = append(jsonlBases, name)
		}
	}
	root := t.TempDir()
	var iter atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		n := iter.Add(1)
		runID := rapid.StringMatching(`run-[a-z0-9]{4,12}`).Draw(rt, "run_id")

		emptyDir := filepath.Join(root, fmt.Sprintf("empty-%d", n))
		_ = os.MkdirAll(emptyDir, 0o700)
		writeJSONDocProp(rt, filepath.Join(emptyDir, "manifest.json"), map[string]any{
			"schema_version": 3, "evidence_layout_version": 2, "run_id": runID, "sealed": true, "files": map[string]any{},
		})
		if _, err := VerifyManifest(emptyDir); !IsEvidenceCode(err, "invalid_manifest") {
			rt.Fatalf("VerifyManifest(empty files) = %v, want invalid_manifest", err)
		}

		omittedIdx := rapid.IntRange(0, len(baseKeys)-1).Draw(rt, "omitted_idx")
		partialDir := filepath.Join(root, fmt.Sprintf("partial-%d", n))
		_ = os.MkdirAll(partialDir, 0o700)
		partialFiles := map[string]any{}
		for i, name := range baseKeys {
			if i == omittedIdx || (i != 0 && rapid.Bool().Draw(rt, fmt.Sprintf("drop_%d", i))) {
				continue
			}
			data := []byte(fmt.Sprintf(`{"file":%q}`+"\n", name))
			_ = os.WriteFile(filepath.Join(partialDir, name), data, 0o600)
			partialFiles[name] = map[string]any{"sha256": SHA256Bytes(data), "bytes": int64(len(data)), "derived": false}
		}
		if len(partialFiles) == 0 {
			keep := baseKeys[(omittedIdx+1)%len(baseKeys)]
			data := []byte(`{"ok":1}` + "\n")
			_ = os.WriteFile(filepath.Join(partialDir, keep), data, 0o600)
			partialFiles[keep] = map[string]any{"sha256": SHA256Bytes(data), "bytes": int64(len(data)), "derived": false}
		}
		writeJSONDocProp(rt, filepath.Join(partialDir, "manifest.json"), map[string]any{
			"schema_version": 3, "evidence_layout_version": 2, "run_id": runID, "sealed": true, "files": partialFiles,
		})
		if _, err := VerifyManifest(partialDir); !IsEvidenceCode(err, "incomplete_layout_manifest") {
			rt.Fatalf("VerifyManifest(omitting %s) = %v, want incomplete_layout_manifest", baseKeys[omittedIdx], err)
		}

		mixedTarget := rapid.SampledFrom(jsonlBases).Draw(rt, "mixed_jsonl")
		fullDir := filepath.Join(root, fmt.Sprintf("full-%d", n))
		_ = os.MkdirAll(fullDir, 0o700)
		fullFiles := map[string]any{}
		for _, name := range baseKeys {
			raw := []byte(fmt.Sprintf(`{"k":%q}`+"\n", name))
			diskName, diskBytes := name, raw
			if name == mixedTarget {
				diskName, diskBytes = name+".gz", gzipBytesForProp(rt, raw)
			}
			_ = os.WriteFile(filepath.Join(fullDir, diskName), diskBytes, 0o600)
			fullFiles[diskName] = map[string]any{"sha256": SHA256Bytes(diskBytes), "bytes": int64(len(diskBytes)), "derived": false}
		}
		writeJSONDocProp(rt, filepath.Join(fullDir, "manifest.json"), map[string]any{
			"schema_version": 3, "evidence_layout_version": 2, "run_id": runID, "sealed": true, "files": fullFiles,
		})
		if lims, err := VerifyManifest(fullDir); err != nil || len(lims) != 0 {
			rt.Fatalf("VerifyManifest(valid full) = (%v, %v), want nil", lims, err)
		}
		_ = os.WriteFile(filepath.Join(fullDir, mixedTarget), []byte("ROGUE\n"), 0o600)
		if _, err := VerifyManifest(fullDir); !IsEvidenceCode(err, "mixed_evidence_layout") {
			rt.Fatalf("VerifyManifest(mixed %s + .gz) = %v, want mixed_evidence_layout", mixedTarget, err)
		}

		k := rapid.IntRange(2, 6).Draw(rt, "seal_files")
		sealDir := filepath.Join(root, fmt.Sprintf("seal-%d", n))
		_ = os.MkdirAll(sealDir, 0o700)
		names := make([]string, k)
		sealMap := make(map[string]any, k)
		for i := range k {
			names[i] = fmt.Sprintf("art-%d.html", i)
			content := rapid.SliceOfN(rapid.Byte(), 1, 64).Draw(rt, fmt.Sprintf("seal_bytes_%d", i))
			_ = os.WriteFile(filepath.Join(sealDir, names[i]), content, 0o600)
			sealMap[names[i]] = SHA256Bytes(content)
		}
		writeJSONDocProp(rt, filepath.Join(sealDir, presentationSealFile), map[string]any{
			"definition": presentationSealDef, "files": sealMap,
		})
		if err := CheckPresentationSeal(sealDir, rapid.Permutation(names).Draw(rt, "perm")); err != nil {
			rt.Fatalf("CheckPresentationSeal(intact) = %v", err)
		}
		tamperIdx := rapid.IntRange(0, k-1).Draw(rt, "tamper_idx")
		tamperPath := filepath.Join(sealDir, names[tamperIdx])
		origTamper, _ := os.ReadFile(tamperPath)
		_ = os.WriteFile(tamperPath, append(origTamper, '!'), 0o600)
		if err := CheckPresentationSeal(sealDir, names); !IsEvidenceCode(err, "presentation_bytes_changed") {
			rt.Fatalf("CheckPresentationSeal(tampered) = %v, want presentation_bytes_changed", err)
		}
		intactName := names[(tamperIdx+1)%k]
		dupNames := make([]string, 0, k)
		subset := make([]string, 0, k-1)
		for i, nm := range names {
			if i == tamperIdx {
				dupNames = append(dupNames, intactName)
			} else {
				dupNames = append(dupNames, nm)
				subset = append(subset, nm)
			}
		}
		if err := CheckPresentationSeal(sealDir, dupNames); !IsEvidenceCode(err, "presentation_seal_invalid") {
			rt.Fatalf("CheckPresentationSeal(dup) = %v, want presentation_seal_invalid", err)
		}
		if err := CheckPresentationSeal(sealDir, subset); !IsEvidenceCode(err, "presentation_seal_invalid") {
			rt.Fatalf("CheckPresentationSeal(subset) = %v, want presentation_seal_invalid", err)
		}
	})
}

func TestPropB845_27_TrialReadsCorruptJSONL(t *testing.T) {
	root := t.TempDir()
	var iter atomic.Int64
	logChoices := []string{"events.jsonl", "memory.jsonl", "environment.jsonl", "schedule.jsonl"}
	corruptChoices := []string{"{BROKEN_JSON", "[1,2", "not-json-line", `{"unterminated":`}

	rapid.Check(t, func(rt *rapid.T) {
		n := iter.Add(1)
		runID := fmt.Sprintf("prop-jsonl-%d", n)
		logName := rapid.SampledFrom(logChoices).Draw(rt, "log_name")
		validCount := rapid.IntRange(0, 3).Draw(rt, "valid_lines")
		corruptLine := rapid.SampledFrom(corruptChoices).Draw(rt, "corrupt_line")

		j, err := OpenTrialJournal(minimalJournalOpts(root, runID))
		if err != nil {
			rt.Fatalf("OpenTrialJournal: %v", err)
		}
		runDir := j.Dir()
		_ = j.Close()
		_ = os.Remove(filepath.Join(runDir, logName))
		_ = os.Remove(filepath.Join(runDir, "request-bodies.jsonl"))

		evMiss, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
		if err != nil {
			rt.Fatalf("LoadTrialEvidence(missing): %v", err)
		}
		if recs, tails, err := evMiss.JSONL(logName); err != nil || len(recs) != 0 || len(tails) != 0 {
			rt.Fatalf("JSONL(missing %s) = (%d, %v, %v)", logName, len(recs), tails, err)
		}
		if ids, err := evMiss.PreparedRequestIDs(); err != nil || len(ids) != 0 || evMiss.CheckInputErrors() != nil {
			rt.Fatalf("missing request-bodies check failed: ids=%v err=%v", ids, err)
		}

		var sb strings.Builder
		for i := range validCount {
			fmt.Fprintf(&sb, "{\"idx\":%d}\n", i)
		}
		sb.WriteString(corruptLine + "\n")
		_ = os.WriteFile(filepath.Join(runDir, logName), []byte(sb.String()), 0o600)
		evBadLog, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
		if err != nil {
			rt.Fatalf("LoadTrialEvidence(corrupt log): %v", err)
		}
		if recs, tails, err := evBadLog.JSONL(logName); !IsEvidenceCode(err, "corrupt_jsonl_evidence") || recs != nil || tails != nil {
			rt.Fatalf("JSONL(corrupt %s) = (%v, %v, %v), want corrupt_jsonl_evidence", logName, recs, tails, err)
		}

		_ = os.WriteFile(filepath.Join(runDir, "request-bodies.jsonl"), []byte(corruptLine+"\n"), 0o600)
		evBadPrep, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
		if err != nil {
			rt.Fatalf("LoadTrialEvidence(corrupt prep): %v", err)
		}
		if _, err := evBadPrep.PreparedRequestIDs(); !IsEvidenceCode(err, "invalid_prepared_request") {
			rt.Fatalf("PreparedRequestIDs(corrupt) = %v, want invalid_prepared_request", err)
		}
		if err := evBadPrep.CheckInputErrors(); !IsEvidenceCode(err, "invalid_prepared_request") {
			rt.Fatalf("CheckInputErrors(corrupt prep) = %v, want invalid_prepared_request", err)
		}
	})
}

func TestPropB845_28_ValidateLabBudget(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctxSize := rapid.Int64Range(1, 1<<30).Draw(rt, "ctx_size")
		inTok := rapid.Int64Range(0, ctxSize).Draw(rt, "in_tok")
		maxTok := rapid.Int64Range(0, ctxSize-inTok).Draw(rt, "max_tok")
		tmplSHA := propHex64(rt, "tmpl_sha")
		promptSHA := propHex64(rt, "prompt_sha")

		makeVal := func(inV, ctxV any) map[string]any {
			return map[string]any{
				"input_tokens": inV, "context_size": ctxV,
				"template_sha256": tmplSHA, "template_prompt_sha256": promptSHA,
			}
		}
		makeCfg := func(cfgCtx, cfgMax any) map[string]any {
			return map[string]any{
				"conditions": map[string]any{"context_size": cfgCtx},
				"generation": map[string]any{"max_tokens": cfgMax},
				"model":      map[string]any{"template_sha256": tmplSHA},
			}
		}

		if err := ValidateLabBudget(makeVal(inTok, ctxSize), makeCfg(ctxSize, maxTok)); err != nil {
			rt.Fatalf("valid budget failed: %v", err)
		}
		excess := (ctxSize - inTok) + rapid.Int64Range(1, 10000).Draw(rt, "excess")
		assertPreflightCodeProp(rt, ValidateLabBudget(makeVal(inTok, ctxSize), makeCfg(ctxSize, excess)), "context_budget_exceeded")
		if inTok >= 1 {
			overflowMax := math.MaxInt64 - rapid.Int64Range(0, inTok-1).Draw(rt, "overflow_delta")
			assertPreflightCodeProp(rt, ValidateLabBudget(makeVal(inTok, ctxSize), makeCfg(ctxSize, overflowMax)), "context_budget_exceeded")
		}
		badVals := []any{
			math.NaN(), math.Inf(1), math.Inf(-1),
			-rapid.Int64Range(1, 10000).Draw(rt, "neg_i64"),
			-float64(rapid.IntRange(1, 1000).Draw(rt, "neg_f64")),
			float64(rapid.IntRange(0, 1000).Draw(rt, "frac_base")) + 0.5,
			float64(uint64(1) << 63), "64", nil,
		}
		badMax := rapid.SampledFrom(badVals).Draw(rt, "bad_max")
		assertPreflightCodeProp(rt, ValidateLabBudget(makeVal(inTok, ctxSize), makeCfg(ctxSize, badMax)), "context_budget_invalid")
		badCtx := rapid.SampledFrom(badVals).Draw(rt, "bad_ctx")
		assertPreflightCodeProp(rt, ValidateLabBudget(makeVal(inTok, ctxSize), makeCfg(badCtx, maxTok)), "lab_token_budget_binding_mismatch")
	})
}

func TestPropB851_02_UniformReasoningEffort(t *testing.T) {
	qwenVariants := []string{"qwen4-35b-a3b", "Qwen4-35B-A3B", "QWEN4-35B-A3B", "qWeN4-35b-a3B"}
	rapid.Check(t, func(rt *rapid.T) {
		injectTarget := rapid.IntRange(0, 3).Draw(rt, "inject_target")
		variant := rapid.SampledFrom(qwenVariants).Draw(rt, "variant")
		prefix := rapid.StringMatching(`[A-Za-z0-9_-]{1,10}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[A-Za-z0-9_-]{1,10}`).Draw(rt, "suffix")

		served, display, localPath := prefix+"-served", prefix+"-display", "/models/"+suffix+".gguf"
		switch injectTarget {
		case 0:
			served = prefix + "-" + variant + "-" + suffix
		case 1:
			display = prefix + "-" + variant + "-" + suffix
		case 2:
			localPath = "/models/" + prefix + "/" + variant + "-" + suffix + ".gguf"
		}
		mode := rapid.SampledFrom([]string{"on", "off"}).Draw(rt, "reasoning_mode")
		cfg := map[string]any{
			"engine":     map[string]any{"adapter": LocalAdapter, "family": "splash", "served_model": served},
			"model":      map[string]any{"display_name": display, "local_path": localPath},
			"generation": map[string]any{"temperature": 0.0, "max_tokens": rapid.Int64Range(1, 8192).Draw(rt, "max_tokens"), "reasoning_mode": mode},
		}
		body, err := RequestBodyForAdapter(cfg, rapid.StringMatching(`[A-Za-z0-9 ]{1,32}`).Draw(rt, "prompt"), rapid.Bool().Draw(rt, "stream"))
		if err != nil {
			rt.Fatalf("RequestBodyForAdapter: %v", err)
		}
		want := "none"
		if mode == "on" {
			want = "medium"
		}
		if body["reasoning_effort"] != want {
			rt.Fatalf("reasoning_effort = %v, want %q (served=%q display=%q path=%q)", body["reasoning_effort"], want, served, display, localPath)
		}
	})
}

func TestPropG30_LedgerImagePayloadSanitizer(t *testing.T) {
	root := t.TempDir()
	var iter atomic.Int64
	subtypes := []string{"png", "jpeg", "webp"}

	rapid.Check(t, func(rt *rapid.T) {
		n := iter.Add(1)
		runID := fmt.Sprintf("prop-img-%d", n)
		imgBytes := rapid.SliceOfN(rapid.Byte(), 16, 256).Draw(rt, "img_bytes")
		subtype := rapid.SampledFrom(subtypes).Draw(rt, "subtype")
		textPrompt := rapid.StringMatching(`[A-Za-z0-9 ]{1,32}`).Draw(rt, "prompt")
		extURL := "https://example.com/" + rapid.StringMatching(`[a-z0-9]{4,12}`).Draw(rt, "ext_slug") + ".png"
		detail := rapid.SampledFrom([]string{"", "low", "high"}).Draw(rt, "detail")

		b64 := base64.StdEncoding.EncodeToString(imgBytes)
		rawDataURI := "data:image/" + subtype + ";base64," + b64
		wantSanitized := fmt.Sprintf("data:image/%s;sha256=%s;bytes=%d", subtype, SHA256Bytes(imgBytes), len(imgBytes))

		dataImgObj := map[string]any{"url": rawDataURI}
		if detail != "" {
			dataImgObj["detail"] = detail
		}
		body := map[string]any{
			"model":      "vision-model",
			"stream":     false,
			"generation": map[string]any{"max_tokens": int64(16), "temperature": 0.0},
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": textPrompt},
						map[string]any{"type": "image_url", "image_url": dataImgObj},
						map[string]any{"type": "image_url", "image_url": map[string]any{"url": extURL}},
					},
				},
			},
		}

		j, err := OpenTrialJournal(minimalJournalOpts(root, runID))
		if err != nil {
			rt.Fatalf("OpenTrialJournal: %v", err)
		}
		runDir, reqID := j.Dir(), runID+":formal:1"
		if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": int64(1), "body": body}); err != nil {
			_ = j.Close()
			rt.Fatalf("PrepareRequest: %v", err)
		}
		if err := j.AppendEvent(map[string]any{
			"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1000),
			"data": map[string]any{"case_id": "case-0", "plan_index": 0, "attempt": 1, "body": body},
		}); err != nil {
			_ = j.Close()
			rt.Fatalf("AppendEvent: %v", err)
		}
		if err := j.Close(); err != nil {
			rt.Fatalf("Close: %v", err)
		}

		if dataImgObj["url"] != rawDataURI {
			rt.Fatalf("PrepareRequest mutated caller image_url map")
		}
		rawDisk, err := os.ReadFile(filepath.Join(runDir, "request-bodies.jsonl"))
		if err != nil || strings.Contains(string(rawDisk), b64) {
			rt.Fatalf("raw base64 leaked or unreadable: err=%v", err)
		}
		rows, trunc, err := ReadJSONL(filepath.Join(runDir, "request-bodies.jsonl"), false)
		if err != nil || trunc || len(rows) != 1 {
			rt.Fatalf("ReadJSONL = (len=%d, trunc=%v, err=%v)", len(rows), trunc, err)
		}
		persistedMsgs, _ := asSlice(mapAt(rows[0], "body")["messages"])
		persistedParts, _ := asSlice(persistedMsgs[0].(map[string]any)["content"])
		if strAt(persistedParts[0].(map[string]any), "text") != textPrompt ||
			strAt(mapAt(persistedParts[1].(map[string]any), "image_url"), "url") != wantSanitized ||
			strAt(mapAt(persistedParts[2].(map[string]any), "image_url"), "url") != extURL {
			rt.Fatalf("sanitized message parts mismatch: %+v", persistedParts)
		}

		ev, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
		if err != nil {
			rt.Fatalf("LoadTrialEvidence: %v", err)
		}
		events, _, err := ev.Events()
		if err != nil {
			rt.Fatalf("Events: %v", err)
		}
		if err := VerifyMessageSnapshotsWithEvents(ev, events); err != nil {
			rt.Fatalf("VerifyMessageSnapshotsWithEvents: %v", err)
		}
	})
}
