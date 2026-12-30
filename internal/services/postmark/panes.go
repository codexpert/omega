package postmark

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/codexpert/omega/internal/services"
)

var (
	_ services.Paneler   = (*Client)(nil)
	_ services.RowOpener = (*Client)(nil)
)

// Panes are for mail servers. A sending domain has only its DNS records to
// show, so it opens as a plain list of facts.
func (c *Client) Panes(it services.Item) []services.Pane {
	if it.Type != typeServer {
		return nil
	}
	return []services.Pane{
		{ID: "sending", Title: "Sending", Ranges: []services.Range{services.Week, services.Month}},
		{ID: "messages", Title: "Messages"},
		{ID: "bounces", Title: "Bounces"},
		{ID: "suppressions", Title: "Suppressed", Manual: true},
		{ID: "settings", Title: "Settings"},
	}
}

func (c *Client) Load(ctx context.Context, it services.Item, pane string, r services.Range) (services.Content, error) {
	if pane == "settings" {
		facts, err := c.Open(ctx, it)
		return services.Content{Facts: append(slices.Clone(it.Facts), facts...)}, err
	}
	_, token, err := c.server(ctx, it)
	if err != nil {
		return services.Content{}, err
	}
	switch pane {
	case "sending":
		return c.sending(ctx, token, r)
	case "messages":
		return c.messages(ctx, token)
	case "bounces":
		return c.bounces(ctx, token)
	case "suppressions":
		return c.suppressions(ctx, token)
	}
	return services.Content{}, fmt.Errorf("postmark: unknown pane %q", pane)
}

type serverSettings struct {
	server
	SMTPActivated bool `json:"SmtpApiActivated"`
	TrackOpens    bool
	TrackLinks    string
}

// server returns a mail server and the token for its own API.
func (c *Client) server(ctx context.Context, it services.Item) (serverSettings, string, error) {
	var s serverSettings
	id, err := itemID(it)
	if err != nil {
		return s, "", err
	}
	if err := c.accountDo(ctx, http.MethodGet, "/servers/"+id, &s); err != nil {
		return s, "", err
	}
	token := s.usableToken()
	if token == "" {
		return s, "", errors.New(noToken)
	}
	return s, token, nil
}

// day is one day of a statistic; n holds its counts by name.
type day struct {
	date string
	n    map[string]int64
}

// days reads a daily statistic. Postmark leaves out days without any.
func (c *Client) days(ctx context.Context, token, what string, n int) ([]day, error) {
	var raw struct{ Days []map[string]any }
	if err := c.serverGet(ctx, token, "/stats/outbound/"+what+"?fromdate="+since(n), &raw); err != nil {
		return nil, err
	}
	out := make([]day, n)
	first, _ := time.Parse(time.DateOnly, since(n))
	at := map[string]int{}
	for i := range out {
		out[i] = day{first.AddDate(0, 0, i).Format(time.DateOnly), map[string]int64{}}
		at[out[i].date] = i
	}
	for _, d := range raw.Days {
		date, _ := d["Date"].(string)
		i, ok := at[date]
		if !ok {
			continue
		}
		for k, v := range d {
			if f, ok := v.(float64); ok {
				out[i].n[k] += int64(f)
			}
		}
	}
	return out, nil
}

// streams returns the active streams that send mail.
func (c *Client) streams(ctx context.Context, token string) ([]stream, error) {
	var l struct{ MessageStreams []stream }
	if err := c.serverGet(ctx, token, "/message-streams?MessageStreamType=All", &l); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(l.MessageStreams, func(s stream) bool { return s.ArchivedAt != nil || s.MessageStreamType == "Inbound" }), nil
}

// each runs f for every sending stream at once and joins the results. Most of
// Postmark's lists cover a single stream per request.
func each[T any](ctx context.Context, c *Client, token string, f func(stream) ([]T, int, error)) (all []T, total int, err error) {
	streams, err := c.streams(ctx, token)
	if err != nil {
		return nil, 0, err
	}
	lists, totals, errs := make([][]T, len(streams)), make([]int, len(streams)), make([]error, len(streams))
	var wg sync.WaitGroup
	for i, s := range streams {
		wg.Go(func() { lists[i], totals[i], errs[i] = f(s) })
	}
	wg.Wait()
	for _, n := range totals {
		total += n
	}
	return slices.Concat(lists...), total, errors.Join(errs...)
}

const latest = 500 // Postmark's limit for one page

type bounce struct {
	ID                         int64
	Type, Email, From, Subject string
	Description, Details       string
	MessageID, MessageStream   string
	Inactive, CanActivate      bool
	BouncedAt                  time.Time
}

func (c *Client) recentBounces(ctx context.Context, token, from string) ([]bounce, int, error) {
	l, total, err := each(ctx, c, token, func(s stream) ([]bounce, int, error) {
		var page struct {
			TotalCount int
			Bounces    []bounce
		}
		path := fmt.Sprintf("/bounces?count=%d&offset=0&messagestream=%s", latest, url.QueryEscape(s.ID))
		if from != "" {
			path += "&fromdate=" + from
		}
		err := c.serverGet(ctx, token, path, &page)
		return page.Bounces, page.TotalCount, err
	})
	slices.SortStableFunc(l, func(a, b bounce) int { return b.BouncedAt.Compare(a.BouncedAt) })
	return l, total, err
}

// words turns "HardBounce" into "hard bounce".
func words(s string) string {
	switch s {
	case "SMTPApiError":
		return "refused by Postmark" // never sent: the sender or the recipient is not allowed
	case "DnsError":
		return "DNS error"
	case "AutoResponder":
		return "auto-reply"
	case "DMARCPolicy":
		return "DMARC policy"
	}
	var b strings.Builder
	for i, r := range clean(s) {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func (c *Client) sending(ctx context.Context, token string, r services.Range) (services.Content, error) {
	n := 7
	if r == services.Month {
		n = 30
	}
	var (
		st                          stats
		sent, failed                []day
		perStream                   []services.Count
		recent                      []bounce
		total                       int
		err, serr, ferr, terr, berr error
		wg                          sync.WaitGroup
	)
	wg.Go(func() { err = c.serverGet(ctx, token, "/stats/outbound?fromdate="+since(n), &st) })
	wg.Go(func() { sent, serr = c.days(ctx, token, "sends", n) })
	wg.Go(func() { failed, ferr = c.days(ctx, token, "bounces", n) })
	wg.Go(func() { recent, total, berr = c.recentBounces(ctx, token, since(n)) })
	wg.Go(func() {
		perStream, _, terr = each(ctx, c, token, func(s stream) ([]services.Count, int, error) {
			var one stats
			err := c.serverGet(ctx, token, "/stats/outbound?fromdate="+since(n)+"&messagestream="+url.QueryEscape(s.ID), &one)
			return []services.Count{{Label: clean(s.Name + " (" + s.ID + ")"), N: one.Sent}}, 0, err
		})
	})
	wg.Wait()
	if err := cmp.Or(err, serr, ferr); err != nil {
		return services.Content{}, err
	}
	opens := "not tracked"
	if st.WithOpenTracking > 0 {
		opens = fmt.Sprintf("%.1f%%", 100*float64(st.UniqueOpens)/float64(st.WithOpenTracking))
	}
	out := services.Content{BadLabel: "bounce", Stats: []services.Fact{
		{Label: "Sent", Value: fmt.Sprint(st.Sent)},
		{Label: "Bounced", Value: fmt.Sprintf("%d (%.1f%%)", st.Bounced, st.BounceRate)},
		{Label: "Spam reports", Value: fmt.Sprintf("%d (%.2f%%)", st.SpamComplaints, st.SpamComplaintsRate)},
		{Label: "Refused", Value: fmt.Sprint(st.SMTPApiErrors)},
		{Label: "Opened", Value: opens},
	}}
	kinds := map[string]int64{}
	for i, d := range sent {
		at, _ := time.Parse(time.DateOnly, d.date)
		p := services.Point{Label: at.Format("2 Jan"), Value: d.n["Sent"]}
		for k, v := range failed[i].n {
			kinds[words(k)] += v
			if k != "SMTPApiError" { // Postmark does not count these as bounces
				p.Bad += v
			}
		}
		out.Chart = append(out.Chart, p)
	}
	to, by := map[string]int64{}, map[string]int64{}
	for _, b := range recent {
		to[host(b.Email)]++
		by[cmp.Or(address(b.From), "unknown")]++
	}
	out.Tops = []services.Top{
		{Title: "Why mail failed", Rows: ranking(kinds)},
		{Title: "Failed, by sender", Rows: ranking(by)},
		{Title: "Failed, by recipient's domain", Rows: ranking(to)},
		{Title: "Sent, by stream", Rows: perStream},
	}
	if err := errors.Join(berr, terr); err != nil {
		out.Notes = append(out.Notes, "Some rankings are incomplete: "+strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	if total > len(recent) {
		out.Notes = append(out.Notes, fmt.Sprintf("Senders and recipients are from the latest %d of %d failures.", len(recent), total))
	}
	return out, nil
}

func ranking(m map[string]int64) []services.Count {
	var l []services.Count
	for k, n := range m {
		l = append(l, services.Count{Label: k, N: n})
	}
	slices.SortFunc(l, func(a, b services.Count) int { return cmp.Or(cmp.Compare(b.N, a.N), cmp.Compare(a.Label, b.Label)) })
	return l[:min(8, len(l))]
}

// address takes the address out of `"Joe" <joe@example.com>`.
func address(s string) string {
	if i := strings.LastIndexByte(s, '<'); i >= 0 {
		s, _, _ = strings.Cut(s[i+1:], ">")
	}
	return strings.ToLower(clean(strings.TrimSpace(s)))
}

func host(s string) string {
	s = address(s)
	return cmp.Or(s[strings.LastIndexByte(s, '@')+1:], "unknown")
}

func (c *Client) bounces(ctx context.Context, token string) (services.Content, error) {
	l, total, err := c.recentBounces(ctx, token, "")
	if err != nil {
		return services.Content{}, err
	}
	t := &services.Table{
		Columns: []services.Column{{Name: "TIME", Width: 15}, {Name: "WHAT", Width: 19}, {Name: "TO", Width: 32}, {Name: "FROM", Width: 28}, {Name: "REASON"}},
		Empty:   "No bounces.",
	}
	for _, b := range l {
		state := "still active"
		if b.Inactive {
			state = "blocked: Postmark no longer sends to this address"
			if b.CanActivate {
				state += " until it is reactivated"
			}
		}
		t.Rows = append(t.Rows, services.Row{
			ID: fmt.Sprintf("%s/%d", b.MessageStream, b.ID), Copy: clean(b.Email),
			Cells: []string{services.When(b.BouncedAt), words(b.Type), clean(b.Email), address(b.From), clean(cmp.Or(b.Details, b.Description))},
			Facts: []services.Fact{
				{Label: "Time", Value: services.When(b.BouncedAt)}, {Label: "What", Value: words(b.Type)}, {Label: "Meaning", Value: clean(b.Description)},
				{Label: "Reason", Value: clean(b.Details)}, {Label: "To", Value: clean(b.Email)}, {Label: "From", Value: clean(b.From)},
				{Label: "Subject", Value: clean(b.Subject)}, {Label: "Stream", Value: clean(b.MessageStream)}, {Label: "Address", Value: state},
				{Label: "Message ID", Value: clean(b.MessageID)},
			},
		})
	}
	return services.Content{List: t, Notes: shownOf(len(l), total, "bounces")}, nil
}

func shownOf(n, total int, what string) []string {
	if n >= total {
		return nil
	}
	return []string{fmt.Sprintf("The latest %d of %d %s.", n, total, what)}
}

type message struct {
	MessageID, Status, From, Subject string
	Tag, MessageStream               string
	Recipients                       []string
	ReceivedAt                       time.Time
}

func (c *Client) messages(ctx context.Context, token string) (services.Content, error) {
	var (
		l         []message
		total     int
		failed    []bounce
		err, berr error
		wg        sync.WaitGroup
	)
	wg.Go(func() {
		l, total, err = each(ctx, c, token, func(s stream) ([]message, int, error) {
			var page struct {
				TotalCount int
				Messages   []message
			}
			err := c.serverGet(ctx, token, fmt.Sprintf("/messages/outbound?count=%d&offset=0&messagestream=%s", latest, url.QueryEscape(s.ID)), &page)
			return page.Messages, page.TotalCount, err
		})
	})
	// The message list says "Sent" even when a message bounced later.
	wg.Go(func() { failed, _, berr = c.recentBounces(ctx, token, "") })
	wg.Wait()
	if err != nil {
		return services.Content{}, err
	}
	out := services.Content{Notes: shownOf(len(l), total, "messages")}
	if berr != nil {
		out.Notes = append(out.Notes, "Bounced messages are not marked: "+berr.Error())
	}
	why := map[string]string{}
	for _, b := range failed {
		why[b.MessageID] = words(b.Type)
	}
	slices.SortStableFunc(l, func(a, b message) int { return b.ReceivedAt.Compare(a.ReceivedAt) })
	out.List = &services.Table{
		Columns: []services.Column{{Name: "TIME", Width: 15}, {Name: "STATUS", Width: 19}, {Name: "TO", Width: 32}, {Name: "FROM", Width: 28}, {Name: "SUBJECT"}},
		Empty:   "No messages. Postmark keeps them for a limited time.",
	}
	for _, m := range l {
		to := clean(strings.Join(m.Recipients, ", "))
		status := cmp.Or(why[m.MessageID], strings.ToLower(clean(m.Status)))
		facts := []services.Fact{
			{Label: "Time", Value: services.When(m.ReceivedAt)}, {Label: "Status", Value: status}, {Label: "To", Value: to},
			{Label: "From", Value: clean(m.From)}, {Label: "Subject", Value: clean(m.Subject)}, {Label: "Stream", Value: clean(m.MessageStream)},
			{Label: "Message ID", Value: clean(m.MessageID)},
		}
		if m.Tag != "" {
			facts = append(facts, services.Fact{Label: "Tag", Value: clean(m.Tag)})
		}
		out.List.Rows = append(out.List.Rows, services.Row{
			ID: m.MessageID, Copy: to, Facts: facts,
			Cells: []string{services.When(m.ReceivedAt), status, to, address(m.From), clean(m.Subject)},
		})
	}
	return out, nil
}

// OpenRow adds what happened to a message after it was sent. The reply holds
// the message's text too, which is left unread.
func (c *Client) OpenRow(ctx context.Context, it services.Item, pane string, r services.Row) ([]services.Fact, error) {
	if pane != "messages" {
		return nil, nil
	}
	_, token, err := c.server(ctx, it)
	if err != nil {
		return nil, err
	}
	type event struct {
		Recipient, Type string
		ReceivedAt      time.Time
		Details         map[string]any
	}
	var m struct{ MessageEvents []event }
	if err := c.serverGet(ctx, token, "/messages/outbound/"+url.PathEscape(r.ID)+"/details", &m); err != nil {
		return nil, err
	}
	if len(m.MessageEvents) == 0 {
		return []services.Fact{{Label: "Events", Value: "none yet"}}, nil
	}
	slices.SortStableFunc(m.MessageEvents, func(a, b event) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	var facts []services.Fact
	for _, e := range m.MessageEvents {
		v := services.When(e.ReceivedAt) + "  " + clean(e.Recipient)
		for _, k := range []string{"DeliveryMessage", "Summary", "DestinationServer"} {
			if s, _ := e.Details[k].(string); s != "" {
				v += "\n" + clean(s)
			}
		}
		facts = append(facts, services.Fact{Label: words(e.Type), Value: v})
	}
	return facts, nil
}

func (c *Client) suppressions(ctx context.Context, token string) (services.Content, error) {
	type suppression struct {
		EmailAddress, SuppressionReason, Origin string
		CreatedAt                               time.Time
		stream                                  string
	}
	l, _, err := each(ctx, c, token, func(s stream) ([]suppression, int, error) {
		var page struct{ Suppressions []suppression }
		err := c.serverGet(ctx, token, "/message-streams/"+url.PathEscape(s.ID)+"/suppressions/dump", &page)
		for i := range page.Suppressions {
			page.Suppressions[i].stream = s.ID
		}
		return page.Suppressions, 0, err
	})
	if err != nil {
		return services.Content{}, err
	}
	slices.SortStableFunc(l, func(a, b suppression) int { return b.CreatedAt.Compare(a.CreatedAt) })
	t := &services.Table{
		Columns: []services.Column{{Name: "SINCE", Width: 12}, {Name: "REASON", Width: 19}, {Name: "ADDED BY", Width: 10}, {Name: "STREAM", Width: 14}, {Name: "ADDRESS"}},
		Empty:   "Postmark sends to every address.",
	}
	for _, s := range l {
		at := s.CreatedAt.Local().Format("2 Jan 2006")
		cells := []string{at, words(s.SuppressionReason), strings.ToLower(clean(s.Origin)), clean(s.stream), clean(s.EmailAddress)}
		t.Rows = append(t.Rows, services.Row{
			ID: s.stream + "/" + s.EmailAddress, Cells: cells, Copy: cells[4],
			Facts: []services.Fact{{Label: "Address", Value: cells[4]}, {Label: "Reason", Value: cells[1]}, {Label: "Added by", Value: cells[2]},
				{Label: "Since", Value: services.When(s.CreatedAt)}, {Label: "Stream", Value: cells[3]}},
		})
	}
	return services.Content{List: t}, nil
}

func (c *Client) settings(ctx context.Context, id string) ([]services.Fact, error) {
	s, token, err := c.server(ctx, services.Item{ID: id})
	if err != nil {
		return nil, err
	}
	on := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	facts := []services.Fact{
		{Label: "SMTP sending", Value: on(s.SMTPActivated)}, {Label: "Open tracking", Value: on(s.TrackOpens)},
		{Label: "Link tracking", Value: strings.ToLower(clean(cmp.Or(s.TrackLinks, "none")))},
	}
	var streams struct{ MessageStreams []stream }
	if err := c.serverGet(ctx, token, "/message-streams?MessageStreamType=All", &streams); err != nil {
		facts = append(facts, services.Fact{Label: "Streams", Value: err.Error()})
	}
	for _, m := range streams.MessageStreams {
		if m.ArchivedAt == nil {
			facts = append(facts, services.Fact{Label: "Stream", Value: clean(m.Name + " (" + m.ID + "), " + strings.ToLower(m.MessageStreamType))})
		}
	}
	var hooks struct {
		Webhooks []struct {
			URL           string `json:"Url"`
			MessageStream string
			Triggers      map[string]json.RawMessage
		}
	}
	if err := c.serverGet(ctx, token, "/webhooks", &hooks); err != nil {
		facts = append(facts, services.Fact{Label: "Webhooks", Value: err.Error()})
	}
	for _, h := range hooks.Webhooks {
		var events []string
		for k, raw := range h.Triggers {
			var t struct{ Enabled bool }
			if json.Unmarshal(raw, &t) == nil && t.Enabled {
				events = append(events, words(k))
			}
		}
		slices.Sort(events)
		// Only the host: the rest of the address may hold a password or a key.
		where := "unknown address"
		if u, err := url.Parse(h.URL); err == nil && u.Host != "" {
			where = u.Host
		}
		facts = append(facts, services.Fact{Label: "Webhook", Value: clean(fmt.Sprintf("%s, for %s (%s)", where, strings.Join(events, ", "), h.MessageStream))})
	}
	return facts, ctx.Err()
}
