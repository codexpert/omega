// Package sshx runs commands on servers through the system ssh client, so the
// user's keys, agent, known_hosts and ~/.ssh/config all apply unchanged.
package sshx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Target is how to reach a server. Alias, when set, is a ~/.ssh/config host
// and the other fields are only informational.
type Target struct {
	Alias string
	Host  string
	User  string
	Port  int
	Key   string
	// Opts are extra ssh arguments, used to adjust an alias.
	Opts []string
	// Proxied is set for an alias that goes through a jump host, whose address
	// may therefore mean a different machine than the same address elsewhere.
	Proxied bool
}

func (t Target) String() string {
	if t.Alias != "" {
		return t.Alias
	}
	s := t.Host
	if t.User != "" {
		s = t.User + "@" + s
	}
	if t.Port != 0 && t.Port != 22 {
		s += ":" + strconv.Itoa(t.Port)
	}
	return s
}

type Client struct {
	socketDir string
	sem       chan struct{}
	// extra options, used by tests to isolate known_hosts and config.
	Extra []string
}

func New(home string) (*Client, error) {
	dir := filepath.Join(home, "ssh")
	return &Client{socketDir: dir, sem: make(chan struct{}, 10)}, os.MkdirAll(dir, 0o700)
}

func (c *Client) args(t Target, batch bool, remote ...string) ([]string, error) {
	dest := t.Alias
	if dest == "" {
		dest = t.Host
	}
	if dest == "" {
		return nil, errors.New("no address to connect to")
	}
	if strings.HasPrefix(dest, "-") || strings.HasPrefix(t.User, "-") {
		return nil, fmt.Errorf("invalid SSH destination %q", dest)
	}
	a := append([]string{}, c.Extra...)
	a = append(a,
		"-o", "ControlMaster=auto",
		"-o", "ControlPath="+filepath.Join(c.socketDir, "%C"),
		"-o", "ControlPersist=10m",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ConnectTimeout=8",
		// The shared connection outlives each command, and would hold the local
		// ports of any LocalForward the user has configured.
		"-o", "ClearAllForwardings=yes",
	)
	if batch {
		// Never prompt in the background; an unknown host key is an error, and
		// is accepted by the user in an interactive session instead.
		a = append(a, "-T", "-o", "BatchMode=yes")
	}
	if t.Alias == "" {
		if t.User != "" {
			a = append(a, "-l", t.User)
		}
		if t.Port != 0 {
			a = append(a, "-p", strconv.Itoa(t.Port))
		}
		if t.Key != "" {
			a = append(a, "-i", expandHome(t.Key))
		}
	}
	a = append(a, t.Opts...)
	a = append(a, "--", dest)
	return append(a, remote...), nil
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, rest)
		}
	}
	return p
}

// Shell is an interactive login for the TUI to hand the terminal to. Its
// connection stays open for monitoring, which also makes password logins work.
func (c *Client) Shell(t Target) (*exec.Cmd, error) {
	a, err := c.args(t, false)
	if err != nil {
		return nil, err
	}
	return exec.Command("ssh", a...), nil
}

// Script runs a POSIX shell script, sent over stdin so nothing needs quoting.
func (c *Client) Script(ctx context.Context, t Target, script string) (string, error) {
	return c.run(ctx, t, strings.NewReader(script), "sh -s")
}

// Command runs one command line in the user's login shell and returns stdout
// and stderr together.
func (c *Client) Command(ctx context.Context, t Target, line string) (string, error) {
	return c.run(ctx, t, nil, line)
}

const maxOutput = 4 << 20

type capped struct{ bytes.Buffer }

func (b *capped) Write(p []byte) (int, error) {
	if room := maxOutput - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (c *Client) run(ctx context.Context, t Target, in io.Reader, remote string) (string, error) {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	a, err := c.args(t, true, remote)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "ssh", a...)
	cmd.WaitDelay = 2 * time.Second
	var out, errb capped
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &out, &errb
	err = cmd.Run()
	if ctx.Err() != nil {
		return out.String(), &Error{Kind: Unreachable, Msg: "timed out"}
	}
	if err != nil {
		e := classify(err, errb.String())
		return out.String() + errb.String(), e
	}
	if in == nil {
		return out.String() + errb.String(), nil
	}
	return out.String(), nil
}

type Kind int

const (
	Failed      Kind = iota // the remote command returned an error
	Unreachable             // network problem, worth retrying
	Auth                    // login refused; retrying could trip fail2ban
	HostKey                 // host key unknown or changed
)

type Error struct {
	Kind Kind
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func classify(err error, stderr string) *Error {
	last := ""
	for l := range strings.Lines(stderr) {
		if l = strings.TrimSpace(l); l != "" {
			last = l
		}
	}
	var x *exec.ExitError
	if !errors.As(err, &x) {
		return &Error{Unreachable, err.Error()}
	}
	if x.ExitCode() != 255 { // 255 is ssh's own failure code
		if last == "" {
			last = fmt.Sprintf("exit status %d", x.ExitCode())
		}
		return &Error{Failed, last}
	}
	switch {
	case strings.Contains(stderr, "REMOTE HOST IDENTIFICATION HAS CHANGED"):
		return &Error{HostKey, "host key has CHANGED; check before connecting"}
	case strings.Contains(stderr, "Host key verification failed"):
		return &Error{HostKey, "host key not trusted yet; press s to log in once"}
	case strings.Contains(stderr, "Permission denied"), strings.Contains(stderr, "Too many authentication failures"):
		return &Error{Auth, "login refused; check the SSH user and key"}
	}
	// "ssh: connect to host 10.0.0.1 port 22: Connection refused"
	if strings.HasPrefix(last, "ssh: ") {
		last = last[strings.LastIndex(last, ": ")+2:]
	}
	if last == "" {
		last = "connection failed"
	}
	return &Error{Unreachable, last}
}

// Quote makes s safe as one word in a POSIX shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Stream runs a follow-style command until ctx ends. The remote wrapper holds
// stdin open and kills the command when we hang up, so quiet logs do not leave
// "tail -f" processes behind on the server. It uses sudo when that needs no
// password, since most logs are root-only.
func (c *Client) Stream(ctx context.Context, t Target, command string) (<-chan string, func() error, error) {
	inner := `exec 3<&0; { ` + command + `; } 2>&1 & p=$!
{ cat <&3; pkill -P $p; kill $p; } >/dev/null 2>&1 & w=$!
wait $p; r=$?; kill $w 2>/dev/null; exit $r`
	outer := `if [ "$(id -u)" != 0 ] && sudo -n true 2>/dev/null; then exec sudo -n sh -c ` + Quote(inner) +
		`; else exec sh -c ` + Quote(inner) + `; fi`
	a, err := c.args(t, true, "sh -c "+Quote(outer))
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, "ssh", a...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	// Close stdin first and let the remote side clean up before ssh is killed.
	cmd.Cancel = func() error { return stdin.Close() }
	cmd.WaitDelay = 3 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	var errb capped
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	lines := make(chan string, 256)
	done := make(chan error, 1)
	go func() {
		r := bufio.NewReaderSize(stdout, 64<<10)
		for {
			l, err := readLine(r)
			if l != "" || err == nil {
				select {
				case lines <- l:
				case <-ctx.Done():
				}
			}
			if err != nil {
				break
			}
		}
		err := cmd.Wait()
		if err != nil && ctx.Err() == nil {
			err = classify(err, errb.String())
		} else {
			err = nil
		}
		done <- err
		close(lines)
	}()
	return lines, func() error { return <-done }, nil
}

// readLine reads one line, cutting anything absurdly long.
func readLine(r *bufio.Reader) (string, error) {
	const limit = 16 << 10
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(b) < limit {
			b = append(b, part[:min(len(part), limit-len(b))]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return strings.TrimRight(string(b), "\r\n"), err
	}
}

// Close lets the shared connections end. "stop" rather than "exit" leaves
// sessions of another Omega window running.
func (c *Client) Close() {
	socks, _ := filepath.Glob(filepath.Join(c.socketDir, "*"))
	for _, s := range socks {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = exec.CommandContext(ctx, "ssh", "-o", "ControlPath="+s, "-O", "stop", "omega").Run()
		cancel()
	}
}
