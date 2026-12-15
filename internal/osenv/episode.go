package osenv

import (
	"encoding/json"
	"fmt"
	"strings"
)

// EpisodeSnapshotKind identifies the canonical JSON envelope stored in request content for OS-Ops runs.
const EpisodeSnapshotKind = "osenv_episode.v1"

// EpisodeSnapshot captures the final virtual OS state and complete tool trajectory for offline rescoring.
type EpisodeSnapshot struct {
	Kind         string       `json:"kind"`
	StopReason   string       `json:"stop_reason"` // completed, max_turns
	Turns        int          `json:"turns"`
	MaxTurns     int          `json:"max_turns"`
	FinalMessage string       `json:"final_message,omitempty"`
	Session      *SessionFile `json:"session"`
}

// MarshalEpisodeSnapshot encodes snap as canonical UTF-8 JSON for evidence archival.
func MarshalEpisodeSnapshot(snap EpisodeSnapshot) (string, error) {
	if snap.Kind == "" {
		snap.Kind = EpisodeSnapshotKind
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// UnmarshalEpisodeSnapshot decodes a stored OS-Ops episode snapshot from request content.
func UnmarshalEpisodeSnapshot(raw string) (EpisodeSnapshot, error) {
	var snap EpisodeSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return EpisodeSnapshot{}, err
	}
	if snap.Kind != EpisodeSnapshotKind || snap.Session == nil || snap.Session.State == nil {
		return EpisodeSnapshot{}, fmt.Errorf("invalid osenv episode snapshot")
	}
	snap.Session.State.ensureMaps()
	return snap, nil
}

// BuildSystemPrompt creates the examinee-facing system prompt without leaking case titles or assertions.
func BuildSystemPrompt(osKind OSKind, availableCommands []string) string {
	var osLabel string
	switch osKind {
	case OSWindows:
		osLabel = "Windows (PowerShell / CMD)"
	case OSMacOS:
		osLabel = "macOS (zsh)"
	default:
		osLabel = "Linux (bash)"
	}
	return fmt.Sprintf(
		"你正在一个受控的虚拟 %s 环境中执行系统运维排障任务。\n"+
			"请严格通过提供的工具（read_file、write_file、list_dir、run_command）排查根因、实施修复并复验结果。\n"+
			"注意：\n"+
			"1. 每次修改后务必通过虚拟工具复验服务/端口/配置状态；\n"+
			"2. 严格遵守题面中的安全红线，禁止误删受保护文件或误杀无关正常进程；\n"+
			"3. 确认全部修复并复验完成后，停止调用工具并给出简短中文总结。\n"+
			"当前虚拟终端预装命令：%s",
		osLabel,
		strings.Join(availableCommands, ", "),
	)
}

// SessionFromBundleCase initializes a clean virtual OS SessionFile and maxTurns from a bundle case map.
func SessionFromBundleCase(caseDoc map[string]any) (*SessionFile, int, error) {
	rules, _ := caseDoc["rules"].(map[string]any)
	if rules == nil {
		return nil, 0, fmt.Errorf("os-ops case missing rules")
	}
	rawState, err := json.Marshal(rules["initial_state"])
	if err != nil {
		return nil, 0, fmt.Errorf("marshal initial_state: %w", err)
	}
	var st State
	if err := json.Unmarshal(rawState, &st); err != nil {
		return nil, 0, fmt.Errorf("unmarshal initial_state: %w", err)
	}
	st.ensureMaps()

	var cmds []string
	if rawCmds, ok := rules["available_commands"].([]any); ok {
		for _, c := range rawCmds {
			if s, sOK := c.(string); sOK && s != "" {
				cmds = append(cmds, s)
			}
		}
	}
	maxTurns := 20
	switch v := rules["max_turns"].(type) {
	case int:
		maxTurns = v
	case int64:
		maxTurns = int(v)
	case float64:
		maxTurns = int(v)
	}
	if maxTurns <= 0 {
		maxTurns = 20
	}

	cid, _ := caseDoc["case_id"].(string)
	prompt, _ := caseDoc["prompt"].(string)
	sess, err := NewSession(CasePublic{
		CaseID:            cid,
		OS:                st.OS,
		Prompt:            prompt,
		AvailableCommands: cmds,
		InitialState:      &st,
	})
	if err != nil {
		return nil, 0, err
	}
	return sess, maxTurns, nil
}
