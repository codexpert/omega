// Package digitalocean is the DigitalOcean infra.Provider.
package digitalocean

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/codexpert/omega/internal/infra"
	"github.com/digitalocean/godo"
	"golang.org/x/oauth2"
)

const (
	perPage = 200
	// Consecutive failed status checks tolerated before giving up on an action.
	maxPollFailures = 3
)

type Provider struct {
	account string
	client  *godo.Client
	poll    time.Duration
}

var _ infra.Provider = (*Provider)(nil)

func New(account, token string) *Provider {
	// godo.NewClient, unlike godo.NewFromToken, never retries, so a write is
	// sent once.
	client := godo.NewClient(&http.Client{
		Timeout: 30 * time.Second,
		Transport: &oauth2.Transport{
			Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: strings.TrimSpace(token)}),
		},
		// A followed 307 would send a write twice, with the token.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	return &Provider{account: account, client: client, poll: 2 * time.Second}
}

func (p *Provider) Account() string { return p.account }
func (p *Provider) Kind() string    { return "digitalocean" }

func (p *Provider) List(ctx context.Context) ([]infra.Server, error) {
	var out []infra.Server
	opt := &godo.ListOptions{Page: 1, PerPage: perPage}
	for {
		droplets, res, err := p.client.Droplets.List(ctx, opt)
		if err != nil {
			return nil, fmt.Errorf("list droplets: %w", explain(err, "droplet:read"))
		}
		for _, d := range droplets {
			out = append(out, p.server(d))
		}
		if res.Links == nil || res.Links.IsLastPage() || len(droplets) == 0 {
			return out, nil
		}
		opt.Page++
	}
}

func (p *Provider) server(d godo.Droplet) infra.Server {
	id := strconv.Itoa(d.ID)
	s := infra.Server{
		ID:         p.account + "/" + id,
		Name:       d.Name,
		Account:    p.account,
		Kind:       p.Kind(),
		ProviderID: id,
		Status:     status(d.Status),
		Size:       d.SizeSlug,
		CPUs:       d.Vcpus,
		MemoryMB:   d.Memory,
		DiskGB:     d.Disk,
		Tags:       d.Tags,
		URL:        "https://cloud.digitalocean.com/droplets/" + id,
	}
	s.Created, _ = time.Parse(time.RFC3339, d.Created)
	if d.Region != nil {
		s.Region = d.Region.Slug
	}
	// Absent when the token lacks image:read.
	if i := d.Image; i != nil {
		s.Image = strings.TrimSpace(i.Distribution + " " + i.Name)
		if strings.HasPrefix(i.Name, i.Distribution) {
			s.Image = i.Name
		}
	}
	if n := d.Networks; n != nil {
		for _, a := range n.V4 {
			switch {
			case a.Type == "public" && s.IP == "":
				s.IP = a.IPAddress
			case a.Type == "private" && s.PrivateIP == "":
				s.PrivateIP = a.IPAddress
			}
		}
		for _, a := range n.V6 {
			if a.Type == "public" && s.IP == "" {
				s.IP = a.IPAddress
			}
		}
	}
	return s
}

func status(s string) infra.Status {
	switch s {
	case "new":
		return infra.Busy
	case "active":
		return infra.Running
	case "off", "archive":
		return infra.Stopped
	}
	return infra.Unknown
}

// Do sends the action once and waits for it to finish. A completed Shutdown
// only means DigitalOcean issued it; the OS may still ignore it.
func (p *Provider) Do(ctx context.Context, s infra.Server, power infra.Power) error {
	id, err := strconv.Atoi(s.ProviderID)
	if err != nil || id < 1 {
		return fmt.Errorf("%s: invalid droplet id %q; refresh the server list", power, s.ProviderID)
	}
	actions := p.client.DropletActions
	var send func(context.Context, int) (*godo.Action, *godo.Response, error)
	switch power {
	case infra.PowerOn:
		send = actions.PowerOn
	case infra.Reboot:
		send = actions.Reboot
	case infra.Shutdown:
		send = actions.Shutdown
	case infra.PowerOff:
		send = actions.PowerOff
	case infra.Reset:
		send = actions.PowerCycle
	default:
		return fmt.Errorf("unsupported power action %q", power)
	}

	a, _, err := send(ctx, id)
	if err != nil {
		var reply *godo.ErrorResponse
		if errors.As(err, &reply) && reply.Response.StatusCode < 500 {
			return fmt.Errorf("%s %s: %w", power, s.Name, explain(err, "droplet:update"))
		}
		return fmt.Errorf("%s %s: may or may not have been sent, check the droplet before retrying: %w", power, s.Name, explain(err, "droplet:update"))
	}
	if a == nil || a.ID < 1 {
		return fmt.Errorf("%s %s: sent, but DigitalOcean returned no action; check the droplet before retrying", power, s.Name)
	}
	if err := p.wait(ctx, id, a); err != nil {
		return fmt.Errorf("%s %s: %w", power, s.Name, err)
	}
	return nil
}

func (p *Provider) wait(ctx context.Context, dropletID int, a *godo.Action) error {
	actionID, state, failures := a.ID, a.Status, 0
	for {
		switch state {
		case godo.ActionCompleted:
			return nil
		case "errored":
			return fmt.Errorf("DigitalOcean reports action %d errored; check the droplet in the console", actionID)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("sent, stopped waiting before it finished: %w", ctx.Err())
		case <-time.After(p.poll):
		}
		got, _, err := p.client.DropletActions.Get(ctx, dropletID, actionID)
		switch {
		case err == nil && got != nil:
			state, failures = got.Status, 0
		case ctx.Err() != nil:
			// The select above reports it.
		default:
			if err == nil {
				err = errors.New("empty reply")
			}
			if failures++; failures >= maxPollFailures || !transient(err) {
				return fmt.Errorf("sent, but its result is unknown; check the droplet before retrying: %w", explain(err, "droplet:read"))
			}
		}
	}
}

func transient(err error) bool {
	var reply *godo.ErrorResponse
	if !errors.As(err, &reply) {
		return true
	}
	code := reply.Response.StatusCode
	return code == http.StatusTooManyRequests || code >= 500
}

// apiError replaces godo's long message while keeping it reachable by errors.As.
type apiError struct {
	msg   string
	cause error
}

func (e *apiError) Error() string { return e.msg }
func (e *apiError) Unwrap() error { return e.cause }

func explain(err error, scope string) error {
	var reply *godo.ErrorResponse
	if !errors.As(err, &reply) {
		return err
	}
	detail := strings.Join(strings.Fields(reply.Message), " ")
	if len(detail) > 200 {
		detail = detail[:200] + "..."
	}
	var msg string
	switch code := reply.Response.StatusCode; code {
	case http.StatusUnauthorized:
		msg = "DigitalOcean rejected the token (401); create a new one and update this account"
	case http.StatusForbidden:
		msg = fmt.Sprintf("DigitalOcean token lacks permission (403); give it the %s scope", scope)
	case http.StatusNotFound:
		msg = "not found on DigitalOcean (404); refresh the server list"
	case http.StatusTooManyRequests:
		msg = "DigitalOcean rate limit reached (429); try again " + retryAt(reply.Response)
	case http.StatusUnprocessableEntity:
		msg = fmt.Sprintf("DigitalOcean refused (422): %s If the droplet is locked or busy, wait for its current action to finish", sentence(detail))
	default:
		msg = fmt.Sprintf("DigitalOcean HTTP %d: %s", code, detail)
	}
	return &apiError{msg, err}
}

func sentence(s string) string {
	return strings.TrimSuffix(s, ".") + "."
}

func retryAt(res *http.Response) string {
	if unix, err := strconv.ParseInt(res.Header.Get("RateLimit-Reset"), 10, 64); err == nil && unix > 0 {
		return "after " + time.Unix(unix, 0).Format("15:04:05")
	}
	return "shortly"
}
