package postshiba

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/codexpert/omega/internal/services"
)

// Fixtures follow the documented example responses.
const (
	statusJSON    = `{"suspended":false,"kyc_status":"approved","clusters_at_cap":[{"id":"NmQpXr","name":"outbound","hourly_remaining":0,"daily_remaining":12,"queued":15}],"held_tenants":[]}`
	analyticsJSON = `{"dimension":"mx_provider","totals":{"processed":10,"delivered":8,"deferred":1,"bounce":1,"spamreport":0,"unsubscribe":0},"rows":[]}`
	domainJSON    = `{"id":"HsVtYk","name":"mail.example.com","tenant":"default","dkim_status":"verified","return_path_status":"pending","dmarc_status":"pending","sending_allowed":false,"dkim_selector":"ps1","dkim_manual":false,"dkim_cname_host":"ps1._domainkey.mail.example.com","dkim_cname_target":"HsVtYk.customers.capsule.test","dmarc_host":"_dmarc.mail.example.com","dmarc_record":"v=DMARC1; p=none;","return_path_host":"rp.mail.example.com","return_path_target":"rp.capsule.test","last_verification_error":null,"suspended":false,"suspended_reason":null}`
	clusterJSON   = `{"id":"NmQpXr","name":"edge","status":"active","desired_status":"active","classification":"transactional","plan":"nano","emails_per_hour":100,"emails_per_day":600,"sending_ready":true,"smtp_endpoint":"smtp.capsule.test:587","sending_ips":[{"address":"203.0.113.2","status":"active","egress_down_since":null}],"refused_sends":[]}`
	forbid        = `{"error":"forbidden"}`
)

type fake struct {
	mu    sync.Mutex
	calls []string
}

func serve(t *testing.T, key string, h func(w http.ResponseWriter, r *http.Request)) (*Client, *fake) {
	t.Helper()
	f := &fake{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	c := New("acme", key)
	c.api.Base = s.URL
	return c, f
}

func reply(w http.ResponseWriter, code int, body string) {
	w.WriteHeader(code)
	io.WriteString(w, body)
}

func full(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/teams":
		if r.URL.Query().Get("after") == "" {
			reply(w, 200, `[{"id":"Other1","name":"Other"}]`)
		} else {
			reply(w, 200, `[{"id":"KjkAJW","name":"Acme\u001b[2J"}]`)
		}
	case "/teams/Other1/status":
		reply(w, 404, `{"error":"team_mismatch"}`)
	case "/teams/KjkAJW/status":
		reply(w, 200, statusJSON)
	case "/teams/KjkAJW/analytics":
		reply(w, 200, analyticsJSON)
	case "/teams/KjkAJW/sending_domains":
		reply(w, 200, "["+domainJSON+"]")
	case "/teams/KjkAJW/clusters":
		reply(w, 200, "["+clusterJSON+"]")
	case "/sending_domains/HsVtYk":
		reply(w, 200, domainJSON)
	case "/sending_domains/HsVtYk/verify":
		reply(w, 200, strings.ReplaceAll(domainJSON, "pending", "verified"))
	case "/clusters/NmQpXr":
		reply(w, 200, clusterJSON)
	default:
		reply(w, 404, `{"error":"Not found"}`)
	}
}

func values(facts []services.Fact) string {
	var b strings.Builder
	for _, f := range facts {
		b.WriteString(f.Label + "=" + f.Value + "\n")
	}
	return b.String()
}

func TestListFullAccess(t *testing.T) {
	c, _ := serve(t, "secret", full)
	items, err := c.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	tm, d, cl := items[0], items[1], items[2]
	if tm.ID != "KjkAJW" || tm.Name != "Acme[2J" || tm.Health != services.Bad {
		t.Errorf("team = %+v", tm)
	}
	for _, want := range []string{"Delivered (7d)=8 (80.00%)", "Bounced (7d)=1 (10.00%)", "Cluster at cap=outbound"} {
		if !strings.Contains(values(tm.Facts), want) {
			t.Errorf("team facts missing %q:\n%s", want, values(tm.Facts))
		}
	}
	if d.Type != "sending domain" || d.Health != services.Bad || !strings.Contains(d.Summary, "return-path pending") {
		t.Errorf("domain = %+v", d)
	}
	if cl.Type != "cluster" || cl.Health != services.OK {
		t.Errorf("cluster = %+v", cl)
	}

	for _, it := range items[1:] {
		facts, err := c.Open(context.Background(), it)
		if err != nil {
			t.Fatal(err)
		}
		want := "Return-path (pending)=CNAME rp.mail.example.com -> rp.capsule.test"
		if it.Type == "cluster" {
			want = "Sending IP=203.0.113.2 active"
		}
		if !strings.Contains(values(facts), want) {
			t.Errorf("missing %q:\n%s", want, values(facts))
		}
	}
}

func TestListSupportKey(t *testing.T) {
	c, f := serve(t, "KjkAJW:secret", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "sending_domains") || strings.HasSuffix(r.URL.Path, "clusters") {
			reply(w, 403, forbid)
			return
		}
		full(w, r)
	})
	items, err := c.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Type != "team" {
		t.Fatalf("items = %+v", items)
	}
	for _, call := range f.calls {
		if call == "GET /teams" {
			t.Error("looked up teams although the id was given")
		}
	}
}

func TestListErrors(t *testing.T) {
	for _, tc := range []struct {
		name, key  string
		code       int
		body, want string
	}{
		{"send only", "KjkAJW:secret", 403, forbid, `"Support" or "Full access"`},
		{"no team id", "secret", 403, forbid, "TEAMID:KEY"},
		{"revoked", "secret", 401, `{"error":"Invalid token or no user signed in"}`, "rejected"},
		{"network policy", "KjkAJW:secret", 403, `{"error":"network_not_allowed"}`, "network_not_allowed"},
		{"wrong team", "nope:secret", 404, `{"error":"team_mismatch"}`, "team id doesn't match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := serve(t, tc.key, func(w http.ResponseWriter, _ *http.Request) { reply(w, tc.code, tc.body) })
			_, err := c.List(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestOpenTeam(t *testing.T) {
	c, _ := serve(t, "KjkAJW:secret", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/teams/KjkAJW/message_events":
			if q.Get("since") == "" {
				t.Error("no since")
			}
			switch q.Get("event_type") {
			case "bounce":
				reply(w, 200, `[{"id":"a","event_type":"bounce","recipient":"x\u0007@example.com","explanation":"Mailbox does not exist","occurred_at":"2026-12-20T00:00:00Z"}]`)
			case "spamreport":
				reply(w, 200, `[{"id":"b","event_type":"spamreport","recipient":"y@example.com","occurred_at":"2026-12-21T00:00:00Z","payload":{"subject":"Hi\u001b]0;x\u0007\u202e"}}]`)
			default:
				reply(w, 200, `[]`)
			}
		case "/teams/KjkAJW/suppressions":
			n := 1000
			if q.Get("after") == "s999" {
				n = 3
			}
			rows := make([]string, n)
			for i := range rows {
				rows[i] = `{"id":"s` + strconv.Itoa(i) + `"}`
			}
			reply(w, 200, "["+strings.Join(rows, ",")+"]")
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	facts, err := c.Open(context.Background(), services.Item{ID: "KjkAJW", Type: "team"})
	if err != nil {
		t.Fatal(err)
	}
	want := "Suppressed addresses=1003\n" +
		"spamreport Dec 21 00:00=y@example.com - \"Hi]0;x\"\n" +
		"bounce Dec 20 00:00=x@example.com - Mailbox does not exist\n"
	if got := values(facts); got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestVerify(t *testing.T) {
	c, f := serve(t, "secret", full)
	it := services.Item{ID: "HsVtYk", Type: "sending domain"}
	if a := c.Actions(it); len(a) != 1 || a[0].ID != "verify" {
		t.Fatalf("actions = %+v", a)
	}
	if c.Actions(services.Item{Type: "cluster"}) != nil {
		t.Error("cluster has actions")
	}
	if err := c.Do(context.Background(), it, "verify"); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(context.Background(), it, "delete"); err == nil {
		t.Error("unknown action accepted")
	}
	if len(f.calls) != 1 || f.calls[0] != "POST /sending_domains/HsVtYk/verify" {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestVerifySentOnce(t *testing.T) {
	c, f := serve(t, "secret", func(w http.ResponseWriter, _ *http.Request) { reply(w, 503, "busy") })
	if err := c.Do(context.Background(), services.Item{ID: "HsVtYk", Type: "sending domain"}, "verify"); err == nil {
		t.Fatal("no error")
	}
	if len(f.calls) != 1 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestVerifyReportsFailure(t *testing.T) {
	c, _ := serve(t, "secret", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 200, `{"id":"HsVtYk","dkim_status":"failed","return_path_status":"verified"}`)
	})
	err := c.Do(context.Background(), services.Item{ID: "HsVtYk", Type: "sending domain"}, "verify")
	if err == nil || !strings.Contains(err.Error(), "DKIM failed") {
		t.Errorf("got %v", err)
	}
}
