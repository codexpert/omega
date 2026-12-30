package postshiba

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/services"
)

var (
	teamPage    = services.Item{ID: "KjkAJW", Type: typeTeam, Name: "Acme"}
	clusterPage = services.Item{ID: "NmQpXr", Type: typeCluster, Name: "edge"}
)

const (
	bounceJSON  = `{"id":"e1","event_type":"bounce","recipient":"joe\u001b[2J@example.com","sender":"b-1@rp.example.org","message_id":"m/1","mx_provider":"example","sending_ip":"203.0.113.2","bounce_classification":"Mailbox Unavailable","bounce_reason":"userunknown","smtp_code":550,"explanation":"This mailbox does not exist.","occurred_at":"2026-12-20T10:00:02Z","payload":{"response":{"code":550,"content":"5.1.1 no such\u0007 user"}}}`
	droppedJSON = `{"id":"e2","event_type":"dropped","recipient":"ann@example.net","sender":"b-2@rp.example.org","message_id":"m2","bounce_reason":"undefined","bounce_classification":"Unclassified","smtp_code":null,"explanation":"We did not send this message because the address is on your suppression list.","occurred_at":"2026-12-21T10:00:00Z","payload":{"response":"odd"}}`
	spamJSON    = `{"id":"e3","event_type":"spamreport","recipient":"kim@example.com","sender":"b-3@rp.example.org","message_id":"m3","occurred_at":"2026-12-19T10:00:00Z"}`
	sentJSON    = `{"id":"e0","event_type":"processed","recipient":"joe\u001b[2J@example.com","sender":"b-1@rp.example.org","message_id":"m/1","occurred_at":"2026-12-20T10:00:02Z","payload":{}}`
	retryJSON   = `{"id":"e4","event_type":"deferred","recipient":"joe@example.com","sender":"b-4@rp.example.org","message_id":"m4","bounce_reason":"networkerror","smtp_code":"451","explanation":"We will retry.","occurred_at":"2026-12-20T09:00:00Z"}`
)

// panes answers what the panes ask for on top of full.
func panes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch strings.TrimPrefix(r.URL.Path, "/teams/KjkAJW") {
	case "/message_events":
		if q.Get("message_id") != "" {
			reply(w, 200, "["+bounceJSON+","+sentJSON+"]")
			return
		}
		reply(w, 200, map[string]string{
			"":           "[" + droppedJSON + "," + bounceJSON + "," + sentJSON + "," + retryJSON + "]",
			"bounce":     "[" + bounceJSON + "]",
			"dropped":    "[" + droppedJSON + "]",
			"deferred":   "[" + retryJSON + "]",
			"spamreport": "[" + spamJSON + "]",
		}[q.Get("event_type")])
	case "/suppressions":
		if q.Get("after") == "" {
			reply(w, 200, "["+strings.TrimSuffix(strings.Repeat(`{"id":"s1","email":"old@example.com","reason":"bounce","tenant":"default","created_at":"2026-01-02T12:00:00Z"},`, 1000), ",")+"]")
		} else {
			reply(w, 200, `[{"id":"s2","email":"new\u0007@example.com","reason":"spamreport","tenant":"default","created_at":"2026-12-02T12:00:00Z"}]`)
		}
	case "/tenants":
		reply(w, 200, `[{"id":"t","name":"Default","slug":"default","suspended":false}]`)
	case "/outbound_retention":
		reply(w, 200, `{"retention_days":0}`)
	case "/webhook_endpoints":
		reply(w, 200, `[{"id":"w","url":"https://user:hunter2@hooks.example.com/in?key=hunter2","enabled":true,"event_types":["bounce","spamreport"],"status":"failing","consecutive_failures":3,"secret":"hunter2"}]`)
	default:
		full(w, r)
	}
}

func load(t *testing.T, c *Client, it services.Item, pane string, r services.Range) services.Content {
	t.Helper()
	out, err := c.Load(context.Background(), it, pane, r)
	if err != nil {
		t.Fatalf("%s: %v", pane, err)
	}
	if s := fmt.Sprintf("%q", fmt.Sprint(out, out.List)); strings.Contains(s, `\x1b`) || strings.Contains(s, `\a`) || strings.Contains(s, "hunter2") {
		t.Errorf("%s shows an escape code or a secret: %s", pane, s)
	}
	return out
}

func rows(l *services.Table) string {
	var b strings.Builder
	for _, r := range l.Rows {
		b.WriteString(strings.Join(r.Cells[1:], " | ") + "\n")
	}
	return b.String()
}

func top(out services.Content, title string) string {
	for _, t := range out.Tops {
		if t.Title == title {
			return fmt.Sprint(t.Rows)
		}
	}
	return "missing"
}

func TestPanes(t *testing.T) {
	c := New("acme", "secret")
	if n := len(c.Panes(teamPage)); n != 5 {
		t.Errorf("team has %d panes", n)
	}
	for _, p := range c.Panes(clusterPage) {
		if p.ID == "suppressions" {
			t.Error("a cluster shows the team's suppressed addresses")
		}
	}
	if c.Panes(services.Item{Type: typeDomain}) != nil {
		t.Error("a domain has panes")
	}
}

func TestSending(t *testing.T) {
	c, f := serve(t, "KjkAJW:secret", panes)
	out := load(t, c, teamPage, "sending", services.Week)
	if got, want := values(out.Stats), "Sent=10\nDelivered=8 (80.00%)\nBounced=1 (10.00%)\nSpam reports=0 (0.00%)\nRetries=1\nNot sent=1\n"; got != want {
		t.Errorf("stats:\n%s", got)
	}
	if n := len(out.Chart); n != 7 || out.Chart[6].Value != 10 || out.Chart[6].Bad != 1 || out.Chart[0].Value != 0 {
		t.Errorf("chart = %v", out.Chart)
	}
	for title, want := range map[string]string{
		"Why mail failed":               "[{address is suppressed 1} {mailbox does not exist 1}]",
		"Why mail was retried":          "[{server did not answer 1}]",
		"Failed, by recipient's domain": "[{example.com 1} {example.net 1}]",
		"Failed, by sending domain":     "[{example.org 2}]",
		"Bounced, by cluster":           "[{edge 1}]",
	} {
		if got := top(out, title); got != want {
			t.Errorf("%s = %s", title, got)
		}
	}
	if len(out.Notes) != 0 {
		t.Errorf("notes = %v", out.Notes)
	}
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("sent %s", call)
		}
	}
	if n := len(load(t, c, teamPage, "sending", services.Day).Chart); n != 24 {
		t.Errorf("a day has %d bars", n)
	}
}

func TestSendingOfCluster(t *testing.T) {
	c, _ := serve(t, "KjkAJW:secret", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/message_events") && r.URL.Query().Get("cluster_id") != "NmQpXr" {
			t.Errorf("events of the whole team: %s", r.URL)
		}
		if strings.HasSuffix(r.URL.Path, "/analytics") {
			reply(w, 200, `{"totals":{"processed":50},"rows":[{"label":"edge","processed":2,"bounce":1},{"label":"other","processed":48}]}`)
			return
		}
		panes(w, r)
	})
	out := load(t, c, clusterPage, "sending", services.Week)
	if got := values(out.Stats); !strings.HasPrefix(got, "Sent=14\n") || !strings.Contains(got, "Bounced=7 ") {
		t.Errorf("stats:\n%s", got)
	}
	if top(out, "Sent, by cluster") != "missing" {
		t.Error("compares clusters on the page of one")
	}
}

// One failing list must not hide the numbers, and a full one is labelled.
func TestSendingPartly(t *testing.T) {
	c, _ := serve(t, "KjkAJW:secret", func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query(); {
		case strings.HasSuffix(r.URL.Path, "/analytics"):
			reply(w, 200, `{"totals":{"processed":1000,"bounce":100},"rows":[]}`)
		case q.Get("event_type") == "bounce":
			reply(w, 200, "["+strings.TrimSuffix(strings.Repeat(bounceJSON+",", latest), ",")+"]")
		case q.Get("event_type") == "dropped":
			reply(w, 422, `{"error":"query_timeout"}`)
		default:
			panes(w, r)
		}
	})
	out := load(t, c, teamPage, "sending", services.Week)
	notes := strings.Join(out.Notes, "\n")
	if !strings.Contains(notes, "query_timeout") || !strings.Contains(notes, "Only the latest 500 of 700 bounces were read.") {
		t.Errorf("notes = %s", notes)
	}
	if !strings.Contains(values(out.Stats), "Not sent=unknown") {
		t.Errorf("stats:\n%s", values(out.Stats))
	}
}

func TestMessages(t *testing.T) {
	c, _ := serve(t, "KjkAJW:secret", panes)
	out := load(t, c, teamPage, "messages", 0)
	want := "not sent | ann@example.net | example.org | We did not send this message because the address is on your suppression list.\n" +
		"bounced | joe[2J@example.com | example.org | This mailbox does not exist.\n" +
		"retrying | joe@example.com | example.org | We will retry.\n"
	if got := rows(out.List); got != want {
		t.Errorf("got:\n%s", got)
	}
	facts, err := c.OpenRow(context.Background(), teamPage, "messages", out.List.Rows[1])
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 2 || facts[0].Label != "accepted" || facts[1].Label != "bounced" || !strings.HasSuffix(facts[1].Value, "\nThis mailbox does not exist.\n5.1.1 no such user") {
		t.Errorf("history = %q", facts)
	}
}

func TestFailures(t *testing.T) {
	c, f := serve(t, "KjkAJW:secret", panes)
	out := load(t, c, teamPage, "failures", services.Week)
	want := "not sent | ann@example.net | example.org | address is suppressed\n" +
		"bounced | joe[2J@example.com | example.org | mailbox does not exist: 5.1.1 no such user\n" +
		"spam report | kim@example.com | example.org | marked as spam by the recipient\n"
	if got := rows(out.List); got != want {
		t.Errorf("got:\n%s", got)
	}
	if got := values(out.List.Rows[1].Facts); !strings.Contains(got, "SMTP code=550\n") {
		t.Errorf("facts:\n%s", got)
	}
	if slices.Contains(f.calls, "GET /teams/KjkAJW/analytics") {
		t.Error("asked for totals although nothing was cut off")
	}
	if facts, err := c.OpenRow(context.Background(), teamPage, "failures", out.List.Rows[1]); err != nil || len(facts) != 2 {
		t.Errorf("history = %q, %v", facts, err)
	}
}

func TestSuppressions(t *testing.T) {
	c, _ := serve(t, "KjkAJW:secret", panes)
	out := load(t, c, teamPage, "suppressions", 0)
	if n := len(out.List.Rows); n != 1001 {
		t.Fatalf("%d rows", n)
	}
	if got := out.List.Rows[0].Cells; got[1] != "spam report" || got[3] != "new@example.com" {
		t.Errorf("newest = %q", got)
	}
}

func TestSettings(t *testing.T) {
	c, _ := serve(t, "KjkAJW:secret", panes)
	got := values(load(t, c, teamPage, "settings", 0).Facts)
	for _, want := range []string{
		"Sending domains=1, 0 can send\n", "Cluster=edge: active, nano plan, up to 100 an hour and 600 a day\n", "Tenant=Default: active\n",
		"Message storage=off", "Webhook=hooks.example.com, for bounce, spamreport (failing, failed 3 times in a row)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if got := values(load(t, c, clusterPage, "settings", 0).Facts); !strings.Contains(got, "Sending IP=203.0.113.2 active") {
		t.Errorf("cluster:\n%s", got)
	}
}

// A key that reads only the team's health explains what it lacks.
func TestPanesOfLimitedKey(t *testing.T) {
	c, _ := serve(t, "KjkAJW:secret", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/status") {
			full(w, r)
			return
		}
		reply(w, 403, forbid)
	})
	items, err := c.List(context.Background())
	if err != nil || len(items) != 1 || items[0].Mail != nil {
		t.Fatalf("items = %+v, %v", items, err)
	}
	for _, p := range []string{"sending", "messages", "failures", "suppressions"} {
		_, err := c.Load(context.Background(), items[0], p, services.Week)
		if err == nil || !strings.Contains(err.Error(), `a "Support" or "Full access" key can`) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", p, err)
		}
	}
	out := load(t, c, items[0], "settings", 0)
	if !strings.Contains(values(out.Facts), "Sending=active") || !strings.Contains(strings.Join(out.Notes, ""), `can't read sending domains, clusters, tenants, message storage, webhooks; a "Full access" key can.`) {
		t.Errorf("settings = %+v", out)
	}
}

func TestStarts(t *testing.T) {
	dhaka := time.FixedZone("", 6*3600)
	now := time.Date(2026, 3, 2, 1, 30, 5, 7, dhaka)
	if l := starts(services.Week, now); len(l) != 7 || !l[0].Equal(time.Date(2026, 2, 24, 0, 0, 0, 0, dhaka)) || !l[6].Equal(time.Date(2026, 3, 2, 0, 0, 0, 0, dhaka)) {
		t.Errorf("week = %v", l)
	}
	if l := starts(services.Day, now); len(l) != 24 || !l[23].Equal(time.Date(2026, 3, 2, 1, 0, 0, 0, dhaka)) || !l[0].Equal(time.Date(2026, 3, 1, 2, 0, 0, 0, dhaka)) {
		t.Errorf("day = %v", l)
	}
	if n := len(starts(services.Month, now)); n != 30 {
		t.Errorf("month has %d days", n)
	}
	if s, _ := url.QueryUnescape(stamp(now)); s != "2026-03-01T19:30:05.000Z" {
		t.Errorf("stamp = %s", s)
	}
}

func TestWhy(t *testing.T) {
	for _, tc := range []struct{ reason, class, reply, want string }{
		{"undefined", "Unclassified", "failed to resolve queue example.com: NXDOMAIN", "domain does not exist"},
		{"undefined", "Unclassified", "failed to resolve queue example.com: Server Failure", "domain lookup failed"},
		{"undefined", "Unclassified", "odd", "unrecognized reply"},
		{"undefined", "Reputation", "", "reputation"},
		{"contenterror", "", "", "contenterror"},
	} {
		e := event{Type: "deferred", Reason: tc.reason, Class: tc.class, Payload: []byte(`{"response":{"content":"` + tc.reply + `"}}`)}
		if got := e.why(); got != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
}

// Finished days do not change, so a page that reloads asks only for today.
func TestFinishedDaysAreRemembered(t *testing.T) {
	c, f := serve(t, "KjkAJW:secret", panes)
	asked := func() (n int) {
		first := load(t, c, teamPage, "sending", services.Month)
		for _, call := range f.calls {
			if strings.HasSuffix(call, "/analytics") {
				n++
			}
		}
		f.calls = nil
		if len(first.Chart) != 30 {
			t.Errorf("%d bars", len(first.Chart))
		}
		return n
	}
	if a, b := asked(), asked(); a != 30 || b != 1 {
		t.Errorf("asked %d times, then %d", a, b)
	}
	now := time.Now()
	c.past.put("k", bucket{}, now)
	if _, ok := c.past.get("k", now.Add(keepFor)); ok {
		t.Error("kept for too long")
	}
}
