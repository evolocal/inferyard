package core

import (
	"encoding/json"
	"inferyard/studio/internal/core/proctree"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func (s *Service) resolveRunProbeTarget(t *runEntry) (int, []int) {
	var port int
	var pids []int
	add := func(p, pid int) {
		if port <= 0 && p > 0 {
			port = p
		}
		if pid > 0 {
			pids = append(pids, pid)
		}
	}
	if t.probeEndpoint != "" {
		add(portFromEndpoint(t.probeEndpoint), t.probePID)
	} else if t.probePID > 0 {
		pids = append(pids, t.probePID)
	}
	if port <= 0 && t.local != nil && t.local.bound != nil {
		add(portFromEndpoint(t.local.bound.Endpoint), int(t.local.bound.Pid))
	}
	if port <= 0 && t.Task.ConfigPath != nil {
		add(readConfigEndpointTarget(*t.Task.ConfigPath))
	}
	if port <= 0 && t.Task.ResumeFrom != nil && *t.Task.ResumeFrom != "" {
		add(readInputsEndpointTarget(*t.Task.ResumeFrom))
	}
	if port <= 0 && t.Task.ContextSpeed != nil {
		eng := s.Engine()
		add(portFromEndpoint(eng.Endpoint), int(eng.Pid))
	}
	if port > 0 {
		pids = append(pids, s.managedPIDsOnPort(port)...)
	}
	return port, pids
}

func readInputsEndpointTarget(runDir string) (int, int) {
	if strings.TrimSpace(runDir) == "" {
		return 0, 0
	}
	raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json"))
	if err != nil {
		return 0, 0
	}
	ep := obj(payload(raw, "config")["endpoint"])
	if ep == nil {
		return 0, 0
	}
	var serverPID int
	if p := integer(ep["server_pid"]); p != nil && *p > 0 {
		serverPID = int(*p)
	}
	return portFromEndpoint(str(text(ep["url"]))), serverPID
}

func readConfigEndpointTarget(configPath string) (int, int) {
	if configPath == "" {
		return 0, 0
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return 0, 0
	}
	fields, _ := scanTOMLFields(raw)
	var endpointURL string
	var p int64
	_ = json.Unmarshal(fields["endpoint.url"], &endpointURL)
	_ = json.Unmarshal(fields["endpoint.server_pid"], &p)
	if p < 0 {
		p = 0
	}
	return portFromEndpoint(endpointURL), int(p)
}

func descendantPIDsOf(rootPID int) []int {
	if runtime.GOOS == "windows" || rootPID <= 0 {
		return nil
	}
	rows, err := proctree.TableFresh()
	if err != nil {
		return nil
	}
	children := map[int64][]int64{}
	for _, r := range rows {
		children[r.Parent] = append(children[r.Parent], r.PID)
	}
	var out []int
	queue := []int64{int64(rootPID)}
	seen := map[int64]bool{int64(rootPID): true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if !seen[ch] && ch > 0 {
				seen[ch] = true
				out = append(out, int(ch))
				queue = append(queue, ch)
			}
		}
	}
	return out
}
