package restapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/codexpert/omega/internal/httpx"
	"github.com/codexpert/omega/internal/infra"
)

const (
	maxPages = 100
	// Consecutive failed status checks tolerated before giving up on an action.
	maxPollFailures = 3
)

type Provider struct {
	account, kind string
	file          File
	power         bool
	base          string // path in front of every other, from the api address
	host          string // scheme and host
	client        *httpx.Client
	poll          time.Duration
}

var (
	_ infra.Provider = (*Provider)(nil)
	_ infra.Limited  = (*Provider)(nil)
)

// New makes a provider from a file. Power actions stay off unless power is set.
func New(account, kind, token string, f File, power bool) *Provider {
	token = strings.TrimSpace(token)
	fill := strings.NewReplacer("{token}", token, "{token_base64}", base64.StdEncoding.EncodeToString([]byte(token)))
	header := map[string]string{}
	for k, v := range f.Headers {
		header[k] = fill.Replace(v)
	}
	u, _ := url.Parse(f.API) // checked by Parse
	host := u.Scheme + "://" + u.Host
	return &Provider{account: account, kind: kind, file: f, power: power, base: strings.TrimRight(u.EscapedPath(), "/"),
		host: host, client: httpx.New(host, header), poll: 5 * time.Second}
}

func (p *Provider) Account() string { return p.account }
func (p *Provider) Kind() string    { return p.kind }

func (p *Provider) Powers() []infra.Power {
	if !p.power {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(infra.Powers), func(x infra.Power) bool { _, ok := p.file.Power[x]; return !ok })
}

func (p *Provider) List(ctx context.Context) ([]infra.Server, error) {
	l := p.file.List
	path, page, seen := p.base+l.Path, 1, map[string]bool{}
	if l.PageParam != "" {
		path = with(p.base+l.Path, l.PageParam, "1")
	}
	var out []infra.Server
	for range maxPages {
		seen[path] = true
		var raw json.RawMessage
		if err := p.client.Do(ctx, "GET", path, nil, &raw); err != nil {
			return nil, fmt.Errorf("%s: %w", p.file.Title, err)
		}
		reply, err := decode(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: unexpected reply: %w", p.file.Title, err)
		}
		items, err := itemsOf(reply, l.Items)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			s, err := p.server(it)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}

		switch {
		case l.PageParam != "":
			page++
			last, _ := strconv.Atoi(first(reply, Paths{l.Pages}))
			if len(items) == 0 || l.Pages != "" && page > last {
				return out, nil
			}
			path = with(p.base+l.Path, l.PageParam, strconv.Itoa(page))
		case l.Next != "":
			next := first(reply, Paths{l.Next})
			if next == "" {
				return out, nil
			}
			if path, err = p.next(next); err != nil {
				return nil, err
			}
		default:
			return out, nil
		}
		// A page seen before would repeat servers for ever.
		if seen[path] {
			return nil, fmt.Errorf("%s: the list of servers goes in circles; check next and page_param in the provider file", p.file.Title)
		}
	}
	return nil, fmt.Errorf("%s: over %d pages of servers; check the provider file", p.file.Title, maxPages)
}

// next turns the reply's pointer to the next page into a path.
func (p *Provider) next(v string) (string, error) {
	if p.file.List.NextParam != "" {
		return with(p.base+p.file.List.Path, p.file.List.NextParam, v), nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Host != "" && u.Scheme+"://"+u.Host != p.host) || !strings.HasPrefix(u.EscapedPath(), "/") {
		// The token must not follow a link to somewhere else.
		return "", fmt.Errorf("%s: the next page is not on %s; if it is a value and not a link, set next_param in the provider file", p.file.Title, p.host)
	}
	return u.RequestURI(), nil
}

// with sets one query parameter of a path.
func with(path, name, value string) string {
	path, query, _ := strings.Cut(path, "?")
	q, _ := url.ParseQuery(query)
	q.Set(name, value)
	return path + "?" + q.Encode()
}

// decode keeps numbers as they are written: an ID may not fit a float.
func decode(b []byte) (any, error) {
	if len(b) == 0 {
		return nil, errors.New("it is empty")
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	var v any
	return v, d.Decode(&v)
}

func itemsOf(reply any, path string) ([]map[string]any, error) {
	v := reply
	if path != "" {
		for _, key := range strings.Split(path, ".") {
			m, _ := v.(map[string]any)
			next, ok := m[key]
			if !ok {
				return nil, fmt.Errorf("list.items: there is no %q in the reply%s", key, has(m))
			}
			v = next
		}
	}
	if v == nil { // some APIs write an empty list as null
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		m, _ := v.(map[string]any)
		return nil, fmt.Errorf("list.items: %q is not a list%s", path, has(m))
	}
	out := make([]map[string]any, len(l))
	for i := range l {
		if out[i], ok = l[i].(map[string]any); !ok {
			return nil, errors.New("list.items: the list does not hold servers with fields")
		}
	}
	return out, nil
}

// has names the keys of a reply, to help write the file.
func has(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	keys := slices.Sorted(maps.Keys(m))
	if len(keys) > 40 {
		keys = append(keys[:40], "...")
	}
	return "; it has: " + strings.Join(keys, ", ")
}

// values collects what a path holds. A list on the way is searched item by
// item, so "ipv4.address" works for [{"address": ...}, ...].
func values(v any, path string) []string {
	if l, ok := v.([]any); ok {
		var out []string
		for _, x := range l {
			out = append(out, values(x, path)...)
		}
		return out
	}
	if path != "" {
		key, rest, _ := strings.Cut(path, ".")
		m, _ := v.(map[string]any)
		return values(m[key], rest)
	}
	switch x := v.(type) {
	case string:
		if x = strings.TrimSpace(x); x != "" {
			return []string{x}
		}
	case json.Number:
		return []string{x.String()}
	case bool:
		return []string{strconv.FormatBool(x)}
	}
	return nil
}

func first(v any, paths Paths) string {
	for _, p := range paths {
		if l := values(v, p); p != "" && len(l) > 0 {
			return l[0]
		}
	}
	return ""
}

func number(v any, paths Paths) float64 {
	n, _ := strconv.ParseFloat(first(v, paths), 64)
	return n
}

// address returns the first usable address of the wanted sort. Anything that
// is not an address is skipped, since it ends up in an ssh command.
func address(v any, paths Paths, private bool) string {
	for _, p := range paths {
		for _, s := range values(v, p) {
			s, _, _ = strings.Cut(s, "/")
			if ip, err := netip.ParseAddr(s); err == nil && !ip.IsUnspecified() && !ip.IsLoopback() && ip.Zone() == "" && ip.IsPrivate() == private {
				return ip.String()
			}
		}
	}
	return ""
}

var layouts = []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"}

func when(s string) time.Time {
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0).UTC()
	}
	return time.Time{}
}

func (p *Provider) server(it map[string]any) (infra.Server, error) {
	f := p.file.Fields
	id := first(it, f.ID)
	if id == "" {
		return infra.Server{}, fmt.Errorf("fields.id: nothing found at %s%s", strings.Join(f.ID, " or "), has(it))
	}
	s := infra.Server{
		ID: p.account + "/" + id, ProviderID: id, Account: p.account, Kind: p.kind,
		Name: first(it, f.Name), Status: p.status(first(it, f.Status)),
		IP: address(it, f.IP, false), PrivateIP: address(it, append(slices.Clone(f.PrivateIP), f.IP...), true),
		Region: first(it, f.Region), Size: first(it, f.Size), Image: first(it, f.Image),
		CPUs:     int(number(it, f.CPUs)),
		MemoryMB: int(number(it, f.MemoryMB) + 1024*number(it, f.MemoryGB)),
		DiskGB:   int(number(it, f.DiskGB) + number(it, f.DiskMB)/1024),
		Created:  when(first(it, f.Created)),
	}
	if s.Name == "" {
		s.Name = id
	}
	for _, t := range f.Tags {
		s.Tags = append(s.Tags, values(it, t)...)
	}
	if p.file.Console != "" {
		s.URL = strings.ReplaceAll(p.file.Console, "{id}", url.PathEscape(id))
	}
	return s, nil
}

func (p *Provider) status(word string) infra.Status {
	for s, words := range p.file.Status {
		if slices.ContainsFunc(words, func(w string) bool { return strings.EqualFold(w, word) }) {
			return s
		}
	}
	return infra.Unknown
}

// Do sends the action once, then watches the list until the server's status
// fits. Without a status in the file it can only tell that the request was
// accepted.
func (p *Provider) Do(ctx context.Context, s infra.Server, power infra.Power) error {
	if !slices.Contains(p.Powers(), power) {
		return fmt.Errorf("%s is not available for account %s", power, p.account)
	}
	id := s.ProviderID
	if s.Account != p.account || id == "" || strings.Trim(id, ".") == "" {
		return fmt.Errorf("%s: %q is not a server of account %s; refresh the list", power, s.Name, p.account)
	}
	c := p.file.Power[power]
	err := p.client.Do(ctx, c.Method, p.base+strings.ReplaceAll(c.Path, "{id}", url.PathEscape(id)), c.Body, nil)
	if err != nil {
		var refused *httpx.Error
		if errors.As(err, &refused) && refused.Status < 500 {
			return fmt.Errorf("%s %s: %s refused: %w", power, s.Name, p.file.Title, err)
		}
		return fmt.Errorf("%s %s: may or may not have been sent, check the server before retrying: %w", power, s.Name, err)
	}
	if len(p.file.Fields.Status) == 0 {
		return nil
	}
	want := infra.Running
	if power == infra.Shutdown || power == infra.PowerOff {
		want = infra.Stopped
	}
	for failures := 0; ; {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s %s: sent, but it was not %s yet when Omega stopped waiting", power, s.Name, want)
		case <-time.After(p.poll):
		}
		l, err := p.List(ctx)
		if err != nil {
			if failures++; failures >= maxPollFailures && ctx.Err() == nil {
				return fmt.Errorf("%s %s: sent, but its result is unknown; check the server before retrying: %w", power, s.Name, err)
			}
			continue
		}
		failures = 0
		i := slices.IndexFunc(l, func(x infra.Server) bool { return x.ProviderID == id })
		if i < 0 {
			return fmt.Errorf("%s %s: sent, but the server is no longer in the list", power, s.Name)
		}
		if l[i].Status == want {
			return nil
		}
	}
}
