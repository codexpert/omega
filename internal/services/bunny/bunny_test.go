package bunny

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/codexpert/omega/internal/services"
)

// fake serves bodies by request URI and records every request.
func fake(t *testing.T, routes map[string]string, status map[string]int) (*Client, func() []string) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		mu.Unlock()
		if r.Header.Get("AccessKey") != "secret-key" {
			t.Error("missing AccessKey")
		}
		if s := status[r.URL.Path]; s != 0 {
			w.WriteHeader(s)
			return
		}
		b, ok := routes[r.URL.RequestURI()]
		if !ok {
			t.Errorf("unexpected request %s", r.URL.RequestURI())
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, b)
	}))
	t.Cleanup(srv.Close)
	c := New("main", "secret-key")
	c.api.Base = srv.URL
	return c, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(seen) }
}

const (
	pull = `{"Id":1,"Name":"site","OriginUrl":"https://origin.example.com","StorageZoneId":-1,"Enabled":true,"Suspended":false,
"ZoneSecurityKey":"leak-me","MonthlyBandwidthUsed":2500000000,"MonthlyCharges":0.456,"Hostnames":[
{"Value":"site.b-cdn.net","IsSystemHostname":true,"HasCertificate":true,"ForceSSL":false},
{"Value":"cdn.example.com","IsSystemHostname":false,"HasCertificate":true,"ForceSSL":true}]}`
	empty = `{"Items":[],"CurrentPage":1,"TotalItems":0,"HasMoreItems":false}`
)

func page(more string, items ...string) string {
	return `{"Items":[` + strings.Join(items, ",") + `],"HasMoreItems":` + more + `}`
}

func TestList(t *testing.T) {
	c, _ := fake(t, map[string]string{
		"/pullzone?page=1&perPage=1000": page("true", pull),
		"/pullzone?page=2&perPage=1000": page("false",
			`{"Id":2,"Name":"off","Enabled":false}`,
			`{"Id":3,"Name":"held","Enabled":true,"Suspended":true}`,
			`{"Id":4,"Name":"nossl","Enabled":true,"Hostnames":[{"Value":"x.example.com","HasCertificate":false}]}`),
		"/storagezone?page=1&perPage=1000": page("false", `{"Id":5,"Name":"files","StorageUsed":1500000,"Password":"leak-me"}`),
		"/dnszone?page=1&perPage=1000":     page("false", `{"Id":6,"Domain":"example.com","Records":[{"Type":0},{"Type":"MX"}]}`),
	}, nil)
	items, err := c.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Type+"|"+it.Name+"|"+string(it.Health)+"|"+it.Summary)
	}
	want := []string{
		"pull zone|site|ok|cdn.example.com · 2.5 GB · $0.46 this month",
		"pull zone|off|bad|disabled · 0 B · $0.00 this month",
		"pull zone|held|bad|suspended · 0 B · $0.00 this month",
		"pull zone|nossl|warn|no SSL on x.example.com · x.example.com · 0 B · $0.00 this month",
		"storage zone|files|ok|1.5 MB used",
		"dns zone|example.com|ok|2 records",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
}

func TestListPartialAccess(t *testing.T) {
	routes := map[string]string{"/dnszone?page=1&perPage=1000": page("false", `{"Id":6,"Domain":"example.com"}`)}
	c, _ := fake(t, routes, map[string]int{"/pullzone": 403, "/storagezone": 403})
	items, err := c.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("403: %v %v", items, err)
	}
	c, _ = fake(t, routes, map[string]int{"/pullzone": 403, "/storagezone": 400})
	items, err = c.List(context.Background())
	if len(items) != 1 || err == nil || !strings.Contains(err.Error(), "storage zones") {
		t.Fatalf("400: %v %v", items, err)
	}
	for _, code := range []int{401, 403} {
		c, _ = fake(t, nil, map[string]int{"/pullzone": code, "/storagezone": code, "/dnszone": code})
		if _, err = c.List(context.Background()); err == nil || strings.Contains(err.Error(), "secret-key") {
			t.Fatalf("%d: %v", code, err)
		}
	}
}

func text(f []services.Fact) string {
	var b strings.Builder
	for _, x := range f {
		b.WriteString(x.Label + ": " + x.Value + "\n")
	}
	return b.String()
}

func TestOpen(t *testing.T) {
	const stats = "/statistics?loadErrors=true&loadRequestsServed=true&loadBandwidthUsed=true&pullZone=1"
	c, _ := fake(t, map[string]string{
		"/pullzone/1": pull,
		stats: `{"TotalBandwidthUsed":3000,"TotalRequestsServed":42,"CacheHitRate":91.25,
"Error4xxChart":{"2026-12-01T00:00:00Z":2,"2026-12-02T00:00:00Z":3},"Error5xxChart":{}}`,
		"/storagezone/5": `{"Id":5,"Region":"DE","ReplicationRegions":["NY","SG"],"StorageUsed":10,"FilesStored":2,"Password":"leak-me","PullZones":[{"Name":"site"}]}`,
		"/dnszone/6": `{"Id":6,"NameserversDetected":true,"Records":[{"Type":0,"Name":"","Value":"192.0.2.1","Ttl":300},
{"Type":4,"Name":"","Value":"mx.example.com","Priority":10,"Ttl":60,"Disabled":true}]}`,
	}, nil)
	for _, tc := range []struct {
		it   services.Item
		want []string
	}{
		{services.Item{ID: "1", Type: typePull}, []string{"cdn.example.com (SSL active, HTTPS forced)", "Origin: https://origin.example.com",
			"Requests (30 days): 42", "3.0 KB", "91.2%", "4xx errors (30 days): 5", "5xx errors (30 days): 0"}},
		{services.Item{ID: "5", Type: typeStorage}, []string{"Main region: DE", "NY, SG", "Used space: 10 B", "Pull zones: site"}},
		{services.Item{ID: "6", Type: typeDNS}, []string{"A @: 192.0.2.1 (TTL 300)", "MX @: 10 mx.example.com (TTL 60, disabled)"}},
	} {
		facts, err := c.Open(context.Background(), tc.it)
		if err != nil {
			t.Fatal(err)
		}
		got := text(facts)
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: missing %q in\n%s", tc.it.Type, w, got)
			}
		}
		if strings.Contains(got, "leak-me") {
			t.Error("secret shown")
		}
	}

	c, _ = fake(t, map[string]string{"/pullzone/1": pull}, map[string]int{"/statistics": 403})
	facts, err := c.Open(context.Background(), services.Item{ID: "1", Type: typePull})
	if err != nil || !strings.Contains(text(facts), "PullZone.Statistics") {
		t.Errorf("no stats permission: %v %v", facts, err)
	}
}

func TestPurge(t *testing.T) {
	zone := services.Item{ID: "1", Type: typePull, Name: "site"}
	c, seen := fake(t, map[string]string{"/pullzone/1/purgeCache": ""}, nil)
	if err := c.Do(context.Background(), zone, "purge"); err != nil {
		t.Fatal(err)
	}
	if got := seen(); !slices.Equal(got, []string{"POST /pullzone/1/purgeCache {}"}) {
		t.Errorf("requests %q", got)
	}
	for _, bad := range []services.Item{{ID: "5", Type: typeStorage}, {ID: "1/../2", Type: typePull}} {
		if c.Do(context.Background(), bad, "purge") == nil {
			t.Errorf("purged %v", bad)
		}
	}
	if len(seen()) != 1 || len(c.Actions(zone)) != 1 || c.Actions(services.Item{Type: typeDNS}) != nil {
		t.Error("purge offered or sent where it should not be")
	}

	for _, code := range []int{403, 429, 500} {
		c, seen = fake(t, nil, map[string]int{"/pullzone/1/purgeCache": code})
		if c.Do(context.Background(), zone, "purge") == nil || len(seen()) != 1 {
			t.Errorf("%d: want one failed request, got %q", code, seen())
		}
	}
}
