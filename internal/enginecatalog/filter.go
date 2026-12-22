package enginecatalog

import "reflect"

// FilterCompatible returns a copy of c where any release failing isCompatible falls back
// to the corresponding track in fallback. Tracks sharing a differing shared_runtime with
// any fallen-back track are held back together so no live release mixes mismatched runtimes.
func (c *VerifiedCatalog) FilterCompatible(fallback *VerifiedCatalog, isCompatible func(minVer string) bool) (*VerifiedCatalog, error) {
	if c == nil || fallback == nil || isCompatible == nil {
		return c, nil
	}
	fellBack := make(map[string]bool)
	trackRefs := make(map[string]map[string]bool)
	for _, fam := range c.Engines {
		for _, rel := range fam.Releases {
			if !isCompatible(rel.MinInferYardVersion) {
				fellBack[rel.Track] = true
			}
			refs := make(map[string]bool)
			for _, b := range rel.Builds {
				for _, ref := range b.RuntimeRefs {
					refs[ref] = true
				}
			}
			trackRefs[rel.Track] = refs
		}
	}

	differingRTs := make(map[string]bool)
	for ref, rt := range c.SharedRuntimes {
		if fbRT, ok := fallback.SharedRuntimes[ref]; !ok || !reflect.DeepEqual(rt, fbRT) {
			differingRTs[ref] = true
		}
	}

	for {
		changed := false
		for ref := range differingRTs {
			anyFallBack := false
			for track, refs := range trackRefs {
				if refs[ref] && fellBack[track] {
					anyFallBack = true
					break
				}
			}
			if !anyFallBack {
				continue
			}
			for track, refs := range trackRefs {
				if refs[ref] && !fellBack[track] {
					fellBack[track] = true
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}

	filtered := &VerifiedCatalog{
		SchemaVersion:  c.SchemaVersion,
		GeneratedAt:    c.GeneratedAt,
		MirrorBase:     c.MirrorBase,
		SharedRuntimes: make(map[string]Artifact, len(c.SharedRuntimes)+len(fallback.SharedRuntimes)),
		Engines:        make(map[string]EngineFamily, len(c.Engines)),
	}
	for k, rt := range fallback.SharedRuntimes {
		filtered.SharedRuntimes[k] = rt
	}
	for k, rt := range c.SharedRuntimes {
		filtered.SharedRuntimes[k] = rt
	}
	for fk, fam := range c.Engines {
		outRels := make([]EngineRelease, 0, len(fam.Releases))
		for _, rel := range fam.Releases {
			if !fellBack[rel.Track] {
				outRels = append(outRels, rel)
				continue
			}
			if _, fbRel, ok := fallback.Track(rel.Track); ok {
				outRels = append(outRels, fbRel)
				for _, b := range fbRel.Builds {
					for _, ref := range b.RuntimeRefs {
						if fbRT, hasRT := fallback.SharedRuntimes[ref]; hasRT {
							filtered.SharedRuntimes[ref] = fbRT
						}
					}
				}
			}
		}
		famCopy := fam
		famCopy.Releases = outRels
		filtered.Engines[fk] = famCopy
	}
	if err := filtered.buildIndex(); err != nil {
		return nil, err
	}
	return filtered, nil
}
