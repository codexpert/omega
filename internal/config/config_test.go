package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStarterAndAccounts(t *testing.T) {
	t.Setenv("OMEGA_HOME", t.TempDir())
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.GitHub.Orgs) != 0 || c.ReadOnly || c.SSH.User != "root" {
		t.Errorf("starter config: %+v", c)
	}
	for _, a := range []Account{{Name: "main", Type: "hetzner"}, {Name: "do", Type: "digitalocean", SSHUser: "deploy"}, {Name: "main", Type: "hetzner"}} {
		if err := SaveAccount(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveAccount(Account{Name: "main", Type: "bunny"}); err == nil {
		t.Error("one name was allowed for two types")
	}
	if c, err = Load(); err != nil || len(c.Accounts) != 2 || c.Accounts[1].SSHUser != "deploy" {
		t.Fatalf("%+v %v", c.Accounts, err)
	}
	if b, _ := os.ReadFile(Path()); string(b) != starter {
		t.Error("config.yaml was edited")
	}
	for _, bad := range []Account{{Name: "MAIN", Type: "bunny"}, {Name: "x", Type: "nope"}, {Name: "a b", Type: "bunny"}} {
		if err := SaveAccount(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if fi, _ := os.Stat(accountsPath()); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	if err := RemoveAccount("main"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAccount("do"); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(); err != nil || len(c.Accounts) != 0 {
		t.Fatalf("%+v %v", c.Accounts, err)
	}
}

func TestServers(t *testing.T) {
	t.Setenv("OMEGA_HOME", t.TempDir())
	if err := os.WriteFile(Path(), []byte("servers: [{name: old, host: 203.0.113.1}] # mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AddServer(Manual{Name: "new", Host: "203.0.113.2", Port: 2222}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old", "new"} {
		if err := AddServer(Manual{Name: name, Host: "x"}); err == nil {
			t.Errorf("added a second %q", name)
		}
	}
	c, err := Load()
	if err != nil || len(c.Servers) != 2 || c.Servers[1].Port != 2222 {
		t.Fatalf("%+v %v", c.Servers, err)
	}
	if b, _ := os.ReadFile(Path()); string(b) != "servers: [{name: old, host: 203.0.113.1}] # mine\n" {
		t.Error("config.yaml was edited")
	}
	// The same name in both files is an error that "server remove" can solve.
	os.WriteFile(Path(), []byte("servers: [{name: new, host: 203.0.113.1}]\n"), 0o600)
	if _, err := Load(); err == nil {
		t.Error("one name for two servers")
	}
	if ok, err := RemoveServer("new"); !ok || err != nil {
		t.Error(ok, err)
	}
	if ok, err := RemoveServer("new"); ok || err != nil {
		t.Error("removed twice", err)
	}
	if c, err := Load(); err != nil || len(c.Servers) != 1 {
		t.Errorf("%+v %v", c.Servers, err)
	}
}

func TestProviderFileAccounts(t *testing.T) {
	t.Setenv("OMEGA_HOME", t.TempDir())
	os.MkdirAll(ProvidersDir(), 0o700)
	file := filepath.Join(ProvidersDir(), "acme.yaml")
	os.WriteFile(file, nil, 0o600)
	os.WriteFile(filepath.Join(ProvidersDir(), "hetzner.yaml"), nil, 0o600)
	if l := Types(); !slices.Contains(l, "acme") || !slices.Contains(l, "linode") || len(slices.Compact(slices.Sorted(slices.Values(l)))) != len(l) {
		t.Errorf("types %v", l)
	}
	if err := SaveAccount(Account{Name: "a", Type: "acme", Power: true}); err != nil {
		t.Fatal(err)
	}
	// Losing one file must not stop everything else.
	os.Remove(file)
	if c, err := Load(); err != nil || len(c.Accounts) != 1 || !c.Accounts[0].Power {
		t.Errorf("%+v %v", c.Accounts, err)
	}
	if err := RemoveAccount("a"); err != nil {
		t.Error(err)
	}
}

func TestParseRejects(t *testing.T) {
	for _, s := range []string{
		"read_onyl: true",
		"logs: ['/var/log/$(id)']", "logs: ['relative.log']", "refresh: {metrics: 1s}", "servers: [{name: x}]",
		"servers: [{name: x, host: a}, {name: x, host: b}]",
	} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}
