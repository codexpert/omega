// Package config loads Omega's settings. Tokens are never stored here: they
// live in the system keychain (see tokens.go).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/codexpert/omega/internal/infra/restapi"
)

type Config struct {
	GitHub    GitHub              `yaml:"github"`
	Accounts  []Account           `yaml:"-"` // from accounts.yaml
	Servers   []Manual            `yaml:"servers"`
	Overrides map[string]Override `yaml:"overrides"`
	SSH       SSH                 `yaml:"ssh"`
	Refresh   Refresh             `yaml:"refresh"`
	Logs      []string            `yaml:"logs"`
	ReadOnly  bool                `yaml:"read_only"`
}

type GitHub struct {
	Orgs []string `yaml:"orgs"`
}

// Account is one cloud API token. Hetzner tokens cover a single project, so
// several Hetzner projects need several accounts.
type Account struct {
	Name    string `yaml:"name"`
	Type    string `yaml:"type"`
	SSHUser string `yaml:"ssh_user,omitempty"`
	// Power allows power actions through a provider file. The providers in
	// AccountTypes do not need it.
	Power bool `yaml:"power,omitempty"`
}

// Manual is a server with no supported provider API.
type Manual struct {
	Name     string `yaml:"name"`
	Host     string `yaml:"host"`
	User     string `yaml:"user,omitempty"`
	Port     int    `yaml:"port,omitempty"`
	Key      string `yaml:"key,omitempty"`
	Provider string `yaml:"provider,omitempty"`
}

// Override changes how a discovered server is reached.
type Override struct {
	Host string `yaml:"host,omitempty"`
	User string `yaml:"user,omitempty"`
	Port int    `yaml:"port,omitempty"`
	Key  string `yaml:"key,omitempty"`
	Hide bool   `yaml:"hide,omitempty"`
}

type SSH struct {
	User         string   `yaml:"user"`
	ImportConfig bool     `yaml:"import_config"`
	Ignore       []string `yaml:"ignore"`
}

type Refresh struct {
	Servers time.Duration `yaml:"servers"`
	Metrics time.Duration `yaml:"metrics"`
	GitHub  time.Duration `yaml:"github"`
}

// AccountTypes are the providers with an API client in Omega itself. Others
// come from provider files; see Types.
var AccountTypes = []string{"hetzner", "digitalocean", "cloudflare", "bunny", "postmark", "postshiba"}

const starter = `# Omega settings. API tokens are NOT stored here; add them with:
#   omega auth add hetzner <name>
#   omega auth add digitalocean <name>
# omega providers lists every supported company.

# Your GitHub organizations, for example: [acme, acme-labs]
github:
  orgs: []

# Servers from any other company. "omega server add" is an easier way, or list
# them here:
#   - name: legacy-db
#     host: 203.0.113.10
#     user: root
#     provider: ovh
servers: []

# Change how a discovered server is reached, by server name:
#   web-1: {user: deploy, port: 2222, key: ~/.ssh/deploy}
#   scratch: {hide: true}
overrides: {}

ssh:
  user: root            # default login for servers found through an API
  import_config: true   # also list hosts from ~/.ssh/config
  ignore: [orb]         # ~/.ssh/config hosts to skip

refresh:
  servers: 2m
  metrics: 15s
  github: 5m

# Extra log files to offer in the log picker (wildcards allowed).
logs:
  - /var/www/*/storage/logs/*.log
  - /home/*/*/storage/logs/*.log

# true hides every action that changes a server or GitHub.
read_only: false
`

func defaults() Config {
	return Config{
		SSH:     SSH{User: "root", ImportConfig: true, Ignore: []string{"orb"}},
		Refresh: Refresh{Servers: 2 * time.Minute, Metrics: 15 * time.Second, GitHub: 5 * time.Minute},
	}
}

// Home is Omega's private folder. The path is kept short because SSH control
// sockets have a ~100 character limit on macOS.
func Home() string {
	if h := os.Getenv("OMEGA_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".omega"
	}
	return filepath.Join(h, ".omega")
}

func Path() string { return filepath.Join(Home(), "config.yaml") }

// Load reads the config, creating a commented starter file on first run.
func Load() (Config, error) {
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return Config{}, err
	}
	b, err := os.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) {
		b = []byte(starter)
		err = os.WriteFile(Path(), b, 0o600)
	}
	if err != nil {
		return Config{}, err
	}
	c, err := Parse(b)
	if err != nil {
		return c, fmt.Errorf("%s: %w", Path(), err)
	}
	if c.Accounts, err = loadAccounts(); err != nil {
		return c, fmt.Errorf("%s: %w", accountsPath(), err)
	}
	added, err := loadServers()
	if err != nil {
		return c, fmt.Errorf("%s: %w", serversPath(), err)
	}
	for _, s := range added {
		if slices.ContainsFunc(c.Servers, func(m Manual) bool { return m.Name == s.Name }) {
			return c, fmt.Errorf("server %q is in config.yaml and was also added with omega server add; run: omega server remove %s", s.Name, s.Name)
		}
	}
	c.Servers = append(c.Servers, added...)
	return c, nil
}

// ProvidersDir holds the user's own provider files.
func ProvidersDir() string { return filepath.Join(Home(), "providers") }

// Types lists every account type: Omega's own first, then provider files.
func Types() []string {
	files := slices.DeleteFunc(restapi.Names(ProvidersDir()), func(n string) bool { return slices.Contains(AccountTypes, n) })
	return append(slices.Clone(AccountTypes), files...)
}

// Accounts and servers added by a command live in files of their own, which
// Omega writes. It never edits config.yaml, so the user's comments and layout
// there are safe.
func accountsPath() string { return filepath.Join(Home(), "accounts.yaml") }
func serversPath() string  { return filepath.Join(Home(), "servers.yaml") }

// readList decodes a file that holds one list. No file means an empty list.
func readList[T any](path string) ([]T, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l []T
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(&l); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return l, nil
}

func writeList(path, note string, l any) error {
	b, err := yaml.Marshal(l)
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // keep a link into a dotfiles folder
	}
	if err := os.WriteFile(path+".tmp", append([]byte("# "+note+"\n"), b...), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func loadServers() ([]Manual, error) {
	l, err := readList[Manual](serversPath())
	if err != nil {
		return nil, err
	}
	return l, checkServers(l)
}

func checkServers(l []Manual) error {
	seen := map[string]bool{}
	for _, s := range l {
		if s.Name == "" || s.Host == "" {
			return errors.New("every server needs a name and a host")
		}
		if seen[s.Name] {
			return fmt.Errorf("server name %q is used twice", s.Name)
		}
		seen[s.Name] = true
	}
	return nil
}

const serversNote = `Written by "omega server". Servers can also be listed in config.yaml.`

// AddServer saves a server under a name that is not in use yet.
func AddServer(m Manual) error {
	c, err := Load()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(c.Servers, func(x Manual) bool { return x.Name == m.Name }) {
		return fmt.Errorf("there is already a server called %q", m.Name)
	}
	l, err := loadServers()
	if err != nil {
		return err
	}
	return writeList(serversPath(), serversNote, append(l, m))
}

// RemoveServer forgets a server that AddServer saved, and reports whether
// there was one.
func RemoveServer(name string) (bool, error) {
	l, err := readList[Manual](serversPath())
	if err != nil {
		return false, err
	}
	n := len(l)
	if l = slices.DeleteFunc(l, func(m Manual) bool { return m.Name == name }); len(l) == n {
		return false, nil
	}
	return true, writeList(serversPath(), serversNote, l)
}

func loadAccounts() ([]Account, error) {
	l, err := readList[Account](accountsPath())
	if err != nil {
		return nil, err
	}
	return l, checkAccounts(l)
}

func checkAccounts(l []Account) error {
	seen := map[string]string{}
	for _, a := range l {
		if !nameRE.MatchString(a.Name) {
			return fmt.Errorf("account name %q: use letters, digits, dot, dash or underscore", a.Name)
		}
		// Whether the type exists is not checked here: one lost provider file
		// must not stop everything else.
		if !nameRE.MatchString(a.Type) {
			return fmt.Errorf("account %q: invalid type %q", a.Name, a.Type)
		}
		// Names are compared as their environment variable, so one account's
		// token can never be picked up by another.
		if other, ok := seen[tokenEnv(a.Name)]; ok {
			return fmt.Errorf("account names %q and %q are too similar; rename one", other, a.Name)
		}
		seen[tokenEnv(a.Name)] = a.Name
	}
	return nil
}

func saveAccounts(l []Account) error {
	if err := checkAccounts(l); err != nil {
		return err
	}
	return writeList(accountsPath(), `Written by "omega auth". Tokens are in the system keychain, not here.`, l)
}

// SaveAccount adds an account, or updates the one with the same name.
func SaveAccount(a Account) error {
	if !slices.Contains(Types(), a.Type) {
		return fmt.Errorf("account %q: unknown type %q", a.Name, a.Type)
	}
	l, err := loadAccounts()
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(l, func(x Account) bool { return x.Name == a.Name }); i < 0 {
		l = append(l, a)
	} else if l[i].Type != a.Type {
		return fmt.Errorf("account %q already exists with type %s", a.Name, l[i].Type)
	} else {
		l[i] = a
	}
	return saveAccounts(l)
}

func RemoveAccount(name string) error {
	l, err := loadAccounts()
	if err != nil {
		return err
	}
	return saveAccounts(slices.DeleteFunc(l, func(a Account) bool { return a.Name == name }))
}

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// Log globs are expanded by the remote shell, so only path characters and
	// wildcards are allowed.
	globRE = regexp.MustCompile(`^/[A-Za-z0-9_./*?@:+-]+$`)
)

func Parse(b []byte) (Config, error) {
	c := defaults()
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return c, err
	}
	if err := checkServers(c.Servers); err != nil {
		return c, err
	}
	for _, g := range c.Logs {
		if !globRE.MatchString(g) {
			return c, fmt.Errorf("log path %q: use an absolute path with optional * or ?", g)
		}
	}
	if c.Refresh.Metrics < 5*time.Second {
		return c, errors.New("refresh.metrics must be at least 5s")
	}
	if c.Refresh.Servers < 30*time.Second || c.Refresh.GitHub < 30*time.Second {
		return c, errors.New("refresh.servers and refresh.github must be at least 30s")
	}
	return c, nil
}
