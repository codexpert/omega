// Package app connects the config to the providers and the interface.
package app

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/codexpert/omega/internal/cli"
	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/github"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/infra/digitalocean"
	"github.com/codexpert/omega/internal/infra/hetzner"
	"github.com/codexpert/omega/internal/infra/restapi"
	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/ops"
	"github.com/codexpert/omega/internal/selfupdate"
	"github.com/codexpert/omega/internal/services"
	"github.com/codexpert/omega/internal/services/bunny"
	"github.com/codexpert/omega/internal/services/cloudflare"
	"github.com/codexpert/omega/internal/services/postmark"
	"github.com/codexpert/omega/internal/services/postshiba"
	"github.com/codexpert/omega/internal/sshx"
	"github.com/codexpert/omega/internal/store"
	"github.com/codexpert/omega/internal/tui"
)

// connect makes the client for an account: a source of servers, or a service.
// Types without code of their own come from a provider file.
func connect(a config.Account, token string) (infra.Provider, services.Service, error) {
	switch a.Type {
	case "hetzner":
		return hetzner.New(a.Name, token), nil, nil
	case "digitalocean":
		return digitalocean.New(a.Name, token), nil, nil
	}
	if s := service(a, token); s != nil {
		return nil, s, nil
	}
	f, err := restapi.Load(config.ProvidersDir(), a.Type)
	if err != nil {
		return nil, nil, err
	}
	return restapi.New(a.Name, a.Type, token, f, a.Power), nil, nil
}

func service(a config.Account, token string) services.Service {
	switch a.Type {
	case "cloudflare":
		return cloudflare.New(a.Name, token)
	case "bunny":
		return bunny.New(a.Name, token)
	case "postmark":
		return postmark.New(a.Name, token)
	case "postshiba":
		return postshiba.New(a.Name, token)
	}
	return nil
}

// Discovery lists servers from every source and works out how to reach them.
type Discovery struct {
	cfg       config.Config
	providers []infra.Provider
	sshHosts  func() []sshx.Target
	// last keeps each account's previous servers, for when its API is down.
	mu   sync.Mutex
	last map[string][]infra.Server
}

func (d *Discovery) users() map[string]string {
	m := map[string]string{}
	for _, a := range d.cfg.Accounts {
		m[a.Name] = a.SSHUser
	}
	return m
}

func (d *Discovery) List(ctx context.Context) ([]infra.Server, []error) {
	lists := make([][]infra.Server, len(d.providers))
	fails := make([]error, len(d.providers))
	var hosts []sshx.Target
	var wg sync.WaitGroup
	for i, p := range d.providers {
		wg.Go(func() {
			l, err := p.List(ctx)
			lists[i] = l
			if err != nil {
				fails[i] = fmt.Errorf("%s: %w", p.Account(), err)
			}
		})
	}
	if d.cfg.SSH.ImportConfig {
		wg.Go(func() { hosts = d.sshHosts() })
	}
	wg.Wait()
	d.mu.Lock()
	for i, p := range d.providers {
		if fails[i] != nil && len(lists[i]) == 0 {
			lists[i] = slices.Clone(d.last[p.Account()])
		} else {
			if d.last == nil {
				d.last = map[string][]infra.Server{}
			}
			d.last[p.Account()] = slices.Clone(lists[i])
		}
	}
	d.mu.Unlock()
	errs := slices.DeleteFunc(fails, func(e error) bool { return e == nil })
	out, bad := d.merge(slices.Concat(lists...), hosts)
	return out, append(errs, bad...)
}

// merge combines the sources. A config or ~/.ssh/config entry for a cloud
// server's address says how to reach that server. Otherwise every entry stays a
// row of its own: one address can lead to several machines through different
// ports or jump hosts, and mixing those up would send an action to the wrong one.
func (d *Discovery) merge(cloud []infra.Server, hosts []sshx.Target) ([]infra.Server, []error) {
	users := d.users()
	out := cloud
	byIP := map[string]int{} // cloud servers still using the default login
	for i := range out {
		s := &out[i]
		user := users[s.Account]
		if user == "" {
			user = d.cfg.SSH.User
		}
		s.SSH = sshx.Target{Host: s.IP, User: user}
		if s.IP != "" {
			byIP[s.IP] = i
		}
	}
	type addr struct {
		host string
		port int
	}
	listed := map[addr]bool{}
	for _, m := range d.cfg.Servers {
		t := sshx.Target{Host: m.Host, User: m.User, Port: m.Port, Key: m.Key}
		if t.User == "" {
			t.User = d.cfg.SSH.User
		}
		if i, ok := byIP[m.Host]; ok {
			out[i].SSH = t
			delete(byIP, m.Host)
			continue
		}
		listed[addr{m.Host, max(m.Port, 22)}] = true
		out = append(out, infra.Server{ID: "cfg/" + m.Name, Name: m.Name, Kind: m.Provider, Status: infra.Unknown, IP: m.Host, SSH: t})
	}
	for _, t := range hosts {
		if t.User == "git" { // a code host, not a server to manage
			continue
		}
		if !t.Proxied {
			if i, ok := byIP[t.Host]; ok && (t.Port == 0 || t.Port == 22) {
				out[i].SSH = t
				delete(byIP, t.Host)
				continue
			}
			if listed[addr{t.Host, max(t.Port, 22)}] {
				continue
			}
		}
		out = append(out, infra.Server{ID: "ssh/" + t.Alias, Name: t.Alias, Kind: "ssh config", Status: infra.Unknown, IP: t.Host, SSH: t})
	}
	return d.override(out)
}

// override applies the config's overrides, by "name" or "account/name".
func (d *Discovery) override(out []infra.Server) ([]infra.Server, []error) {
	var errs []error
	hide := map[string]bool{}
	for key, o := range d.cfg.Overrides {
		var hit []int
		for i, s := range out {
			if key == s.Name || s.Account != "" && key == s.Account+"/"+s.Name {
				hit = append(hit, i)
			}
		}
		if len(hit) > 1 {
			errs = append(errs, fmt.Errorf("override %q matches %d servers and was ignored; use account/name", key, len(hit)))
		}
		if len(hit) != 1 {
			continue
		}
		s := &out[hit[0]]
		hide[s.ID] = o.Hide
		s.SSH = adjust(s.SSH, o)
	}
	return slices.DeleteFunc(out, func(s infra.Server) bool { return hide[s.ID] }), errs
}

// adjust changes a target. An alias stays one, keeping its jump host and keys.
func adjust(t sshx.Target, o config.Override) sshx.Target {
	if t.Alias == "" {
		t.Host, t.User = cmp.Or(o.Host, t.Host), cmp.Or(o.User, t.User)
		t.Port, t.Key = cmp.Or(o.Port, t.Port), cmp.Or(o.Key, t.Key)
		return t
	}
	if o.Host != "" {
		t.Host = o.Host
		t.Opts = append(t.Opts, "-o", "HostName="+o.Host)
	}
	if o.User != "" {
		t.User = o.User
		t.Opts = append(t.Opts, "-o", "User="+o.User)
	}
	if o.Port != 0 {
		t.Port = o.Port
		t.Opts = append(t.Opts, "-o", fmt.Sprintf("Port=%d", o.Port))
	}
	if o.Key != "" {
		t.Opts = append(t.Opts, "-o", "IdentityFile="+o.Key)
	}
	return t
}

// App holds the long-lived pieces.
type App struct {
	cfg  config.Config
	disc *Discovery
	svcs []services.Service
	warn []string
	ssh  *sshx.Client
}

func New(cfg config.Config) (*App, error) {
	ssh, err := sshx.New(config.Home())
	if err != nil {
		return nil, err
	}
	a := &App{cfg: cfg, ssh: ssh}
	a.disc = &Discovery{cfg: cfg, sshHosts: func() []sshx.Target { return sshx.ConfigHosts(cfg.SSH.Ignore) }}
	for _, acc := range cfg.Accounts {
		token, err := config.Token(acc)
		if err != nil {
			a.warn = append(a.warn, acc.Name+": "+err.Error())
			continue
		}
		p, s, err := connect(acc, token)
		switch {
		case err != nil:
			a.warn = append(a.warn, acc.Name+": "+err.Error())
		case p != nil:
			a.disc.providers = append(a.disc.providers, p)
		default:
			a.svcs = append(a.svcs, s)
		}
	}
	return a, nil
}

func (a *App) Close() { a.ssh.Close() }

func (a *App) Backend(ctx context.Context, version string) (tui.Backend, error) {
	st, err := store.New(config.Home())
	if err != nil {
		return tui.Backend{}, err
	}
	var cached []infra.Server
	st.Load("servers", &cached)
	a.disc.last = map[string][]infra.Server{}
	for _, s := range cached {
		if s.Account != "" {
			a.disc.last[s.Account] = append(a.disc.last[s.Account], s)
		}
	}
	find := func(s infra.Server) infra.Provider {
		for _, p := range a.disc.providers {
			if s.Account != "" && p.Account() == s.Account {
				return p
			}
		}
		return nil
	}
	b := tui.Backend{
		Config:  a.cfg,
		Store:   st,
		Servers: a.disc.List,
		Powers:  func(s infra.Server) []infra.Power { return infra.PowersOf(find(s)) },
		Power: func(ctx context.Context, s infra.Server, p infra.Power) error {
			if pr := find(s); pr != nil {
				return pr.Do(ctx, s, p)
			}
			return fmt.Errorf("no provider account for %s", s.Name)
		},
		RebootOS: func(ctx context.Context, t sshx.Target) error { return ops.RebootOS(ctx, a.ssh, t) },
		Metrics: func(ctx context.Context, t sshx.Target) (inspect.Metrics, error) {
			return inspect.Collect(ctx, a.ssh, t)
		},
		Details: func(ctx context.Context, t sshx.Target) (inspect.Details, error) {
			return inspect.Inspect(ctx, a.ssh, t, a.cfg.Logs)
		},
		Follow: func(ctx context.Context, t sshx.Target, src inspect.LogSource) (<-chan string, func() error, error) {
			return ops.Follow(ctx, a.ssh, t, src, 300)
		},
		ServiceAction: func(ctx context.Context, t sshx.Target, unit, verb string) (string, error) {
			return ops.ServiceAction(ctx, a.ssh, t, unit, verb)
		},
		ContainerAction: func(ctx context.Context, t sshx.Target, c inspect.Container, verb string) (string, error) {
			return ops.ContainerAction(ctx, a.ssh, t, c, verb)
		},
		Command:  a.ssh.Command,
		Shell:    a.ssh.Shell,
		Services: a.svcs,
		Warnings: a.warn,
	}
	if u, err := selfupdate.New(version); err == nil && u.Known() {
		b.UpdateAvailable = u.Available
	}
	if len(a.cfg.GitHub.Orgs) > 0 {
		if token, err := github.Token(ctx); err != nil {
			b.Warnings = append(b.Warnings, err.Error())
		} else {
			b.GitHub = github.New(token)
		}
	}
	return b, nil
}

// found sums up a list of servers. What is missing usually points at a wrong
// field in a provider file.
func found(l []infra.Server) string {
	out := fmt.Sprintf("%d servers", len(l))
	for _, x := range []struct {
		what string
		miss func(infra.Server) bool
	}{
		{"without a public address", func(s infra.Server) bool { return s.IP == "" }},
		{"with an unknown status", func(s infra.Server) bool { return s.Status == infra.Unknown }},
	} {
		n := 0
		for _, s := range l {
			if x.miss(s) {
				n++
			}
		}
		if n > 0 {
			out += fmt.Sprintf(", %d %s", n, x.what)
		}
	}
	return out
}

// CLI returns what the command line needs. The app is built on first use, so
// "omega auth add" works even when another account is broken.
func CLI(version string) cli.Deps {
	build := sync.OnceValues(func() (*App, error) {
		cfg, err := config.Load()
		if err != nil {
			return nil, err
		}
		return New(cfg)
	})
	updater := sync.OnceValues(func() (*selfupdate.Updater, error) { return selfupdate.New(version) })
	return cli.Deps{
		Version: selfupdate.Version(version),
		Update: func(ctx context.Context, w io.Writer) error {
			u, err := updater()
			if err != nil {
				return err
			}
			return u.Update(ctx, w)
		},
		UpdateAvailable: func(ctx context.Context) (bool, error) {
			u, err := updater()
			if err != nil {
				return false, err
			}
			return u.Available(ctx)
		},
		Verify: func(ctx context.Context, acc config.Account, token string) (string, error) {
			p, s, err := connect(acc, token)
			if err != nil {
				return "", err
			}
			if s != nil {
				l, err := s.List(ctx)
				return fmt.Sprintf("%d items", len(l)), err
			}
			l, err := p.List(ctx)
			return found(l), err
		},
		Servers: func(ctx context.Context) ([]infra.Server, []error) {
			a, err := build()
			if err != nil {
				return nil, []error{err}
			}
			l, errs := a.disc.List(ctx)
			for _, w := range a.warn {
				errs = append(errs, fmt.Errorf("%s", w))
			}
			return l, errs
		},
		GitHubLogin: func(ctx context.Context) (string, error) {
			t, err := github.Token(ctx)
			if err != nil {
				return "", err
			}
			return github.New(t).Viewer(ctx)
		},
		Probe: func(ctx context.Context, t sshx.Target) error {
			a, err := build()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			_, err = a.ssh.Script(ctx, t, "true\n")
			return err
		},
	}
}
