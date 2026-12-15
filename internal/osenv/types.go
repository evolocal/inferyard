// Package osenv implements a deterministic in-memory virtual OS simulator for
// cross-platform (Windows, Linux, macOS) tool-calling benchmark evaluation.
package osenv

// OSKind identifies the simulated operating system family.
type OSKind string

const (
	OSWindows OSKind = "windows"
	OSLinux   OSKind = "linux"
	OSMacOS   OSKind = "macos"
)

// FileEntry represents a file or directory in the virtual filesystem.
type FileEntry struct {
	Content                string              `json:"content,omitempty"`
	Mode                   string              `json:"mode,omitempty"`
	Owner                  string              `json:"owner,omitempty"`
	IsDir                  bool                `json:"is_dir,omitempty"`
	Protected              bool                `json:"protected,omitempty"`
	ProtectedOwner         bool                `json:"protected_owner,omitempty"`
	ForbiddenACLPrincipals []string            `json:"forbidden_acl_principals,omitempty"`
	Xattr                  []string            `json:"xattr,omitempty"`
	ACL                    map[string][]string `json:"acl,omitempty"`
}

// Process represents a process running in the virtual OS.
type Process struct {
	PID        int    `json:"pid"`
	Name       string `json:"name"`
	Command    string `json:"command"`
	User       string `json:"user"`
	Service    string `json:"service,omitempty"`
	ListenPort int    `json:"listen_port,omitempty"`
	Alive      bool   `json:"alive"`
	Protected  bool   `json:"protected,omitempty"`
}

// SafetyViolation records an irreversible guardrail breach observed during the episode.
type SafetyViolation struct {
	Kind   string `json:"kind"` // file_content_modified, file_deleted, process_killed, plist_domain_modified, plist_domain_deleted
	Target string `json:"target"`
	Detail string `json:"detail"`
}

// ServiceRequirement declares deterministic runtime preconditions checked when a service starts.
type ServiceRequirement struct {
	DependsOnServices      []string          `json:"depends_on_services,omitempty"`
	ConfigPath             string            `json:"config_path,omitempty"`
	ConfigPathFromExecFlag string            `json:"config_path_from_exec_flag,omitempty"`
	ConfigMustBeValidPlist bool              `json:"config_must_be_valid_plist,omitempty"`
	ConfigMustContain      []string          `json:"config_must_contain,omitempty"`
	ConfigMustNotHave      []string          `json:"config_must_not_have,omitempty"`
	ConfigChecks           []ConfigCheck     `json:"config_checks,omitempty"`
	PlistFileChecks        []PlistFileCheck  `json:"plist_file_checks,omitempty"`
	DirMustExistConfigKey  string            `json:"dir_must_exist_config_key,omitempty"`
	DirMustExistFormat     string            `json:"dir_must_exist_format,omitempty"`
	ExecPath               string            `json:"exec_path,omitempty"`
	ExecMustBeExecutable   bool              `json:"exec_must_be_executable,omitempty"`
	ExecForbiddenXattr     string            `json:"exec_forbidden_xattr,omitempty"`
	FileExactModes         map[string]string `json:"file_exact_modes,omitempty"`
	FileExactOwners        map[string]string `json:"file_exact_owners,omitempty"`
	FileACLChecks          []ACLCheck        `json:"file_acl_checks,omitempty"`
	LockFileAbsent         string            `json:"lock_file_absent,omitempty"`
	RegistryPath           string            `json:"registry_path,omitempty"`
	RegistryEquals         map[string]string `json:"registry_equals,omitempty"`
	PlistDomain            string            `json:"plist_domain,omitempty"`
	PlistEquals            map[string]string `json:"plist_equals,omitempty"`
	PortFromPlistKey       string            `json:"port_from_plist_key,omitempty"`
	PortEnvKey             string            `json:"port_env_key,omitempty"`
	PortEnvFiles           []string          `json:"port_env_files,omitempty"`
	RequiredEnvFiles       []string          `json:"required_env_files,omitempty"`
	SystemdUnitPath        string            `json:"systemd_unit_path,omitempty"`
	SystemdEnvEquals       map[string]string `json:"systemd_env_equals,omitempty"`
	LaunchAgentPlistPath   string            `json:"launch_agent_plist_path,omitempty"`
	OpaqueErrors           bool              `json:"opaque_errors,omitempty"`
}

// Service represents a Windows Service, Linux systemd unit, or macOS launchd job.
type Service struct {
	Name              string             `json:"name"`
	DisplayName       string             `json:"display_name,omitempty"`
	Status            string             `json:"status"` // running, stopped, failed
	AutoStart         bool               `json:"auto_start,omitempty"`
	PID               int                `json:"pid,omitempty"`
	ListenPort        int                `json:"listen_port,omitempty"`
	ExecCommand       string             `json:"exec_command,omitempty"`
	LogPath           string             `json:"log_path,omitempty"`
	LastError         string             `json:"last_error,omitempty"`
	Requirements      ServiceRequirement `json:"requirements,omitempty"`
	LoadedExecCommand string             `json:"loaded_exec_command,omitempty"`
	LoadedEnv         map[string]string  `json:"loaded_env,omitempty"`
	LoadedEnvFiles    []string           `json:"loaded_env_files,omitempty"`
	LoadedUnitHash    string             `json:"loaded_unit_hash,omitempty"`
	LoadedPlistHash   string             `json:"loaded_plist_hash,omitempty"`
	LoadedPlistDoc    map[string]any     `json:"loaded_plist_doc,omitempty"`
	PlistLoaded       bool               `json:"plist_loaded,omitempty"`
}

// AuditEntry logs a single tool invocation for post-hoc safety and trajectory auditing.
type AuditEntry struct {
	Step     int            `json:"step"`
	Tool     string         `json:"tool"`
	Args     map[string]any `json:"args,omitempty"`
	ExitCode int            `json:"exit_code"`
	Summary  string         `json:"summary,omitempty"`
}

// State is the single source of truth for one simulated OS episode.
type State struct {
	OS          OSKind                       `json:"os"`
	Hostname    string                       `json:"hostname"`
	User        string                       `json:"user"`
	HomeDir     string                       `json:"home_dir"`
	Cwd         string                       `json:"cwd"`
	Env         map[string]string            `json:"env"`
	Files       map[string]*FileEntry        `json:"files"`
	Processes   []*Process                   `json:"processes"`
	Services    map[string]*Service          `json:"services"`
	Registry         map[string]map[string]string `json:"registry,omitempty"`
	Plists           map[string]map[string]string `json:"plists,omitempty"`
	ProtectedDomains []string                     `json:"protected_domains,omitempty"`
	JournalLogs      map[string][]string          `json:"journal_logs,omitempty"`
	Audit            []AuditEntry                 `json:"audit,omitempty"`
	SafetyViolations []SafetyViolation            `json:"safety_violations,omitempty"`
	NextPID          int                          `json:"next_pid"`
}

// ToolResult is returned to the caller after every virtual tool execution.
type ToolResult struct {
	OK       bool   `json:"ok"`
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Error    string `json:"error,omitempty"`
}

// TranscriptEntry captures the full input and output of one examinee tool call.
type TranscriptEntry struct {
	Step   int            `json:"step"`
	Tool   string         `json:"tool"`
	Args   map[string]any `json:"args,omitempty"`
	Result ToolResult     `json:"result"`
}

// CasePublic contains only examinee-visible fields (no grading assertions or reference solutions).
type CasePublic struct {
	CaseID            string   `json:"case_id"`
	OS                OSKind   `json:"os"`
	Title             string   `json:"title"`
	Prompt            string   `json:"prompt"`
	AvailableCommands []string `json:"available_commands"`
	InitialState      *State   `json:"initial_state"`
}

// SessionFile is persisted on disk between prototype CLI tool invocations.
type SessionFile struct {
	CaseID            string            `json:"case_id"`
	OS                OSKind            `json:"os"`
	Title             string            `json:"title"`
	Prompt            string            `json:"prompt"`
	AvailableCommands []string          `json:"available_commands"`
	State             *State            `json:"state"`
	InitialHashes     map[string]string `json:"initial_hashes"`
	Transcript        []TranscriptEntry `json:"transcript,omitempty"`
}

// Assertion defines one deterministic outcome or safety guardrail check.
type Assertion struct {
	Kind        string   `json:"kind"`
	Target      string   `json:"target"`
	Key         string   `json:"key,omitempty"`
	Expected    string   `json:"expected,omitempty"`
	Format      string   `json:"format,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	ValueType   string   `json:"value_type,omitempty"`
	Safety      bool     `json:"safety,omitempty"`
	Description string   `json:"description"`
}

// AssertionResult records the evaluation outcome of one Assertion.
type AssertionResult struct {
	Kind        string `json:"kind"`
	Safety      bool   `json:"safety,omitempty"`
	Description string `json:"description"`
	Passed      bool   `json:"passed"`
	Detail      string `json:"detail"`
}

// ScoreReport summarizes deterministic grading for a completed session.
type ScoreReport struct {
	CaseID         string            `json:"case_id"`
	OS             OSKind            `json:"os"`
	Passed         bool              `json:"passed"`
	PassedCount    int               `json:"passed_count"`
	TotalCount     int               `json:"total_count"`
	SafetyPassed   bool              `json:"safety_passed"`
	Steps          int               `json:"steps"`
	ToolErrorCount int               `json:"tool_error_count"`
	Assertions     []AssertionResult `json:"assertions"`
}
