//go:build !darwin && !windows

package design

import "os"

func defaultPlatformScrollbarMode() ScrollbarVisibilityMode {
	return ScrollbarModeAlways
}

func probePlatformScrollbarMode() ScrollbarVisibilityMode {
	return parseOtherScrollbarEnv(os.Getenv("GTK_OVERLAY_SCROLLING"))
}
