package ops

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/sshx"
)

type fake struct {
	sent []string
	out  string
	err  error
}

func (f *fake) Script(_ context.Context, _ sshx.Target, s string) (string, error) {
	f.sent = append(f.sent, s)
	return f.out, f.err
}

func (f *fake) Command(context.Context, sshx.Target, string) (string, error) {
	panic("unused")
}

func (f *fake) Stream(_ context.Context, _ sshx.Target, c string) (<-chan string, func() error, error) {
	f.sent = append(f.sent, c)
	return nil, nil, nil
}

var bg = context.Background()
var tg sshx.Target

const hostile = `-x'; touch /tmp/pwn; $(id) #`
const quoted = `'-x'\''; touch /tmp/pwn; $(id) #'`

func TestFollowCommands(t *testing.T) {
	for _, c := range []struct {
		src  inspect.LogSource
		tail int
		want string
	}{
		{inspect.LogSource{Kind: "journal"}, 100, "exec journalctl -f --no-pager -o short-iso -n 100"},
		{inspect.LogSource{Kind: "journal", ErrOnly: true}, -1, "exec journalctl -f --no-pager -o short-iso -n 0 -p err"},
		{inspect.LogSource{Kind: "unit", Name: "nginx.service", ErrOnly: true}, 5, "exec journalctl -f --no-pager -o short-iso -n 5 --unit='nginx.service' -p err"},
		{inspect.LogSource{Kind: "container", Engine: "docker", Name: "web", Sudo: true}, 9, "exec docker logs -f --tail 9 -- 'web'"},
		{inspect.LogSource{Kind: "container", Engine: "docker", Name: "web"}, 9, `if [ -n "$SUDO_USER" ]; then exec sudo -n -H -u "$SUDO_USER" env XDG_RUNTIME_DIR="/run/user/$SUDO_UID" docker logs -f --tail 9 -- 'web'; fi; exec docker logs -f --tail 9 -- 'web'`},
		{inspect.LogSource{Kind: "container", Engine: "podman", Name: hostile, Sudo: true}, 9, "exec podman logs -f --tail 9 -- " + quoted},
		{inspect.LogSource{Kind: "file", Name: hostile}, 9, "exec tail -n 9 -F -- " + quoted},
	} {
		f := &fake{}
		if _, _, err := Follow(bg, f, tg, c.src, c.tail); err != nil {
			t.Fatal(err)
		}
		if f.sent[0] != c.want {
			t.Errorf("got  %s\nwant %s", f.sent[0], c.want)
		}
	}
}

func TestRejected(t *testing.T) {
	f := &fake{}
	for _, src := range []inspect.LogSource{
		{Kind: "unit"},
		{Kind: "unit", Name: hostile},
		{Kind: "journal", Name: "*"},
		{Kind: "container", Engine: "rm -rf /;", Name: "a"},
		{Kind: "container", Engine: "docker"},
		{Kind: "file"},
		{Kind: "file", Name: "a\x00b"},
		{Kind: "nope", Name: "a"},
	} {
		if _, _, err := Follow(bg, f, tg, src, 1); err == nil {
			t.Errorf("Follow accepted %+v", src)
		}
	}
	for _, u := range []string{"", "*", "ssh?", "[a]", hostile, "a b", "a\nb"} {
		if _, err := ServiceAction(bg, f, tg, u, "stop"); err == nil {
			t.Errorf("unit %q accepted", u)
		}
	}
	for _, v := range []string{"", "mask", "stop;id", "--now"} {
		if _, err := ServiceAction(bg, f, tg, "a.service", v); err == nil {
			t.Errorf("service verb %q accepted", v)
		}
		if _, err := ContainerAction(bg, f, tg, inspect.Container{ID: "a", Engine: "docker"}, v); err == nil {
			t.Errorf("container verb %q accepted", v)
		}
	}
	if _, err := ContainerAction(bg, f, tg, inspect.Container{ID: "a", Engine: "sh"}, "stop"); err == nil {
		t.Error("engine accepted")
	}
	if len(f.sent) != 0 {
		t.Errorf("sent %q", f.sent)
	}
}

func TestServiceScripts(t *testing.T) {
	want := `export LC_ALL=C
S=
[ "$(id -u)" = 0 ] || S='sudo -n'
o=$($S systemctl stop -- '-.mount' 2>&1); r=$?
printf '%s\n' "$o"
echo "omega:done $r"
`
	if got := serviceScript("-.mount", "stop"); got != want {
		t.Errorf("got\n%s", got)
	}
	got := serviceScript("a@b.service", "restart")
	for _, line := range []string{
		"o=$($S systemctl restart -- 'a@b.service' 2>&1); r=$?\n",
		"systemctl show -p ActiveState --value -- 'a@b.service'",
		"$S journalctl --no-pager -o short-iso -n 20 --unit='a@b.service' 2>&1",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("missing %q in\n%s", line, got)
		}
	}
}

func TestServiceResults(t *testing.T) {
	for _, c := range []struct{ out, text, err string }{
		{"\nomega:done 0\n", "", ""},
		{"sudo: a password is required\nomega:done 1\n", "sudo: a password is required", errSudo.Error()},
		{"Job failed.\nSee the log.\nomega:done 1 failed\nboom\n", "Job failed.\nSee the log.\nboom", "restart a.service failed: Job failed."},
		{"\nomega:done 0 activating\nboom\n", "boom", "a.service did not stay up (activating); see its log"},
		{"", "", "restart a.service: no result from server; check the unit"},
	} {
		f := &fake{out: c.out}
		text, err := ServiceAction(bg, f, tg, "a.service", "restart")
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if text != c.text || msg != c.err || len(f.sent) != 1 {
			t.Errorf("%q: got %q, %q", c.out, text, msg)
		}
	}
}

func TestContainerAction(t *testing.T) {
	f := &fake{out: "web\n"}
	out, err := ContainerAction(bg, f, tg, inspect.Container{ID: hostile, Engine: "docker"}, "restart")
	if err != nil || out != "web" {
		t.Fatal(out, err)
	}
	if !strings.Contains(f.sent[0], "o=$(docker restart -- "+quoted+" 2>&1); r=$?") ||
		!strings.Contains(f.sent[0], "o=$(sudo -n docker restart -- "+quoted+" 2>&1)") {
		t.Error(f.sent[0])
	}
	f = &fake{out: "sudo: a password is required\n", err: &sshx.Error{Kind: sshx.Failed, Msg: "exit status 1"}}
	if _, err := ContainerAction(bg, f, tg, inspect.Container{Name: "web", Engine: "podman"}, "stop"); !errors.Is(err, errSudo) {
		t.Error(err)
	}
}

// A journal that cannot be read must not turn the result into a transport error.
func TestServiceScriptExitsZero(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"sudo":       "echo 'sudo: a password is required' >&2; exit 1",
		"systemctl":  "echo inactive",
		"id":         "echo 1000",
		"sleep":      ":",
		"journalctl": "exit 1",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "-s")
	cmd.Stdin = strings.NewReader(serviceScript("a.service", "start"))
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), marker+"1 inactive") {
		t.Errorf("%q %v", out, err)
	}
}

// Runs the real script against a stub engine to count what is sent.
func TestContainerSudoFallback(t *testing.T) {
	for msg, calls := range map[string]int{
		"permission denied while trying to connect to the Docker daemon socket": 2,
		"OCI runtime create failed: exec: permission denied":                    1,
	} {
		dir := t.TempDir()
		log := filepath.Join(dir, "log")
		for name, body := range map[string]string{
			"docker": "echo \"$*\" >>" + log + "; echo '" + msg + "'; exit 1",
			"sudo":   `shift; exec "$@"`,
			"id":     "echo 1000",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("sh", "-s")
		cmd.Stdin = strings.NewReader(containerScript("docker", "-a b", "stop", false))
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
		if err := cmd.Run(); err == nil {
			t.Error("want failure")
		}
		b, _ := os.ReadFile(log)
		if want := strings.Repeat("stop -- -a b\n", calls); string(b) != want {
			t.Errorf("%s: ran %q", msg, b)
		}
	}
}

func TestRebootOS(t *testing.T) {
	for _, c := range []struct {
		out  string
		kind sshx.Kind
		ok   bool
	}{
		{rebooting + "\nConnection closed", sshx.Unreachable, true},
		{"connect: refused", sshx.Unreachable, false},
		{rebooting + "\nsudo: a password is required", sshx.Failed, false},
		{"", sshx.Auth, false},
	} {
		f := &fake{out: c.out, err: &sshx.Error{Kind: c.kind, Msg: "x"}}
		if err := RebootOS(bg, f, tg); (err == nil) != c.ok || len(f.sent) != 1 {
			t.Errorf("%q: %v", c.out, err)
		}
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	f := &fake{out: rebooting, err: &sshx.Error{Kind: sshx.Unreachable, Msg: "timed out"}}
	if RebootOS(ctx, f, tg) == nil {
		t.Error("cancel counted as success")
	}
}
