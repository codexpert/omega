package postshiba

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/codexpert/omega/internal/services"
)

var (
	_ services.Paneler   = (*Client)(nil)
	_ services.RowOpener = (*Client)(nil)
)

// Panes are for the team and its clusters. A sending domain has only its DNS
// records to show, so it opens as a plain list of facts.
func (c *Client) Panes(it services.Item) []services.Pane {
	panes := []services.Pane{
		{ID: "sending", Title: "Sending", Ranges: []services.Range{services.Week, services.Month, services.Day}},
		{ID: "messages", Title: "Messages"},
		{ID: "failures", Title: "Failures", Ranges: []services.Range{services.Week, services.Month}},
		{ID: "suppressions", Title: "Suppressed", Manual: true},
		{ID: "settings", Title: "Settings"},
	}
	switch it.Type {
	case typeTeam:
		return panes
	case typeCluster: // suppressed addresses belong to the team
		return slices.DeleteFunc(panes, func(p services.Pane) bool { return p.ID == "suppressions" })
	}
	return nil
}

func (c *Client) Load(ctx context.Context, it services.Item, pane string, r services.Range) (services.Content, error) {
	if c.Panes(it) == nil {
		return services.Content{}, fmt.Errorf("PostShiba %s has no panes", it.Type)
	}
	if pane == "settings" {
		if it.Type == typeTeam {
			out, err := c.settings(ctx, it.ID)
			out.Facts = append(slices.Clone(it.Facts), out.Facts...)
			return out, err
		}
		facts, err := c.Open(ctx, it)
		return services.Content{Facts: append(slices.Clone(it.Facts), facts...)}, err
	}
	s, err := c.scope(ctx, it)
	if err != nil {
		return services.Content{}, err
	}
	switch pane {
	case "sending":
		return c.sending(ctx, s, r)
	case "messages":
		return c.messages(ctx, s)
	case "failures":
		return c.failures(ctx, s, r)
	case "suppressions":
		return c.suppressions(ctx, s.team)
	}
	return services.Content{}, fmt.Errorf("unknown PostShiba pane %q", pane)
}

// scope is what a page covers: a whole team, or one of its clusters.
type scope struct{ team, cluster, name string }

func (c *Client) scope(ctx context.Context, it services.Item) (scope, error) {
	if it.Type == typeTeam {
		return scope{team: it.ID}, nil
	}
	t, _, err := c.findTeam(ctx)
	return scope{t.ID, it.ID, it.Name}, err
}

// readable explains which key can read what this one was refused.
func readable(err error, what string) error {
	if forbidden(err) {
		return fmt.Errorf(`this PostShiba key can't read %s; a "Support" or "Full access" key can`, what)
	}
	return err
}

type counts struct {
	Processed   int `json:"processed"`
	Delivered   int `json:"delivered"`
	Deferred    int `json:"deferred"`
	Bounce      int `json:"bounce"`
	Spamreport  int `json:"spamreport"`
	Unsubscribe int `json:"unsubscribe"`
}

func (n *counts) add(m counts) {
	n.Processed += m.Processed
	n.Delivered += m.Delivered
	n.Deferred += m.Deferred
	n.Bounce += m.Bounce
	n.Spamreport += m.Spamreport
	n.Unsubscribe += m.Unsubscribe
}

// bucket is one bar of the chart: an hour or a day.
type bucket struct {
	from     time.Time
	total    counts
	clusters map[string]counts // by name
}

type buckets []bucket

// sum adds up a cluster, or the whole team if cluster is "".
func (l buckets) sum(cluster string) (n counts) {
	for _, b := range l {
		n.add(b.of(cluster))
	}
	return n
}

func (b bucket) of(cluster string) counts {
	if cluster == "" {
		return b.total
	}
	return b.clusters[cluster]
}

// starts returns when each bar of a range begins, in the user's time zone.
func starts(r services.Range, now time.Time) []time.Time {
	y, m, d := now.Date()
	if r == services.Day {
		hour := now.Add(-time.Duration(now.Minute())*time.Minute - time.Duration(now.Second())*time.Second - time.Duration(now.Nanosecond()))
		l := make([]time.Time, 24)
		for i := range l {
			l[i] = hour.Add(time.Duration(i-23) * time.Hour)
		}
		return l
	}
	n := 7
	if r == services.Month {
		n = 30
	}
	l := make([]time.Time, n)
	for i := range l {
		l[i] = time.Date(y, m, d+i-n+1, 0, 0, 0, 0, now.Location())
	}
	return l
}

func stamp(t time.Time) string {
	return url.QueryEscape(t.UTC().Format("2006-01-02T15:04:05.000Z"))
}

// memory keeps finished hours and days for a while, so that an open page does
// not ask for all of them every minute.
type memory struct {
	mu sync.Mutex
	m  map[string]kept
}

type kept struct {
	b  bucket
	at time.Time
}

const keepFor = 10 * time.Minute

func (p *memory) get(key string, now time.Time) (bucket, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k, ok := p.m[key]
	return k.b, ok && now.Sub(k.at) < keepFor
}

func (p *memory) put(key string, b bucket, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]kept{}
	}
	maps.DeleteFunc(p.m, func(_ string, k kept) bool { return now.Sub(k.at) >= keepFor })
	p.m[key] = kept{b, now}
}

// analytics counts mail per hour or day. PostShiba only totals a period, so
// every bar is a request of its own.
func (c *Client) analytics(ctx context.Context, team string, r services.Range) (buckets, error) {
	now := time.Now()
	from := starts(r, now)
	out, errs := make(buckets, len(from)), make([]error, len(from))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, t := range from {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			path := "/analytics?dimension=cluster_id&min_processed=0&since=" + stamp(t)
			if i+1 < len(from) {
				path += "&until=" + stamp(from[i+1].Add(-time.Millisecond))
				if b, ok := c.past.get(team+path, now); ok {
					out[i] = b
					return
				}
			}
			var reply struct {
				Totals counts `json:"totals"`
				Rows   []struct {
					Label string `json:"label"`
					counts
				} `json:"rows"`
			}
			errs[i] = c.get(ctx, teamPath(team, path), &reply)
			out[i] = bucket{t, reply.Totals, map[string]counts{}}
			for _, row := range reply.Rows {
				name := cmp.Or(clean(row.Label), "unknown")
				n := out[i].clusters[name]
				n.add(row.counts)
				out[i].clusters[name] = n
			}
			if i+1 < len(from) && errs[i] == nil {
				c.past.put(team+path, out[i], now)
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

const latest = 500 // events of one kind to read; 1000 is PostShiba's limit

type event struct {
	ID          string          `json:"id"`
	Type        string          `json:"event_type"`
	Recipient   string          `json:"recipient"`
	Sender      string          `json:"sender"`
	MessageID   string          `json:"message_id"`
	Provider    string          `json:"mx_provider"`
	IP          string          `json:"sending_ip"`
	Class       string          `json:"bounce_classification"`
	Reason      string          `json:"bounce_reason"`
	Explanation string          `json:"explanation"`
	Code        any             `json:"smtp_code"` // a number, or a string in the docs
	At          time.Time       `json:"occurred_at"`
	Payload     json.RawMessage `json:"payload"` // its shape differs per type; a Support key gets none
}

// events returns the latest events, newest first. An empty type means all.
func (c *Client) events(ctx context.Context, s scope, typ string, since time.Time) ([]event, error) {
	q := url.Values{"limit": {fmt.Sprint(latest)}}
	if typ != "" {
		q.Set("event_type", typ)
	}
	if s.cluster != "" {
		q.Set("cluster_id", s.cluster)
	}
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	var l []event
	err := c.get(ctx, teamPath(s.team, "/message_events?"+q.Encode()), &l)
	return l, readable(err, "delivery events")
}

// eventsOf reads several types at once. The lists follow the order of types.
func (c *Client) eventsOf(ctx context.Context, s scope, since time.Time, types ...string) ([][]event, []error) {
	lists, errs := make([][]event, len(types)), make([]error, len(types))
	var wg sync.WaitGroup
	for i, typ := range types {
		wg.Go(func() { lists[i], errs[i] = c.events(ctx, s, typ, since) })
	}
	wg.Wait()
	return lists, errs
}

// serverReply is what the receiving server answered.
func (e event) serverReply() string {
	var p struct {
		Response struct {
			Content string `json:"content"`
		} `json:"response"`
	}
	_ = json.Unmarshal(e.Payload, &p)
	return clean(p.Response.Content)
}

func (e event) what() string {
	switch e.Type {
	case "processed":
		return "accepted"
	case "deferred":
		return "retrying"
	case "bounce":
		return "bounced"
	case "dropped":
		return "not sent"
	case "spamreport":
		return "spam report"
	case "unsubscribe":
		return "unsubscribed"
	case "open":
		return "opened"
	case "click":
		return "clicked"
	}
	return clean(e.Type)
}

var reasons = map[string]string{
	"authfailure":     "SPF, DKIM or DMARC failed",
	"badreputation":   "bad reputation",
	"blocked":         "sending IP blocked",
	"expired":         "gave up after retrying",
	"filtered":        "filtered by the recipient",
	"hostunknown":     "domain does not exist",
	"mailboxfull":     "mailbox is full",
	"mesgtoobig":      "message too big",
	"networkerror":    "server did not answer",
	"norelaying":      "server refuses this domain",
	"notaccept":       "domain accepts no mail",
	"policyviolation": "against the server's policy",
	"ratelimited":     "sending too fast",
	"spamdetected":    "looks like spam",
	"suspend":         "mailbox suspended",
	"systemerror":     "server had an error",
	"systemfull":      "server is full",
	"toomanyconn":     "too many connections",
	"userunknown":     "mailbox does not exist",
}

// why names the reason in a few words, for the rankings.
func (e event) why() string {
	if e.Type == "dropped" {
		if e.Reason == "suppressed" || strings.Contains(e.Explanation, "suppression list") {
			return "address is suppressed"
		}
		return "not sent by PostShiba"
	}
	if s := reasons[e.Reason]; s != "" {
		return s
	}
	// PostShiba leaves these unclassified, and they were most of the retries.
	if reply := e.serverReply(); strings.Contains(reply, "NXDOMAIN") {
		return reasons["hostunknown"]
	} else if strings.Contains(reply, "failed to resolve") {
		return "domain lookup failed"
	}
	if e.Reason != "" && e.Reason != "undefined" {
		return clean(e.Reason)
	}
	switch e.Class {
	case "", "Unclassified", "Unknown":
		return "unrecognized reply"
	}
	return strings.ToLower(clean(e.Class))
}

func (e event) facts() []services.Fact {
	var l []services.Fact
	add := func(label, value string) {
		if value != "" {
			l = append(l, services.Fact{Label: label, Value: clean(value)})
		}
	}
	add("Time", services.When(e.At))
	add("What", e.what())
	if e.Type == "bounce" || e.Type == "dropped" || e.Type == "deferred" {
		add("Reason", e.why())
	}
	add("Meaning", e.Explanation)
	add("Server's reply", e.serverReply())
	if e.Code != nil {
		add("SMTP code", fmt.Sprint(e.Code))
	}
	add("To", e.Recipient)
	add("Provider", e.Provider)
	add("Envelope sender", e.Sender)
	add("Sending IP", e.IP)
	add("Message ID", e.MessageID)
	return l
}

func (c *Client) sending(ctx context.Context, s scope, r services.Range) (services.Content, error) {
	var (
		days  buckets
		err   error
		lists [][]event
		errs  []error
		wg    sync.WaitGroup
	)
	wg.Go(func() { days, err = c.analytics(ctx, s.team, r) })
	wg.Go(func() { lists, errs = c.eventsOf(ctx, s, starts(r, time.Now())[0], "bounce", "dropped", "deferred") })
	wg.Wait()
	if err != nil {
		return services.Content{}, readable(err, "sending statistics")
	}
	bounced, dropped, deferred := lists[0], lists[1], lists[2]

	n := days.sum(s.name)
	unsent := fmt.Sprint(len(dropped))
	switch {
	case errs[1] != nil:
		unsent = "unknown"
	case len(dropped) == latest:
		unsent += " or more"
	}
	out := services.Content{BadLabel: "bounce", Stats: []services.Fact{
		{Label: "Sent", Value: fmt.Sprint(n.Processed)},
		{Label: "Delivered", Value: fmt.Sprintf("%d (%s)", n.Delivered, percent(n.Delivered, n.Processed))},
		{Label: "Bounced", Value: fmt.Sprintf("%d (%s)", n.Bounce, percent(n.Bounce, n.Processed))},
		{Label: "Spam reports", Value: fmt.Sprintf("%d (%s)", n.Spamreport, percent(n.Spamreport, n.Delivered))},
		{Label: "Retries", Value: fmt.Sprint(n.Deferred)},
		{Label: "Not sent", Value: unsent},
	}}
	label := "2 Jan"
	if r == services.Day {
		label = "15:04"
	}
	sent, failed := map[string]int64{}, map[string]int64{}
	for _, b := range days {
		p := b.of(s.name)
		out.Chart = append(out.Chart, services.Point{Label: b.from.Format(label), Value: int64(p.Processed), Bad: int64(p.Bounce)})
		for name, n := range b.clusters {
			sent[name] += int64(n.Processed)
			failed[name] += int64(n.Bounce)
		}
	}
	why, retry, to, by := map[string]int64{}, map[string]int64{}, map[string]int64{}, map[string]int64{}
	for _, e := range slices.Concat(bounced, dropped) {
		why[e.why()]++
		to[host(e.Recipient)]++
		by[e.from()]++
	}
	for _, e := range deferred {
		retry[e.why()]++
	}
	out.Tops = []services.Top{
		{Title: "Why mail failed", Rows: ranking(why)},
		{Title: "Why mail was retried", Rows: ranking(retry)},
		{Title: "Failed, by recipient's domain", Rows: ranking(to)},
		{Title: "Failed, by sending domain", Rows: ranking(by)},
	}
	if s.cluster == "" {
		out.Tops = append(out.Tops,
			services.Top{Title: "Sent, by cluster", Rows: ranking(sent)},
			services.Top{Title: "Bounced, by cluster", Rows: ranking(failed)})
	}
	if err := cmp.Or(errs...); err != nil {
		out.Notes = append(out.Notes, "Some rankings are incomplete: "+err.Error())
	}
	out.Notes = append(out.Notes, capped(bounced, n.Bounce, "bounces")...)
	out.Notes = append(out.Notes, capped(dropped, 0, "unsent messages")...)
	out.Notes = append(out.Notes, capped(deferred, n.Deferred, "retries")...)
	return out, nil
}

// capped says so when a list stops at the limit. The total is 0 if PostShiba
// does not tell it.
func capped(l []event, total int, what string) []string {
	switch {
	case len(l) < latest || total == len(l):
		return nil
	case total > len(l):
		return []string{fmt.Sprintf("Only the latest %d of %d %s were read.", len(l), total, what)}
	}
	return []string{fmt.Sprintf("Only the latest %d %s were read; there may be more.", len(l), what)}
}

func ranking(m map[string]int64) []services.Count {
	var l []services.Count
	for k, n := range m {
		if n > 0 {
			l = append(l, services.Count{Label: k, N: n})
		}
	}
	slices.SortFunc(l, func(a, b services.Count) int { return cmp.Or(cmp.Compare(b.N, a.N), cmp.Compare(a.Label, b.Label)) })
	return l[:min(8, len(l))]
}

// host is the domain of an address.
func host(s string) string {
	s = strings.ToLower(clean(strings.TrimSpace(s)))
	return cmp.Or(strings.TrimSuffix(s[strings.LastIndexByte(s, '@')+1:], ">"), "unknown")
}

// from is the sending domain. PostShiba puts "rp." in front of it in the
// envelope sender.
func (e event) from() string { return strings.TrimPrefix(host(e.Sender), "rp.") }

// rowID holds what OpenRow needs to find the message again.
func (e event) rowID(extra string) string {
	if e.MessageID == "" {
		return ""
	}
	return clean(e.MessageID) + "\n" + clean(e.Recipient) + "\n" + extra
}

// messages shows the last known state of each recipient of a message.
// PostShiba lists events, not messages, and gives no subjects.
func (c *Client) messages(ctx context.Context, s scope) (services.Content, error) {
	l, err := c.events(ctx, s, "", time.Time{})
	if err != nil {
		return services.Content{}, err
	}
	slices.SortStableFunc(l, func(a, b event) int { return b.At.Compare(a.At) })
	t := &services.Table{
		Columns: []services.Column{{Name: "TIME", Width: 15}, {Name: "STATUS", Width: 12}, {Name: "TO", Width: 32}, {Name: "SENDING DOMAIN", Width: 24}, {Name: "DETAILS"}},
		Empty:   "No messages yet.",
	}
	seen := map[string]bool{}
	for _, e := range l {
		id := e.rowID("")
		if id != "" && seen[id] {
			continue
		}
		seen[id] = true
		t.Rows = append(t.Rows, services.Row{
			ID: id, Copy: clean(e.Recipient), Facts: e.facts(),
			Cells: []string{services.When(e.At), e.what(), clean(e.Recipient), e.from(), clean(cmp.Or(e.Explanation, e.Provider))},
		})
	}
	out := services.Content{List: t}
	if len(l) == latest {
		out.Notes = []string{fmt.Sprintf("%d messages from the latest %d events; PostShiba does not say how many more there are.", len(t.Rows), len(l))}
	}
	return out, nil
}

func (c *Client) failures(ctx context.Context, s scope, r services.Range) (services.Content, error) {
	since := starts(r, time.Now())[0]
	lists, errs := c.eventsOf(ctx, s, since, "bounce", "dropped", "spamreport")
	if err := cmp.Or(errs...); err != nil {
		return services.Content{}, err
	}
	var out services.Content
	if len(lists[0]) == latest || len(lists[2]) == latest {
		var n counts // stays 0, "there may be more", if the totals fail
		if days, err := c.analytics(ctx, s.team, r); err == nil {
			n = days.sum(s.name)
		}
		out.Notes = append(capped(lists[0], n.Bounce, "bounces"), capped(lists[2], n.Spamreport, "spam reports")...)
	}
	out.Notes = append(out.Notes, capped(lists[1], 0, "unsent messages")...)

	l := slices.Concat(lists...)
	slices.SortStableFunc(l, func(a, b event) int { return b.At.Compare(a.At) })
	out.List = &services.Table{
		Columns: []services.Column{{Name: "TIME", Width: 15}, {Name: "WHAT", Width: 12}, {Name: "TO", Width: 32}, {Name: "SENDING DOMAIN", Width: 24}, {Name: "REASON"}},
		Empty:   "No failures in the last " + r.String() + ".",
	}
	for _, e := range l {
		reason := cmp.Or(clean(e.Explanation), "marked as spam by the recipient")
		if e.Type != "spamreport" {
			reason = e.why()
			if reply := cmp.Or(e.serverReply(), clean(e.Explanation)); reply != "" && e.Type != "dropped" {
				reason += ": " + reply
			}
		}
		out.List.Rows = append(out.List.Rows, services.Row{
			ID: e.rowID(e.ID), Copy: clean(e.Recipient), Facts: e.facts(),
			Cells: []string{services.When(e.At), e.what(), clean(e.Recipient), e.from(), reason},
		})
	}
	return out, nil
}

// OpenRow adds everything that happened to a message, oldest first.
func (c *Client) OpenRow(ctx context.Context, it services.Item, pane string, r services.Row) ([]services.Fact, error) {
	id := strings.Split(r.ID, "\n")
	if (pane != "messages" && pane != "failures") || len(id) != 3 {
		return nil, nil
	}
	s, err := c.scope(ctx, it)
	if err != nil {
		return nil, err
	}
	const limit = 200
	var l []event
	path := fmt.Sprintf("/message_events?limit=%d&message_id=%s", limit, url.QueryEscape(id[0]))
	if err := c.get(ctx, teamPath(s.team, path), &l); err != nil {
		return nil, readable(err, "delivery events")
	}
	var facts []services.Fact
	if len(l) == limit {
		facts = append(facts, services.Fact{Label: "History", Value: fmt.Sprintf("the latest %d events; there may be more", limit)})
	}
	slices.Reverse(l) // events of the same second stay in order
	slices.SortStableFunc(l, func(a, b event) int { return a.At.Compare(b.At) })
	for _, e := range l {
		if !strings.EqualFold(clean(e.Recipient), id[1]) {
			continue
		}
		v := services.When(e.At)
		for _, s := range []string{clean(e.Explanation), e.serverReply()} {
			if s != "" {
				v += "\n" + s
			}
		}
		facts = append(facts, services.Fact{Label: e.what(), Value: v})
	}
	if len(facts) == 0 {
		return []services.Fact{{Label: "History", Value: "none"}}, nil
	}
	return facts, nil
}

func (c *Client) suppressions(ctx context.Context, team string) (services.Content, error) {
	type suppression struct {
		ID     string    `json:"id"`
		Email  string    `json:"email"`
		Reason string    `json:"reason"`
		Tenant string    `json:"tenant"`
		At     time.Time `json:"created_at"`
	}
	const limit, maxPages = 1000, 20
	var (
		l     []suppression
		after string
		out   services.Content
	)
	for n := 1; ; n++ {
		var page []suppression
		if err := c.get(ctx, teamPath(team, fmt.Sprintf("/suppressions?limit=%d%s", limit, after)), &page); err != nil {
			return out, readable(err, "suppressed addresses")
		}
		l = append(l, page...)
		if len(page) < limit {
			break
		}
		if n == maxPages {
			// PostShiba lists the oldest first and has no other order.
			out.Notes = []string{fmt.Sprintf("Only the oldest %d addresses were read; there may be more.", len(l))}
			break
		}
		after = "&after=" + url.QueryEscape(page[len(page)-1].ID)
	}
	slices.SortStableFunc(l, func(a, b suppression) int { return b.At.Compare(a.At) })
	out.List = &services.Table{
		Columns: []services.Column{{Name: "SINCE", Width: 12}, {Name: "REASON", Width: 14}, {Name: "TENANT", Width: 20}, {Name: "ADDRESS"}},
		Empty:   "PostShiba sends to every address.",
	}
	for _, s := range l {
		why := clean(s.Reason)
		switch why {
		case "bounce":
			why = "bounced"
		case "spamreport":
			why = "spam report"
		}
		email, tenant := clean(s.Email), clean(s.Tenant)
		out.List.Rows = append(out.List.Rows, services.Row{
			ID: s.ID, Copy: email, Cells: []string{s.At.Local().Format("2 Jan 2006"), why, tenant, email},
			Facts: []services.Fact{{Label: "Address", Value: email}, {Label: "Reason", Value: why}, {Label: "Since", Value: services.When(s.At)}, {Label: "Tenant", Value: tenant}},
		})
	}
	return out, nil
}

// settings lists what is set up in a team. Sections the key can't read are
// named in a note.
func (c *Client) settings(ctx context.Context, team string) (services.Content, error) {
	var (
		domains  []domain
		clusters []cluster
		tenants  []struct {
			Name      string `json:"name"`
			Slug      string `json:"slug"`
			Suspended bool   `json:"suspended"`
		}
		keep struct {
			Days int `json:"retention_days"`
		}
		hooks []struct { // the reply also holds a secret, which is left unread
			URL      string   `json:"url"`
			Enabled  bool     `json:"enabled"`
			Events   []string `json:"event_types"`
			Status   string   `json:"status"`
			Failures int      `json:"consecutive_failures"`
		}
	)
	parts := []struct {
		name, path string
		out        any
	}{
		{"sending domains", "/sending_domains", &domains},
		{"clusters", "/clusters", &clusters},
		{"tenants", "/tenants", &tenants},
		{"message storage", "/outbound_retention", &keep},
		{"webhooks", "/webhook_endpoints", &hooks},
	}
	errs := make([]error, len(parts))
	var wg sync.WaitGroup
	for i, p := range parts {
		wg.Go(func() { errs[i] = c.get(ctx, teamPath(team, p.path), p.out) })
	}
	wg.Wait()

	var out services.Content
	var hidden []string
	add := func(label, value string) {
		out.Facts = append(out.Facts, services.Fact{Label: label, Value: clean(value)})
	}
	for i, p := range parts {
		switch {
		case forbidden(errs[i]):
			hidden = append(hidden, p.name)
			continue
		case errs[i] != nil:
			add(strings.ToUpper(p.name[:1])+p.name[1:], errs[i].Error())
			continue
		}
		switch p.name {
		case "sending domains":
			ready := 0
			for _, d := range domains {
				if d.SendingAllowed && !d.Suspended && !d.OperatorHeld {
					ready++
				}
			}
			add("Sending domains", fmt.Sprintf("%d, %d can send", len(domains), ready))
		case "clusters":
			for _, cl := range clusters {
				add("Cluster", fmt.Sprintf("%s: %s, %s plan, up to %d an hour and %d a day", cl.Name, cl.Status, cl.Plan, cl.PerHour, cl.PerDay))
			}
		case "tenants":
			for _, t := range tenants {
				state := "active"
				if t.Suspended {
					state = "suspended"
				}
				add("Tenant", cmp.Or(t.Name, t.Slug)+": "+state)
			}
		case "message storage":
			v := "off: PostShiba keeps no copies of sent messages"
			if keep.Days > 0 {
				v = fmt.Sprintf("sent messages are kept for %d days", keep.Days)
			}
			add("Message storage", v)
		case "webhooks":
			if len(hooks) == 0 {
				add("Webhooks", "none")
			}
			for _, h := range hooks {
				// Only the host: the rest of the address may hold a password or a key.
				where := "unknown address"
				if u, err := url.Parse(h.URL); err == nil && u.Host != "" {
					where = u.Host
				}
				state := h.Status
				if !h.Enabled {
					state = "disabled"
				}
				if h.Failures > 0 {
					state += fmt.Sprintf(", failed %d times in a row", h.Failures)
				}
				add("Webhook", fmt.Sprintf("%s, for %s (%s)", where, cmp.Or(strings.Join(h.Events, ", "), "no events"), cmp.Or(state, "unknown")))
			}
		}
	}
	if len(hidden) > 0 {
		out.Notes = []string{`This key can't read ` + strings.Join(hidden, ", ") + `; a "Full access" key can.`}
	}
	return out, ctx.Err()
}
