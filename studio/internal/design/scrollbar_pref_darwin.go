//go:build darwin

package design

import (
	"context"
	"os/exec"
	"time"
)

func defaultPlatformScrollbarMode() ScrollbarVisibilityMode {
	return ScrollbarModeWhenScrolling
}

func probePlatformScrollbarMode() ScrollbarVisibilityMode {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "defaults", "read", "-g", "AppleShowScrollBars").Output()
	if err != nil {
		return ScrollbarModeWhenScrolling
	}
	return parseDarwinScrollbarPref(string(out))
}
