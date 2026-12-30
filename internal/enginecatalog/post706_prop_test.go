package enginecatalog

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/embedded"
)

func propCloneEmbeddedDoc(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(embedded.VerifiedEnginesJSON(), &doc); err != nil {
		t.Fatalf("unmarshal embedded verified catalog: %v", err)
	}
	return doc
}

func propMarshalAndParse(doc map[string]any) (*VerifiedCatalog, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

func TestPropCatalogParseFailClosedValidation(t *testing.T) {
	embeddedCat := Embedded()
	allTracks := slices.Clone(requiredTrackIDs)
	allFamilies := slices.Sorted(maps.Keys(embeddedCat.Engines))

	rapid.Check(t, func(rt *rapid.T) {
		doc := propCloneEmbeddedDoc(t)
		mutation := rapid.SampledFrom([]string{
			"valid",
			"bad_schema_version",
			"missing_required_track",
			"family_key_mismatch",
			"duplicate_track",
			"duplicate_build_id",
			"unknown_runtime_ref",
			"duplicate_tier2_id",
		}).Draw(rt, "mutation")

		enginesMap := doc["engines"].(map[string]any)

		switch mutation {
		case "valid":
			cat, err := propMarshalAndParse(doc)
			if err != nil {
				rt.Fatalf("valid catalog failed Parse: %v", err)
			}
			for _, tr := range allTracks {
				if _, _, ok := cat.Track(tr); !ok {
					rt.Fatalf("valid catalog missing indexed track %q", tr)
				}
			}
			return
		case "bad_schema_version":
			badVer := rapid.IntRange(2, 99).Draw(rt, "badVer")
			if rapid.Bool().Draw(rt, "zeroVer") {
				badVer = 0
			}
			doc["schema_version"] = badVer
		case "missing_required_track":
			targetTrack := rapid.SampledFrom(allTracks).Draw(rt, "missingTrack")
			for fk, rawFam := range enginesMap {
				fam := rawFam.(map[string]any)
				rels := fam["releases"].([]any)
				kept := make([]any, 0, len(rels))
				for _, r := range rels {
					rm := r.(map[string]any)
					if rm["track"] != targetTrack {
						kept = append(kept, r)
					}
				}
				if len(kept) == 0 {
					delete(enginesMap, fk)
				} else {
					fam["releases"] = kept
				}
			}
		case "family_key_mismatch":
			fk := rapid.SampledFrom(allFamilies).Draw(rt, "mismatchFam")
			fam := enginesMap[fk].(map[string]any)
			other := rapid.SampledFrom(allFamilies).Draw(rt, "otherFam")
			if other == fk {
				other = fk + "-alt"
			}
			fam["id"] = other
		case "duplicate_track":
			llama := enginesMap["llama-cpp"].(map[string]any)
			rels := llama["releases"].([]any)
			if len(rels) >= 2 {
				rels[1].(map[string]any)["track"] = rels[0].(map[string]any)["track"]
			}
		case "duplicate_build_id":
			llama := enginesMap["llama-cpp"].(map[string]any)
			rels := llama["releases"].([]any)
			b0 := rels[0].(map[string]any)["builds"].([]any)[0].(map[string]any)
			b1 := rels[1].(map[string]any)["builds"].([]any)[0].(map[string]any)
			b1["id"] = b0["id"]
		case "unknown_runtime_ref":
			unknownRef := "missing-rt-" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "unknownRef")
			patched := false
			for _, fk := range allFamilies {
				fam := enginesMap[fk].(map[string]any)
				for _, r := range fam["releases"].([]any) {
					for _, b := range r.(map[string]any)["builds"].([]any) {
						bm := b.(map[string]any)
						if refs, ok := bm["runtime_refs"].([]any); ok && len(refs) > 0 {
							bm["runtime_refs"] = []any{unknownRef}
							patched = true
							break
						}
					}
					if patched {
						break
					}
				}
				if patched {
					break
				}
			}
			if !patched {
				rt.Fatalf("could not locate build with runtime_refs")
			}
		case "duplicate_tier2_id":
			rts := doc["shared_runtimes"].(map[string]any)
			keys := slices.Sorted(maps.Keys(rts))
			if len(keys) >= 2 {
				first := rts[keys[0]].(map[string]any)
				second := rts[keys[1]].(map[string]any)
				second["id"] = first["id"]
			}
		}

		if _, err := propMarshalAndParse(doc); err == nil {
			rt.Fatalf("mutation %q must fail Parse, got nil", mutation)
		}
	})
}

func TestPropCatalogFilterCompatibleCohortAtomicity(t *testing.T) {
	fb := Embedded()
	if got, err := (*VerifiedCatalog)(nil).FilterCompatible(fb, func(string) bool { return true }); err != nil || got != nil {
		t.Fatalf("nil receiver FilterCompatible = (%v, %v)", got, err)
	}
	if got, err := fb.FilterCompatible(nil, func(string) bool { return false }); err != nil || got != fb {
		t.Fatalf("nil fallback FilterCompatible = (%v, %v)", got, err)
	}
	if got, err := fb.FilterCompatible(fb, nil); err != nil || got != fb {
		t.Fatalf("nil predicate FilterCompatible = (%v, %v)", got, err)
	}

	rtNames := slices.Sorted(maps.Keys(fb.SharedRuntimes))
	allTracks := slices.Clone(requiredTrackIDs)

	rapid.Check(t, func(rt *rapid.T) {
		doc := propCloneEmbeddedDoc(t)
		rts := doc["shared_runtimes"].(map[string]any)
		mutatedRTs := map[string]bool{}
		for _, rk := range rtNames {
			if rapid.Bool().Draw(rt, "mutRT_"+rk) {
				mutatedRTs[rk] = true
				rm := rts[rk].(map[string]any)
				hexDigit := rapid.SampledFrom([]string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "a", "b", "c", "d", "e"}).Draw(rt, "hex_"+rk)
				newSHA := strings.Repeat(hexDigit, 64)
				if newSHA == fb.SharedRuntimes[rk].SHA256 {
					newSHA = strings.Repeat("f", 64)
				}
				rm["sha256"] = newSHA
			}
		}

		incompatTracks := map[string]bool{}
		bumpedVersions := map[string]string{}
		trackRTs := map[string]map[string]bool{}
		enginesMap := doc["engines"].(map[string]any)
		for _, fk := range slices.Sorted(maps.Keys(enginesMap)) {
			fam := enginesMap[fk].(map[string]any)
			for _, rawRel := range fam["releases"].([]any) {
				rm := rawRel.(map[string]any)
				tr := rm["track"].(string)
				bumped := fmt.Sprintf("99.%d.%d", rapid.IntRange(1, 50).Draw(rt, "maj_"+tr), rapid.IntRange(0, 99).Draw(rt, "min_"+tr))
				rm["version"] = bumped
				bumpedVersions[tr] = bumped

				if rapid.Bool().Draw(rt, "incompat_"+tr) {
					incompatTracks[tr] = true
					rm["min_inferyard_version"] = "9.9.9"
				} else {
					rm["min_inferyard_version"] = "0.1.0"
				}

				refs := map[string]bool{}
				for _, rawB := range rm["builds"].([]any) {
					if rawRefs, ok := rawB.(map[string]any)["runtime_refs"].([]any); ok {
						for _, rr := range rawRefs {
							refs[rr.(string)] = true
						}
					}
				}
				trackRTs[tr] = refs
			}
		}

		cand, err := propMarshalAndParse(doc)
		if err != nil {
			rt.Fatalf("Parse mutated candidate failed: %v", err)
		}

		wantFallback := maps.Clone(incompatTracks)
		for {
			changed := false
			for rk := range mutatedRTs {
				anyFB := false
				for tr, refs := range trackRTs {
					if refs[rk] && wantFallback[tr] {
						anyFB = true
						break
					}
				}
				if !anyFB {
					continue
				}
				for tr, refs := range trackRTs {
					if refs[rk] && !wantFallback[tr] {
						wantFallback[tr] = true
						changed = true
					}
				}
			}
			if !changed {
				break
			}
		}

		filtered, err := cand.FilterCompatible(fb, func(minVer string) bool { return minVer != "9.9.9" })
		if err != nil {
			rt.Fatalf("FilterCompatible failed: %v", err)
		}

		for _, tr := range allTracks {
			_, gotRel, ok := filtered.Track(tr)
			if !ok {
				rt.Fatalf("filtered catalog missing required track %q", tr)
			}
			_, fbRel, _ := fb.Track(tr)
			if wantFallback[tr] {
				if gotRel.Version != fbRel.Version {
					rt.Fatalf("track %q should fall back to %q (cohort), got %q", tr, fbRel.Version, gotRel.Version)
				}
				for _, b := range gotRel.Builds {
					for _, ref := range b.RuntimeRefs {
						if filtered.SharedRuntimes[ref].SHA256 != fb.SharedRuntimes[ref].SHA256 {
							rt.Fatalf("fallen-back track %q runtime %q not reverted to fallback", tr, ref)
						}
					}
				}
			} else if gotRel.Version != bumpedVersions[tr] {
				rt.Fatalf("compatible isolated track %q should upgrade to %q, got %q", tr, bumpedVersions[tr], gotRel.Version)
			}
		}
		for _, rk := range rtNames {
			if _, ok := filtered.Runtime(rk); !ok {
				rt.Fatalf("filtered catalog missing shared runtime %q (case %s)", rk, strconv.Itoa(len(mutatedRTs)))
			}
		}
	})
}
