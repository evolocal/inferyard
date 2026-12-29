package bundles

import (
	"bytes"
	"strings"
	"testing"

	"inferyard/internal/scoring"
)

func TestZhVisionBundleAssetsAndReferenceAnswers(t *testing.T) {
	name, raw, doc, err := ResolveSpec("zh-vision")
	if err != nil {
		t.Fatalf("ResolveSpec(zh-vision): %v", err)
	}
	if name != "zh-vision" {
		t.Fatalf("name = %q, want zh-vision", name)
	}
	if err := VerifyBundleAssets(doc, ""); err != nil {
		t.Fatalf("VerifyBundleAssets: %v", err)
	}
	assets, _ := asSlice(doc["assets"])
	if len(assets) != 34 {
		t.Fatalf("len(assets) = %d, want 34", len(assets))
	}
	cases, _ := asSlice(doc["cases"])
	if len(cases) != 30 {
		t.Fatalf("len(cases) = %d, want 30", len(cases))
	}

	sctx := scoring.NewContext()
	if _, err := sctx.PrepareBundleBytes(raw); err != nil {
		t.Fatalf("PrepareBundleBytes: %v", err)
	}
	policy, _ := doc["answer_policy"].(map[string]any)
	catCounts := map[string]int{}
	pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

	for _, rawCase := range cases {
		cm := rawCase.(map[string]any)
		cid := cm["case_id"].(string)
		cat := cm["category"].(string)
		ref := cm["reference_answer"].(string)
		catCounts[cat]++

		atts, _ := asSlice(cm["attachments"])
		if len(atts) == 0 {
			t.Fatalf("%s missing attachments", cid)
		}
		for _, rawAtt := range atts {
			aid := rawAtt.(map[string]any)["asset_id"].(string)
			meta, imgBytes, err := LoadBundleAsset(doc, "", aid)
			if err != nil {
				t.Fatalf("%s LoadBundleAsset(%s): %v", cid, aid, err)
			}
			if meta.MIME != "image/png" || !bytes.HasPrefix(imgBytes, pngMagic) {
				t.Fatalf("%s asset %s invalid PNG header or MIME %q", cid, aid, meta.MIME)
			}
		}

		res, err := sctx.Score(cid, ref, policy, scoring.ScorerVersion, "stop")
		if err != nil {
			t.Fatalf("Score(%s): %v", cid, err)
		}
		if res["quality_state"] != "pass" {
			t.Fatalf("Score(%s) reference_answer did not pass: %#v", cid, res)
		}
		if res["category"] != cat {
			t.Fatalf("Score(%s) category = %v, want %s", cid, res["category"], cat)
		}
		wantScorerID := cat + "." + scoring.ScorerVersion
		if res["scorer_id"] != wantScorerID {
			t.Fatalf("Score(%s) scorer_id = %v, want %s", cid, res["scorer_id"], wantScorerID)
		}
	}

	for _, cat := range scoring.VisionCategories {
		if catCounts[cat] != 6 {
			t.Fatalf("category %s count = %d, want 6", cat, catCounts[cat])
		}
	}
}

func TestZhVisionAssetValidationErrors(t *testing.T) {
	_, _, doc, err := ResolveSpec("zh-vision")
	if err != nil {
		t.Fatalf("ResolveSpec: %v", err)
	}
	badDoc := deepCopyMap(doc)
	badCases := badDoc["cases"].([]any)
	badCase := badCases[0].(map[string]any)
	badCase["attachments"] = []any{map[string]any{"asset_id": "nonexistent-asset"}}
	if err := ValidateBundleSemantics(badDoc); err == nil || !strings.Contains(err.Error(), "unknown asset_id") {
		t.Fatalf("expected unknown asset_id error, got %v", err)
	}

	corruptDoc := deepCopyMap(doc)
	corruptAssets := corruptDoc["assets"].([]any)
	corruptAssets[0].(map[string]any)["sha256"] = strings.Repeat("0", 64)
	if err := VerifyBundleAssets(corruptDoc, ""); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
}
