//go:build windows

package design

import "golang.org/x/sys/windows/registry"

func defaultPlatformScrollbarMode() ScrollbarVisibilityMode {
	return ScrollbarModeAlways
}

func probePlatformScrollbarMode() ScrollbarVisibilityMode {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Control Panel\Accessibility`, registry.QUERY_VALUE)
	if err != nil {
		return ScrollbarModeAlways
	}
	defer k.Close()
	val, _, err := k.GetIntegerValue("DynamicScrollbars")
	if err != nil {
		return ScrollbarModeAlways
	}
	return parseWindowsDynamicScrollbars(uint32(val), true)
}
