// Package cli implements Omega's subcommands.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"

	"golang.org/x/term"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/sshx"
)

// Deps are the pieces Run needs. The functions without a default below are
// required; every other field has a working default when left zero.
type Deps struct {
	// Verify makes one read call with the token and describes the result,
	// e.g. "4 servers". It must not change anything.
	Verify      func(ctx context.Context, a config.Account, token string) (summary string, err error)
	Servers     func(ctx context.Context) ([]infra.Server, []error)
	GitHubLogin func(ctx context.Context) (string, error)
	Probe       func(ctx context.Context, t sshx.Target) error
	// Update installs the newest version. UpdateAvailable only looks for one.
	Update          func(ctx context.Context, w io.Writer) error
	UpdateAvailable func(ctx context.Context) (bool, error)

	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// ReadPassword reads a line without echo. Leave it nil: it is set only
	// when Stdin is a terminal, so a piped token is read from Stdin.
	ReadPassword func() (string, error)

	Token       func(config.Account) (string, error)
	SetToken    func(config.Account, string) error
	DeleteToken func(config.Account) error
	LookPath    func(string) (string, error)
	Version     string
}

func (d *Deps) defaults() {
	if d.Stdin == nil {
		d.Stdin = os.Stdin
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if f, ok := d.Stdin.(*os.File); ok && d.ReadPassword == nil && term.IsTerminal(int(f.Fd())) {
		d.ReadPassword = func() (string, error) {
			b, err := term.ReadPassword(int(f.Fd()))
			return string(b), err
		}
	}
	if d.Token == nil {
		d.Token = config.Token
	}
	if d.SetToken == nil {
		d.SetToken = config.SetToken
	}
	if d.DeleteToken == nil {
		d.DeleteToken = config.DeleteToken
	}
	if d.LookPath == nil {
		d.LookPath = exec.LookPath
	}
	if d.Version == "" {
		d.Version = "dev"
		if i, ok := debug.ReadBuildInfo(); ok && i.Main.Version != "" {
			d.Version = i.Main.Version
		}
	}
}

const usage = `Usage: omega [command]

With no command, omega opens the terminal app.

  auth add <type> <name> [--ssh-user u]   save and check an API token
  auth list                               show accounts
  auth remove <name>                      delete an account and its token
  server add <name> <user@address>        add one server of any company
         [--port n] [--key file] [--provider label] [--no-check]
  server remove <name>                    forget a server added this way
  providers [show <name>]                 list supported companies, or print a provider file
  doctor [--ssh]                          check the setup (--ssh logs in to every server)
  servers [--json]                        list servers
  update [--check]                        install the newest version (--check only looks)
  config                                  print the config file path
  version                                 print the version
  help                                    show this help
`

var errUsage = errors.New("run: omega help")

// Run handles one subcommand and returns the exit code: 0 on success, 1 when
// something failed, 2 when the command line is wrong.
func Run(args []string, d Deps) int {
	d.defaults()
	cmd, rest := "help", []string(nil)
	if len(args) > 0 {
		cmd, rest = args[0], args[1:]
	}
	var err error
	switch {
	case cmd == "auth":
		err = d.auth(rest)
	case cmd == "server":
		err = d.server(rest)
	case cmd == "providers":
		err = d.providers(rest)
	case cmd == "doctor" && onlyFlag(rest, "--ssh"):
		err = d.doctor(len(rest) > 0)
	case cmd == "servers" && onlyFlag(rest, "--json"):
		err = d.servers(len(rest) > 0)
	case cmd == "update" && onlyFlag(rest, "--check"):
		err = d.update(len(rest) > 0)
	case cmd == "config" && len(rest) == 0:
		fmt.Fprintln(d.Stdout, config.Path())
	case (cmd == "version" || cmd == "--version") && len(rest) == 0:
		fmt.Fprintln(d.Stdout, "omega", d.Version)
	case cmd == "help" || cmd == "--help" || cmd == "-h":
		fmt.Fprint(d.Stdout, usage)
	default:
		// Arguments are not echoed: one of them could be a token.
		err = fmt.Errorf("unknown command or option; %w", errUsage)
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errBroken):
		return 1
	}
	fmt.Fprintln(d.Stderr, "omega:", clean(err.Error()))
	if errors.Is(err, errUsage) {
		return 2
	}
	return 1
}

// errBroken means the failure has already been printed.
var errBroken = errors.New("broken")

func onlyFlag(args []string, flag string) bool {
	return len(args) == 0 || len(args) == 1 && args[0] == flag
}

// timeout bounds a network call and lets Ctrl-C cancel it. It must not be held
// while waiting for input, or Ctrl-C would not stop the program there.
func timeout(limit time.Duration) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	ctx, cancel := context.WithTimeout(ctx, limit)
	return ctx, func() { cancel(); stop() }
}

// clean keeps text from providers from sending escape codes to the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func (d *Deps) update(check bool) error {
	ctx, cancel := timeout(10 * time.Minute) // the first build can be slow
	defer cancel()
	if !check {
		return d.Update(ctx, d.Stdout)
	}
	found, err := d.UpdateAvailable(ctx)
	if err != nil {
		return err
	}
	if found {
		fmt.Fprintln(d.Stdout, "A new version is available. Run: omega update")
	} else {
		fmt.Fprintln(d.Stdout, "Omega is up to date")
	}
	return nil
}

func (d *Deps) servers(asJSON bool) error {
	ctx, cancel := timeout(time.Minute)
	defer cancel()
	servers, errs := d.Servers(ctx)
	for _, err := range errs {
		fmt.Fprintln(d.Stderr, "omega:", clean(err.Error()))
	}
	if asJSON {
		if servers == nil {
			servers = []infra.Server{}
		}
		enc := json.NewEncoder(d.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(servers); err != nil {
			return err
		}
	} else if len(servers) == 0 {
		if len(errs) == 0 {
			fmt.Fprintln(d.Stdout, "No servers yet. Add an account:  omega auth add <type> <name>\nor one server:  omega server add <name> <user@address>")
		}
	} else {
		w := tabwriter.NewWriter(d.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tACCOUNT\tKIND\tSTATUS\tIP\tREGION\tSIZE")
		for _, s := range servers {
			cells := []string{s.Name, s.Account, s.Kind, string(s.Status), s.IP, s.Region, s.Size}
			for i, c := range cells {
				if cells[i] = clean(c); c == "" {
					cells[i] = "-"
				}
			}
			fmt.Fprintln(w, strings.Join(cells, "\t"))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(errs) > 0 {
		return errBroken
	}
	return nil
}

func (d *Deps) doctor(probe bool) error {
	broken := false
	report := func(what, detail string, err error) {
		mark := "ok  "
		if err != nil {
			mark, detail, broken = "FAIL", err.Error(), true
		}
		fmt.Fprintf(d.Stdout, "%s  %s: %s\n", mark, clean(what), clean(detail))
	}

	cfg, cfgErr := config.Load()
	report("config", config.Path(), cfgErr)

	path, err := d.LookPath("ssh")
	report("ssh", path, err)

	ctx, cancel := timeout(30 * time.Second)
	login, err := d.GitHubLogin(ctx)
	cancel()
	report("github", "logged in as "+login, err)

	if cfgErr == nil {
		if len(cfg.Accounts) == 0 {
			fmt.Fprintln(d.Stdout, "--    accounts: none yet; run: omega auth add <type> <name>")
		}
		for _, a := range cfg.Accounts {
			var summary string
			token, err := d.Token(a)
			if err == nil {
				ctx, cancel := timeout(30 * time.Second)
				summary, err = d.Verify(ctx, a, token)
				cancel()
				summary, err = redact(summary, err, token)
			}
			report(a.Type+" "+a.Name, summary, err)
		}
	}

	if probe {
		d.probeAll(report)
	}
	if broken {
		return errBroken
	}
	return nil
}

func (d *Deps) probeAll(report func(what, detail string, err error)) {
	ctx, cancel := timeout(time.Minute)
	servers, errs := d.Servers(ctx)
	cancel()
	for _, err := range errs {
		report("server list", "", err)
	}

	ctx, cancel = timeout(2 * time.Minute)
	defer cancel()
	results := make([]error, len(servers))
	slots := make(chan struct{}, 10)
	var wg sync.WaitGroup
	for i, s := range servers {
		if s.Status == infra.Stopped {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			results[i] = d.Probe(ctx, s.SSH)
		})
	}
	wg.Wait()

	for i, s := range servers {
		what := "ssh " + s.Name
		if s.Status == infra.Stopped {
			fmt.Fprintf(d.Stdout, "--    %s: skipped, server is stopped\n", clean(what))
			continue
		}
		err := results[i]
		var se *sshx.Error
		if errors.As(err, &se) && se.Kind == sshx.HostKey {
			// sshx words this for the terminal app, which has its own shell key.
			msg, _, _ := strings.Cut(se.Msg, "; press")
			err = fmt.Errorf("%s; log in once with ssh to check and accept it", msg)
		}
		report(what, s.SSH.String(), err)
	}
}

// redact is a backstop in case a provider client repeats the token.
func redact(summary string, err error, token string) (string, error) {
	if token == "" {
		return summary, err
	}
	hide := func(s string) string {
		s = strings.ReplaceAll(s, token, "[token]")
		// PostShiba takes TEAMID:KEY, which may be typed the wrong way round.
		for _, part := range strings.Split(token, ":") {
			if len(part) >= 12 {
				s = strings.ReplaceAll(s, part, "[token]")
			}
		}
		return s
	}
	if err != nil {
		err = errors.New(hide(err.Error()))
	}
	return hide(summary), err
}
