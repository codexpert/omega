// Package hetzner implements infra.Provider for one Hetzner Cloud project.
package hetzner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/codexpert/omega/internal/infra"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

const kind = "hetzner"

// How long a graceful shutdown may take before we report that the OS ignored it.
const shutdownWait = 2 * time.Minute

var _ infra.Provider = (*Provider)(nil)

type Provider struct {
	account string
	// hcloud retries writes too (502, 429, timeouts...), so writes need their
	// own client with retries off.
	read, write *hcloud.Client
	poll        time.Duration
}

// New returns a provider for the project the token belongs to.
func New(account, token string) *Provider { return newProvider(account, token) }

func newProvider(account, token string, extra ...hcloud.ClientOption) *Provider {
	opts := append([]hcloud.ClientOption{
		hcloud.WithToken(strings.TrimSpace(token)),
		hcloud.WithApplication("omega", ""),
		hcloud.WithHTTPClient(&http.Client{
			Timeout: 30 * time.Second,
			// A 307 would send a power action, and the token, a second time.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}),
	}, extra...)
	return &Provider{
		account: account,
		read:    hcloud.NewClient(opts...),
		write:   hcloud.NewClient(append(opts, hcloud.WithRetryOpts(hcloud.RetryOpts{MaxRetries: 0}))...),
		poll:    2 * time.Second,
	}
}

func (p *Provider) Account() string { return p.account }
func (p *Provider) Kind() string    { return kind }

func (p *Provider) List(ctx context.Context) ([]infra.Server, error) {
	servers, err := p.read.Server.All(ctx)
	if err != nil {
		return nil, p.explain(err)
	}
	out := make([]infra.Server, len(servers))
	for i, s := range servers {
		out[i] = p.convert(s)
	}
	return out, nil
}

func (p *Provider) convert(s *hcloud.Server) infra.Server {
	id := strconv.FormatInt(s.ID, 10)
	out := infra.Server{
		ID:         p.account + "/" + id,
		Name:       s.Name,
		Account:    p.account,
		Kind:       kind,
		ProviderID: id,
		Status:     status(s.Status),
		IP:         publicIP(s.PublicNet),
		DiskGB:     s.PrimaryDiskSize,
		Created:    s.Created,
		// URL stays empty: console links need a project ID the API does not return.
	}
	if len(s.PrivateNet) > 0 && s.PrivateNet[0].IP != nil {
		out.PrivateIP = s.PrivateNet[0].IP.String()
	}
	if s.Location != nil {
		out.Region = s.Location.Name
	}
	if t := s.ServerType; t != nil {
		out.Size = t.Name
		out.CPUs = t.Cores
		out.MemoryMB = int(t.Memory * 1024)
		if out.DiskGB == 0 {
			out.DiskGB = t.Disk
		}
	}
	if img := s.Image; img != nil {
		// Snapshots and backups have no name.
		if out.Image = img.Name; out.Image == "" {
			out.Image = img.Description
		}
	}
	for k, v := range s.Labels {
		out.Tags = append(out.Tags, k+"="+v)
	}
	slices.Sort(out.Tags)
	return out
}

func status(s hcloud.ServerStatus) infra.Status {
	switch s {
	case hcloud.ServerStatusRunning:
		return infra.Running
	case hcloud.ServerStatusOff:
		return infra.Stopped
	case hcloud.ServerStatusInitializing, hcloud.ServerStatusStarting, hcloud.ServerStatusStopping,
		hcloud.ServerStatusMigrating, hcloud.ServerStatusRebuilding, hcloud.ServerStatusDeleting:
		return infra.Busy
	}
	return infra.Unknown
}

func publicIP(n hcloud.ServerPublicNet) string {
	if ip := n.IPv4.IP; ip != nil && !ip.IsUnspecified() {
		return ip.String()
	}
	ip := n.IPv6.IP
	if ip == nil || ip.IsUnspecified() {
		return ""
	}
	// Hetzner assigns a /64; its images configure ::1 within it.
	if nw := n.IPv6.Network; nw != nil && ip.Equal(nw.IP) {
		ip = slices.Clone(ip.To16())
		ip[net.IPv6len-1] |= 1
	}
	return ip.String()
}

// Do waits for the Hetzner action; for Shutdown it also waits until the server
// is off, while Reboot can only confirm that the ACPI request was delivered.
func (p *Provider) Do(ctx context.Context, s infra.Server, power infra.Power) error {
	id, err := strconv.ParseInt(s.ProviderID, 10, 64)
	if err != nil || id <= 0 || s.Kind != kind || s.Account != p.account {
		return fmt.Errorf("hetzner %s: %q is not a server of this account", p.account, s.Name)
	}

	var send func(context.Context, *hcloud.Server) (*hcloud.Action, *hcloud.Response, error)
	switch power {
	case infra.PowerOn:
		send = p.write.Server.Poweron
	case infra.Reboot:
		send = p.write.Server.Reboot
	case infra.Shutdown:
		send = p.write.Server.Shutdown
	case infra.PowerOff:
		send = p.write.Server.Poweroff
	case infra.Reset:
		send = p.write.Server.Reset
	default:
		return fmt.Errorf("hetzner %s: unsupported power action %q", p.account, power)
	}

	action, _, err := send(ctx, &hcloud.Server{ID: id})
	if err != nil {
		if _, ok := errors.AsType[hcloud.Error](err); ok {
			return p.explain(err)
		}
		return fmt.Errorf("hetzner %s: %s may or may not have been applied, refresh before retrying: %w", p.account, power, err)
	}
	if err := p.read.Action.WaitFor(ctx, action); err != nil {
		if failed, ok := errors.AsType[hcloud.ActionError](err); ok {
			return fmt.Errorf("hetzner %s: %s failed: %w", p.account, power, failed)
		}
		return fmt.Errorf("hetzner %s: %s was sent but not confirmed, refresh before retrying: %w", p.account, power, p.explain(err))
	}
	if power == infra.Shutdown {
		return p.waitOff(ctx, id)
	}
	return nil
}

func (p *Provider) waitOff(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, shutdownWait)
	defer cancel()
	for {
		s, _, err := p.read.Server.GetByID(ctx, id)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			return fmt.Errorf("hetzner %s: shut down was sent but not confirmed: %w", p.account, p.explain(err))
		case s == nil:
			return fmt.Errorf("hetzner %s: server no longer exists; refresh the list", p.account)
		case s.Status == hcloud.ServerStatusOff:
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("hetzner %s: shut down was sent but the server is not off yet; check again or use power off: %w", p.account, ctx.Err())
		case <-time.After(p.poll):
		}
	}
}

// explain turns API error codes into something the user can act on.
func (p *Provider) explain(err error) error {
	e, ok := errors.AsType[hcloud.Error](err)
	if !ok {
		return fmt.Errorf("hetzner %s: %w", p.account, err)
	}
	var msg string
	switch e.Code {
	case hcloud.ErrorCodeUnauthorized:
		msg = "token rejected; create a new API token in the Hetzner Console and update it"
	case hcloud.ErrorCodeForbidden, "token_readonly":
		msg = "token is read-only or lacks permission; use a Read & Write API token"
	case hcloud.ErrorCodeLocked:
		msg = "server is locked by another running action; try again when it finishes"
	case hcloud.ErrorCodeRateLimitExceeded:
		msg = "rate limited; wait a minute and try again"
	case hcloud.ErrorCodeNotFound:
		msg = "server no longer exists; refresh the list"
	default:
		return fmt.Errorf("hetzner %s: %w", p.account, e)
	}
	return fmt.Errorf("hetzner %s: %s", p.account, msg)
}
