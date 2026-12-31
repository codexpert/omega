package cli

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/infra/restapi"
	"github.com/codexpert/omega/internal/sshx"
)

const serverUsage = "use server add <name> <user@address> [--port n] [--key file] [--provider label] [--no-check], or server remove <name>"

var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

func (d *Deps) server(args []string) error {
	switch {
	case len(args) > 0 && args[0] == "add":
		return d.serverAdd(args[1:])
	case len(args) == 2 && args[0] == "remove":
		return d.serverRemove(args[1])
	}
	return fmt.Errorf("%s; %w", serverUsage, errUsage)
}

// parseServer reads the arguments of "server add".
func parseServer(args []string) (m config.Manual, check bool, err error) {
	bad := func(format string, a ...any) (config.Manual, bool, error) {
		return m, false, fmt.Errorf(format+"; %w", append(a, errUsage)...)
	}
	var pos []string
	port := ""
	check = true
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if flag == "--no-check" && !inline {
			check = false
			continue
		}
		var to *string
		switch flag {
		case "--port", "-p":
			to = &port
		case "--key", "-i":
			to = &m.Key
		case "--provider":
			to = &m.Provider
		default:
			if strings.HasPrefix(args[i], "-") {
				return bad("unknown option %q; %s", args[i], serverUsage)
			}
			pos = append(pos, args[i])
			continue
		}
		if !inline && i+1 < len(args) {
			i++
			value = args[i]
		}
		if value == "" || !inline && strings.HasPrefix(value, "-") {
			return bad("%s needs a value", flag)
		}
		*to = value
	}
	if len(pos) != 2 {
		return bad("%s", serverUsage)
	}
	m.Name = pos[0]
	if !accountName.MatchString(m.Name) || len(m.Name) > 64 {
		return bad("server name: use up to 64 letters, digits, dots, dashes or underscores")
	}

	host := pos[1]
	if user, rest, ok := strings.Cut(host, "@"); ok {
		if m.User, host = user, rest; !sshUser.MatchString(user) {
			return bad("%q is not a login name", user)
		}
	}
	// "[2001:db8::1]:22", "2001:db8::1", "example.com:22" or "example.com"
	if inner, rest, ok := strings.Cut(strings.TrimPrefix(host, "["), "]"); ok && strings.HasPrefix(host, "[") {
		host = inner
		if rest != "" {
			if !strings.HasPrefix(rest, ":") || port != "" {
				return bad("%q is not an address", pos[1])
			}
			port = rest[1:]
		}
	} else if strings.Count(host, ":") == 1 {
		if port != "" {
			return bad("the port is given twice")
		}
		host, port, _ = strings.Cut(host, ":")
		port = cmp.Or(port, "none")
	}
	if _, err := netip.ParseAddr(host); err != nil && !hostName.MatchString(host) {
		return bad("%q is not an address", pos[1])
	}
	m.Host = host
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return bad("%q is not a port", port)
		}
		if n != 22 {
			m.Port = n
		}
	}
	if clean(m.Provider) != m.Provider || len(m.Provider) > maxName {
		return bad("--provider is a short label, such as ovh")
	}
	if m.Key != "" {
		if m.Key, err = keyFile(m.Key); err != nil {
			return m, false, err
		}
	}
	return m, check, nil
}

// keyFile checks a private key's path and makes it work from any folder.
func keyFile(path string) (string, error) {
	if strings.HasSuffix(path, ".pub") {
		return "", errors.New("--key: that is the public key; give the private one, without .pub")
	}
	real := path
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		real = filepath.Join(home, rest)
	} else {
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		path, real = abs, abs
	}
	if fi, err := os.Stat(real); err != nil || fi.IsDir() {
		return "", fmt.Errorf("--key: there is no file %s", path)
	}
	return path, nil
}

func (d *Deps) serverAdd(args []string) error {
	m, check, err := parseServer(args)
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(cfg.Servers, func(x config.Manual) bool { return x.Name == m.Name }) {
		return fmt.Errorf("there is already a server called %q; pick another name, or first run: omega server remove %s", m.Name, m.Name)
	}
	t := sshx.Target{Host: m.Host, User: cmp.Or(m.User, cfg.SSH.User), Port: m.Port, Key: m.Key}
	note := ""
	if check {
		fmt.Fprintf(d.Stdout, "Logging in as %s ...\n", t)
		ctx, cancel := timeout(30 * time.Second)
		err := d.Probe(ctx, t)
		cancel()
		var se *sshx.Error
		switch {
		case err == nil:
			note = "the login works"
		// A server seen for the first time. Its key is for the user to accept.
		case errors.As(err, &se) && se.Kind == sshx.HostKey && !strings.Contains(se.Msg, "CHANGED"):
			note = "ssh does not know this server yet. Log in once to check and accept its key:\n  " + sshCommand(t)
		default:
			return fmt.Errorf("could not log in, so nothing was saved: %w (try it yourself: %s; to add the server anyway, repeat the command with --no-check)", err, sshCommand(t))
		}
	}
	if err := config.AddServer(m); err != nil {
		return err
	}
	if note == "" {
		note = "the login was not checked"
	}
	fmt.Fprintf(d.Stdout, "Added server %q: %s\n", m.Name, note)
	return nil
}

func sshCommand(t sshx.Target) string {
	c := "ssh"
	if t.Port != 0 {
		c += " -p " + strconv.Itoa(t.Port)
	}
	if t.Key != "" {
		if strings.ContainsAny(t.Key, " '\"$") {
			c += " -i " + sshx.Quote(t.Key)
		} else {
			c += " -i " + t.Key
		}
	}
	return c + " " + t.User + "@" + t.Host
}

func (d *Deps) serverRemove(name string) error {
	ok, err := config.RemoveServer(name)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(`no server with that name was added with "omega server add"; one from config.yaml or ~/.ssh/config is removed there`)
	}
	fmt.Fprintf(d.Stdout, "Removed %q from Omega. Nothing changed on the server itself.\n", clean(name))
	return nil
}

// providers lists the companies Omega can find servers at, or prints the file
// of one, to use as an example.
func (d *Deps) providers(args []string) error {
	dir := config.ProvidersDir()
	if len(args) == 2 && args[0] == "show" {
		if slices.Contains(config.AccountTypes, args[1]) {
			return errors.New("this one is part of Omega's code and has no file; try: omega providers show linode")
		}
		text, _, err := restapi.Source(dir, args[1])
		if err != nil {
			return err
		}
		_, err = d.Stdout.Write(text)
		return err
	}
	if len(args) != 0 {
		return fmt.Errorf("use providers, or providers show <name>; %w", errUsage)
	}
	broken := false
	w := tabwriter.NewWriter(d.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TYPE\tPOWER ACTIONS\tFROM")
	for _, n := range config.Types() {
		if slices.Contains(config.AccountTypes, n) {
			if n == "hetzner" || n == "digitalocean" {
				fmt.Fprintf(w, "%s\tall\tOmega\n", n)
			}
			continue
		}
		_, path, _ := restapi.Source(dir, n)
		f, err := restapi.Load(dir, n)
		var can []string
		for _, p := range infra.Powers {
			if _, ok := f.Power[p]; ok {
				can = append(can, string(p))
			}
		}
		what := cmp.Or(strings.Join(can, ", "), "none")
		if err != nil {
			what, broken = "BROKEN: "+err.Error(), true
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", n, clean(what), clean(cmp.Or(path, "Omega, as a file")))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(d.Stdout, "\nTo add another company, put a file in %s\nStart from an example: omega providers show linode\nServers of any company, one by one: omega server add <name> <user@address>\n", dir)
	if broken {
		return errBroken
	}
	return nil
}
