package app

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/sshx"
)

func names(l []infra.Server) map[string]infra.Server {
	m := map[string]infra.Server{}
	for _, s := range l {
		m[s.ID] = s
	}
	return m
}

func TestMerge(t *testing.T) {
	d := &Discovery{cfg: config.Config{
		SSH:       config.SSH{User: "root"},
		Accounts:  []config.Account{{Name: "hz", Type: "hetzner"}, {Name: "do", Type: "digitalocean", SSHUser: "deploy"}},
		Servers:   []config.Manual{{Name: "legacy", Host: "9.9.9.9", Port: 2222}},
		Overrides: map[string]config.Override{"secret": {Hide: true}, "web": {Port: 2200}},
	}}
	l, errs := d.merge([]infra.Server{
		{ID: "hz/1", Name: "web", Account: "hz", IP: "1.1.1.1"},
		{ID: "do/2", Name: "api", Account: "do", IP: "2.2.2.2"},
		{ID: "hz/3", Name: "secret", Account: "hz", IP: "3.3.3.3"},
	}, []sshx.Target{{Alias: "my-web", Host: "1.1.1.1", User: "admin", Port: 22}, {Alias: "other", Host: "4.4.4.4"}})
	got := names(l)
	if len(got) != 4 || len(errs) != 0 {
		t.Fatalf("want web, api, legacy, other; got %v %v", got, errs)
	}
	if s := got["hz/1"].SSH; s.Alias != "my-web" || !slices.Equal(s.Opts, []string{"-o", "Port=2200"}) {
		t.Errorf("an override must keep the alias: %+v", s)
	}
	if s := got["do/2"].SSH; s.User != "deploy" || s.Host != "2.2.2.2" {
		t.Errorf("account ssh_user: %+v", s)
	}
	if s := got["cfg/legacy"].SSH; s.User != "root" || s.Port != 2222 {
		t.Errorf("manual server: %+v", s)
	}
}

// Different machines that share an address or a name must never be merged.
func TestMergeKeepsMachinesApart(t *testing.T) {
	d := &Discovery{cfg: config.Config{
		SSH: config.SSH{User: "root"},
		Servers: []config.Manual{
			{Name: "staging", Host: "5.5.5.5", Port: 2201}, {Name: "prod", Host: "5.5.5.5", Port: 2202}, {Name: "web", Host: "6.6.6.6"},
		},
		Overrides: map[string]config.Override{"app": {Host: "7.7.7.7"}, "b/solo": {Port: 99}},
	}}
	l, errs := d.merge([]infra.Server{
		{ID: "a/1", Name: "app", Account: "a", IP: "1.1.1.1"}, {ID: "b/1", Name: "app", Account: "b", IP: "2.2.2.2"},
		{ID: "b/2", Name: "solo", Account: "b", IP: "3.3.3.3"},
	}, []sshx.Target{
		{Alias: "web", Host: "8.8.8.8", Port: 22},
		{Alias: "db-a", Host: "10.0.0.9", Port: 22, Proxied: true}, {Alias: "db-b", Host: "10.0.0.9", Port: 22, Proxied: true},
		{Alias: "forge", Host: "1.1.1.1", Port: 2222, User: "x"}, {Alias: "code", Host: "1.1.1.1", Port: 22, User: "git"},
	})
	got := names(l)
	if len(l) != 10 || len(got) != 10 {
		t.Fatalf("got %d rows, %d IDs: %v", len(l), len(got), l)
	}
	if got["cfg/staging"].SSH.Port != 2201 || got["cfg/prod"].SSH.Port != 2202 {
		t.Error("staging and prod were mixed up")
	}
	if got["cfg/web"].IP == got["ssh/web"].IP {
		t.Error("two servers called web were mixed up")
	}
	if s := got["a/1"].SSH; s.Host != "1.1.1.1" || s.Port != 0 {
		t.Errorf("another service's alias or an ambiguous override took over app: %+v", s)
	}
	if len(errs) != 1 || got["b/2"].SSH.Port != 99 {
		t.Errorf("overrides: %v %+v", errs, got["b/2"].SSH)
	}
}

type flaky struct {
	infra.Provider
	fail bool
}

func (f *flaky) Account() string { return "hz" }
func (f *flaky) List(context.Context) ([]infra.Server, error) {
	if f.fail {
		return nil, errors.New("down")
	}
	return []infra.Server{{ID: "hz/1", Name: "web", Account: "hz", IP: "1.1.1.1"}}, nil
}

func TestAnOutageKeepsKnownServers(t *testing.T) {
	p := &flaky{}
	d := &Discovery{cfg: config.Config{SSH: config.SSH{User: "root", ImportConfig: true}}, providers: []infra.Provider{p},
		sshHosts: func() []sshx.Target { return []sshx.Target{{Alias: "w", Host: "1.1.1.1", Port: 22}} }}
	for _, p.fail = range []bool{false, true, true} {
		l, errs := d.List(t.Context())
		if len(l) != 1 || l[0].ID != "hz/1" || l[0].SSH.Alias != "w" || (len(errs) == 1) != p.fail {
			t.Fatalf("fail=%v: %+v %v", p.fail, l, errs)
		}
	}
}

func TestConnect(t *testing.T) {
	t.Setenv("OMEGA_HOME", t.TempDir())
	for typ, powers := range map[string]int{"hetzner": 5, "digitalocean": 5, "linode": 0, "vultr": 0} {
		p, s, err := connect(config.Account{Name: "a", Type: typ}, "x")
		if err != nil || p == nil || s != nil || p.Kind() != typ || len(infra.PowersOf(p)) != powers {
			t.Errorf("%s: %v %v %v", typ, p, s, err)
		}
	}
	if p, _, _ := connect(config.Account{Name: "a", Type: "linode", Power: true}, "x"); len(infra.PowersOf(p)) != 3 {
		t.Error("power was not turned on")
	}
	if p, s, err := connect(config.Account{Name: "a", Type: "bunny"}, "x"); p != nil || s == nil || err != nil {
		t.Error("bunny is a service")
	}
	if _, _, err := connect(config.Account{Name: "a", Type: "gone"}, "x"); err == nil {
		t.Error("connected to a provider without a file")
	}
	if infra.PowersOf(nil) != nil {
		t.Error("no provider has no power actions")
	}
}

func TestFound(t *testing.T) {
	if s := found([]infra.Server{{IP: "1.1.1.1", Status: infra.Running}, {Status: infra.Running}, {IP: "1.1.1.2", Status: infra.Unknown}}); s != "3 servers, 1 without a public address, 1 with an unknown status" {
		t.Error(s)
	}
}
