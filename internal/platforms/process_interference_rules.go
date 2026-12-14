package platforms

import (
	"path/filepath"
	"strings"
)

var (
	interferenceSelfNames = map[string]bool{
		"inferyard":        true,
		"inferyardd":       true,
		"inferyard-studio": true,
		"inferyard studio": true,
	}

	interferenceCoreOSNames = map[string]bool{
		// macOS
		"kernel_task": true, "launchd": true, "windowserver": true,
		"finder": true, "dock": true, "loginwindow": true,
		"systemuiserver": true, "controlcenter": true, "notificationcenter": true,
		"coreaudiod": true, "bluetoothd": true, "airportd": true,
		"opendirectoryd": true, "configd": true, "fseventsd": true,
		"distnoted": true, "cfprefsd": true, "usbd": true, "hidd": true,
		"powerd": true, "logd": true, "syslogd": true, "notifyd": true,
		"trustd": true, "securityd": true, "runningboardd": true,
		"dasd": true, "nsurlsessiond": true, "watchdogd": true,
		// Windows
		"system": true, "system idle process": true, "registry": true,
		"memcompression": true, "memory compression": true,
		"csrss": true, "smss": true, "wininit": true, "winlogon": true,
		"services": true, "lsass": true, "svchost": true, "dwm": true,
		"explorer": true, "fontdrvhost": true, "sihost": true, "ctfmon": true,
		"conhost": true, "audiodg": true, "spoolsv": true, "searchhost": true,
		"startmenuexperiencehost": true, "shellhost": true,
		"shellexperiencehost": true, "runtimebroker": true,
		"taskhostw": true, "dllhost": true, "wmiprvse": true,
		// Linux
		"systemd": true, "init": true, "kthreadd": true,
		"xorg": true, "xwayland": true, "gnome-shell": true,
		"kwin_wayland": true, "kwin_x11": true, "sway": true,
		"hyprland": true, "waybar": true, "pipewire": true,
		"wireplumber": true, "pulseaudio": true, "dbus-daemon": true,
		"dbus-broker": true, "systemd-journald": true, "systemd-udevd": true,
		"systemd-logind": true, "networkmanager": true, "polkitd": true,
		"sshd": true,
	}

	interferenceKernelPrefixes = []string{
		"kworker", "ksoftirqd", "migration/", "rcu_", "kswapd", "jbd2/", "irq/", "watchdog/",
	}

	aiRuntimeByName = map[string]string{
		"ollama":                   "Ollama",
		"ollama-runner":            "Ollama",
		"ollama_llama_server":      "Ollama",
		"lm studio":                "LM Studio",
		"lmstudio":                 "LM Studio",
		"lms":                      "LM Studio",
		"llama-server":             "llama.cpp",
		"llama-cli":                "llama.cpp",
		"llama-bench":              "llama.cpp",
		"llama-rpc-server":         "llama.cpp",
		"llama-kvmem-server":       "KVMem",
		"omlx":                     "oMLX",
		"omlx-server":              "oMLX",
		"mlx_lm":                   "mlx-lm",
		"mlx-lm":                   "mlx-lm",
		"mlx_vlm":                  "mlx-vlm",
		"mlx-vlm":                  "mlx-vlm",
		"vllm":                     "vLLM",
		"sglang":                   "SGLang",
		"polystrata":               "PolyStrata",
		"strata-server":            "PolyStrata",
		"ninfer":                   "NInfer",
		"ninfer-server":            "NInfer",
		"koboldcpp":                "KoboldCpp",
		"comfyui":                  "ComfyUI",
		"whisper-server":           "whisper.cpp",
		"whisper-cli":              "whisper.cpp",
		"sd-server":                "Stable Diffusion",
		"stable-diffusion":         "Stable Diffusion",
		"text-generation-launcher": "TGI",
		"text-generation-router":   "TGI",
		"tritonserver":             "Triton",
		"local-ai":                 "LocalAI",
		"localai":                  "LocalAI",
		"xinference":               "Xinference",
		"xinference-local":         "Xinference",
		"exo":                      "exo",
		"ramalama":                 "Ramalama",
		"msty":                     "Msty",
		"gpt4all":                  "GPT4All",
		"tabbyapi":                 "TabbyAPI",
	}

	aiModuleMatches = []struct {
		prefix string
		name   string
	}{
		{"mlx_lm", "mlx-lm"},
		{"mlx_vlm", "mlx-vlm"},
		{"vllm", "vLLM"},
		{"sglang", "SGLang"},
		{"omlx", "oMLX"},
		{"llama_cpp.server", "llama.cpp"},
		{"xinference", "Xinference"},
		{"tabbyapi", "TabbyAPI"},
		{"torchrun", "PyTorch"},
		{"deepspeed", "PyTorch"},
	}

	friendlyDesktopAppAliases = map[string]string{
		"chrome":             "Google Chrome",
		"google-chrome":      "Google Chrome",
		"chromium":           "Chromium",
		"chromium-browser":   "Chromium",
		"msedge":             "Microsoft Edge",
		"firefox":            "Firefox",
		"firefox-bin":        "Firefox",
		"brave":              "Brave",
		"brave-browser":      "Brave",
		"code":               "VS Code",
		"cursor":             "Cursor",
		"docker":             "Docker",
		"dockerd":            "Docker",
		"docker desktop":     "Docker",
		"com.docker.backend": "Docker",
		"com.docker.virtual": "Docker",
		"orbstack":           "OrbStack",
		"wechat":             "WeChat",
		"slack":              "Slack",
		"discord":            "Discord",
		"blender":            "Blender",
		"ffmpeg":             "FFmpeg",
	}
)

func shouldExcludeProcess(s rawProcSample, exclude map[int]bool) bool {
	if s.PID <= 1 || exclude[s.PID] {
		return true
	}
	stem := normalizedProcessStem(s.Name, s.Executable)
	if stem == "" {
		return true
	}
	if interferenceSelfNames[stem] || interferenceCoreOSNames[stem] {
		return true
	}
	if appName := extractMacOSAppName(s.Executable); appName != "" {
		lowApp := strings.ToLower(appName)
		if interferenceSelfNames[lowApp] || interferenceCoreOSNames[lowApp] {
			return true
		}
	}
	for _, pref := range interferenceKernelPrefixes {
		if strings.HasPrefix(stem, pref) {
			return true
		}
	}
	return false
}

func normalizedProcessStem(name, executable string) string {
	cand := strings.TrimSpace(name)
	if executable != "" {
		base := filepath.Base(strings.ReplaceAll(executable, "\\", "/"))
		if base != "" && base != "." && base != "/" {
			cand = base
		}
	}
	cand = strings.ToLower(strings.TrimSpace(cand))
	cand = strings.TrimSuffix(cand, ".exe")
	return cand
}

func isScriptInterpreter(name, executable string) bool {
	stem := normalizedProcessStem(name, executable)
	switch {
	case stem == "python" || stem == "python3" || stem == "pythonw" || stem == "py":
		return true
	case strings.HasPrefix(stem, "python3.") || strings.HasPrefix(stem, "python2."):
		return true
	case stem == "uv" || stem == "node" || stem == "bun" || stem == "deno":
		return true
	default:
		return false
	}
}

func extractMacOSAppName(executable string) string {
	if executable == "" || !strings.Contains(executable, ".app/") {
		return ""
	}
	for _, seg := range strings.Split(executable, "/") {
		if strings.HasSuffix(seg, ".app") && len(seg) > 4 {
			return strings.TrimSuffix(seg, ".app")
		}
	}
	return ""
}

func detectAIRuntime(s rawProcSample) (string, bool) {
	if appName := extractMacOSAppName(s.Executable); appName != "" {
		lowApp := strings.ToLower(appName)
		if disp, ok := aiRuntimeByName[lowApp]; ok {
			return disp, true
		}
		if lowApp == "jan" {
			return "Jan", true
		}
	}
	stem := normalizedProcessStem(s.Name, s.Executable)
	if disp, ok := aiRuntimeByName[stem]; ok {
		return disp, true
	}
	if strings.HasPrefix(stem, "ollama") {
		return "Ollama", true
	}
	if !isScriptInterpreter(s.Name, s.Executable) || len(s.Argv) < 2 {
		return "", false
	}
	return detectAIRuntimeFromArgv(s.Argv)
}

func detectAIRuntimeFromArgv(argv []string) (string, bool) {
	for i := 1; i < len(argv); i++ {
		tok := strings.TrimSpace(argv[i])
		if tok == "" {
			continue
		}
		low := strings.ToLower(tok)
		if low == "pytest" || low == "unittest" || strings.HasSuffix(low, "/pytest") {
			return "", false
		}
		if low == "-m" && i+1 < len(argv) {
			mod := strings.ToLower(strings.TrimSpace(argv[i+1]))
			for _, m := range aiModuleMatches {
				if mod == m.prefix || strings.HasPrefix(mod, m.prefix+".") {
					return m.name, true
				}
			}
			continue
		}
		normPath := strings.ReplaceAll(low, "\\", "/")
		base := filepath.Base(normPath)
		baseNoExt := strings.TrimSuffix(base, ".py")
		if disp, ok := aiRuntimeByName[base]; ok {
			return disp, true
		}
		if disp, ok := aiRuntimeByName[baseNoExt]; ok {
			return disp, true
		}
		if strings.Contains(normPath, "/comfyui/") && base == "main.py" {
			return "ComfyUI", true
		}
		if strings.Contains(normPath, "/tabbyapi/") && base == "main.py" {
			return "TabbyAPI", true
		}
		if base == "webui.py" && (strings.Contains(normPath, "stable-diffusion") || strings.Contains(normPath, "sd-webui")) {
			return "Stable Diffusion", true
		}
	}
	return "", false
}

func classifyProcessGroup(s rawProcSample) (groupKey, displayName string, isAI bool) {
	if aiName, ok := detectAIRuntime(s); ok {
		return "ai:" + strings.ToLower(aiName), aiName, true
	}
	if appName := extractMacOSAppName(s.Executable); appName != "" {
		return "app:" + strings.ToLower(appName), appName, false
	}
	stem := normalizedProcessStem(s.Name, s.Executable)
	if stem == "" {
		return "", "", false
	}
	if friendly, ok := friendlyDesktopAppAliases[stem]; ok {
		return "app:" + strings.ToLower(friendly), friendly, false
	}
	if strings.HasPrefix(stem, "qemu-system-") {
		return "app:qemu", "QEMU", false
	}
	display := strings.TrimSuffix(strings.TrimSpace(s.Name), ".exe")
	if display == "" && s.Executable != "" {
		display = strings.TrimSuffix(filepath.Base(strings.ReplaceAll(s.Executable, "\\", "/")), ".exe")
	}
	if display == "" {
		display = stem
	}
	return "proc:" + stem, display, false
}
