package runtime

import (
	"context"
	"errors"
	"io"

	"github.com/PRLabsInc/yass/internal/protocol"
)

// Backend abstracts sandbox execution so yassd can run either full KVM microVMs
// (on bare metal) or hardened containers/gVisor (on cheap cloud VPSs / Lima)
// behind the exact same control-plane API.
type Backend interface {
	Name() string
	Create(ctx context.Context, sb *protocol.Sandbox) error
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Delete(ctx context.Context, id string) error
	Exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error)
	Snapshot(ctx context.Context, sandboxID string, imageRef string) error
	IP(ctx context.Context, id string) (string, error)
	ListeningPorts(ctx context.Context, id string) ([]int, error)
	IsRunning(ctx context.Context, id string) bool
}

type FilePutter interface {
	PutFile(ctx context.Context, id string, path string, mode uint32, content io.Reader) error
}

var ErrPathNotFound = errors.New("path not found in the sandbox")

type FileCopier interface {
	CopyIn(ctx context.Context, id string, dir string, archive io.Reader) error
	CopyOut(ctx context.Context, id string, path string, archive io.Writer) error
}

// StatsProvider is optionally implemented by backends that can report live
// per-sandbox CPU, memory, PID, and network counters.
type StatsProvider interface {
	Stats(ctx context.Context, id string) (*protocol.SandboxStats, error)
}

// LogsProvider is optionally implemented by backends that capture container
// stdout/stderr logs.
type LogsProvider interface {
	Logs(ctx context.Context, id string, tail int) (string, error)
}

// DiagnosticsProvider is optionally implemented by backends to surface runtime
// metadata and host-level health checks for `yass inspect` and `yass doctor`.
type DiagnosticsProvider interface {
	RuntimeInfo(ctx context.Context, id string) (runtimeDetail string, network string)
	Diagnose(ctx context.Context, dataDir string) []protocol.DoctorCheck
}

// MockBackend is a deterministic in-memory runtime for unit tests.
type MockBackend struct {
	CreateFunc         func(ctx context.Context, sb *protocol.Sandbox) error
	DeleteFunc         func(ctx context.Context, id string) error
	ExecFunc           func(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error)
	ListeningPortsFunc func(ctx context.Context, id string) ([]int, error)
	IsRunningFunc      func(ctx context.Context, id string) bool
	StatsFunc          func(ctx context.Context, id string) (*protocol.SandboxStats, error)
	LogsFunc           func(ctx context.Context, id string, tail int) (string, error)
	DiagnoseFunc       func(ctx context.Context, dataDir string) []protocol.DoctorCheck
	CopyInFunc         func(ctx context.Context, id string, dir string, archive io.Reader) error
	CopyOutFunc        func(ctx context.Context, id string, path string, archive io.Writer) error
}

func (m *MockBackend) CopyIn(ctx context.Context, id string, dir string, archive io.Reader) error {
	if m.CopyInFunc != nil {
		return m.CopyInFunc(ctx, id, dir, archive)
	}
	_, err := io.Copy(io.Discard, archive)
	return err
}

func (m *MockBackend) CopyOut(ctx context.Context, id string, path string, archive io.Writer) error {
	if m.CopyOutFunc != nil {
		return m.CopyOutFunc(ctx, id, path, archive)
	}
	return ErrPathNotFound
}

func (m *MockBackend) Name() string { return "mock" }
func (m *MockBackend) Create(ctx context.Context, sb *protocol.Sandbox) error {
	if m.CreateFunc != nil {
		return m.CreateFunc(ctx, sb)
	}
	return nil
}
func (m *MockBackend) Start(ctx context.Context, id string) error { return nil }
func (m *MockBackend) Stop(ctx context.Context, id string) error  { return nil }
func (m *MockBackend) Delete(ctx context.Context, id string) error {
	if m.DeleteFunc != nil {
		return m.DeleteFunc(ctx, id)
	}
	return nil
}
func (m *MockBackend) Snapshot(ctx context.Context, sandboxID, ref string) error { return nil }
func (m *MockBackend) IP(ctx context.Context, id string) (string, error)         { return "127.0.0.1", nil }
func (m *MockBackend) ListeningPorts(ctx context.Context, id string) ([]int, error) {
	if m.ListeningPortsFunc != nil {
		return m.ListeningPortsFunc(ctx, id)
	}
	return nil, nil
}
func (m *MockBackend) IsRunning(ctx context.Context, id string) bool {
	if m.IsRunningFunc != nil {
		return m.IsRunningFunc(ctx, id)
	}
	return true
}
func (m *MockBackend) Exec(ctx context.Context, id string, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	if m.ExecFunc != nil {
		return m.ExecFunc(ctx, id, req)
	}
	return &protocol.ExecResponse{ExitCode: 0, Stdout: "mock: " + req.Command + "\n"}, nil
}
func (m *MockBackend) Stats(ctx context.Context, id string) (*protocol.SandboxStats, error) {
	if m.StatsFunc != nil {
		return m.StatsFunc(ctx, id)
	}
	return &protocol.SandboxStats{SandboxID: id, CPUPercent: 1.5, MemoryUsageMB: 64, MemoryLimitMB: 2048, MemoryPercent: 3.1, PIDs: 4}, nil
}
func (m *MockBackend) Logs(ctx context.Context, id string, tail int) (string, error) {
	if m.LogsFunc != nil {
		return m.LogsFunc(ctx, id, tail)
	}
	return "", nil
}
func (m *MockBackend) RuntimeInfo(ctx context.Context, id string) (string, string) {
	return "mock", "mock-net"
}
func (m *MockBackend) Diagnose(ctx context.Context, dataDir string) []protocol.DoctorCheck {
	if m.DiagnoseFunc != nil {
		return m.DiagnoseFunc(ctx, dataDir)
	}
	return []protocol.DoctorCheck{{Name: "runtime", Status: "ok", Detail: "mock backend"}}
}
