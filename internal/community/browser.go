package community

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func validateBrowserURL(targetURL string) (string, error) {
	trimmed := strings.TrimSpace(targetURL)
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid_browser_url")
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("invalid_browser_url")
	}
	return trimmed, nil
}

func buildBrowserCommands(goos, targetURL string) []*exec.Cmd {
	switch goos {
	case "darwin":
		return []*exec.Cmd{exec.Command("open", targetURL)}
	case "windows":
		psCmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "Start-Process -FilePath $env:INFERYARD_OPEN_URL")
		psCmd.Env = append(os.Environ(), "INFERYARD_OPEN_URL="+targetURL)
		return []*exec.Cmd{
			exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL),
			psCmd,
		}
	default:
		return []*exec.Cmd{exec.Command("xdg-open", targetURL)}
	}
}

// OpenBrowser launches targetURL in the user's default web browser.
func OpenBrowser(targetURL string) error {
	trimmed, err := validateBrowserURL(targetURL)
	if err != nil {
		return err
	}
	var lastErr error
	for _, cmd := range buildBrowserCommands(runtime.GOOS, trimmed) {
		if err := cmd.Start(); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}
