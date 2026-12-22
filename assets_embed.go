package inferyard

import _ "embed"

//go:embed studio/VERSION
var StudioVersionRaw string

//go:embed engines/verified.json
var VerifiedEnginesRaw []byte
