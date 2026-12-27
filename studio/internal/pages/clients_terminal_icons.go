package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

var (
	svgTermMacOS   = brandSVG("term-macos-color.svg")
	svgTermCon     = brandSVG("term-con-color.svg")
	svgTermConBeta = brandSVG("term-con-beta-color.svg")
	svgTermITerm2  = brandSVG("term-iterm2-color.svg")
	svgTermGhostty = brandSVG("term-ghostty-color.svg")
	svgTermWarp    = brandSVG("term-warp-color.svg")
	svgTermKitty   = brandSVG("term-kitty-color.svg")
	svgTermAlacrit = brandSVG("term-alacritty-color.svg")
	svgTermWezTerm = brandSVG("term-wezterm-color.svg")
	svgTermRio     = brandSVG("term-rio-color.svg")
	svgTermGNOME   = brandSVG("term-gnome-color.svg")
	svgTermKonsole = brandSVG("term-konsole-color.svg")
	svgTermXFCE    = brandSVG("term-xfce-color.svg")
	svgTermXTerm   = brandSVG("term-xterm-color.svg")
	svgTermSystem  = brandSVG("term-system-color.svg")
	svgTermWindows = brandSVG("term-windows-color.svg")
	svgTermPwsh    = brandSVG("term-pwsh-color.svg")
	svgTermCmd     = brandSVG("term-cmd-color.svg")
)

func resolveTerminalBrandIcon(terminalID string) *ui.SVG {
	switch clientconnect.NormalizeTerminalID(terminalID) {
	case "terminal":
		return svgTermMacOS.get()
	case "con":
		return svgTermCon.get()
	case "con-beta":
		return svgTermConBeta.get()
	case "iterm2":
		return svgTermITerm2.get()
	case "ghostty":
		return svgTermGhostty.get()
	case "warp":
		return svgTermWarp.get()
	case "kitty":
		return svgTermKitty.get()
	case "alacritty":
		return svgTermAlacrit.get()
	case "wezterm":
		return svgTermWezTerm.get()
	case "rio":
		return svgTermRio.get()
	case "gnome-terminal":
		return svgTermGNOME.get()
	case "konsole":
		return svgTermKonsole.get()
	case "xfce4-terminal":
		return svgTermXFCE.get()
	case "xterm":
		return svgTermXTerm.get()
	case "windows-terminal":
		return svgTermWindows.get()
	case "pwsh":
		return svgTermPwsh.get()
	case "cmd":
		return svgTermCmd.get()
	default:
		return svgTermSystem.get()
	}
}

func defaultClientTerminalID(terms []core.ClientTerminalApp) string {
	for _, app := range terms {
		if app.IsDefault {
			if id := clientconnect.NormalizeTerminalID(app.ID); id != "" {
				return id
			}
		}
	}
	if len(terms) > 0 {
		return clientconnect.NormalizeTerminalID(terms[0].ID)
	}
	return ""
}

func renderTerminalBrandIcon(terminalID string, size float32, tint style.Color) {
	svg := resolveTerminalBrandIcon(terminalID)
	renderBrandIconWithFallback(svg, false, size, remixicon.Monitor, tint)
}
