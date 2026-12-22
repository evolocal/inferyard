//go:build linux

package desktop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// RegisterURLScheme installs a user-level XDG desktop entry pointing to the current executable
// with an absolute quoted path so `inferyard://` links work from any working directory.
func RegisterURLScheme() error {
	exePath, err := os.Executable()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && resolved != "" {
		exePath = resolved
	}
	dataHome := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	if dataHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dataHome = filepath.Join(home, ".local", "share")
	}
	appsDir := filepath.Join(dataHome, "applications")
	if err := os.MkdirAll(appsDir, 0o755); err != nil {
		return err
	}
	escapedExe := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(exePath)
	iconPath := filepath.Join(filepath.Dir(exePath), "icon.png")
	content := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=InferYard Studio
Exec="%s" %%u
Icon=%s
Terminal=false
Categories=Development;Utility;
MimeType=x-scheme-handler/inferyard;
`, escapedExe, iconPath)
	desktopFile := filepath.Join(appsDir, "inferyard-studio.desktop")
	if err := os.WriteFile(desktopFile, []byte(content), 0o644); err != nil {
		return err
	}
	if xdgMime, err := exec.LookPath("xdg-mime"); err == nil {
		_ = exec.Command(xdgMime, "default", "inferyard-studio.desktop", "x-scheme-handler/inferyard").Run()
	}
	return nil
}
