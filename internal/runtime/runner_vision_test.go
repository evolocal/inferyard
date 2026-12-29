package runtime

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/adapters"
	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

func TestApplyVisionAttachmentsAndJournalRoundTrip(t *testing.T) {
	_, _, doc, err := bundles.ResolveSpec("zh-vision")
	if err != nil {
		t.Fatalf("ResolveSpec(zh-vision): %v", err)
	}
	byID := casesByID(doc)
	multiCase := byID["vision-multi-03"]
	if multiCase == nil {
		t.Fatal("vision-multi-03 missing from zh-vision bundle")
	}
	prompt := asString(multiCase["prompt"])
	baseBody := M{
		"model":    "qwen-vl-test",
		"messages": []any{M{"role": "user", "content": prompt}},
		"stream":   true,
	}
	outBody, err := applyVisionAttachments(baseBody, multiCase, doc, M{}, prompt)
	if err != nil {
		t.Fatalf("applyVisionAttachments: %v", err)
	}
	msgs := outBody["messages"].([]any)
	userMsg := msgs[0].(M)
	parts, ok := userMsg["content"].([]any)
	if !ok || len(parts) != 4 {
		t.Fatalf("expected 3 image parts + 1 text part, got %#v", userMsg["content"])
	}
	for i := range 3 {
		part := parts[i].(M)
		if part["type"] != "image_url" {
			t.Fatalf("part[%d].type = %v, want image_url", i, part["type"])
		}
		url := asString(asMap(part["image_url"])["url"])
		if !strings.HasPrefix(url, "data:image/png;base64,") || len(url) < 1000 {
			t.Fatalf("part[%d] invalid data URI prefix/length", i)
		}
	}
	textPart := parts[3].(M)
	if textPart["type"] != "text" || textPart["text"] != prompt {
		t.Fatalf("text part mismatch: %#v", textPart)
	}

	ws := t.TempDir()
	runID := "20261229T000001Z-" + strings.Repeat("a", 32)
	j := openMinimalTestJournal(t, ws, runID, adapters.LocalOpenAIAdapterID, []any{multiCase})
	if err := j.PrepareRequest(M{"request_id": "req-v1", "phase": "formal", "ordinal": int64(1), "body": outBody}); err != nil {
		t.Fatalf("PrepareRequest multimodal failed: %v", err)
	}
	msgSHA, err := evidence.MessagesSHA256(outBody["messages"])
	if err != nil {
		t.Fatalf("MessagesSHA256: %v", err)
	}
	ev := M{
		"phase":        "formal",
		"request_id":   "req-v1",
		"event_type":   "request_started",
		"monotonic_ns": int64(1000),
		"data": M{
			"case_id":    "vision-multi-03",
			"plan_index": int64(0),
			"attempt":    int64(1),
			"body": M{
				"model":           "qwen-vl-test",
				"messages_sha256": msgSHA,
				"stream":          true,
				"generation":      M{"max_tokens": int64(1024)},
			},
		},
	}
	if err := j.AppendEvent(ev); err != nil {
		t.Fatalf("AppendEvent multimodal request_started: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	te, err := evidence.LoadTrialEvidence(j.Dir(), evidence.LoadOptions{AllowUnsealed: true})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}
	events, _, err := te.Events()
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if err := evidence.VerifyMessageSnapshotsWithEvents(te, events); err != nil {
		t.Fatalf("VerifyMessageSnapshotsWithEvents: %v", err)
	}
	reqBodiesRaw, err := os.ReadFile(filepath.Join(j.Dir(), "request-bodies.jsonl"))
	if err != nil {
		t.Fatalf("ReadFile request-bodies.jsonl: %v", err)
	}
	for _, rawAtt := range multiCase["attachments"].([]any) {
		asset, raw, err := bundles.LoadBundleAsset(doc, "", asString(rawAtt.(M)["asset_id"]))
		if err != nil {
			t.Fatalf("LoadBundleAsset: %v", err)
		}
		if bytes.Contains(reqBodiesRaw, []byte(base64.StdEncoding.EncodeToString(raw))) {
			t.Fatalf("request-bodies.jsonl must not persist raw PNG base64 for %s", asset.AssetID)
		}
		wantRef := fmt.Sprintf("data:%s;sha256=%s;bytes=%d", asset.MIME, asset.SHA256, len(raw))
		if !bytes.Contains(reqBodiesRaw, []byte(wantRef)) {
			t.Fatalf("request-bodies.jsonl missing sanitized asset digest ref %q", wantRef)
		}
	}
	for i := range 3 {
		url := asString(asMap(parts[i].(M)["image_url"])["url"])
		if !strings.HasPrefix(url, "data:image/png;base64,") {
			t.Fatalf("PrepareRequest must not mutate HTTP body part[%d], got %q", i, url)
		}
	}
}
