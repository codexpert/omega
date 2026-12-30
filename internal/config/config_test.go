package config

import (
	"os"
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
