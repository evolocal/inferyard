package provisioning

import (
	"cmp"
	"strings"

	"inferyard/internal/enginecatalog"
)

func BuildTier2MirrorManifestForCatalog(cat *enginecatalog.VerifiedCatalog, mirrorBase string) EngineMirrorManifest {
	if cat == nil {
		cat = enginecatalog.Active()
	}
	base := cmp.Or(strings.TrimRight(cat.MirrorBase, "/"), DefaultEngineMirrorBase)
	if t := strings.TrimSpace(mirrorBase); t != "" {
		norm, ok := ValidateEngineMirrorBase(t)
		base = pick(ok, norm, strings.TrimRight(t, "/"))
	}
	tier2 := cat.Tier2Artifacts()
	assets, total := make([]EngineMirrorAsset, 0, len(tier2)), int64(0)
	for _, a := range tier2 {
		r2Key := engineMirrorBlobPfx + "/" + a.SHA256 + "/" + a.Filename
		assets = append(assets, EngineMirrorAsset{
			ID: a.ID, Family: a.Family, ReleaseID: a.ReleaseID, Platform: a.Platform,
			Role: a.Role, Filename: a.Filename, UpstreamURL: a.URL,
			R2Key: r2Key, R2URL: base + "/" + r2Key, SHA256: a.SHA256, Bytes: a.Bytes,
		})
		total += a.Bytes
	}
	return EngineMirrorManifest{EngineMirrorSchemaVersion, EngineMirrorTier2, base, total, assets, []string{}}
}
