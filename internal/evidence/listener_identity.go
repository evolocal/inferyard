package evidence

import (
	"fmt"
	"strings"
)

// FormatLocalListenerIdentity formats the listener source and identity recorded in
// local-engine-binding.v1 and re-verified during preflight. system accepts either
// Go runtime.GOOS values ("darwin", "linux", "windows") or platform names ("Darwin", "Linux", "Windows").
func FormatLocalListenerIdentity(system, family, address string, port, ownerPID int, rawListenerID string) (source, identity string) {
	isStrata := family == "polystrata" || family == "strata"
	if strings.EqualFold(system, "darwin") || (!isStrata && family != "llama-cpp" && family != "vllm") {
		return "lsof:TCP:LISTEN:pid", fmt.Sprintf("macos:tcp:%s:%d:pid:%d", address, port, ownerPID)
	}
	return "psutil:TCP:LISTEN:pid", rawListenerID
}
