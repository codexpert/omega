// Package inspect reads a Linux server's health over SSH and acts on its
// services and containers. It needs nothing installed on the server.
package inspect

import (
	"context"
	"time"

	"github.com/codexpert/omega/internal/sshx"
)

// Runner is the part of sshx.Client this package uses.
type Runner interface {
	Script(ctx context.Context, t sshx.Target, script string) (string, error)
	Command(ctx context.Context, t sshx.Target, line string) (string, error)
	Stream(ctx context.Context, t sshx.Target, command string) (<-chan string, func() error, error)
}

type Disk struct {
	Mount       string
	UsedKB      uint64
	TotalKB     uint64
	UsedPercent float64
}

// Metrics is the cheap snapshot polled for every server.
type Metrics struct {
	At             time.Time
	Hostname       string
	OS             string // e.g. "Ubuntu 24.04.1 LTS"
	Kernel         string
	Uptime         time.Duration
	CPUs           int
	CPUPercent     float64 // across all cores, 0-100, measured over ~1s
	StealPercent   float64 // time taken by the hypervisor, 0-100
	Load           [3]float64
	MemTotalKB     uint64
	MemUsedKB      uint64 // total - available
	SwapTotalKB    uint64
	SwapUsedKB     uint64
	Disks          []Disk // real filesystems, "/" first
	RxBytesPerSec  float64
	TxBytesPerSec  float64
	FailedUnits    []string
	RebootRequired bool
}

type Service struct {
	Unit        string // "nginx.service"
	Active      string // active, inactive, failed, activating
	Sub         string // running, exited, dead...
	Description string
}

type Container struct {
	ID     string
	Name   string
	Image  string
	State  string // running, exited, paused, restarting
	Status string // "Up 3 days (healthy)"
	Engine string // docker or podman
	Sudo   bool   // only visible through sudo
}

type Process struct {
	PID     int
	User    string
	CPU     float64
	Mem     float64
	Command string
}

// LogSource is something Follow can stream.
type LogSource struct {
	Label   string // shown in the picker
	Kind    string // journal, unit, container, file
	Name    string // unit, container name, or path; "" for the whole journal
	Engine  string // container engine
	Sudo    bool   // container only visible through sudo
	ErrOnly bool   // journal: priority err and above
}

// Details is the fuller picture for the server the user has open.
type Details struct {
	Services   []Service // failed first, then running, then the rest
	Containers []Container
	Processes  []Process // busiest first
	Logs       []LogSource
	Systemd    bool
}
