package postmark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/services"
)

const (
	accountToken = "acct-secret-0000"
	serverToken  = "srv-secret-1111"
)

type fake struct {
	mu   sync.Mutex
	hits []string
}

// serve answers with documented example shapes. override may handle a request
// first.
func serve(t *testing.T, override func(w http.ResponseWriter, r *http.Request) bool) (*Client, *fake) {
	f := &fake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits = append(f.hits, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		p := r.URL.Path
		account := p == "/servers" || strings.HasPrefix(p, "/servers/") || strings.HasPrefix(p, "/domains")
		if account && r.Header.Get("X-Postmark-Account-Token") != accountToken ||
			!account && r.Header.Get("X-Postmark-Server-Token") != serverToken {
			w.WriteHeader(401)
			return
		}
		if override != nil && override(w, r) {
			return
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		switch p {
		case "/servers":
			// Two pages: offset 0 then 1.
			s := []string{
				`{"ID":1,"Name":"Staging","ApiTokens":["` + serverToken + `"],"ServerLink":"https://postmarkapp.com/servers/1/streams","DeliveryType":"Live"}`,
				`{"ID":2,"Name":"Masked","ApiTokens":["********"]}`,
			}
			fmt.Fprintf(w, `{"TotalCount":2,"Servers":[%s]}`, s[offset])
		case "/servers/1":
			fmt.Fprintf(w, `{"ID":1,"Name":"Staging","ApiTokens":["%s"]}`, serverToken)
		case "/domains":
			fmt.Fprint(w, `{"TotalCount":2,"Domains":[{"Name":"postmarkapp.com","DKIMVerified":false,"ReturnPathDomainVerified":false,"ID":36735},{"Name":"example.com","DKIMVerified":true,"ReturnPathDomainVerified":true,"ID":81605}]}`)
		case "/domains/36735", "/domains/36735/verifyDkim", "/domains/36735/verifyReturnPath":
			fmt.Fprint(w, `{"Name":"postmarkapp.com","DKIMVerified":false,"DKIMHost":"jan2013pm._domainkey.postmarkapp.com","DKIMTextValue":"old","DKIMPendingHost":"2013pm._domainkey.postmarkapp.com","DKIMPendingTextValue":"k=rsa; p=MIGf","ReturnPathDomain":"pm-bounces.postmarkapp.com","ReturnPathDomainVerified":false,"ReturnPathDomainCNAMEValue":"pm.mtasv.net","ID":36735}`)
		case "/stats/outbound":
			if r.URL.Query().Get("messagestream") == "broadcasts" {
				fmt.Fprint(w, `{"Sent":15}`)
				return
			}
			fmt.Fprint(w, `{"SMTPApiErrors":25,"Sent":615,"Bounced":64,"BounceRate":10.406,"SpamComplaints":10,"SpamComplaintsRate":1.626,"UniqueOpens":26,"WithOpenTracking":51,"WithLinkTracking":90,"TotalClicks":72,"UniqueLinksClicked":30}`)
		case "/stats/outbound/bounces":
			fmt.Fprint(w, `{"Days":[{"Date":"2014-01-14","HardBounce":12,"SMTPApiError":25},{"Date":"2014-01-15","SoftBounce":36,"Blocked":16},{"Date":"1999-01-01","Blocked":999}],"HardBounce":12,"SMTPApiError":25,"SoftBounce":36,"Blocked":16}`)
		case "/stats/outbound/sends":
			fmt.Fprint(w, `{"Days":[{"Date":"2014-01-09","Sent":600},{"Date":"2014-01-15","Sent":15}],"Sent":615}`)
		case "/messages/outbound":
			if r.URL.Query().Get("messagestream") != "outbound" {
				fmt.Fprint(w, `{"TotalCount":0,"Messages":[]}`)
				return
			}
			fmt.Fprint(w, `{"TotalCount":900,"Messages":[{"MessageID":"m1","Status":"Sent","From":"\"Joe\" <Joe@Shop.example>","Recipients":["a@example.com"],"Subject":"Hi\u001b[31m","MessageStream":"outbound","ReceivedAt":"2014-01-14T10:00:00-05:00"},
				{"MessageID":"m-14-3","Status":"Sent","From":"joe@shop.example","Recipients":["b@example.com"],"Subject":"Later","ReceivedAt":"2014-01-14T11:00:00-05:00"}]}`)
		case "/messages/outbound/m1/details":
			fmt.Fprint(w, `{"TextBody":"private text","HtmlBody":"private html","MessageEvents":[{"Recipient":"a@example.com","Type":"Opened","ReceivedAt":"2014-01-14T10:05:00-05:00","Details":{"Summary":"opened"}},
				{"Recipient":"a@example.com","Type":"Delivered","ReceivedAt":"2014-01-14T10:01:00-05:00","Details":{"DeliveryMessage":"smtp;250 OK"}}]}`)
		case "/message-streams/outbound/suppressions/dump":
			fmt.Fprint(w, `{"Suppressions":[{"EmailAddress":"old@example.com","SuppressionReason":"HardBounce","Origin":"Recipient","CreatedAt":"2013-12-10T08:58:33-05:00"},{"EmailAddress":"new@example.com","SuppressionReason":"SpamComplaint","Origin":"Recipient","CreatedAt":"2013-12-11T08:58:33-05:00"}]}`)
		case "/message-streams/broadcasts/suppressions/dump":
			fmt.Fprint(w, `{"Suppressions":[]}`)
		case "/webhooks":
			fmt.Fprint(w, `{"Webhooks":[{"ID":1,"Url":"https://user:hook-secret@hooks.example.com/in/hook-secret?key=hook-secret","MessageStream":"outbound","HttpAuth":{"Username":"u","Password":"hook-secret"},"Triggers":{"Bounce":{"Enabled":true,"IncludeContent":false},"SpamComplaint":{"Enabled":true},"Open":{"Enabled":false}}}]}`)
		case "/message-streams":
			fmt.Fprint(w, `{"MessageStreams":[{"ID":"outbound","Name":"Transactional Stream","MessageStreamType":"Transactional","ArchivedAt":null},{"ID":"broadcasts","Name":"Broadcast Stream","MessageStreamType":"Broadcasts","ArchivedAt":null},{"ID":"inbound","Name":"Inbound","MessageStreamType":"Inbound","ArchivedAt":null}]}`)
		case "/bounces":
			day := map[string]string{"outbound": "14", "broadcasts": "15"}[r.URL.Query().Get("messagestream")]
			var list []map[string]any
			for i := range 10 {
				list = append(list, map[string]any{"ID": i + 1, "MessageID": fmt.Sprintf("m-%s-%d", day, i), "From": "joe@shop.example", "Details": "550 no such user", "MessageStream": r.URL.Query().Get("messagestream"), "Type": "HardBounce", "Email": "a\x1b[31m@example.com",
					"Subject": "Test\r\n\u202e" + day, "BouncedAt": fmt.Sprintf("2014-01-%sT16:%02d:19.6421112-05:00", day, i)})
			}
			json.NewEncoder(w).Encode(map[string]any{"TotalCount": 10, "Bounces": list})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	c := New("work", accountToken)
	c.base = srv.URL
	now = func() time.Time { return time.Date(2014, 1, 15, 18, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })
	return c, f
}

func noSecrets(t *testing.T, v ...any) {
	t.Helper()
	b, _ := json.Marshal(v)
	s := string(b) + fmt.Sprintf("%v %+v %#v", v, v, v)
	for _, secret := range []string{accountToken, serverToken} {
		if strings.Contains(s, secret) {
			t.Fatalf("token leaked: %s", s)
		}
	}
}

func text(facts []services.Fact) string {
	var b strings.Builder
	for _, f := range facts {
		b.WriteString(f.Label + ": " + f.Value + "\n")
	}
	return b.String()
}

func TestListAndOpen(t *testing.T) {
	c, _ := serve(t, nil)
	ctx := context.Background()
	items, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 {
		t.Fatalf("got %d items", len(items))
	}
	for i, want := range []services.Health{services.Bad, services.Warn, services.Warn, services.OK} {
		if items[i].Health != want {
			t.Errorf("%s health = %s, want %s", items[i].Name, items[i].Health, want)
		}
	}
	if !strings.Contains(text(items[1].Facts), "masked") {
		t.Errorf("no masked-token fact: %v", items[1].Facts)
	}
	if m := items[0].Mail; m == nil || m.Sent != 615 || m.Bounced != 64 || !slices.Equal(m.Days, []int64{600, 0, 0, 0, 0, 0, 15}) {
		t.Errorf("mail = %+v", m)
	}
	all := []any{c, items}
	facts, err := c.Open(ctx, items[2])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2013pm._domainkey", "k=rsa; p=MIGf", "pm-bounces.postmarkapp.com", "pm.mtasv.net"} {
		if !strings.Contains(text(facts), want) {
			t.Errorf("missing %q in %v", want, facts)
		}
	}
	noSecrets(t, append(all, facts)...)
}

func TestServerPanes(t *testing.T) {
	c, _ := serve(t, nil)
	ctx := context.Background()
	it := services.Item{ID: "1", Name: "Staging", Type: typeServer}
	if c.Panes(services.Item{Type: typeDomain}) != nil {
		t.Error("a domain has no panes")
	}
	got := map[string]services.Content{}
	var all []any
	for _, p := range c.Panes(it) {
		x, err := c.Load(ctx, it, p.ID, services.Week)
		if err != nil {
			t.Fatalf("%s: %v", p.ID, err)
		}
		got[p.ID] = x
		all = append(all, x)
	}
	noSecrets(t, all...)
	if b, _ := json.Marshal(all); strings.Contains(string(b), "hook-secret") || strings.ContainsAny(string(b), "\x1b\u202e") || strings.Contains(string(b), `\u001b`) {
		t.Errorf("secret or control character in %s", b)
	}

	s := got["sending"]
	if len(s.Chart) != 7 || s.Chart[0].Value != 600 || s.Chart[0].Label != "9 Jan" || s.Chart[5].Bad != 12 || s.Chart[6].Bad != 52 {
		t.Errorf("chart %+v", s.Chart)
	}
	if text(s.Stats) != "Sent: 615\nBounced: 64 (10.4%)\nSpam reports: 10 (1.63%)\nRefused: 25\nOpened: 51.0%\n" {
		t.Errorf("stats\n%s", text(s.Stats))
	}
	if why := fmt.Sprint(s.Tops[0].Rows); why != "[{soft bounce 36} {refused by Postmark 25} {blocked 16} {hard bounce 12}]" {
		t.Errorf("why %s", why)
	}
	if s.Tops[1].Rows[0] != (services.Count{Label: "joe@shop.example", N: 20}) || s.Tops[2].Rows[0].Label != "example.com" || s.Tops[3].Rows[1].N != 15 {
		t.Errorf("rankings %+v", s.Tops[1:])
	}

	m := got["messages"]
	if len(m.List.Rows) != 2 || m.List.Rows[0].Cells[1] != "hard bounce" || m.List.Rows[1].Cells[1] != "sent" || m.List.Rows[1].Cells[3] != "joe@shop.example" ||
		len(m.Notes) != 1 || !strings.Contains(m.Notes[0], "2 of 900") {
		t.Errorf("messages %+v %v", m.List.Rows, m.Notes)
	}
	events, err := c.OpenRow(ctx, it, "messages", m.List.Rows[1])
	if err != nil || len(events) != 2 || events[0].Label != "delivered" || !strings.Contains(events[0].Value, "250 OK") || strings.Contains(text(events), "private") {
		t.Errorf("events %v %v", events, err)
	}
	if b := got["bounces"].List.Rows; len(b) != 20 || !strings.Contains(b[0].Facts[6].Value, "Test") || b[0].Cells[4] != "550 no such user" || b[0].ID != "broadcasts/10" {
		t.Errorf("bounces %+v", b[0])
	}
	if l := got["suppressions"].List.Rows; len(l) != 2 || l[0].Copy != "new@example.com" || l[0].Cells[1] != "spam complaint" {
		t.Errorf("suppressions %+v", l)
	}
	if f := text(got["settings"].Facts); !strings.Contains(f, "Webhook: hooks.example.com, for bounce, spam complaint (outbound)") || !strings.Contains(f, "Broadcast Stream (broadcasts), broadcasts") {
		t.Errorf("settings\n%s", f)
	}
	if _, err := c.Load(ctx, services.Item{ID: "2", Type: typeServer}, "sending", services.Week); err == nil {
		t.Error("a missing server must be an error")
	}
}

// A server that echoes request headers must not get a token into anything.
func TestErrorsNeverCarryTokens(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(422)
		fmt.Fprintf(w, `{"ErrorCode":614,"Message":"no %s %s"}`,
			r.Header.Get("X-Postmark-Server-Token"), r.Header.Get("X-Postmark-Account-Token"))
		return true
	}
	ctx := context.Background()
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-Postmark-Server-Token") != "" {
			return echo(w, r)
		}
		return false
	})
	items, err := c.List(ctx)
	if err != nil {
		t.Fatalf("one server's stats failing must not fail List: %v", err)
	}
	if items[0].Health != services.Warn || !strings.Contains(text(items[0].Facts), "HTTP 422: no [redacted]") {
		t.Errorf("item = %+v", items[0])
	}
	facts, err := c.Open(ctx, items[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range c.Panes(items[0]) {
		x, err := c.Load(ctx, items[0], p.ID, services.Week)
		noSecrets(t, x, err, fmt.Sprint(err))
	}
	c2, _ := serve(t, echo)
	_, listErr := c2.List(ctx)
	if listErr == nil {
		t.Fatal("want error")
	}
	noSecrets(t, items, facts, listErr, listErr.Error())

	c3, _ := serve(t, nil)
	c3.token = "wrong"
	if _, err := c3.List(ctx); err == nil || !strings.Contains(err.Error(), "check the Postmark account API token") {
		t.Errorf("401 error = %v", err)
	}
}

func TestVerify(t *testing.T) {
	c, f := serve(t, nil)
	it := services.Item{ID: "36735", Type: typeDomain}
	for _, a := range c.Actions(it) {
		f.hits = nil
		if err := c.Do(context.Background(), it, a.ID); err == nil || !strings.Contains(err.Error(), "not verified yet") {
			t.Errorf("%s: %v", a.ID, err)
		}
		want := map[string]string{verifyDKIM: "verifyDkim", verifyReturnPath: "verifyReturnPath"}[a.ID]
		if len(f.hits) != 1 || f.hits[0] != "PUT /domains/36735/"+want {
			t.Errorf("hits = %v", f.hits)
		}
	}

	// A failed write is sent once, and bad input sends nothing.
	c, f = serve(t, func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(500); return true })
	if c.Do(context.Background(), it, verifyDKIM) == nil || len(f.hits) != 1 {
		t.Errorf("hits = %v", f.hits)
	}
	f.hits = nil
	for _, bad := range []services.Item{{ID: "1/../2", Type: typeDomain}, {ID: "1", Type: typeServer}} {
		if c.Do(context.Background(), bad, verifyDKIM) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if len(f.hits) != 0 || c.Actions(services.Item{Type: typeServer}) != nil {
		t.Errorf("hits = %v", f.hits)
	}
}

func TestWords(t *testing.T) {
	for in, want := range map[string]string{"HardBounce": "hard bounce", "DMARCPolicy": "DMARC policy", "DnsError": "DNS error", "Blocked": "blocked", "": ""} {
		if got := words(in); got != want {
			t.Errorf("%q = %q", in, got)
		}
	}
}

func TestHealth(t *testing.T) {
	for _, tc := range []struct {
		s    stats
		want services.Health
	}{
		{stats{}, services.OK},
		{stats{Sent: 100, BounceRate: 4.9, SpamComplaintsRate: 0.01}, services.OK},
		{stats{Sent: 100, BounceRate: 5}, services.Warn},
		{stats{Sent: 100, BounceRate: 10}, services.Bad},
		{stats{Sent: 5000, SpamComplaintsRate: 0.1}, services.Bad},
		{stats{Sent: 3, BounceRate: 33}, services.Warn},
	} {
		if got := health(tc.s); got != tc.want {
			t.Errorf("%+v = %s", tc.s, got)
		}
	}
}
