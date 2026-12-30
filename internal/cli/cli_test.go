package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/sshx"
)

const secret = "s3cr3t-token-value"

type fake struct {
	out, errb strings.Builder
	keys      map[string]string
	verified  int
	verifyErr error
	d         Deps
}

func newFake(t *testing.T) *fake {
	t.Setenv("OMEGA_HOME", t.TempDir())
	f := &fake{keys: map[string]string{}}
	f.d = Deps{
		Stdin: strings.NewReader(secret + "\n"), Stdout: &f.out, Stderr: &f.errb,
		Verify: func(_ context.Context, _ config.Account, token string) (string, error) {
			f.verified++
			if token != secret {
				return "", errors.New("wrong token passed")
			}
			return "4 servers", f.verifyErr
		},
		Servers:     func(context.Context) ([]infra.Server, []error) { return nil, nil },
		GitHubLogin: func(context.Context) (string, error) { return "octo", nil },
		Probe:       func(context.Context, sshx.Target) error { return nil },
		Token: func(a config.Account) (string, error) {
			if v, ok := f.keys[a.Name]; ok {
				return v, nil
			}
			return "", errors.New("no token saved")
		},
		SetToken:    func(a config.Account, v string) error { f.keys[a.Name] = v; return nil },
		DeleteToken: func(a config.Account) error { delete(f.keys, a.Name); return nil },
		LookPath:    func(string) (string, error) { return "/usr/bin/ssh", nil },
		Version:     "1.2.3",
	}
	return f
}

func (f *fake) run(t *testing.T, want int, args ...string) string {
	t.Helper()
	f.out.Reset()
	f.errb.Reset()
	got := Run(args, f.d)
	all := f.out.String() + f.errb.String()
	if got != want {
		t.Fatalf("%v: exit %d, want %d\n%s", args, got, want, all)
	}
	if strings.Contains(all, secret) {
		t.Fatalf("%v printed the token:\n%s", args, all)
	}
	return all
}

func (f *fake) accounts(t *testing.T) []config.Account {
	t.Helper()
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c.Accounts
}

func TestAuthLifecycle(t *testing.T) {
	f := newFake(t)
	out := f.run(t, 0, "auth", "add", "hetzner", "prod", "--ssh-user", "deploy")
	if !strings.Contains(out, "Read & Write") || !strings.Contains(out, "4 servers") {
		t.Errorf("add output: %s", out)
	}
	want := []config.Account{{Name: "prod", Type: "hetzner", SSHUser: "deploy"}}
	if got := f.accounts(t); !slices.Equal(got, want) || f.keys["prod"] != secret {
		t.Fatalf("accounts %v, keys %v", got, f.keys)
	}
	if b, _ := os.ReadFile(config.Path()); strings.Contains(string(b), secret) {
		t.Fatal("token in config file")
	}

	// Re-adding rotates the token, keeps the user, and can change it.
	f.d.Stdin = strings.NewReader(secret)
	f.run(t, 0, "auth", "add", "hetzner", "prod")
	if got := f.accounts(t); !slices.Equal(got, want) {
		t.Fatalf("after re-add: %v", got)
	}
	f.d.Stdin = strings.NewReader(secret)
	f.run(t, 0, "auth", "add", "--ssh-user=ops", "hetzner", "prod")
	if got := f.accounts(t); len(got) != 1 || got[0].SSHUser != "ops" {
		t.Fatalf("after user change: %v", got)
	}

	if out := f.run(t, 0, "auth", "list"); !strings.Contains(out, "prod") || !strings.Contains(out, "saved") {
		t.Errorf("list: %s", out)
	}
	f.run(t, 1, "auth", "add", "digitalocean", "prod")
	f.run(t, 0, "auth", "remove", "prod")
	if len(f.accounts(t)) != 0 || len(f.keys) != 0 {
		t.Fatalf("not removed: %v %v", f.accounts(t), f.keys)
	}
	f.run(t, 1, "auth", "remove", "prod")
}

func TestHiddenPrompt(t *testing.T) {
	f := newFake(t)
	f.d.Stdin = strings.NewReader("")
	f.d.ReadPassword = func() (string, error) { return "  " + secret + " ", nil }
	if out := f.run(t, 0, "auth", "add", "digitalocean", "do"); !strings.Contains(out, "Token (hidden)") {
		t.Errorf("no prompt: %s", out)
	}
}

func TestFailedAddSavesNothing(t *testing.T) {
	for name, setup := range map[string]func(*fake){
		"check fails": func(f *fake) { f.verifyErr = errors.New("401 for " + secret) },
		"empty":       func(f *fake) { f.d.Stdin = strings.NewReader("\n") },
		"two words":   func(f *fake) { f.d.Stdin = strings.NewReader("Bearer " + secret) },
		"keychain": func(f *fake) {
			f.d.SetToken = func(config.Account, string) error { return errors.New("locked") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			setup(f)
			f.run(t, 1, "auth", "add", "hetzner", "prod")
			if len(f.keys) != 0 || len(f.accounts(t)) != 0 {
				t.Fatalf("saved %v %v", f.keys, f.accounts(t))
			}
		})
	}
}

func TestTokenAsArgumentRejected(t *testing.T) {
	long := secret + strings.Repeat("x", 30)
	for _, args := range [][]string{
		{"auth", "add", "hetzner", "prod", secret},
		{"auth", "add", "hetzner", "prod", "--token", secret},
		{"auth", "add", "hetzner", "prod", "--token=" + secret},
		{"auth", "add", "hetzner", long},
		{"auth", "add", secret, "prod"},
		{secret},
	} {
		f := newFake(t)
		f.run(t, 2, args...)
		if f.verified != 0 || len(f.keys) != 0 {
			t.Fatalf("%v went ahead", args)
		}
	}
}

func TestGuides(t *testing.T) {
	for _, typ := range append([]string{"hetzner", "digitalocean", "cloudflare", "bunny", "postmark", "postshiba"}, config.AccountTypes...) {
		if guides[typ] == "" {
			t.Errorf("no guidance for %s", typ)
		}
	}
}

func TestDoctor(t *testing.T) {
	f := newFake(t)
	f.d.Servers = func(context.Context) ([]infra.Server, []error) {
		t.Error("listed servers without --ssh")
		return nil, nil
	}
	f.d.Probe = func(context.Context, sshx.Target) error { t.Error("probed without --ssh"); return nil }
	f.run(t, 0, "auth", "add", "hetzner", "prod")
	if out := f.run(t, 0, "doctor"); !strings.Contains(out, "octo") || !strings.Contains(out, "4 servers") {
		t.Errorf("doctor: %s", out)
	}
	delete(f.keys, "prod")
	if out := f.run(t, 1, "doctor"); !strings.Contains(out, "FAIL  hetzner prod") {
		t.Errorf("doctor: %s", out)
	}
}

func TestDoctorSSH(t *testing.T) {
	f := newFake(t)
	f.d.Servers = func(context.Context) ([]infra.Server, []error) {
		return []infra.Server{
			{Name: "web", SSH: sshx.Target{Host: "web"}},
			{Name: "new", SSH: sshx.Target{Host: "new"}},
			{Name: "off", Status: infra.Stopped, SSH: sshx.Target{Host: "off"}},
		}, nil
	}
	f.d.Probe = func(_ context.Context, target sshx.Target) error {
		switch target.Host {
		case "off":
			t.Error("probed a stopped server")
		case "new":
			return &sshx.Error{Kind: sshx.HostKey, Msg: "host key not trusted yet; press s to log in once"}
		}
		return nil
	}
	out := f.run(t, 1, "doctor", "--ssh")
	for _, want := range []string{"ok    ssh web", "FAIL  ssh new: host key not trusted yet; log in once with ssh", "ssh off: skipped"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDoctorBrokenBasics(t *testing.T) {
	f := newFake(t)
	f.d.LookPath = func(string) (string, error) { return "", errors.New("ssh not found") }
	f.d.GitHubLogin = func(context.Context) (string, error) { return "", errors.New("run: gh auth login") }
	os.WriteFile(config.Path(), []byte("nonsense: true\n"), 0o600)
	out := f.run(t, 1, "doctor")
	for _, want := range []string{"FAIL  config", "FAIL  ssh", "FAIL  github: run: gh auth login"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestServers(t *testing.T) {
	f := newFake(t)
	if out := f.run(t, 0, "servers", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("empty json: %q", out)
	}
	f.d.Servers = func(context.Context) ([]infra.Server, []error) {
		return []infra.Server{{Name: "web\x1b[2J", IP: "203.0.113.5", Status: infra.Running}}, []error{errors.New("do: unauthorized")}
	}
	out := f.run(t, 1, "servers")
	if !strings.Contains(out, "203.0.113.5") || !strings.Contains(out, "do: unauthorized") || strings.Contains(out, "\x1b") {
		t.Errorf("table: %q", out)
	}
	f.run(t, 1, "servers", "--json")
	var got []infra.Server
	if err := json.Unmarshal([]byte(f.out.String()), &got); err != nil || len(got) != 1 {
		t.Errorf("json: %v %s", err, f.out.String())
	}
}

func TestUpdateCommand(t *testing.T) {
	f := newFake(t)
	updated, found := 0, true
	f.d.Update = func(_ context.Context, w io.Writer) error { updated++; fmt.Fprintln(w, "Building"); return nil }
	f.d.UpdateAvailable = func(context.Context) (bool, error) { return found, nil }
	if out := f.run(t, 0, "update", "--check"); !strings.Contains(out, "omega update") || updated != 0 {
		t.Errorf("check: %q, updated %d", out, updated)
	}
	found = false
	if out := f.run(t, 0, "update", "--check"); !strings.Contains(out, "up to date") {
		t.Errorf("check: %q", out)
	}
	if out := f.run(t, 0, "update"); !strings.Contains(out, "Building") || updated != 1 {
		t.Errorf("update: %q, updated %d", out, updated)
	}
	f.run(t, 2, "update", "--force")
	f.d.Update = func(context.Context, io.Writer) error { return errors.New("does not build") }
	if out := f.run(t, 1, "update"); !strings.Contains(out, "does not build") {
		t.Errorf("failed update: %q", out)
	}
}

func TestSimpleCommands(t *testing.T) {
	f := newFake(t)
	if out := f.run(t, 0, "config"); strings.TrimSpace(out) != config.Path() {
		t.Errorf("config: %q", out)
	}
	if out := f.run(t, 0, "version"); out != "omega 1.2.3\n" {
		t.Errorf("version: %q", out)
	}
	f.run(t, 0, "help")
	f.run(t, 0)
	f.run(t, 2, "servers", "--yaml")
	f.run(t, 2, "auth")
}
