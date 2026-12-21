package protocol

import "time"

// HostCapabilities describes what the remote Linux server can run.
type HostCapabilities struct {
	Hostname          string `json:"hostname"`
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	CPUs              int    `json:"cpus"`
	MemoryTotalMB     uint64 `json:"memory_total_mb"`
	MemoryAvailableMB uint64 `json:"memory_available_mb"`
	DiskFreeGB        uint64 `json:"disk_free_gb"`
	HasKVM            bool   `json:"has_kvm"`
	HasZFS            bool   `json:"has_zfs"`
	HasDocker         bool   `json:"has_docker"`
	HasContainerd     bool   `json:"has_containerd"`
	PreferredRuntime  string `json:"preferred_runtime"` // "kvm" or "container"
	Provider          string `json:"provider,omitempty"`
	ProviderName      string `json:"provider_name,omitempty"`
}

// HealthResponse is returned by GET /v1/health.
type HealthResponse struct {
	Status          string           `json:"status"`
	Version         string           `json:"version"`
	UptimeSeconds   int64            `json:"uptime_seconds"`
	Host            HostCapabilities `json:"host"`
	Runtime         string           `json:"runtime,omitempty"`
	ActiveSandboxes int              `json:"active_sandboxes"`
	TotalSandboxes  int              `json:"total_sandboxes"`
}

// Sandbox represents a managed sandbox instance on the host.
type Sandbox struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Runtime        string            `json:"runtime"`
	Image          string            `json:"image"`
	Status         string            `json:"status"`
	VCPUs          int               `json:"vcpus"`
	MemoryMB       int               `json:"memory_mb"`
	WorkDir        string            `json:"work_dir,omitempty"`
	NetworkPolicy  string            `json:"network_policy,omitempty"`
	Browser        bool              `json:"browser,omitempty"`
	BrowserReady   bool              `json:"browser_ready,omitempty"`
	IdleTimeoutSec int               `json:"idle_timeout_sec,omitempty"`
	LastActivityAt time.Time         `json:"last_activity_at,omitempty"`
	ProxyToken     string            `json:"-"`
	SecretEnv      map[string]string `json:"-"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

type AIAccount struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Label     string    `json:"label"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

type AddAIAccountRequest struct {
	Provider string `json:"provider"`
	Label    string `json:"label"`
	Secret   string `json:"secret"`
}

type Secret struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Placeholder  string    `json:"placeholder"`
	AllowedHosts []string  `json:"allowed_hosts"`
	CreatedAt    time.Time `json:"created_at"`
}

type AddSecretRequest struct {
	Name         string   `json:"name"`
	Value        string   `json:"value"`
	AllowedHosts []string `json:"allowed_hosts"`
}

// CreateSandboxRequest is the payload for POST /v1/sandboxes.
type CreateSandboxRequest struct {
	Name           string            `json:"name"`
	Image          string            `json:"image,omitempty"`
	From           string            `json:"from,omitempty"`
	VCPUs          int               `json:"vcpus,omitempty"`
	MemoryMB       int               `json:"memory_mb,omitempty"`
	NetworkPolicy  string            `json:"network_policy,omitempty"`
	Browser        bool              `json:"browser,omitempty"`
	IdleTimeoutSec int               `json:"idle_timeout_sec,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// Webhook represents a registered HMAC-signed webhook endpoint.
type Webhook struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Events    string    `json:"events"`
	CreatedAt time.Time `json:"created_at"`
}

// CreateWebhookRequest is the payload for POST /v1/webhooks.
type CreateWebhookRequest struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
	Events string `json:"events,omitempty"`
}

// ExecRequest runs a command inside a sandbox.
type ExecRequest struct {
	Command        string            `json:"command"`
	WorkDir        string            `json:"work_dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

// ExecResponse is the result of running a command inside a sandbox.
type ExecResponse struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMS int64  `json:"duration_ms"`
}

// Snapshot represents a saved CoW point-in-time state of a sandbox.
type Snapshot struct {
	ID            string    `json:"id"`
	SandboxID     string    `json:"sandbox_id"`
	Name          string    `json:"name"`
	StorageRef    string    `json:"storage_ref"`
	NetworkPolicy string    `json:"network_policy,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// CreateSnapshotRequest is the payload for POST /v1/sandboxes/{id}/snapshots.
type CreateSnapshotRequest struct {
	Name string `json:"name"`
}

// ForkSandboxRequest is the payload for POST /v1/sandboxes/{id}/fork.
type ForkSandboxRequest struct {
	Name          string `json:"name,omitempty"`
	VCPUs         int    `json:"vcpus,omitempty"`
	MemoryMB      int    `json:"memory_mb,omitempty"`
	NetworkPolicy string `json:"network_policy,omitempty"`
}

// Event is streamed over SSE from GET /v1/events.
type Event struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	SandboxID string    `json:"sandbox_id,omitempty"`
	Message   string    `json:"message,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// ErrorResponse is a standard JSON error envelope.
type ErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

type VerifyRequest struct {
	Port              int    `json:"port,omitempty"`
	Path              string `json:"path,omitempty"`
	RequireBrowser    bool   `json:"require_browser,omitempty"`
	IncludeScreenshot bool   `json:"include_screenshot,omitempty"`
}

type VerifyResponse struct {
	Mode             string   `json:"mode"`
	Status           int      `json:"status"`
	ConsoleErrors    []string `json:"console_errors"`
	Screenshot       string   `json:"screenshot,omitempty"`
	ScreenshotBase64 string   `json:"screenshot_base64,omitempty"`
	Error            string   `json:"error,omitempty"`
}

type ScreenshotResponse struct {
	PNG    string `json:"png"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type ClickRequest struct {
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Button string `json:"button,omitempty"`
}

type TypeRequest struct {
	Text string `json:"text"`
}

type KeyRequest struct {
	Combo string `json:"combo"`
}

type ScrollRequest struct {
	X  int `json:"x"`
	Y  int `json:"y"`
	DX int `json:"dx"`
	DY int `json:"dy"`
}

type CursorResponse struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// SandboxStats captures live resource usage for a single sandbox.
type SandboxStats struct {
	SandboxID     string  `json:"sandbox_id"`
	Name          string  `json:"name"`
	Status        string  `json:"status"`
	Runtime       string  `json:"runtime"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryUsageMB float64 `json:"memory_usage_mb"`
	MemoryLimitMB float64 `json:"memory_limit_mb"`
	MemoryPercent float64 `json:"memory_percent"`
	PIDs          int     `json:"pids"`
	NetRxBytes    uint64  `json:"net_rx_bytes"`
	NetTxBytes    uint64  `json:"net_tx_bytes"`
	UptimeSeconds int64   `json:"uptime_seconds,omitempty"`
}

// SandboxProcess represents a single running process inside a sandbox.
type SandboxProcess struct {
	PID     int    `json:"pid"`
	User    string `json:"user"`
	CPU     string `json:"cpu"`
	Mem     string `json:"mem"`
	Command string `json:"command"`
}

// SandboxInspectResponse is returned by GET /v1/sandboxes/{id}/inspect.
type SandboxInspectResponse struct {
	Sandbox         Sandbox          `json:"sandbox"`
	Running         bool             `json:"running"`
	IP              string           `json:"ip,omitempty"`
	Network         string           `json:"network,omitempty"`
	RuntimeDetail   string           `json:"runtime_detail,omitempty"`
	HasLoopback     bool             `json:"has_loopback"`
	ListeningPorts  []int            `json:"listening_ports,omitempty"`
	BrowserServices map[string]bool  `json:"browser_services,omitempty"`
	Stats           *SandboxStats    `json:"stats,omitempty"`
	Processes       []SandboxProcess `json:"processes,omitempty"`
	RecentEvents    []Event          `json:"recent_events,omitempty"`
}

// SandboxLogsResponse is returned by GET /v1/sandboxes/{id}/logs.
type SandboxLogsResponse struct {
	SandboxID string            `json:"sandbox_id"`
	Name      string            `json:"name"`
	Source    string            `json:"source"`
	Logs      map[string]string `json:"logs"`
}

// StatsResponse is returned by GET /v1/stats.
type StatsResponse struct {
	Timestamp time.Time        `json:"timestamp"`
	Host      HostCapabilities `json:"host"`
	Sandboxes []SandboxStats   `json:"sandboxes"`
}

// DoctorCheck represents a single diagnostic check in GET /v1/doctor.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "warn", "fail"
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

// DoctorResponse is returned by GET /v1/doctor.
type DoctorResponse struct {
	OK            bool          `json:"ok"`
	ServerVersion string        `json:"server_version"`
	Runtime       string        `json:"runtime"`
	Checks        []DoctorCheck `json:"checks"`
}

func (h HealthResponse) RuntimeName() string {
	if h.Runtime != "" {
		return h.Runtime
	}
	return h.Host.PreferredRuntime
}

type CopyResult struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}
