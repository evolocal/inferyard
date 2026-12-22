//go:build !linux

package desktop

// RegisterURLScheme is a no-op on macOS (handled via Info.plist CFBundleURLTypes)
// and Windows (handled via Inno Setup registry entries).
func RegisterURLScheme() error { return nil }
