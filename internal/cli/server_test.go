package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/sshx"
)

func TestServerAdd(t *testing.T) {
	key := filepath.Join(t.TempDir(), "id")
	os.WriteFile(key, nil, 0o600)
	for _, tt := range []struct {
		args string
		want config.Manual
		ssh  string
	}{
		{"203.0.113.20", config.Manual{Host: "203.0.113.20"}, "root@203.0.113.20"},
		{"ploi@example.com", config.Manual{Host: "example.com", User: "ploi"}, "ploi@example.com"},
		{"ploi@example.com:2222 --provider ovh", config.Manual{Host: "example.com", User: "ploi", Port: 2222, Provider: "ovh"}, "ploi@example.com:2222"},
		{"--port=2222 --key " + key + " example.com", config.Manual{Host: "example.com", Port: 2222, Key: key}, "root@example.com:2222"},
		{"example.com:22", config.Manual{Host: "example.com"}, "root@example.com"},
		{"2001:db8::1", config.Manual{Host: "2001:db8::1"}, "root@2001:db8::1"},
		{"me@[2001:db8::1]:2200", config.Manual{Host: "2001:db8::1", User: "me", Port: 2200}, "me@2001:db8::1:2200"},
	} {
		f := newFake(t)
		var asked sshx.Target
		f.d.Probe = func(_ context.Context, t sshx.Target) error { asked = t; return nil }
		out := f.run(t, 0, append([]string{"server", "add", "db"}, strings.Fields(tt.args)...)...)
		c, err := config.Load()
		tt.want.Name = "db"
		if err != nil || len(c.Servers) != 1 || c.Servers[0] != tt.want || asked.String() != tt.ssh || !strings.Contains(out, "the login works") {
			t.Errorf("%s: %+v %v, asked %s\n%s", tt.args, c.Servers, err, asked, out)
		}
	}
}

func TestServerAddRejects(t *testing.T) {
	f := newFake(t)
	f.d.Probe = func(context.Context, sshx.Target) error { t.Error("logged in"); return nil }
	for _, args := range []string{
		"", "db", "db a b", "db -oProxyCommand=id", "db root@-oProxyCommand=id", "db -x@host", "db a;b", "db host:", "db host:0", "db host:99999", "db host:22 --port 23",
		"db [::1", "db [::1]x", "-db host", "a/b host", "db host --port", "db host --port --key", "db host --nope", "db host --no-check=1",
	} {
		f.run(t, 2, append([]string{"server", "add"}, strings.Fields(args)...)...)
	}
	f.run(t, 1, "server", "add", "db", "host", "--key", "/nope")
	f.run(t, 1, "server", "add", "db", "host", "--key", "id.pub")
	f.run(t, 2, "server")
	if c, _ := config.Load(); len(c.Servers) != 0 {
		t.Errorf("saved %v", c.Servers)
	}
}

func TestServerAddLogin(t *testing.T) {
	for name, tt := range map[string]struct {
		err   error
		saved bool
		want  string
	}{
		"new server":  {&sshx.Error{Kind: sshx.HostKey, Msg: "host key not trusted yet; press s to log in once"}, true, "ssh -p 2222 root@example.com"},
		"changed key": {&sshx.Error{Kind: sshx.HostKey, Msg: "host key has CHANGED; check before connecting"}, false, "CHANGED"},
		"refused":     {&sshx.Error{Kind: sshx.Auth, Msg: "login refused"}, false, "--no-check"},
		"other":       {errors.New("no route"), false, "nothing was saved"},
	} {
		f := newFake(t)
		f.d.Probe = func(context.Context, sshx.Target) error { return tt.err }
		code := 1
		if tt.saved {
			code = 0
		}
		out := f.run(t, code, "server", "add", "db", "example.com:2222")
		if c, _ := config.Load(); (len(c.Servers) == 1) != tt.saved || !strings.Contains(out, tt.want) {
			t.Errorf("%s: %v\n%s", name, c.Servers, out)
		}
	}

	f := newFake(t)
	f.d.Probe = func(context.Context, sshx.Target) error { t.Error("checked"); return nil }
	f.run(t, 0, "server", "add", "db", "example.com", "--no-check")
	f.run(t, 1, "server", "add", "db", "example.org", "--no-check")
	f.run(t, 0, "server", "remove", "db")
	f.run(t, 1, "server", "remove", "db")
}

func TestProviderFiles(t *testing.T) {
	f := newFake(t)
	if out := f.run(t, 0, "providers"); !strings.Contains(out, "linode") || !strings.Contains(out, "digitalocean") || strings.Contains(out, "bunny") {
		t.Error(out)
	}
	out := f.run(t, 0, "providers", "show", "linode")
	f.run(t, 1, "providers", "show", "hetzner")
	f.run(t, 1, "providers", "show", "../accounts")
	f.run(t, 2, "providers", "nope")

	// The printed example works as a starting point.
	os.MkdirAll(config.ProvidersDir(), 0o700)
	file := filepath.Join(config.ProvidersDir(), "acme.yaml")
	os.WriteFile(file, []byte(strings.Replace(out, "title: Linode", "title: Acme", 1)), 0o600)
	add := func(args ...string) string {
		f.d.Stdin = strings.NewReader(secret)
		return f.run(t, 0, append([]string{"auth", "add", "acme", "mine"}, args...)...)
	}
	if out := add(); !strings.Contains(out, "Personal Access Token") || !strings.Contains(out, "are off") || f.accounts(t)[0].Power {
		t.Error(out)
	}
	if out := add("--power"); !strings.Contains(out, "are on") || !f.accounts(t)[0].Power {
		t.Error(out)
	}
	if add(); !f.accounts(t)[0].Power {
		t.Error("a new token turned power actions off")
	}
	if add("--no-power"); f.accounts(t)[0].Power {
		t.Error("power actions stayed on")
	}
	f.run(t, 2, "auth", "add", "hetzner", "hz", "--power")

	os.WriteFile(file, []byte("api: http://x\n"), 0o600)
	if out := f.run(t, 1, "providers"); !strings.Contains(out, "BROKEN") || !strings.Contains(out, "vultr") {
		t.Error(out)
	}
	f.run(t, 1, "auth", "add", "acme", "other")
}
