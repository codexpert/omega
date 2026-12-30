package tui_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/cvt"
	"github.com/creack/pty"
)

// terminal drives the real binary through a pseudo-terminal.
type terminal struct {
	t    *testing.T
	em   *cvt.SafeEmulator
	mu   sync.Mutex // cvt does not lock String against Write
	tty  *os.File
	cmd  *exec.Cmd
	once sync.Once
}

func start(t *testing.T, w, h int, env ...string) *terminal {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "omega")
	args := []string{"build", "-o", bin}
	if os.Getenv("OMEGA_RACE") == "1" {
		args = append(args, "-race")
	}
	if out, err := exec.Command("go", append(args, "../../cmd/omega")...).CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	c := exec.Command(bin)
	c.Env = append(os.Environ(), append([]string{"TERM=xterm-256color"}, env...)...)
	tty, err := pty.StartWithSize(c, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
	if err != nil {
		t.Fatal(err)
	}
	x := &terminal{t: t, em: cvt.NewSafeEmulator(w, h), tty: tty, cmd: c}
	go func() {
		b := make([]byte, 32<<10)
		for {
			n, err := tty.Read(b)
			if n > 0 {
				x.mu.Lock()
				_, _ = x.em.Write(b[:n])
				x.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { // answers to terminal queries
		b := make([]byte, 1024)
		for {
			n, err := x.em.Read(b)
			if err != nil {
				return
			}
			_, _ = tty.Write(b[:n])
		}
	}()
	t.Cleanup(x.stop)
	return x
}

func (x *terminal) stop() {
	x.once.Do(func() {
		_ = x.cmd.Process.Kill()
		_ = x.cmd.Wait()
		_ = x.tty.Close()
	})
}

func (x *terminal) screen() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.em.String()
}

func (x *terminal) keys(s string) {
	x.t.Helper()
	if _, err := x.tty.WriteString(s); err != nil {
		x.t.Fatal(err)
	}
}

func (x *terminal) wait(want string, d time.Duration) string {
	x.t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if s := x.screen(); strings.Contains(s, want) {
			return s
		}
	}
	x.t.Fatalf("never saw %q; screen:\n%s", want, x.screen())
	return ""
}

func home(t *testing.T, cfg string) string {
	t.Helper()
	h, err := os.MkdirTemp("/tmp", "omega") // short, for the SSH socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(h) })
	if err := os.WriteFile(filepath.Join(h, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

const enter, esc = "\r", "\x1b"

func TestEmptyStart(t *testing.T) {
	h := home(t, "github: {orgs: []}\nssh: {import_config: false}\n")
	x := start(t, 120, 32, "OMEGA_HOME="+h)
	x.wait("Nothing right now", 10*time.Second)
	x.keys("2")
	x.wait("omega auth add hetzner", 3*time.Second)
	x.keys("4")
	x.wait("omega auth add cloudflare", 3*time.Second)
	x.keys("?")
	x.wait("Press any key to close", 3*time.Second)
	x.keys("x")
	x.keys("q")
	done := make(chan error, 1)
	go func() { done <- x.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("q did not quit")
	}
}
