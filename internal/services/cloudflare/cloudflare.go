// Package cloudflare lists zones and manages their cache through the
// Cloudflare v4 API.
package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/codexpert/omega/internal/httpx"
	"github.com/codexpert/omega/internal/services"
)

const (
	permZone         = "Zone > Zone > Read"
	permDNS          = "Zone > DNS > Read"
	permSettings     = "Zone > Zone Settings > Read"
	permSettingsEdit = "Zone > Zone Settings > Edit"
	permPurge        = "Zone > Cache Purge > Purge"
	permAnalytics    = "Zone > Analytics > Read"
	permSSL          = "Zone > SSL and Certificates > Read"
)

type Client struct {
	account string
	http    *httpx.Client
	now     func() time.Time
}

var _ services.Service = (*Client)(nil)

func New(account, token string) *Client {
	return &Client{
		account: account,
		http: httpx.New("https://api.cloudflare.com/client/v4", map[string]string{
			"Authorization": "Bearer " + strings.TrimSpace(token),
		}),
		now: time.Now,
	}
}

func (c *Client) Account() string { return c.account }
func (c *Client) Kind() string    { return "cloudflare" }

type apiMessage struct {
	Message string `json:"message"`
}

type envelope[T any] struct {
	Success    bool         `json:"success"`
	Errors     []apiMessage `json:"errors"`
	Result     T            `json:"result"`
	ResultInfo struct {
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

// apiError is a failure Cloudflare explained. status is 0 for a 2xx reply.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string {
	switch e.status {
	case http.StatusUnauthorized:
		return "Cloudflare rejected the token; save a new one with omega auth add"
	case http.StatusTooManyRequests:
		return "Cloudflare rate limit hit; wait 5 minutes"
	}
	return "Cloudflare: " + e.msg
}

// A regexp rather than JSON decoding: httpx truncates long error bodies.
var messageRE = regexp.MustCompile(`"message":\s*"((?:[^"\\]|\\.)*)"`)

func explain(err error) error {
	var he *httpx.Error
	if !errors.As(err, &he) {
		return err
	}
	var msgs []string
	for _, m := range messageRE.FindAllStringSubmatch(he.Body, -1) {
		s, uerr := strconv.Unquote(`"` + m[1] + `"`)
		if uerr != nil {
			s = m[1]
		}
		msgs = append(msgs, s)
	}
	msg := strings.Join(msgs, "; ")
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", he.Status)
	}
	return &apiError{he.Status, msg}
}

// denied turns a permission failure into advice naming the missing permission.
func denied(err error, perm string) error {
	var ae *apiError
	if !errors.As(err, &ae) {
		return err
	}
	switch {
	case strings.Contains(ae.msg, "does not have access to the path"):
		return errors.New("not available on this zone's plan")
	case ae.status == http.StatusForbidden, strings.Contains(ae.msg, "not authorized"):
		return fmt.Errorf("token needs permission %s (%w)", perm, err)
	}
	return err
}

func call[T any](ctx context.Context, c *Client, method, path string, in any) (envelope[T], error) {
	var env envelope[T]
	if err := c.http.Do(ctx, method, path, in, &env); err != nil {
		return env, explain(err)
	}
	if !env.Success {
		var msgs []string
		for _, e := range env.Errors {
			msgs = append(msgs, e.Message)
		}
		if len(msgs) == 0 {
			msgs = []string{"request failed without a reason"}
		}
		return env, &apiError{msg: strings.Join(msgs, "; ")}
	}
	return env, nil
}

func pages[T any](ctx context.Context, c *Client, path string, perPage int) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		env, err := call[[]T](ctx, c, http.MethodGet, fmt.Sprintf("%s?per_page=%d&page=%d", path, perPage, page), nil)
		if err != nil {
			return nil, err
		}
		all = append(all, env.Result...)
		if page >= env.ResultInfo.TotalPages || len(env.Result) == 0 {
			return all, nil
		}
	}
}

type zone struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Status      string   `json:"status"`
	Paused      bool     `json:"paused"`
	NameServers []string `json:"name_servers"`
	Account     struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"account"`
	Plan struct {
		Name string `json:"name"`
	} `json:"plan"`
}

func health(z zone) services.Health {
	switch z.Status {
	case "moved", "deactivated", "deleted", "purged":
		return services.Bad
	case "active":
		if !z.Paused {
			return services.OK
		}
	}
	return services.Warn
}

func (c *Client) List(ctx context.Context) ([]services.Item, error) {
	zones, err := pages[zone](ctx, c, "/zones", 50)
	if err != nil {
		return nil, denied(err, permZone)
	}
	traffic := c.traffic(ctx, zones)
	items := make([]services.Item, 0, len(zones))
	for _, z := range zones {
		state := z.Status
		if z.Paused {
			state += ", paused"
		}
		// The API calls plans "Free Website", "Pro Website" and so on.
		plan := strings.TrimSuffix(z.Plan.Name, " Website")
		summary := state
		if plan != "" {
			summary += ", " + plan + " plan"
		}
		facts := []services.Fact{{Label: "Status", Value: state}, {Label: "Plan", Value: plan}}
		if len(z.NameServers) > 0 {
			facts = append(facts, services.Fact{Label: "Nameservers", Value: strings.Join(z.NameServers, ", ")})
		}
		h, t := health(z), traffic[z.ID]
		// A few failures on a quiet zone are not worth an alert.
		if t != nil && t.Errors >= 100 && t.Errors*100 >= t.Requests {
			summary = fmt.Sprintf("%.1f%% of requests failed (5xx) in 24h, %s", 100*float64(t.Errors)/float64(t.Requests), summary)
			if h == services.OK {
				h = services.Warn
			}
		}
		items = append(items, services.Item{
			ID: z.ID, Account: c.account, Kind: c.Kind(), Type: "zone", Name: z.Name,
			Owner: clean(z.Account.Name), Health: h, Summary: summary, Facts: facts, Traffic: t,
			URL: "https://dash.cloudflare.com/" + url.PathEscape(z.Account.ID) + "/" + url.PathEscape(z.Name),
		})
	}
	return items, nil
}

// clean keeps record text from carrying terminal control sequences.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func (c *Client) Actions(it services.Item) []services.Action {
	return []services.Action{
		{ID: "purge", Label: "Purge cache", Confirm: fmt.Sprintf(
			"Purge everything cached for %s. Every request goes to the origin until the cache refills, which can sharply raise origin load.", it.Name)},
		{ID: "dev-on", Label: "Development mode on", Confirm: fmt.Sprintf(
			"Bypass Cloudflare's cache for %s for 3 hours (or until turned off). All requests for cached files hit the origin, raising its load.", it.Name)},
		{ID: "dev-off", Label: "Development mode off", Confirm: fmt.Sprintf(
			"Turn development mode off for %s, so Cloudflare serves from cache again.", it.Name)},
	}
}

func (c *Client) Do(ctx context.Context, it services.Item, action string) error {
	base := "/zones/" + url.PathEscape(it.ID)
	var (
		method, path, perm string
		body               any
	)
	switch action {
	case "purge":
		method, path, perm = http.MethodPost, base+"/purge_cache", permPurge
		body = map[string]bool{"purge_everything": true}
	case "dev-on", "dev-off":
		method, path, perm = http.MethodPatch, base+"/settings/development_mode", permSettingsEdit
		body = map[string]string{"value": strings.TrimPrefix(action, "dev-")}
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	if _, err := call[any](ctx, c, method, path, body); err != nil {
		return denied(err, perm)
	}
	return nil
}
