// Package restapi is the infra.Provider for companies described by a file
// instead of code: where their API lists servers and which field means what.
package restapi

import (
	"bytes"
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/codexpert/omega/internal/infra"
)

// File describes one company's API. docs/providers.md explains every key.
type File struct {
	Title   string            `yaml:"title"`
	Help    string            `yaml:"help"` // where to make a token
	API     string            `yaml:"api"`
	Headers map[string]string `yaml:"headers"`
	List    List              `yaml:"list"`
	Fields  Fields            `yaml:"fields"`
	// Status sorts the company's status words under Omega's.
	Status  map[infra.Status][]string `yaml:"status"`
	Console string                    `yaml:"console"`
	Power   map[infra.Power]Call      `yaml:"power"`
}

type List struct {
	Path  string `yaml:"path"`
	Items string `yaml:"items"` // where the servers are; "" if the reply is the list
	// Next is where the reply holds the next page: a full link, or a value to
	// send as NextParam.
	Next      string `yaml:"next"`
	NextParam string `yaml:"next_param"`
	// PageParam counts pages instead: 1, 2, 3... Pages is where the reply
	// holds their number.
	PageParam string `yaml:"page_param"`
	Pages     string `yaml:"pages"`
}

type Fields struct {
	ID        Paths `yaml:"id"`
	Name      Paths `yaml:"name"`
	IP        Paths `yaml:"ip"`
	PrivateIP Paths `yaml:"private_ip"`
	Region    Paths `yaml:"region"`
	Size      Paths `yaml:"size"`
	CPUs      Paths `yaml:"cpus"`
	MemoryMB  Paths `yaml:"memory_mb"`
	MemoryGB  Paths `yaml:"memory_gb"`
	DiskMB    Paths `yaml:"disk_mb"`
	DiskGB    Paths `yaml:"disk_gb"`
	Image     Paths `yaml:"image"`
	Tags      Paths `yaml:"tags"`
	Created   Paths `yaml:"created"`
	Status    Paths `yaml:"status"`
}

// Paths are places to look for a value, such as "specs.memory". The first one
// that holds something wins. In the file it is one path or a list of them.
type Paths []string

func (p *Paths) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*p = Paths{n.Value}
		return nil
	}
	return n.Decode((*[]string)(p))
}

// Call is a request, written "POST /servers/{id}/reboot", or with a JSON body
// as {call: "POST /servers/{id}/action", body: {type: reboot}}.
type Call struct {
	Method, Path string
	Body         any
}

func (c *Call) UnmarshalYAML(n *yaml.Node) error {
	var v struct {
		Call string `yaml:"call"`
		Body any    `yaml:"body"`
	}
	if n.Kind == yaml.ScalarNode {
		v.Call = n.Value
	} else {
		for i := 0; i < len(n.Content); i += 2 {
			if k := n.Content[i].Value; k != "call" && k != "body" {
				return fmt.Errorf("line %d: unknown key %q; use call and body", n.Content[i].Line, k)
			}
		}
		if err := n.Decode(&v); err != nil {
			return err
		}
	}
	c.Method, c.Path, _ = strings.Cut(v.Call, " ")
	c.Path, c.Body = strings.TrimSpace(c.Path), v.Body
	return nil
}

//go:embed providers/*.yaml
var builtin embed.FS

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Names lists the companies that have a file: Omega's own and the user's.
func Names(dir string) []string {
	var l []string
	add := func(entries []fs.DirEntry) {
		for _, e := range entries {
			if n, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && nameRE.MatchString(n) && !e.IsDir() {
				l = append(l, n)
			}
		}
	}
	own, _ := builtin.ReadDir("providers")
	add(own)
	theirs, _ := os.ReadDir(dir)
	add(theirs)
	slices.Sort(l)
	return slices.Compact(l)
}

// Source returns a file's text and its path, which is "" for one of Omega's
// own. A file of the user's replaces Omega's of the same name.
func Source(dir, name string) (text []byte, path string, err error) {
	if !nameRE.MatchString(name) {
		return nil, "", errors.New("a provider's name has only small letters, digits and dashes")
	}
	path = filepath.Join(dir, name+".yaml")
	if text, err = os.ReadFile(path); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return text, path, err
	}
	if text, err = builtin.ReadFile("providers/" + name + ".yaml"); err != nil {
		return nil, "", fmt.Errorf("there is no provider %q; its file would be %s", name, path)
	}
	return text, "", nil
}

func Load(dir, name string) (File, error) {
	text, path, err := Source(dir, name)
	if err != nil {
		return File{}, err
	}
	f, err := Parse(text)
	if err != nil {
		return f, fmt.Errorf("provider file %s: %w", cmp.Or(path, name), err)
	}
	if f.Title == "" {
		f.Title = name
	}
	return f, nil
}

var (
	statuses = []infra.Status{infra.Running, infra.Stopped, infra.Busy}
	methods  = []string{"POST", "PUT", "PATCH"}
)

func Parse(text []byte) (File, error) {
	var f File
	d := yaml.NewDecoder(bytes.NewReader(text))
	d.KnownFields(true)
	if err := d.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("it is empty")
		}
		return f, err
	}
	u, err := url.Parse(f.API)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return f, errors.New(`api: use an address like "https://api.example.com"`)
	}
	// The token goes along with every request.
	if ip, _ := netip.ParseAddr(u.Hostname()); u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
		return f, errors.New("api: must start with https://, or the token could be read on the way")
	}
	if len(f.Headers) == 0 {
		f.Headers = map[string]string{"Authorization": "Bearer {token}"}
	}
	sends := false
	for _, v := range f.Headers {
		sends = sends || strings.Contains(v, "{token}") || strings.Contains(v, "{token_base64}")
	}
	if !sends {
		return f, errors.New("headers: none of them has {token} or {token_base64}")
	}
	if !strings.HasPrefix(f.List.Path, "/") {
		return f, errors.New(`list.path: must start with "/"`)
	}
	if f.List.Next != "" && f.List.PageParam != "" {
		return f, errors.New("list: use next or page_param, not both")
	}
	if len(f.Fields.ID) == 0 || len(f.Fields.IP) == 0 {
		return f, errors.New("fields: id and ip are needed")
	}
	for s := range f.Status {
		if !slices.Contains(statuses, s) {
			return f, fmt.Errorf("status: unknown %q; use running, stopped and busy", s)
		}
	}
	for p, c := range f.Power {
		if !slices.Contains(infra.Powers, p) {
			return f, fmt.Errorf("power: unknown %q; use power on, reboot, shut down, power off and hard reset", p)
		}
		if !slices.Contains(methods, c.Method) || !strings.HasPrefix(c.Path, "/") {
			return f, fmt.Errorf(`power, %s: write it like "POST /servers/{id}/reboot"`, p)
		}
		// Without it the request could be about every server.
		if !strings.Contains(c.Path, "{id}") {
			return f, fmt.Errorf("power, %s: the path needs {id}", p)
		}
	}
	return f, nil
}
