// Package postmark lists Postmark mail servers and sender domains. It never
// sends mail or reactivates bounces.
package postmark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/codexpert/omega/internal/httpx"
	"github.com/codexpert/omega/internal/services"
)

const (
	typeServer = "mail server"
	typeDomain = "sending domain"

	verifyDKIM       = "verify-dkim"
	verifyReturnPath = "verify-return-path"

	dashboard = "https://account.postmarkapp.com"
	pageSize  = 100
	workers   = 4
	recent    = 15

	// Postmark asks for bounces under 10% and spam complaints under 0.1%.
	// Warnings start at half of each.
	badBounce, warnBounce = 10.0, 5.0
	badSpam, warnSpam     = 0.1, 0.05
	// Below this many sends one bounce swings the rate too far to call it bad.
	minSample = 20
)

// Client is a services.Service for one Postmark account. Server tokens are
// fetched when needed and never stored.
type Client struct {
	account, token, base string
}

var _ services.Service = (*Client)(nil)

func New(account, token string) *Client {
	return &Client{account: account, token: token, base: "https://api.postmarkapp.com"}
}

// Format keeps the account token out of %v and %#v dumps.
func (c *Client) Format(f fmt.State, _ rune) { io.WriteString(f, "postmark:"+c.account) }

func (c *Client) Account() string { return c.account }
func (c *Client) Kind() string    { return "postmark" }

type server struct {
	ID           int
	Name         string
	APITokens    []string `json:"ApiTokens"`
	ServerLink   string
	DeliveryType string
}

// usableToken skips tokens that are absent or masked.
func (s server) usableToken() string {
	for _, t := range s.APITokens {
		if t != "" && !strings.ContainsAny(t, "*•…") && !strings.Contains(t, "...") {
			return t
		}
	}
	return ""
}

type domain struct {
	ID                         int
	Name                       string
	DKIMVerified               bool
	WeakDKIM                   bool
	DKIMHost                   string
	DKIMTextValue              string
	DKIMPendingHost            string
	DKIMPendingTextValue       string
	ReturnPathDomain           string
	ReturnPathDomainVerified   bool
	ReturnPathDomainCNAMEValue string
}

type stats struct {
	Sent, Bounced, SpamComplaints   int
	BounceRate, SpamComplaintsRate  float64
	UniqueOpens, WithOpenTracking   int
	TotalClicks, UniqueLinksClicked int
	WithLinkTracking                int
}

type bounce struct {
	Type, Email, Subject string
	BouncedAt            time.Time
}

type stream struct {
	ID, Name, MessageStreamType string
	ArchivedAt                  *string
}

func (c *Client) do(ctx context.Context, header, token, method, path string, out any) error {
	err := httpx.New(c.base, map[string]string{header: token}).Do(ctx, method, path, nil, out)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	msg := err.Error()
	var he *httpx.Error
	if errors.As(err, &he) {
		var body struct{ Message string }
		switch {
		case he.Status == 401:
			msg += ": check the Postmark account API token"
		case he.Status != 429 && json.Unmarshal([]byte(he.Body), &body) == nil && body.Message != "":
			msg = fmt.Sprintf("HTTP %d: %s", he.Status, body.Message)
		}
	}
	for _, secret := range []string{token, c.token} {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
		}
	}
	// Not wrapped: the original error could still carry the token.
	return errors.New("postmark: " + clean(msg))
}

func (c *Client) accountDo(ctx context.Context, method, path string, out any) error {
	return c.do(ctx, "X-Postmark-Account-Token", c.token, method, path, out)
}

func (c *Client) serverGet(ctx context.Context, token, path string, out any) error {
	return c.do(ctx, "X-Postmark-Server-Token", token, http.MethodGet, path, out)
}

// paged reads every page of an account list whose array is named key.
func paged[T any](ctx context.Context, c *Client, path, key string) ([]T, error) {
	var all []T
	for {
		var raw map[string]json.RawMessage
		q := fmt.Sprintf("%s?count=%d&offset=%d", path, pageSize, len(all))
		if err := c.accountDo(ctx, http.MethodGet, q, &raw); err != nil {
			return nil, err
		}
		var total int
		var page []T
		if json.Unmarshal(raw["TotalCount"], &total) != nil || json.Unmarshal(raw[key], &page) != nil {
			return nil, fmt.Errorf("postmark: unexpected reply from %s", path)
		}
		all = append(all, page...)
		if len(page) == 0 || len(all) >= total {
			return all, nil
		}
	}
}

func (c *Client) List(ctx context.Context) ([]services.Item, error) {
	servers, err := paged[server](ctx, c, "/servers", "Servers")
	if err != nil {
		return nil, err
	}
	domains, err := paged[domain](ctx, c, "/domains", "Domains")
	if err != nil {
		return nil, err
	}

	items := make([]services.Item, len(servers), len(servers)+len(domains))
	var wg sync.WaitGroup
	slots := make(chan struct{}, workers)
	for i, s := range servers {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			items[i] = c.serverItem(ctx, s)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, d := range domains {
		items = append(items, c.domainItem(d))
	}
	return items, nil
}

func (c *Client) serverItem(ctx context.Context, s server) services.Item {
	it := services.Item{
		ID: strconv.Itoa(s.ID), Account: c.account, Kind: c.Kind(), Type: typeServer,
		Name: clean(s.Name), Health: services.OK, URL: fmt.Sprintf("%s/servers/%d", dashboard, s.ID),
	}
	if strings.HasPrefix(s.ServerLink, "https://postmarkapp.com/") || strings.HasPrefix(s.ServerLink, dashboard+"/") {
		it.URL = clean(s.ServerLink)
	}
	sandbox := s.DeliveryType == "Sandbox"
	if s.DeliveryType != "" {
		it.Facts = append(it.Facts, services.Fact{Label: "Delivery type", Value: clean(s.DeliveryType)})
	}
	unavailable := func(why string) services.Item {
		it.Health, it.Summary = services.Warn, "stats unavailable"
		it.Facts = append(it.Facts, services.Fact{Label: "Stats", Value: why})
		return it
	}
	token := s.usableToken()
	if token == "" {
		return unavailable(noToken)
	}
	var st stats
	if err := c.serverGet(ctx, token, "/stats/outbound?fromdate="+since(7), &st); err != nil {
		return unavailable(err.Error())
	}
	if st.Sent == 0 {
		it.Summary = "no mail in 7 days"
	} else {
		it.Summary = fmt.Sprintf("%d sent in 7d, %.1f%% bounced, %.2f%% spam", st.Sent, st.BounceRate, st.SpamComplaintsRate)
	}
	it.Facts = append(it.Facts,
		services.Fact{Label: "Sent (7 days)", Value: strconv.Itoa(st.Sent)},
		services.Fact{Label: "Bounce rate (7 days)", Value: fmt.Sprintf("%.2f%% (keep under 10%%)", st.BounceRate)},
		services.Fact{Label: "Spam complaint rate (7 days)", Value: fmt.Sprintf("%.3f%% (keep under 0.1%%)", st.SpamComplaintsRate)},
	)
	if sandbox {
		it.Summary = "sandbox, " + it.Summary
	} else {
		it.Health = health(st)
	}
	return it
}

const noToken = "Postmark returned no usable server API token (missing or masked); use an account token that can see server tokens"

func health(s stats) services.Health {
	switch {
	case s.BounceRate >= badBounce || s.SpamComplaintsRate >= badSpam:
		if s.Sent < minSample {
			return services.Warn
		}
		return services.Bad
	case s.BounceRate >= warnBounce || s.SpamComplaintsRate >= warnSpam:
		return services.Warn
	}
	return services.OK
}

func (c *Client) domainItem(d domain) services.Item {
	state := func(ok bool) string {
		if ok {
			return "verified"
		}
		return "not verified"
	}
	it := services.Item{
		ID: strconv.Itoa(d.ID), Account: c.account, Kind: c.Kind(), Type: typeDomain,
		Name: clean(d.Name), Health: services.OK, URL: dashboard + "/signature_domains",
		Summary: "DKIM " + state(d.DKIMVerified) + ", Return-Path " + state(d.ReturnPathDomainVerified),
		Facts: []services.Fact{
			{Label: "DKIM", Value: state(d.DKIMVerified)},
			{Label: "Return-Path", Value: state(d.ReturnPathDomainVerified)},
		},
	}
	if !d.DKIMVerified {
		it.Health = services.Warn
	}
	if d.WeakDKIM {
		it.Health = services.Warn
		it.Summary += ", weak DKIM key"
		it.Facts = append(it.Facts, services.Fact{Label: "DKIM strength", Value: "weak: request a new DKIM key in Postmark"})
	}
	return it
}

func (c *Client) Open(ctx context.Context, it services.Item) ([]services.Fact, error) {
	id, err := itemID(it)
	if err != nil {
		return nil, err
	}
	switch it.Type {
	case typeServer:
		return c.openServer(ctx, id)
	case typeDomain:
		var d domain
		if err := c.accountDo(ctx, http.MethodGet, "/domains/"+id, &d); err != nil {
			return nil, err
		}
		return dnsFacts(d), nil
	}
	return nil, fmt.Errorf("postmark: unknown item type %q", it.Type)
}

func (c *Client) openServer(ctx context.Context, id string) ([]services.Fact, error) {
	var s server
	if err := c.accountDo(ctx, http.MethodGet, "/servers/"+id, &s); err != nil {
		return nil, err
	}
	token := s.usableToken()
	if token == "" {
		return []services.Fact{{Label: "Details", Value: noToken}}, nil
	}
	var facts []services.Fact
	add := func(label, format string, args ...any) {
		facts = append(facts, services.Fact{Label: label, Value: fmt.Sprintf(format, args...)})
	}
	from := "?fromdate=" + since(30)

	var st stats
	if err := c.serverGet(ctx, token, "/stats/outbound"+from, &st); err != nil {
		add("Stats", "%v", err)
	} else {
		add("Sent (30 days)", "%d", st.Sent)
		add("Bounced (30 days)", "%d (%.2f%%)", st.Bounced, st.BounceRate)
		add("Spam complaints (30 days)", "%d (%.3f%%)", st.SpamComplaints, st.SpamComplaintsRate)
		if st.WithOpenTracking > 0 {
			add("Unique opens (30 days)", "%d of %d tracked (%.1f%%)", st.UniqueOpens, st.WithOpenTracking,
				100*float64(st.UniqueOpens)/float64(st.WithOpenTracking))
		} else {
			add("Opens (30 days)", "not tracked")
		}
		if st.WithLinkTracking > 0 {
			add("Clicks (30 days)", "%d total, %d unique links", st.TotalClicks, st.UniqueLinksClicked)
		} else {
			add("Clicks (30 days)", "not tracked")
		}
	}

	var types struct{ HardBounce, SoftBounce, Transient, SMTPApiError int }
	if err := c.serverGet(ctx, token, "/stats/outbound/bounces"+from, &types); err != nil {
		add("Bounce types", "%v", err)
	} else {
		add("Bounce types (30 days)", "hard %d, soft %d, transient %d, SMTP API error %d",
			types.HardBounce, types.SoftBounce, types.Transient, types.SMTPApiError)
	}

	var streams struct{ MessageStreams []stream }
	if err := c.serverGet(ctx, token, "/message-streams?MessageStreamType=All", &streams); err != nil {
		add("Message streams", "%v", err)
	}
	// /bounces covers only the default transactional stream unless asked
	// per stream, so merge them.
	var bounces []bounce
	for _, m := range streams.MessageStreams {
		if m.ArchivedAt != nil {
			continue
		}
		add("Stream", "%s (%s, %s)", clean(m.Name), clean(m.ID), clean(m.MessageStreamType))
		if m.MessageStreamType == "Inbound" {
			continue
		}
		var page struct{ Bounces []bounce }
		path := fmt.Sprintf("/bounces?count=%d&offset=0&messagestream=%s", recent, url.QueryEscape(m.ID))
		if err := c.serverGet(ctx, token, path, &page); err != nil {
			add("Recent bounces", "%s: %v", clean(m.ID), err)
		}
		bounces = append(bounces, page.Bounces...)
	}
	slices.SortStableFunc(bounces, func(a, b bounce) int { return b.BouncedAt.Compare(a.BouncedAt) })
	for _, b := range bounces[:min(len(bounces), recent)] {
		add("Bounce", "%s  %s  %s  %q", b.BouncedAt.UTC().Format("2006-01-02 15:04 UTC"),
			clean(b.Type), clean(b.Email), clean(b.Subject))
	}
	return facts, ctx.Err()
}

func dnsFacts(d domain) []services.Fact {
	var facts []services.Fact
	add := func(label, value string) {
		facts = append(facts, services.Fact{Label: label, Value: clean(value)})
	}
	host, value := d.DKIMPendingHost, d.DKIMPendingTextValue
	if host == "" && !d.DKIMVerified {
		host, value = d.DKIMHost, d.DKIMTextValue
	}
	if host != "" {
		add("Add TXT (DKIM) name", host)
		add("Add TXT (DKIM) value", value)
	}
	switch {
	case d.ReturnPathDomainVerified:
	case d.ReturnPathDomain == "":
		add("Return-Path", "no custom domain set; set one (e.g. pm-bounces."+d.Name+") in Postmark")
	default:
		target := d.ReturnPathDomainCNAMEValue
		if target == "" {
			target = "pm.mtasv.net"
		}
		add("Add CNAME (Return-Path) name", d.ReturnPathDomain)
		add("Add CNAME (Return-Path) value", target)
	}
	if len(facts) == 0 {
		add("DNS", "no records left to add")
	}
	return facts
}

func (c *Client) Actions(it services.Item) []services.Action {
	if it.Type != typeDomain {
		return nil
	}
	return []services.Action{
		{ID: verifyDKIM, Label: "Verify DKIM", Confirm: "Ask Postmark to re-check the DKIM DNS record for " + it.Name + "."},
		{ID: verifyReturnPath, Label: "Verify Return-Path", Confirm: "Ask Postmark to re-check the Return-Path DNS record for " + it.Name + "."},
	}
}

// Do returns an error when Postmark ran the check but the record still fails.
func (c *Client) Do(ctx context.Context, it services.Item, action string) error {
	id, err := itemID(it)
	if err != nil {
		return err
	}
	var endpoint string
	switch {
	case it.Type == typeDomain && action == verifyDKIM:
		endpoint = "verifyDkim"
	case it.Type == typeDomain && action == verifyReturnPath:
		endpoint = "verifyReturnPath"
	default:
		return fmt.Errorf("postmark: %q is not available for this item", action)
	}
	var d domain
	if err := c.accountDo(ctx, http.MethodPut, "/domains/"+id+"/"+endpoint, &d); err != nil {
		return err
	}
	if action == verifyDKIM && (!d.DKIMVerified || d.DKIMPendingHost != "") {
		return errors.New("DKIM not verified yet: add the TXT record shown for this domain, wait for DNS, retry")
	}
	if action == verifyReturnPath && !d.ReturnPathDomainVerified {
		return errors.New("Return-Path not verified yet: add the CNAME shown for this domain, wait for DNS, retry")
	}
	return nil
}

// itemID rejects anything that could change the request path.
func itemID(it services.Item) (string, error) {
	n, err := strconv.Atoi(it.ID)
	if err != nil || n <= 0 {
		return "", errors.New("postmark: invalid item ID; refresh the list")
	}
	return strconv.Itoa(n), nil
}

// since is the first day of an n-day window; Postmark stats use Eastern time.
func since(days int) string {
	return time.Now().In(time.FixedZone("EST", -5*3600)).AddDate(0, 0, 1-days).Format(time.DateOnly)
}

// clean drops control and invisible format characters (terminal escapes, bidi
// overrides) from remote text.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}
