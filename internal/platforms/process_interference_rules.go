package platforms

import (
	"path/filepath"
	"strconv"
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
		"ollama app":               "Ollama",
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

func isPythonInterpreterStem(stem string) bool {
	return stem == "python" || stem == "python3" || stem == "pythonw" || stem == "py" ||
		strings.HasPrefix(stem, "python3.") || strings.HasPrefix(stem, "python2.")
}

func isScriptInterpreter(name, executable string) bool {
	stem := normalizedProcessStem(name, executable)
	return isPythonInterpreterStem(stem) || stem == "uv" || stem == "node" || stem == "bun" || stem == "deno"
}

func extractMacOSAppBundle(executable string) (bundlePath, appName string) {
	if executable == "" || !strings.Contains(executable, ".app/") {
		return "", ""
	}
	parts := strings.Split(executable, "/")
	for i, seg := range parts {
		if strings.HasSuffix(seg, ".app") && len(seg) > 4 {
			return strings.ToLower(strings.Join(parts[:i+1], "/")), strings.TrimSuffix(seg, ".app")
		}
	}
	return "", ""
}

func extractMacOSAppName(executable string) string {
	_, appName := extractMacOSAppBundle(executable)
	return appName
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
	if !isScriptInterpreter(s.Name, s.Executable) || len(s.Argv) < 2 {
		return "", false
	}
	return detectAIRuntimeFromArgv(stem, s.Argv)
}

func detectAIRuntimeFromArgv(stem string, argv []string) (string, bool) {
	switch {
	case isPythonInterpreterStem(stem):
		return detectPythonAIRuntime(argv)
	case stem == "uv":
		return detectUVAIRuntime(argv)
	case stem == "node" || stem == "bun" || stem == "deno":
		return detectNodeLikeAIRuntime(argv)
	default:
		return "", false
	}
}

func detectPythonAIRuntime(argv []string) (string, bool) {
	for i := 1; i < len(argv); i++ {
		tok := strings.TrimSpace(argv[i])
		if tok == "" {
			continue
		}
		if tok == "--" {
			if i+1 < len(argv) {
				return matchAIScriptEntrypoint(argv[i+1])
			}
			return "", false
		}
		low := strings.ToLower(tok)
		if low == "-c" || strings.HasPrefix(low, "-c") {
			return "", false
		}
		if low == "-m" {
			if i+1 < len(argv) {
				return matchAIModule(argv[i+1])
			}
			return "", false
		}
		if strings.HasPrefix(low, "-m") && len(low) > 2 {
			return matchAIModule(low[2:])
		}
		if low == "-w" || low == "-x" || low == "--check-hash-based-pycs" {
			i++
			continue
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		return matchAIScriptEntrypoint(tok)
	}
	return "", false
}

func skipInterpreterFlags(argv []string, start int, takesValue func(string) bool) int {
	for i := start; i < len(argv); {
		tok := strings.TrimSpace(argv[i])
		if tok == "" {
			i++
			continue
		}
		if tok == "--" {
			return i + 1
		}
		if !strings.HasPrefix(tok, "-") {
			return i
		}
		if takesValue != nil && takesValue(strings.ToLower(tok)) {
			i += 2
			continue
		}
		i++
	}
	return len(argv)
}

func detectUVAIRuntime(argv []string) (string, bool) {
	i := skipInterpreterFlags(argv, 1, uvFlagTakesValue)
	if i >= len(argv) {
		return "", false
	}
	sub := strings.ToLower(strings.TrimSpace(argv[i]))
	if sub == "tool" && i+1 < len(argv) && strings.ToLower(strings.TrimSpace(argv[i+1])) == "run" {
		i += 2
	} else if sub == "run" {
		i++
	} else {
		return "", false
	}
	i = skipInterpreterFlags(argv, i, uvFlagTakesValue)
	if i >= len(argv) {
		return "", false
	}
	cmd := strings.TrimSpace(argv[i])
	if isPythonInterpreterStem(normalizedProcessStem(cmd, cmd)) {
		return detectPythonAIRuntime(argv[i:])
	}
	return matchAIScriptEntrypoint(cmd)
}

func uvFlagTakesValue(flag string) bool {
	switch flag {
	case "-p", "--python", "-c", "--directory", "--project", "--with", "--with-editable", "--from", "--env-file", "--index-url", "--extra-index-url":
		return true
	default:
		return false
	}
}

func detectNodeLikeAIRuntime(argv []string) (string, bool) {
	for i := 1; i < len(argv); i++ {
		tok := strings.TrimSpace(argv[i])
		if tok == "" {
			continue
		}
		if tok == "--" {
			if i+1 < len(argv) {
				return matchAIScriptEntrypoint(argv[i+1])
			}
			return "", false
		}
		low := strings.ToLower(tok)
		if low == "-e" || low == "--eval" || low == "-p" || low == "--print" {
			return "", false
		}
		if low == "-r" || low == "--require" || low == "--loader" || low == "--import" || low == "--env-file" {
			i++
			continue
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		return matchAIScriptEntrypoint(tok)
	}
	return "", false
}

func matchAIModule(raw string) (string, bool) {
	mod := strings.ToLower(strings.TrimSpace(raw))
	if mod == "" || mod == "pytest" || mod == "unittest" {
		return "", false
	}
	for _, m := range aiModuleMatches {
		if mod == m.prefix || strings.HasPrefix(mod, m.prefix+".") {
			return m.name, true
		}
	}
	return "", false
}

func matchAIScriptEntrypoint(tok string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(tok))
	if low == "" {
		return "", false
	}
	normPath := strings.ReplaceAll(low, "\\", "/")
	base := filepath.Base(normPath)
	if base == "pytest" || base == "unittest" {
		return "", false
	}
	if disp, ok := aiRuntimeByName[base]; ok {
		return disp, true
	}
	if disp, ok := matchAIModule(base); ok {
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
	return "", false
}

type procClassification struct {
	baseKey      string
	displayName  string
	isAI         bool
	appBundleKey string
}

func classifyProcessSample(s rawProcSample) procClassification {
	var bundlePath, appName, bundleKey string
	if !isScriptInterpreter(s.Name, s.Executable) {
		bundlePath, appName = extractMacOSAppBundle(s.Executable)
		if bundlePath != "" {
			bundleKey = "bundle:" + bundlePath
		}
	}
	if aiName, ok := detectAIRuntime(s); ok {
		return procClassification{
			baseKey:      "ai:" + strings.ToLower(aiName),
			displayName:  aiName,
			isAI:         true,
			appBundleKey: bundleKey,
		}
	}
	if appName != "" {
		return procClassification{
			baseKey:      "app:" + strings.ToLower(appName),
			displayName:  appName,
			appBundleKey: bundleKey,
		}
	}
	stem := normalizedProcessStem(s.Name, s.Executable)
	if stem == "" {
		return procClassification{}
	}
	if friendly, ok := friendlyDesktopAppAliases[stem]; ok {
		return procClassification{
			baseKey:     "app:" + strings.ToLower(friendly),
			displayName: friendly,
		}
	}
	if strings.HasPrefix(stem, "qemu-system-") {
		return procClassification{
			baseKey:     "app:qemu",
			displayName: "QEMU",
		}
	}
	display := strings.TrimSuffix(strings.TrimSpace(s.Name), ".exe")
	if display == "" && s.Executable != "" {
		display = strings.TrimSuffix(filepath.Base(strings.ReplaceAll(s.Executable, "\\", "/")), ".exe")
	}
	if display == "" {
		display = stem
	}
	return procClassification{
		baseKey:     "proc:" + stem,
		displayName: display,
	}
}

func resolveProcessGroup(
	sample rawProcSample,
	classified map[int]procClassification,
	byPID map[int]rawProcSample,
) (groupKey string, rootPID int, bundleOwned bool) {
	cls := classified[sample.PID]
	if cls.appBundleKey != "" {
		return cls.appBundleKey, sample.PID, true
	}
	rootPID = sample.PID
	cur := sample
	visited := map[int]bool{cur.PID: true}
	for range 64 {
		ppid := cur.PPID
		if ppid <= 1 || visited[ppid] {
			break
		}
		parent, ok := byPID[ppid]
		if !ok {
			break
		}
		parentCls, ok := classified[ppid]
		if !ok || parentCls.baseKey != cls.baseKey {
			break
		}
		if parentCls.appBundleKey != "" {
			return parentCls.appBundleKey, parent.PID, true
		}
		visited[ppid] = true
		rootPID = ppid
		cur = parent
	}
	return cls.baseKey + ":" + strconv.Itoa(rootPID), rootPID, false
}
