package postmark

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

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
			fmt.Fprint(w, `{"Sent":615,"Bounced":64,"BounceRate":10.406,"SpamComplaints":10,"SpamComplaintsRate":1.626,"UniqueOpens":26,"WithOpenTracking":51,"WithLinkTracking":90,"TotalClicks":72,"UniqueLinksClicked":30}`)
		case "/stats/outbound/bounces":
			fmt.Fprint(w, `{"Days":[],"HardBounce":12,"SMTPApiError":25,"SoftBounce":36,"Transient":16}`)
		case "/message-streams":
			fmt.Fprint(w, `{"MessageStreams":[{"ID":"outbound","Name":"Transactional Stream","MessageStreamType":"Transactional","ArchivedAt":null},{"ID":"broadcasts","Name":"Broadcast Stream","MessageStreamType":"Broadcasts","ArchivedAt":null},{"ID":"inbound","Name":"Inbound","MessageStreamType":"Inbound","ArchivedAt":null}]}`)
		case "/bounces":
			day := map[string]string{"outbound": "14", "broadcasts": "15"}[r.URL.Query().Get("messagestream")]
			var list []map[string]any
			for i := range 10 {
				list = append(list, map[string]any{"Type": "HardBounce", "Email": "a\x1b[31m@example.com",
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
	all := []any{c, items}
	for _, it := range items[:1] {
		facts, err := c.Open(ctx, it)
		if err != nil {
			t.Fatal(err)
		}
		s := text(facts)
		for _, want := range []string{"Sent (30 days): 615", "26 of 51", "72 total", "hard 12, soft 36", "Broadcast Stream", "a[31m@example.com", `"Test15"`} {
			if !strings.Contains(s, want) {
				t.Errorf("missing %q in\n%s", want, s)
			}
		}
		if n := strings.Count(s, "Bounce: "); n != 15 {
			t.Errorf("%d bounces", n)
		}
		if strings.Index(s, "2014-01-15") > strings.Index(s, "2014-01-14") || strings.ContainsAny(s, "\x1b\r\u202e") {
			t.Errorf("unsorted or unstripped:\n%q", s)
		}
		all = append(all, facts)
	}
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
