// Package vps_test drives the real ssh client against throwaway containers.
//
//	OMEGA_DOCKER=1 go test ./test/vps/
package vps_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/ops"
	"github.com/codexpert/omega/internal/sshx"
)

var (
	tmp, key, image string
	bg              = context.Background()
)

func TestMain(m *testing.M) {
	if os.Getenv("OMEGA_DOCKER") != "1" {
		fmt.Println("skipping: set OMEGA_DOCKER=1")
		return
	}
	os.Exit(run(m))
}

func run(m *testing.M) int {
	// Short path: macOS limits unix socket names to 104 bytes.
	var err error
	if tmp, err = os.MkdirTemp("/tmp", "ovps"); err != nil {
		panic(err)
	}
	defer os.RemoveAll(tmp)
	key = keygen("id")
	image = "omega-vps-test:" + strconv.Itoa(os.Getpid())
	if out, err := exec.Command("docker", "build", "-q", "-t", image, ".").CombinedOutput(); err != nil {
		fmt.Printf("docker build: %v\n%s", err, out)
		return 1
	}
	defer exec.Command("docker", "rmi", image).Run()
	return m.Run()
}

func keygen(name string) string {
	dir, err := os.MkdirTemp(tmp, "k")
	if err != nil {
		panic(err)
	}
	p := filepath.Join(dir, name)
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", p).CombinedOutput(); err != nil {
		panic(string(out))
	}
	return p
}

type server struct {
	id, known string
	port      int
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s server) sh(t *testing.T, script string) string {
	t.Helper()
	return docker(t, "exec", s.id, "sh", "-c", script)
}

func start(t *testing.T, opts []string, cmd ...string) server {
	t.Helper()
	args := append([]string{"run", "-d", "--label", "omega-vps-test", "-p", "127.0.0.1::22"}, opts...)
	s := server{id: docker(t, append(append(args, image), cmd...)...)}
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "20", s.id).CombinedOutput()
			t.Logf("container log:\n%s", out)
		}
		exec.Command("docker", "rm", "-f", "-v", s.id).Run()
	})
	_, p, err := net.SplitHostPort(docker(t, "port", s.id, "22/tcp"))
	if err != nil {
		t.Fatal(err)
	}
	s.port, _ = strconv.Atoi(p)

	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	s.sh(t, `umask 077; for h in /root /home/deploy /home/plain /home/asker; do
mkdir -p $h/.ssh && echo '`+strings.TrimSpace(string(pub))+`' > $h/.ssh/authorized_keys
u=$(stat -c %U $h); chown -R $u $h/.ssh; chmod 700 $h/.ssh; done; touch /var/log/container.log`)
	s.known = fmt.Sprintf("[127.0.0.1]:%d %s\n", s.port, s.sh(t, "cat /etc/ssh/ssh_host_ed25519_key.pub"))

	c := client(t, s.known)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		_, err := c.Command(bg, s.target("root"), "true")
		if err == nil {
			return s
		}
		if time.Now().After(end) {
			t.Fatal("sshd never answered: ", err)
		}
	}
}

func (s server) target(user string) sshx.Target {
	return sshx.Target{Host: "127.0.0.1", Port: s.port, User: user, Key: key}
}

// client is isolated from the user's ssh config, agent, keys and known_hosts.
// Each gets its own socket dir, so none rides on another's connection.
func client(t *testing.T, knownHosts string) *sshx.Client {
	t.Helper()
	home, err := os.MkdirTemp(tmp, "c")
	if err != nil {
		t.Fatal(err)
	}
	known := filepath.Join(home, "known")
	if err := os.WriteFile(known, []byte(knownHosts), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := sshx.New(home)
	if err != nil {
		t.Fatal(err)
	}
	c.Extra = []string{"-F", "/dev/null",
		"-o", "UserKnownHostsFile=" + known, "-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "IdentityAgent=none", "-o", "IdentitiesOnly=yes"}
	t.Cleanup(c.Close)
	return c
}

func wantKind(t *testing.T, err error, kind sshx.Kind) {
	t.Helper()
	var e *sshx.Error
	if !errors.As(err, &e) || e.Kind != kind {
		t.Errorf("want kind %d, got %v", kind, err)
	}
}

func next(t *testing.T, lines <-chan string, want string) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("stream closed before %q", want)
			}
			if strings.Contains(l, want) {
				return
			}
		case <-timeout:
			t.Fatalf("no line containing %q", want)
		}
	}
}

// eventually polls a condition on the server.
func (s server) eventually(t *testing.T, script, what string) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if exec.Command("docker", "exec", s.id, "sh", "-c", script).Run() == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s\n%s", what, s.sh(t, "ps -eo user,pid,ppid,args"))
		}
	}
}

// quietCancel follows something that says nothing more, hangs up, and checks
// that the follower matching proc is gone from the server.
func quietCancel(t *testing.T, s server, proc string, follow func(context.Context) (<-chan string, func() error, error)) {
	t.Helper()
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	lines, wait, err := follow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The bracket keeps pgrep from matching its own shell.
	pat := "pgrep -f '^([^ ]*/)?[" + proc[:1] + "]" + proc[1:] + "' >/dev/null"
	s.eventually(t, pat, "follower never started")
	cancel()
	done := time.After(10 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-lines:
		case <-done:
			t.Fatal("stream did not close after cancel")
		}
	}
	if err := wait(); err != nil {
		t.Error("wait after cancel: ", err)
	}
	s.eventually(t, "! "+pat, "left behind on the server: "+proc)
}

// No slashes, so it is also a legal file name.
const hostile = `-x'; touch pwned; $(touch pwned) #`

func TestSSH(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	c := client(t, s.known)
	root := s.target("root")

	t.Run("script and command", func(t *testing.T) {
		out, err := c.Script(bg, root, "a='x y'\necho \"$a\"\necho noise >&2")
		if err != nil || out != "x y\n" {
			t.Errorf("script: %q %v", out, err)
		}
		out, err = c.Command(bg, s.target("deploy"), "id -un; echo "+sshx.Quote(hostile))
		if err != nil || out != "deploy\n"+hostile+"\n" {
			t.Errorf("command: %q %v", out, err)
		}
	})
	t.Run("exit code", func(t *testing.T) {
		_, err := c.Command(bg, root, "exit 3")
		wantKind(t, err, sshx.Failed)
		out, err := c.Script(bg, root, "echo partial; echo broke >&2; exit 2")
		wantKind(t, err, sshx.Failed)
		if err == nil || err.Error() != "broke" || !strings.Contains(out, "partial") {
			t.Errorf("%q %v", out, err)
		}
	})
	t.Run("host key", func(t *testing.T) {
		_, err := client(t, "").Command(bg, root, "true")
		wantKind(t, err, sshx.HostKey)
		other, _ := os.ReadFile(keygen("other") + ".pub")
		_, err = client(t, fmt.Sprintf("[127.0.0.1]:%d %s", s.port, other)).Command(bg, root, "true")
		wantKind(t, err, sshx.HostKey)
		if err == nil || !strings.Contains(err.Error(), "CHANGED") {
			t.Error(err)
		}
	})
	t.Run("wrong key", func(t *testing.T) {
		bad := root
		bad.Key = keygen("bad")
		_, err := client(t, s.known).Command(bg, bad, "true")
		wantKind(t, err, sshx.Auth)
	})
	t.Run("closed port", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		shut := root
		shut.Port = l.Addr().(*net.TCPAddr).Port
		l.Close()
		_, err = c.Command(bg, shut, "true")
		wantKind(t, err, sshx.Unreachable)
	})
	t.Run("timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(bg, time.Second)
		defer cancel()
		from := time.Now()
		_, err := c.Command(ctx, root, "sleep 20")
		wantKind(t, err, sshx.Unreachable)
		if d := time.Since(from); d > 5*time.Second {
			t.Error("took ", d)
		}
	})

	for _, user := range []string{"root", "deploy", "plain"} {
		tg := s.target(user)
		t.Run("follow "+user, func(t *testing.T) {
			path := "/tmp/live-" + user + ".log"
			s.sh(t, "echo old > "+path+"; chmod 644 "+path)
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			lines, wait, err := ops.Follow(ctx, c, tg, inspect.LogSource{Kind: "file", Name: path}, 10)
			if err != nil {
				t.Fatal(err)
			}
			next(t, lines, "old")
			for i := range 3 {
				s.sh(t, fmt.Sprintf("echo live-%d >> %s", i, path))
				next(t, lines, fmt.Sprintf("live-%d", i))
			}
			// sudo is used when it needs no password.
			want := map[string]string{"root": "root", "deploy": "root", "plain": "plain"}[user]
			if got := s.sh(t, "ps -o user= -p $(pgrep -x tail)"); got != want {
				t.Errorf("tail runs as %s, want %s", got, want)
			}
			cancel()
			for range lines {
			}
			if err := wait(); err != nil {
				t.Error(err)
			}
			s.eventually(t, "! pgrep -x tail", "tail left behind")
		})
		t.Run("quiet cancel "+user, func(t *testing.T) {
			path := "/tmp/quiet-" + user
			s.sh(t, "touch "+path+"; chmod 644 "+path)
			quietCancel(t, s, "tail -n 0 -F", func(ctx context.Context) (<-chan string, func() error, error) {
				return ops.Follow(ctx, c, tg, inspect.LogSource{Kind: "file", Name: path}, 0)
			})
		})
		// The wrapper must clean up even without ops' leading exec.
		t.Run("quiet cancel bare Stream "+user, func(t *testing.T) {
			quietCancel(t, s, "tail -F /dev/null", func(ctx context.Context) (<-chan string, func() error, error) {
				return c.Stream(ctx, tg, "tail -F /dev/null")
			})
		})
	}

	t.Run("hostile path", func(t *testing.T) {
		s.sh(t, "cd /tmp && echo found-it > "+sshx.Quote("./"+hostile))
		ctx, cancel := context.WithCancel(bg)
		defer cancel()
		lines, wait, err := ops.Follow(ctx, c, root, inspect.LogSource{Kind: "file", Name: "/tmp/" + hostile}, 5)
		if err != nil {
			t.Fatal(err)
		}
		next(t, lines, "found-it")
		cancel()
		for range lines {
		}
		wait()
		if got := s.sh(t, "find /tmp /root -name pwned"); got != "" {
			t.Error("name was executed: ", got)
		}
	})
	t.Run("follow ends with error", func(t *testing.T) {
		lines, wait, err := ops.Follow(bg, c, root, inspect.LogSource{Kind: "container", Engine: "podman", Name: "web"}, 5)
		if err != nil {
			t.Fatal(err)
		}
		next(t, lines, "podman")
		for range lines {
		}
		wantKind(t, wait(), sshx.Failed)
	})
	t.Run("own containers are read as the login user", func(t *testing.T) {
		lines, _, err := ops.Follow(bg, c, s.target("deploy"), inspect.LogSource{Kind: "container", Engine: "docker", Name: "web"}, 5)
		if err != nil {
			t.Fatal(err)
		}
		next(t, lines, "permission denied") // the stub engine only lets root in
		for range lines {
		}
	})
	t.Run("containers", func(t *testing.T) {
		ct := inspect.Container{ID: "abc123", Name: "web", Engine: "docker"}
		// deploy is refused by the stub engine and must go through sudo.
		for _, user := range []string{"root", "deploy"} {
			s.sh(t, "rm -f /var/log/docker-calls")
			out, err := ops.ContainerAction(bg, c, s.target(user), ct, "restart")
			if err != nil || out != "abc123" {
				t.Errorf("%s: %q %v", user, out, err)
			}
			if got := s.sh(t, "cat /var/log/docker-calls"); got != "restart -- abc123" {
				t.Errorf("%s ran %q", user, got)
			}
		}
		for _, user := range []string{"plain", "asker"} {
			_, err := ops.ContainerAction(bg, c, s.target(user), ct, "stop")
			if err == nil || !strings.Contains(err.Error(), "sudo needs a password") {
				t.Errorf("%s: %v", user, err)
			}
		}
		quietCancel(t, s, "tail -n 5 -F /var/log/container.log", func(ctx context.Context) (<-chan string, func() error, error) {
			return ops.Follow(ctx, c, s.target("deploy"), inspect.LogSource{Kind: "container", Engine: "docker", Name: "web", Sudo: true}, 0)
		})
	})
}

func TestSystemd(t *testing.T) {
	t.Parallel()
	s := start(t, []string{
		"--cap-add", "SYS_ADMIN", "--security-opt", "writable-cgroups=true",
		"--tmpfs", "/run", "--tmpfs", "/run/lock", "--stop-signal", "SIGRTMIN+3",
	}, "/sbin/init")
	c := client(t, s.known)
	s.eventually(t, "systemctl is-system-running | grep -qE 'running|degraded'", "systemd never finished booting")

	for _, user := range []string{"root", "deploy"} {
		tg := s.target(user)
		act := func(t *testing.T, unit, verb string) (string, error) {
			t.Helper()
			ctx, cancel := context.WithTimeout(bg, 30*time.Second)
			defer cancel()
			return ops.ServiceAction(ctx, c, tg, unit, verb)
		}
		t.Run("service verbs "+user, func(t *testing.T) {
			for _, step := range []struct{ verb, check string }{
				{"start", "systemctl is-active omega-ok"},
				{"reload", "systemctl is-active omega-ok"},
				{"restart", "systemctl is-active omega-ok"},
				{"stop", "! systemctl is-active omega-ok"},
				{"enable", "systemctl is-enabled omega-ok"},
				{"disable", "! systemctl is-enabled omega-ok"},
			} {
				if out, err := act(t, "omega-ok.service", step.verb); err != nil {
					t.Fatalf("%s: %v\n%s", step.verb, err, out)
				}
				s.sh(t, step.check)
			}
			if out, err := act(t, "omega-oneshot.service", "start"); err != nil {
				t.Errorf("oneshot: %v\n%s", err, out)
			}
		})
		t.Run("service failures "+user, func(t *testing.T) {
			for unit, say := range map[string]string{
				"omega-crash.service":   "omega-crash-says-no",
				"omega-badexec.service": "omega-badexec-says-no",
			} {
				out, err := act(t, unit, "restart")
				if err == nil || !strings.Contains(out, say) {
					t.Errorf("%s: err %v, output:\n%s", unit, err, out)
				}
				t.Log(err)
				s.sh(t, "systemctl reset-failed")
			}
			if _, err := act(t, "no-such.service", "start"); err == nil || !strings.Contains(err.Error(), "not found") {
				t.Error(err)
			}
		})
		t.Run("journal "+user, func(t *testing.T) {
			for _, src := range []inspect.LogSource{
				{Kind: "journal"},
				{Kind: "journal", ErrOnly: true},
				{Kind: "unit", Name: "omega-ok.service"},
			} {
				ctx, cancel := context.WithCancel(bg)
				defer cancel()
				lines, wait, err := ops.Follow(ctx, c, tg, src, 0)
				if err != nil {
					t.Fatal(err)
				}
				s.eventually(t, "pgrep -x journalctl", "journalctl never started")
				time.Sleep(500 * time.Millisecond)
				mark := fmt.Sprintf("mark-%d", time.Now().UnixNano())
				send := "echo " + mark + " | systemd-cat -p err"
				if src.Kind == "unit" {
					// ExecReload output lands in the unit's own journal.
					mark = "omega-ok-reloaded"
					send = "systemctl start omega-ok && systemctl reload omega-ok"
				}
				s.sh(t, send)
				next(t, lines, mark)
				cancel()
				for range lines {
				}
				if err := wait(); err != nil {
					t.Error(err)
				}
				s.eventually(t, "! pgrep -x journalctl", "journalctl left behind")
			}
			quietCancel(t, s, "journalctl -f", func(ctx context.Context) (<-chan string, func() error, error) {
				return ops.Follow(ctx, c, tg, inspect.LogSource{Kind: "unit", Name: "omega-oneshot.service"}, 0)
			})
		})
	}
	t.Run("sudo needs a password", func(t *testing.T) {
		s.sh(t, "systemctl stop omega-ok")
		for _, user := range []string{"asker", "plain"} {
			_, err := ops.ServiceAction(bg, c, s.target(user), "omega-ok.service", "start")
			if err == nil || !strings.Contains(err.Error(), "sudo needs a password") {
				t.Errorf("%s service: %v", user, err)
			}
			err = ops.RebootOS(bg, c, s.target(user))
			if err == nil || !strings.Contains(err.Error(), "sudo needs a password") {
				t.Errorf("%s reboot: %v", user, err)
			}
		}
		s.sh(t, "! systemctl is-active omega-ok")
	})
	// Last: it takes the server down, which for a container means it exits.
	t.Run("reboot", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(bg, 30*time.Second)
		defer cancel()
		if err := ops.RebootOS(ctx, c, s.target("deploy")); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); docker(t, "inspect", "-f", "{{.State.Running}}", s.id) == "true"; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("still running after reboot")
			}
		}
	})
}
