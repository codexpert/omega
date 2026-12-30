// Package postshiba implements services.Service for the PostShiba email API.
package postshiba

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/codexpert/omega/internal/httpx"
	"github.com/codexpert/omega/internal/services"
)

const (
	typeTeam    = "team"
	typeDomain  = "sending domain"
	typeCluster = "cluster"

	dashboard = "https://app.postshiba.com"
	window    = 7 * 24 * time.Hour
)

var errNoAccess = errors.New(`PostShiba key can't read anything; create one with "Support" or "Full access" (not "Send only")`)

// Client reads one PostShiba team.
type Client struct {
	account string
	team    string // empty means discover it, which needs a Full access key
	api     *httpx.Client
}

var _ services.Service = (*Client)(nil)

// New takes an API key, or "TEAMID:KEY". A Support key needs the second form
// because the API gives it no way to learn its team id.
func New(account, key string) *Client {
	team, token, ok := strings.Cut(strings.TrimSpace(key), ":")
	if !ok {
		team, token = "", team
	}
	return &Client{
		account: account,
		team:    strings.TrimSpace(team),
		api: httpx.New("https://app.postshiba.com/api/v1", map[string]string{
			"Authorization": "Bearer " + strings.TrimSpace(token),
		}),
	}
}

func (c *Client) Account() string { return c.account }
func (c *Client) Kind() string    { return "postshiba" }

func (c *Client) get(ctx context.Context, path string, out any) error {
	return clear(c.api.Do(ctx, http.MethodGet, path, nil, out))
}

// clear strips control characters that a server error body could carry into
// the terminal.
func clear(err error) error {
	var e *httpx.Error
	if errors.As(err, &e) {
		e.Body = clean(e.Body)
	}
	return err
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// forbidden reports that the key's access level excludes an endpoint. Other
// 403s (network policy, suspension) must reach the user.
func forbidden(err error) bool {
	var e *httpx.Error
	return errors.As(err, &e) && e.Status == 403 && strings.Contains(e.Body, `"forbidden"`)
}

func mismatch(err error) bool {
	var e *httpx.Error
	return errors.As(err, &e) && e.Status == 404 && strings.Contains(e.Body, "team_mismatch")
}

func teamPath(id, rest string) string { return "/teams/" + url.PathEscape(id) + rest }

type team struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type status struct {
	Suspended     bool   `json:"suspended"`
	KYC           string `json:"kyc_status"`
	ClustersAtCap []struct {
		Name   string `json:"name"`
		Hourly int    `json:"hourly_remaining"`
		Daily  int    `json:"daily_remaining"`
		Queued int    `json:"queued"`
	} `json:"clusters_at_cap"`
	HeldTenants []struct {
		Slug string `json:"slug"`
	} `json:"held_tenants"`
}

type analytics struct {
	Totals struct {
		Processed   int `json:"processed"`
		Delivered   int `json:"delivered"`
		Deferred    int `json:"deferred"`
		Bounce      int `json:"bounce"`
		Spamreport  int `json:"spamreport"`
		Unsubscribe int `json:"unsubscribe"`
	} `json:"totals"`
}

type domain struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Tenant           string `json:"tenant"`
	DKIMStatus       string `json:"dkim_status"`
	ReturnPathStatus string `json:"return_path_status"`
	DMARCStatus      string `json:"dmarc_status"`
	SendingAllowed   bool   `json:"sending_allowed"`
	DKIMManual       bool   `json:"dkim_manual"`
	DKIMTxt          string `json:"dkim_txt"`
	DKIMSelector     string `json:"dkim_selector"`
	DKIMHost         string `json:"dkim_cname_host"`
	DKIMTarget       string `json:"dkim_cname_target"`
	DMARCHost        string `json:"dmarc_host"`
	DMARCRecord      string `json:"dmarc_record"`
	ReturnPathHost   string `json:"return_path_host"`
	ReturnPathTarget string `json:"return_path_target"`
	LastError        string `json:"last_verification_error"`
	Suspended        bool   `json:"suspended"`
	SuspendedReason  string `json:"suspended_reason"`
	OperatorHeld     bool   `json:"operator_held"`
	Primary          bool   `json:"primary"`
	Queued           int    `json:"queued_messages"`
}

type cluster struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Status         string `json:"status"`
	DesiredStatus  string `json:"desired_status"`
	Classification string `json:"classification"`
	Region         string `json:"region"`
	Plan           string `json:"plan"`
	PerHour        int    `json:"emails_per_hour"`
	PerDay         int    `json:"emails_per_day"`
	SendingReady   bool   `json:"sending_ready"`
	SMTPEndpoint   string `json:"smtp_endpoint"`
	SendingIPs     []struct {
		Address   string `json:"address"`
		Status    string `json:"status"`
		DownSince string `json:"egress_down_since"`
	} `json:"sending_ips"`
	Refused []struct {
		Reason string `json:"reason"`
		Count  int    `json:"count"`
	} `json:"refused_sends"`
}

type event struct {
	Type        string    `json:"event_type"`
	Recipient   string    `json:"recipient"`
	Class       string    `json:"bounce_classification"`
	Reason      string    `json:"bounce_reason"`
	Explanation string    `json:"explanation"`
	At          time.Time `json:"occurred_at"`
	Payload     struct {
		Subject string `json:"subject"`
		Reason  string `json:"reason"`
	} `json:"payload"`
}

// List returns the team, then its sending domains and clusters. Sections the
// key's access level excludes are left out.
func (c *Client) List(ctx context.Context) ([]services.Item, error) {
	t, st, err := c.findTeam(ctx)
	if err != nil {
		return nil, err
	}

	var an *analytics
	since := url.QueryEscape(time.Now().Add(-window).UTC().Format(time.RFC3339))
	if err := c.get(ctx, teamPath(t.ID, "/analytics?since="+since), &an); err != nil && !forbidden(err) {
		return nil, err
	}
	var domains []domain
	if err := c.get(ctx, teamPath(t.ID, "/sending_domains"), &domains); err != nil && !forbidden(err) {
		return nil, err
	}
	var clusters []cluster
	if err := c.get(ctx, teamPath(t.ID, "/clusters"), &clusters); err != nil && !forbidden(err) {
		return nil, err
	}

	var items []services.Item
	if st != nil || an != nil {
		items = append(items, c.teamItem(t, st, an))
	}
	for _, d := range domains {
		items = append(items, c.domainItem(d))
	}
	for _, cl := range clusters {
		items = append(items, c.clusterItem(cl))
	}
	// A readable but empty list decodes to non-nil, so nil means unreadable.
	if st == nil && an == nil && domains == nil && clusters == nil {
		return nil, errNoAccess
	}
	return items, nil
}

// findTeam returns the key's team and its status (nil if the key can't read it).
func (c *Client) findTeam(ctx context.Context) (team, *status, error) {
	fetch := func(id string) (*status, error) {
		var st *status
		err := c.get(ctx, teamPath(id, "/status"), &st)
		if forbidden(err) {
			return nil, nil
		}
		if mismatch(err) {
			return nil, fmt.Errorf("PostShiba team id doesn't match this key; copy it from the API keys page: %w", err)
		}
		return st, err
	}
	if c.team != "" {
		st, err := fetch(c.team)
		return team{ID: c.team, Name: "team " + clean(c.team)}, st, err
	}

	var after string
	for {
		var page []team
		path := "/teams"
		if after != "" {
			path += "?after=" + url.QueryEscape(after)
		}
		if err := c.get(ctx, path, &page); err != nil {
			if forbidden(err) {
				return team{}, nil, errors.New(`PostShiba only lets "Full access" keys look up the team id; for a "Support" key store it as TEAMID:KEY (id is on the API keys page)`)
			}
			return team{}, nil, err
		}
		if len(page) == 0 || page[len(page)-1].ID == after {
			return team{}, nil, errors.New("PostShiba returned no team for this key; store it as TEAMID:KEY")
		}
		// The user may belong to several teams; the key only works on one.
		for _, t := range page {
			st, err := fetch(t.ID)
			if !mismatch(err) {
				return t, st, err
			}
		}
		after = page[len(page)-1].ID
	}
}

func percent(n, of int) string {
	if of == 0 {
		return "n/a"
	}
	return strconv.FormatFloat(100*float64(n)/float64(of), 'f', 2, 64) + "%"
}

func worse(a, b services.Health) services.Health {
	if a == services.Bad || b == services.OK {
		return a
	}
	return b
}

func (c *Client) item(id, typ, name string) services.Item {
	return services.Item{
		ID: id, Account: c.account, Kind: c.Kind(), Type: typ,
		Name: clean(name), Health: services.OK, URL: dashboard,
	}
}

func (c *Client) teamItem(t team, st *status, an *analytics) services.Item {
	it := c.item(t.ID, typeTeam, t.Name)
	var summary []string
	fact := func(label, value string) {
		it.Facts = append(it.Facts, services.Fact{Label: label, Value: clean(value)})
	}
	if st != nil {
		sending := "active"
		if st.Suspended {
			sending, it.Health = "suspended", services.Bad
		}
		summary = append(summary, "sending "+sending)
		fact("Sending", sending)
		if st.KYC != "" {
			fact("Production approval", st.KYC)
			if st.KYC != "approved" {
				it.Health = worse(it.Health, services.Warn)
				summary = append(summary, "approval "+clean(st.KYC))
			}
		}
		for _, cl := range st.ClustersAtCap {
			it.Health = worse(it.Health, services.Warn)
			fact("Cluster at cap", fmt.Sprintf("%s: %d left this hour, %d today, %d queued", cl.Name, cl.Hourly, cl.Daily, cl.Queued))
		}
		for _, h := range st.HeldTenants {
			it.Health = worse(it.Health, services.Warn)
			fact("Held tenant", h.Slug)
		}
	}
	if an != nil {
		n := an.Totals
		fact("Processed (7d)", strconv.Itoa(n.Processed))
		fact("Delivered (7d)", fmt.Sprintf("%d (%s)", n.Delivered, percent(n.Delivered, n.Processed)))
		fact("Deferred (7d)", strconv.Itoa(n.Deferred))
		fact("Bounced (7d)", fmt.Sprintf("%d (%s)", n.Bounce, percent(n.Bounce, n.Processed)))
		fact("Complaints (7d)", fmt.Sprintf("%d (%s)", n.Spamreport, percent(n.Spamreport, n.Delivered)))
		fact("Unsubscribes (7d)", strconv.Itoa(n.Unsubscribe))
		summary = append(summary, fmt.Sprintf("7d: %d sent, %s bounced, %s complaints",
			n.Processed, percent(n.Bounce, n.Processed), percent(n.Spamreport, n.Delivered)))
		// Common mailbox-provider limits: 5% bounces, 0.3% complaints.
		switch {
		case n.Bounce*100 >= n.Processed*5 && n.Bounce > 0, n.Spamreport*1000 >= n.Delivered*3 && n.Spamreport > 0:
			it.Health = services.Bad
		case n.Bounce*100 >= n.Processed*2 && n.Bounce > 0, n.Spamreport*1000 >= n.Delivered && n.Spamreport > 0:
			it.Health = worse(it.Health, services.Warn)
		}
	}
	it.Summary = strings.Join(summary, ", ")
	return it
}

func (c *Client) domainItem(d domain) services.Item {
	it := c.item(d.ID, typeDomain, d.Name)
	switch {
	case d.Suspended || d.OperatorHeld:
		it.Health, it.Summary = services.Bad, "suspended"
		if d.SuspendedReason != "" {
			it.Summary += ": " + clean(d.SuspendedReason)
		}
	case !d.SendingAllowed:
		it.Health = services.Bad
		it.Summary = clean(fmt.Sprintf("cannot send: DKIM %s, return-path %s", d.DKIMStatus, d.ReturnPathStatus))
	case d.DKIMStatus != "verified" || d.ReturnPathStatus != "verified":
		it.Health = services.Warn
		it.Summary = clean(fmt.Sprintf("DKIM %s, return-path %s", d.DKIMStatus, d.ReturnPathStatus))
	default:
		it.Summary = "verified"
	}
	it.Facts = []services.Fact{
		{Label: "Tenant", Value: clean(d.Tenant)},
		{Label: "Primary", Value: strconv.FormatBool(d.Primary)},
		{Label: "Queued messages", Value: strconv.Itoa(d.Queued)},
	}
	return it
}

func (c *Client) clusterItem(cl cluster) services.Item {
	it := c.item(cl.ID, typeCluster, cl.Name)
	switch {
	case cl.Status == "suspended" || cl.DesiredStatus == "suspended":
		it.Health = services.Bad
	case !cl.SendingReady:
		it.Health = services.Warn
	}
	ready := "ready"
	if !cl.SendingReady {
		ready = "not ready to send"
	}
	it.Summary = clean(fmt.Sprintf("%s, %s, %s", cl.Status, cl.Classification, ready))
	it.Facts = []services.Fact{
		{Label: "Region", Value: clean(cl.Region)},
	}
	return it
}

// Open fetches the current state of one item.
func (c *Client) Open(ctx context.Context, it services.Item) ([]services.Fact, error) {
	switch it.Type {
	case typeTeam:
		return c.openTeam(ctx, it.ID)
	case typeDomain:
		var d domain
		if err := c.get(ctx, "/sending_domains/"+url.PathEscape(it.ID), &d); err != nil {
			return nil, err
		}
		return domainFacts(d), nil
	case typeCluster:
		var cl cluster
		if err := c.get(ctx, "/clusters/"+url.PathEscape(it.ID), &cl); err != nil {
			return nil, err
		}
		return clusterFacts(cl), nil
	}
	return nil, fmt.Errorf("unknown PostShiba item type %q", it.Type)
}

func (c *Client) openTeam(ctx context.Context, id string) ([]services.Fact, error) {
	const perType = 10
	since := url.QueryEscape(time.Now().Add(-window).UTC().Format(time.RFC3339))
	var events []event
	full := false
	for _, typ := range []string{"bounce", "dropped", "spamreport"} {
		var page []event
		path := fmt.Sprintf("/message_events?event_type=%s&since=%s&limit=%d", typ, since, perType)
		if err := c.get(ctx, teamPath(id, path), &page); err != nil {
			return nil, err
		}
		events = append(events, page...)
		if len(page) == perType {
			full = true
		}
	}
	slices.SortStableFunc(events, func(a, b event) int { return b.At.Compare(a.At) })

	count, err := c.countSuppressions(ctx, id)
	if err != nil {
		return nil, err
	}
	facts := []services.Fact{{Label: "Suppressed addresses", Value: count}}
	if len(events) == 0 {
		return append(facts, services.Fact{Label: "Failures (7d)", Value: "none"}), nil
	}
	if full {
		facts = append(facts, services.Fact{Label: "Failures (7d)", Value: fmt.Sprintf("the latest %d of each kind; there may be more", perType)})
	}
	for _, e := range events {
		parts := []string{e.Recipient}
		if e.Payload.Subject != "" {
			parts = append(parts, strconv.Quote(clean(e.Payload.Subject)))
		}
		for _, why := range []string{e.Explanation, e.Reason, e.Payload.Reason, e.Class} {
			if why != "" {
				parts = append(parts, why)
				break
			}
		}
		facts = append(facts, services.Fact{
			Label: clean(e.Type) + " " + e.At.UTC().Format("Jan 2 15:04"),
			Value: clean(strings.Join(parts, " - ")),
		})
	}
	return facts, nil
}

func (c *Client) countSuppressions(ctx context.Context, id string) (string, error) {
	const limit, maxPages = 1000, 50
	total, after := 0, ""
	for range maxPages {
		var page []struct {
			ID string `json:"id"`
		}
		path := "/suppressions?limit=" + strconv.Itoa(limit)
		if after != "" {
			path += "&after=" + url.QueryEscape(after)
		}
		if err := c.get(ctx, teamPath(id, path), &page); err != nil {
			return "", err
		}
		total += len(page)
		if len(page) < limit {
			return strconv.Itoa(total), nil
		}
		after = page[len(page)-1].ID
	}
	return strconv.Itoa(total) + "+", nil
}

func domainFacts(d domain) []services.Fact {
	var facts []services.Fact
	add := func(label, value string) {
		facts = append(facts, services.Fact{Label: label, Value: clean(value)})
	}
	add("Sending allowed", strconv.FormatBool(d.SendingAllowed))
	if d.Suspended || d.OperatorHeld {
		add("Suspended", d.SuspendedReason)
	}
	if d.DKIMManual {
		add("DKIM ("+d.DKIMStatus+")", "TXT "+d.DKIMSelector+"._domainkey."+d.Name+" = "+d.DKIMTxt)
	} else {
		add("DKIM ("+d.DKIMStatus+")", "CNAME "+d.DKIMHost+" -> "+d.DKIMTarget)
	}
	add("Return-path ("+d.ReturnPathStatus+")", "CNAME "+d.ReturnPathHost+" -> "+d.ReturnPathTarget)
	add("DMARC ("+d.DMARCStatus+", optional)", "TXT "+d.DMARCHost+" = "+d.DMARCRecord)
	if d.LastError != "" {
		add("Last check error", d.LastError)
	}
	return facts
}

func clusterFacts(cl cluster) []services.Fact {
	var facts []services.Fact
	add := func(label, value string) {
		facts = append(facts, services.Fact{Label: label, Value: clean(value)})
	}
	add("Status", cl.Status)
	add("Desired status", cl.DesiredStatus)
	add("Ready to send", strconv.FormatBool(cl.SendingReady))
	add("Type", cl.Classification)
	add("Plan", fmt.Sprintf("%s (%d/hour, %d/day)", cl.Plan, cl.PerHour, cl.PerDay))
	add("SMTP", cl.SMTPEndpoint)
	for _, ip := range cl.SendingIPs {
		v := ip.Address + " " + ip.Status
		if ip.DownSince != "" {
			v += ", down since " + ip.DownSince
		}
		add("Sending IP", v)
	}
	for _, r := range cl.Refused {
		add("Refused sends (12h)", fmt.Sprintf("%d: %s", r.Count, r.Reason))
	}
	return facts
}

func (c *Client) Actions(it services.Item) []services.Action {
	if it.Type != typeDomain {
		return nil
	}
	return []services.Action{{
		ID:      "verify",
		Label:   "Verify DNS",
		Confirm: "Ask PostShiba to re-check the DNS records of " + it.Name + " now.",
	}}
}

func (c *Client) Do(ctx context.Context, it services.Item, action string) error {
	if it.Type != typeDomain || action != "verify" {
		return fmt.Errorf("unknown PostShiba action %q for %s", action, it.Type)
	}
	var d domain
	err := clear(c.api.Do(ctx, http.MethodPost, "/sending_domains/"+url.PathEscape(it.ID)+"/verify", nil, &d))
	if forbidden(err) {
		return errors.New(`verifying a domain needs a PostShiba "Full access" key`)
	}
	if err == nil && (d.DKIMStatus != "verified" || d.ReturnPathStatus != "verified") {
		return fmt.Errorf("checked, but not verified yet: DKIM %s, return path %s", cmp.Or(clean(d.DKIMStatus), "unknown"), cmp.Or(clean(d.ReturnPathStatus), "unknown"))
	}
	return err
}
