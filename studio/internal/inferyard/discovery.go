package inferyard

import "inferyard/internal/platforms"

// Keep Studio's service discovery types on the same definitions as internal/platforms.
type (
	DiscoveredEndpoint = platforms.DiscoveredEndpoint
	DiscoveredService  = platforms.DiscoveredService
	ServiceDiscovery   = platforms.ServiceDiscovery
)
