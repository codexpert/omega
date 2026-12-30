// Package infra lists servers from every source and controls their power.
package infra

import (
	"context"
	"time"

	"github.com/codexpert/omega/internal/sshx"
)

type Status string

const (
	Running Status = "running"
	Stopped Status = "stopped"
	Busy    Status = "busy"    // starting, stopping, rebuilding...
	Unknown Status = "unknown" // no provider API to ask
)

// Server is one machine, whichever way it was discovered.
type Server struct {
	ID         string // unique and stable: "<account>/<provider id>" or "ssh/<name>"
	Name       string
	Account    string // config account name, "" when there is no API
	Kind       string // "hetzner", "digitalocean", or a free label
	ProviderID string
	Status     Status
	IP         string // public IPv4, else public IPv6
	PrivateIP  string
	Region     string
	Size       string
	CPUs       int
	MemoryMB   int
	DiskGB     int
	Image      string
	Tags       []string
	Created    time.Time
	URL        string // provider console page, "" if unknown
	SSH        sshx.Target
}

type Power string

const (
	PowerOn  Power = "power on"
	Reboot   Power = "reboot"    // graceful, through the OS
	Shutdown Power = "shut down" // graceful, through the OS
	PowerOff Power = "power off" // like pulling the plug
	Reset    Power = "hard reset"
)

// Provider is one cloud account.
type Provider interface {
	Account() string
	Kind() string
	// List returns every server in the account, following pagination. It leaves
	// Server.SSH empty; the caller fills it in.
	List(ctx context.Context) ([]Server, error)
	// Do performs a power action and waits until the provider reports it
	// finished, or ctx ends.
	Do(ctx context.Context, s Server, p Power) error
}
