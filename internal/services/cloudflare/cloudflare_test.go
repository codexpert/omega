package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/services"
)

func client(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c := New("main", "secret-token\n")
	c.http.Base = s.URL
	c.now = func() time.Time { return time.Date(2026, 3, 2, 10, 30, 0, 0, time.UTC) }
	return c
}

func reply(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	io.WriteString(w, body)
}

const forbidden = `{"success":false,"errors":[{"code":10000,"message":"Authentication error"}],"messages":[],"result":null}`

func values(facts []services.Fact) map[string]string {
	m := map[string]string{}
	for _, f := range facts {
		m[f.Label] = f.Value
	}
	return m
}

func TestListPaginatesAndMapsHealth(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			reply(w, 200, `{"data":null,"errors":[{"message":"zones [z1] are not authorized"}]}`)
			return
		}
		if r.URL.Path != "/zones" || r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("bad request %s", r.URL)
		}
		switch r.URL.Query().Get("page") {
		case "1":
			reply(w, 200, `{"success":true,"errors":[],"result_info":{"page":1,"total_pages":2},"result":[
			{"id":"z1","name":"a.com","status":"active","paused":false,"plan":{"name":"Pro Website"},"account":{"id":"acc"},"name_servers":["x.ns.cloudflare.com","y.ns.cloudflare.com"]},
			{"id":"z2","name":"b.com","status":"active","paused":true,"plan":{"name":"Free Website"}}]}`)
		case "2":
			reply(w, 200, `{"success":true,"result_info":{"page":2,"total_pages":2},"result":[
			{"id":"z3","name":"c.com","status":"pending"},{"id":"z4","name":"d.com","status":"moved","paused":true}]}`)
		default:
			t.Errorf("unexpected page %s", r.URL)
		}
	})
	items, err := c.List(context.Background())
	if err != nil || len(items) != 4 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	for i, want := range []services.Health{services.OK, services.Warn, services.Warn, services.Bad} {
		if items[i].Health != want {
			t.Errorf("%s: health %s, want %s", items[i].Name, items[i].Health, want)
		}
	}
	a := items[0]
	if a.Summary != "active, Pro plan" || a.URL != "https://dash.cloudflare.com/acc/a.com" || a.Account != "main" {
		t.Errorf("item %+v", a)
	}
	if values(a.Facts)["Nameservers"] != "x.ns.cloudflare.com, y.ns.cloudflare.com" {
		t.Errorf("facts %+v", a.Facts)
	}
}

func TestErrors(t *testing.T) {
	long := `{"success":false,"errors":[{"code":1,"message":"first \"quoted\""}],"messages":[],"result":"` + strings.Repeat("x", 500) + `"}`
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{403, forbidden, "Zone > Zone > Read"},
		{400, long, `first "quoted"`},
		{200, `{"success":false,"errors":[{"message":"nope"}]}`, "nope"},
		{401, `{"success":false,"errors":[{"message":"Invalid API Token"}]}`, "rejected the token"},
	} {
		c := client(t, func(w http.ResponseWriter, _ *http.Request) { reply(w, tc.status, tc.body) })
		_, err := c.List(context.Background())
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("status %d: %v", tc.status, err)
		}
	}
}

const total = `{"requests":200,"cachedRequests":50,"bytes":2500000,"threats":3,"responseStatusMap":[
	{"edgeResponseStatus":200,"requests":190},{"edgeResponseStatus":502,"requests":7},{"edgeResponseStatus":524,"requests":3}]}`

func handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/zones/z1/settings":
			reply(w, 200, `{"success":true,"result":[{"id":"ssl","value":"strict"},{"id":"security_level","value":"under_attack"},
			{"id":"development_mode","value":"on","time_remaining":3600},{"id":"browser_cache_ttl","value":600},{"id":"minify","value":{"css":"off"}}]}`)
		case "/zones/z1/dnssec":
			reply(w, 200, `{"success":true,"result":{"status":"active"}}`)
		case "/zones/z1/ssl/certificate_packs":
			reply(w, 200, `{"success":true,"result":[{"hosts":["a.com","*.a.com"],"status":"active","primary_certificate":"c2","certificates":[
			{"id":"c1","issuer":"X","expires_on":"2026-03-03T00:00:00Z"},{"id":"c2","issuer":"Google","expires_on":"2026-04-01T12:00:00Z"}]}]}`)
		case "/zones/z1/dns_records":
			if r.URL.Query().Get("page") == "1" {
				reply(w, 200, `{"success":true,"result_info":{"total_pages":2},"result":[{"type":"A","name":"a.com","content":"198.51.100.4","proxied":true,"ttl":1}]}`)
				return
			}
			reply(w, 200, `{"success":true,"result_info":{"total_pages":2},"result":[{"type":"MX","name":"a.com","content":"mx.a.com","priority":10,"ttl":300}]}`)
		case "/graphql":
			var in struct {
				Query     string
				Variables map[string]any
			}
			json.NewDecoder(r.Body).Decode(&in)
			if in.Variables["zone"] != "z1" {
				t.Errorf("variables %v", in.Variables)
			}
			switch {
			case strings.Contains(in.Query, "firewallEventsAdaptive"):
				reply(w, 200, `{"data":{"viewer":{"zones":[{"firewallEventsAdaptive":[{"datetime":"2026-03-02T10:00:00Z","action":"managed_challenge","source":"firewallCustom",
				"clientIP":"203.0.113.9","clientCountryName":"FR","clientRequestHTTPMethodName":"GET","clientRequestHTTPHost":"a.com","clientRequestPath":"/\u001b[31mx"}]}]}}}`)
			case strings.Contains(in.Query, "httpRequestsAdaptiveGroups"):
				reply(w, 200, `{"data":{"viewer":{"zones":[{"t0":[{"count":7,"dimensions":{"edgeResponseStatus":502,"clientRequestHTTPMethodName":"POST","clientRequestHTTPHost":"a.com","clientRequestPath":"/pay"}}],
				"t3":[{"count":90,"dimensions":{"clientCountryName":"BD"}}]}]}}}`)
			case strings.Contains(in.Query, "httpRequests1dGroups"):
				if in.Variables["since"] != "2026-02-24" || in.Variables["until"] != "2026-03-02" {
					t.Errorf("variables %v", in.Variables)
				}
				reply(w, 200, `{"data":{"viewer":{"zones":[{"all":[{"uniq":{"uniques":12}}],"each":[{"dimensions":{"date":"2026-02-24"},"sum":`+total+`},{"dimensions":{"date":"2026-03-02"},"sum":`+total+`}]}]}}}`)
			default:
				if in.Variables["since"] != "2026-03-01T11:00:00Z" {
					t.Errorf("variables %v", in.Variables)
				}
				reply(w, 200, `{"data":{"viewer":{"zones":[{"all":[{"uniq":{"uniques":1234}}],"each":[{"dimensions":{"datetime":"2026-03-02T10:00:00Z"},"sum":`+total+`}]}]}},"errors":null}`)
			}
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}
}

var z1 = services.Item{ID: "z1", Name: "a.com", Facts: []services.Fact{{Label: "Plan", Value: "Free"}}}

func load(t *testing.T, c *Client, pane string, r services.Range) services.Content {
	t.Helper()
	got, err := c.Load(context.Background(), z1, pane, r)
	if err != nil {
		t.Fatalf("%s: %v", pane, err)
	}
	return got
}

func TestTrafficPane(t *testing.T) {
	c := client(t, handler(t))
	day := load(t, c, "traffic", services.Day)
	for label, want := range map[string]string{"Requests": "200", "Unique IPs": "1,234", "Cached": "25.0%", "Data": "2.5 MB", "5xx errors": "10", "Threats": "3"} {
		if got := values(day.Stats)[label]; got != want {
			t.Errorf("%s = %q, want %q", label, got, want)
		}
	}
	if n := len(day.Chart); n != 24 || day.Chart[23].Value != 200 || day.Chart[23].Bad != 10 || day.Chart[0].Value != 0 {
		t.Errorf("chart %+v", day.Chart)
	}
	if day.Tops[0].Rows[0] != (services.Count{Label: "502 POST a.com/pay", N: 7}) || day.Tops[3].Rows[0].Label != "BD" || len(day.Tops[1].Rows) != 0 {
		t.Errorf("rankings %+v", day.Tops)
	}
	week := load(t, c, "traffic", services.Week)
	if n := len(week.Chart); n != 7 || week.Chart[0].Value != 200 || week.Chart[6].Value != 200 || week.Chart[0].Label != "24 Feb" || values(week.Stats)["Requests"] != "400" {
		t.Errorf("week %+v %v", week.Chart, week.Stats)
	}
}

func TestOtherPanes(t *testing.T) {
	c := client(t, handler(t))
	dns := load(t, c, "dns", 0).List.Rows
	if len(dns) != 2 || dns[0].IP != "198.51.100.4" || dns[1].IP != "" || strings.Join(dns[1].Cells, "|") != "MX|a.com|-|300s|10 mx.a.com" {
		t.Errorf("dns %+v", dns)
	}
	sec := load(t, c, "security", services.Day).List.Rows
	if len(sec) != 1 || sec[0].Cells[1] != "managed challenge" || sec[0].Copy != "203.0.113.9" || strings.Contains(sec[0].Cells[5], "\x1b") {
		t.Errorf("security %+v", sec)
	}
	set := values(load(t, c, "settings", 0).Facts)
	for label, want := range map[string]string{"Plan": "Free", "SSL mode": "strict", "Security level": "under attack",
		"Development mode": "on (60 min left)", "Browser cache": "10 minutes", "DNSSEC": "active"} {
		if set[label] != want {
			t.Errorf("%s = %q, want %q", label, set[label], want)
		}
	}
	if v := set["Certificate"]; !strings.Contains(v, "a.com, *.a.com: active, expires 1 Apr 2026 (30 days), Google") {
		t.Errorf("certificate %q", v)
	}
}

func TestMissingPermissions(t *testing.T) {
	ok := handler(t)
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/dns_records"), strings.HasSuffix(r.URL.Path, "/certificate_packs"):
			reply(w, 403, forbidden)
		case r.URL.Path == "/graphql":
			reply(w, 200, `{"data":null,"errors":[{"message":"zones [z1] are not authorized"}]}`)
		default:
			ok(w, r)
		}
	})
	for pane, want := range map[string]string{"traffic": permAnalytics, "security": permAnalytics, "dns": permDNS} {
		if _, err := c.Load(context.Background(), z1, pane, 0); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", pane, err)
		}
	}
	if got := values(load(t, c, "settings", 0).Facts); got["SSL mode"] != "strict" || !strings.Contains(got["Certificates"], permSSL) {
		t.Errorf("settings %v", got)
	}
}

// One token can cover several Cloudflare accounts, but a query cannot, and it
// may name only 10 zones.
func TestListTraffic(t *testing.T) {
	var mu sync.Mutex
	asked := map[string][]int{}
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/zones" {
			var zs []string
			for i := range 13 {
				acc := "big"
				if i == 12 {
					acc = "denied"
				}
				zs = append(zs, fmt.Sprintf(`{"id":"z%d","name":"%d.com","status":"active","account":{"id":"%s","name":"Org %s"}}`, i, i, acc, acc))
			}
			reply(w, 200, `{"success":true,"result_info":{"total_pages":1},"result":[`+strings.Join(zs, ",")+`]}`)
			return
		}
		var in struct {
			Variables struct {
				Account string
				Zones   []string
			}
		}
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		asked[in.Variables.Account] = append(asked[in.Variables.Account], len(in.Variables.Zones))
		mu.Unlock()
		if in.Variables.Account == "denied" {
			reply(w, 200, `{"data":null,"errors":[{"message":"zones are not authorized"}]}`)
			return
		}
		busy := strings.Replace(total, `"requests":7`, `"requests":107`, 1)
		reply(w, 200, `{"data":{"viewer":{"accounts":[{"zones":[{"zoneTag":"`+in.Variables.Zones[0]+`","httpRequests1hGroups":[{"dimensions":{"datetime":"2026-03-01T11:00:00Z"},"sum":`+busy+`}]}]}]}}}`)
	})
	items, err := c.List(context.Background())
	if err != nil || len(items) != 13 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	slices.Sort(asked["big"])
	if !slices.Equal(asked["big"], []int{2, 10}) || !slices.Equal(asked["denied"], []int{1}) {
		t.Errorf("queries %v", asked)
	}
	a, quiet, denied := items[0], items[1], items[12]
	if a.Traffic == nil || a.Traffic.Requests != 200 || a.Traffic.Errors != 110 || a.Traffic.Hours[0] != 200 || a.Health != services.Warn || !strings.Contains(a.Summary, "55.0%") {
		t.Errorf("busy zone %+v %+v", a, a.Traffic)
	}
	if quiet.Traffic == nil || quiet.Traffic.Requests != 0 || quiet.Health != services.OK {
		t.Errorf("quiet zone %+v", quiet)
	}
	if denied.Traffic != nil || denied.Owner != "Org denied" || denied.Health != services.OK {
		t.Errorf("unreadable zone %+v", denied)
	}
}

func TestOpenBadTokenAndCancel(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, _ *http.Request) { reply(w, 401, forbidden) })
	if _, err := c.Open(context.Background(), services.Item{ID: "z1"}); err == nil {
		t.Error("want an error for a rejected token")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Open(ctx, services.Item{ID: "z1"}); err != context.Canceled {
		t.Errorf("got %v", err)
	}
}

func TestDo(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	status := 200
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+string(b))
		if status != 200 {
			reply(w, status, forbidden)
			return
		}
		reply(w, 200, `{"success":true,"errors":[],"result":{"id":"z1"}}`)
	})
	it := services.Item{ID: "z1", Name: "a.com"}
	for _, a := range c.Actions(it) {
		if err := c.Do(context.Background(), it, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		`POST /zones/z1/purge_cache {"purge_everything":true}`,
		`PATCH /zones/z1/settings/development_mode {"value":"on"}`,
		`PATCH /zones/z1/settings/development_mode {"value":"off"}`,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests:\n%s", strings.Join(seen, "\n"))
	}

	for code, msg := range map[int]string{403: "Zone > Cache Purge > Purge", 500: "Cloudflare", 429: "rate limit"} {
		seen, status = nil, code
		err := c.Do(context.Background(), it, "purge")
		if err == nil || !strings.Contains(err.Error(), msg) || len(seen) != 1 {
			t.Errorf("%d: %v, %d requests", code, err, len(seen))
		}
	}
	seen = nil
	if err := c.Do(context.Background(), it, "bogus"); err == nil || len(seen) != 0 {
		t.Error("unknown action must not call the API")
	}
}
