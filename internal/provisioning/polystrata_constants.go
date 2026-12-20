package provisioning

// PolyStrata pinned upstream source and receipt identifiers.
// Kept in its own file so Strata provisioning has zero coupling to PolyStrata metadata.
const (
	PolystrataPinnedTag                = "v0.2.20-poly.5"
	PolystrataPinnedCommit             = "d62dfacbe185dfbb447e79c5fb1091ae189afc64"
	DefaultPolystrataSourceURL         = "https://github.com/simplexai-labs/PolyStrata/archive/d62dfacbe185dfbb447e79c5fb1091ae189afc64.tar.gz"
	DefaultPolystrataSourceBytes int64 = 50443059
	DefaultPolystrataSourceSHA256      = "7618eb62d56daec9b3d4d41155d5e5c1f90f0b3278616e3cc18a38d87c753dbf"
	PolystrataRuntimeReceiptDef        = "polystrata-runtime.v1"
)
