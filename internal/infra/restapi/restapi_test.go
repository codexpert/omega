package restapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/infra"
)

const token = "t0ken"

type fake struct {
	calls []string // writes only
	bodys []string
}

// serve points a provider file at a local server.
func serve(t *testing.T, f File, power bool, h http.HandlerFunc) (*Provider, *fake) {
	t.Helper()
	rec := &fake{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		if r.Method != "GET" {
			b, _ := io.ReadAll(r.Body)
			rec.calls, rec.bodys = append(rec.calls, r.Method+" "+r.URL.EscapedPath()), append(rec.bodys, string(b))
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	f.API = s.URL
	p := New("acc", "test", token, f, power)
	p.poll = time.Millisecond
	return p, rec
}

func own(t *testing.T, name string) File {
	t.Helper()
	f, err := Load(t.TempDir(), name)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// The replies are the examples in each company's API documentation.
func TestOwnFiles(t *testing.T) {
	for name, tt := range map[string]struct {
		path, reply string
		want        infra.Server
	}{
		"vultr": {"/v2/instances?per_page=500", `{"instances":[{"id":"cb676a46-66fd-4dfb-b839-443f2e6c0b60","os":"CentOS SELinux 8 x64","ram":2048,"disk":55,
			"main_ip":"192.0.2.123","vcpu_count":1,"region":"atl","plan":"vc2-6c-16gb","date_created":"2020-10-10T01:56:20+00:00","status":"active",
			"power_status":"running","server_status":"ok","v6_main_ip":"2001:0db8:1112:18fb:0200:00ff:fe00:0000","label":"Example Instance","internal_ip":"10.1.96.3",
			"hostname":"my_hostname","tags":["a tag","another"]}],"meta":{"total":1,"links":{"next":"","prev":""}}}`,
			infra.Server{ID: "acc/cb676a46-66fd-4dfb-b839-443f2e6c0b60", ProviderID: "cb676a46-66fd-4dfb-b839-443f2e6c0b60", Name: "Example Instance", IP: "192.0.2.123",
				PrivateIP: "10.1.96.3", Region: "atl", Size: "vc2-6c-16gb", CPUs: 1, MemoryMB: 2048, DiskGB: 55, Image: "CentOS SELinux 8 x64", Tags: []string{"a tag", "another"},
				Created: time.Date(2020, 10, 10, 1, 56, 20, 0, time.UTC), URL: "https://console.vultr.com/subs/?id=cb676a46-66fd-4dfb-b839-443f2e6c0b60"}},
		"linode": {"/v4/linode/instances?page=1&page_size=500", `{"data":[{"id":123,"label":"linode123","status":"running","ipv4":["192.168.128.5","203.0.113.1"],"ipv6":"c001:d00d::1337/128",
			"region":"us-east","type":"g6-standard-1","image":"linode/debian10","specs":{"disk":81920,"memory":4096,"vcpus":2,"gpus":0,"transfer":4000},
			"created":"2018-01-01T00:01:01","tags":["example tag"]}],"page":1,"pages":1,"results":1}`,
			infra.Server{ID: "acc/123", ProviderID: "123", Name: "linode123", IP: "203.0.113.1", PrivateIP: "192.168.128.5", Region: "us-east", Size: "g6-standard-1", CPUs: 2,
				MemoryMB: 4096, DiskGB: 80, Image: "linode/debian10", Tags: []string{"example tag"}, Created: time.Date(2018, 1, 1, 0, 1, 1, 0, time.UTC), URL: "https://cloud.linode.com/linodes/123"}},
		"hostinger": {"/api/vps/v1/virtual-machines", `[{"id":17923,"plan":"KVM 4","hostname":"srv17923.hstgr.cloud","state":"running","cpus":4,"memory":8192,"disk":51200,
			"ipv4":[{"id":52347,"address":"203.0.113.7","ptr":"x"}],"ipv6":null,"template":{"id":6523,"name":"Ubuntu 20.04 LTS"},"created_at":"2024-09-05T07:25:36.00000Z"}]`,
			infra.Server{ID: "acc/17923", ProviderID: "17923", Name: "srv17923.hstgr.cloud", IP: "203.0.113.7", Size: "KVM 4", CPUs: 4, MemoryMB: 8192, DiskGB: 50,
				Image: "Ubuntu 20.04 LTS", Created: time.Date(2024, 9, 5, 7, 25, 36, 0, time.UTC), URL: "https://hpanel.hostinger.com/vps/17923/overview"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := own(t, name)
			if f.Help == "" || !strings.HasPrefix(f.API, "https://") {
				t.Errorf("%+v", f)
			}
			p, _ := serve(t, f, false, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RequestURI() != tt.path {
					t.Errorf("asked for %s", r.URL.RequestURI())
				}
				io.WriteString(w, tt.reply)
			})
			l, err := p.List(t.Context())
			if err != nil || len(l) != 1 {
				t.Fatalf("%v %v", l, err)
			}
			got := l[0]
			tt.want.Account, tt.want.Kind, tt.want.Status = "acc", "test", infra.Running
			if !got.Created.Equal(tt.want.Created) {
				t.Errorf("created %v", got.Created)
			}
			got.Created = tt.want.Created
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
			if p.Powers() != nil {
				t.Error("power actions are on without being asked for")
			}
		})
	}
	if l := Names(t.TempDir()); !slices.Equal(l, []string{"hostinger", "linode", "vultr"}) {
		t.Errorf("own files: %v; each needs a case above", l)
	}
}

const small = `
api: https://api.example.com/v1
list: {path: /servers, items: data.list%s}
fields: {id: id, ip: ip, name: name, status: state}
status: {running: [on], stopped: ["off"]}
power:
  power on: POST /servers/{id}/on
  shut down: {call: "POST /servers/{id}/action", body: {type: stop}}
  hard reset: PUT /servers/{id}/reset
`

func parse(t *testing.T, extra string) File {
	t.Helper()
	f, err := Parse(fmt.Appendf(nil, small, extra))
	if err != nil {
		t.Fatal(err)
	}
	f.Title = "Example"
	return f
}

func TestPages(t *testing.T) {
	page := func(next string, ids ...string) string {
		var l []string
		for _, id := range ids {
			l = append(l, fmt.Sprintf(`{"id":%q,"ip":"203.0.113.9"}`, id))
		}
		return fmt.Sprintf(`{"data":{"list":[%s]},"next":%q,"pages":2}`, strings.Join(l, ","), next)
	}
	for name, tt := range map[string]struct {
		extra string
		reply map[string]string // by query
		want  string            // IDs, or part of the error
	}{
		"value":          {", next: next, next_param: after", map[string]string{"": page("x y", "1", "2"), "after=x+y": page("", "3")}, "1 2 3"},
		"link":           {", next: next", map[string]string{"": page("/v1/servers?p=2", "1"), "p=2": page("", "2")}, "1 2"},
		"numbered":       {", page_param: page, pages: pages", map[string]string{"page=1": page("", "1"), "page=2": page("", "2")}, "1 2"},
		"until empty":    {", page_param: page", map[string]string{"page=1": page("", "1"), "page=2": page("", "2"), "page=3": page("")}, "1 2"},
		"one page":       {"", map[string]string{"": page("ignored", "1")}, "1"},
		"in circles":     {", next: next", map[string]string{"": page("/v1/servers", "1")}, "goes in circles"},
		"somewhere else": {", next: next", map[string]string{"": page("https://evil.example/v1", "1")}, "the next page is not on"},
	} {
		t.Run(name, func(t *testing.T) {
			var p *Provider
			p, _ = serve(t, parse(t, tt.extra), false, func(w http.ResponseWriter, r *http.Request) {
				b, ok := tt.reply[r.URL.RawQuery]
				if !ok || r.URL.Path != "/v1/servers" {
					t.Errorf("asked for %s", r.URL)
				}
				io.WriteString(w, b)
			})
			p.base = "/v1"
			l, err := p.List(t.Context())
			var got []string
			for _, s := range l {
				got = append(got, s.ProviderID)
			}
			if err != nil {
				got = []string{err.Error()}
			}
			if s := strings.Join(got, " "); s != tt.want && !(err != nil && strings.Contains(s, tt.want)) {
				t.Errorf("got %s", s)
			}
		})
	}
}

// Mistakes in a file must say what the reply holds instead.
func TestHelpfulErrors(t *testing.T) {
	for reply, want := range map[string]string{
		`{"servers":[]}`:                            `no "data" in the reply; it has: servers`,
		`{"data":{"list":{"a":1}}}`:                 `"data.list" is not a list`,
		`{"data":{"list":[1]}}`:                     "does not hold servers",
		`{"data":{"list":[{"uuid":"x","ip":"y"}]}}`: "fields.id: nothing found at id; it has: ip, uuid",
		`<html>`: "unexpected reply",
	} {
		p, _ := serve(t, parse(t, ""), false, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, reply) })
		if _, err := p.List(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", reply, err)
		}
	}
	p, _ := serve(t, parse(t, ""), false, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":{"list":null}}`) })
	if l, err := p.List(t.Context()); err != nil || len(l) != 0 {
		t.Errorf("null list: %v %v", l, err)
	}
}

// What a reply holds ends up in ssh commands and in request paths.
func TestOddValues(t *testing.T) {
	p, _ := serve(t, parse(t, ""), false, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"list":[{"id":9007199254740993,"ip":"-oProxyCommand=id","state":"ON"},{"id":"b","ip":["0.0.0.0","10.0.0.4","2001:db8::1/64"],"state":"new"}]}}`)
	})
	l, err := p.List(t.Context())
	if err != nil || len(l) != 2 {
		t.Fatal(l, err)
	}
	if a := l[0]; a.ProviderID != "9007199254740993" || a.Name != a.ProviderID || a.IP != "" || a.Status != infra.Running {
		t.Errorf("%+v", a)
	}
	if b := l[1]; b.IP != "2001:db8::1" || b.PrivateIP != "10.0.0.4" || b.Status != infra.Unknown {
		t.Errorf("%+v", b)
	}
}

func TestPower(t *testing.T) {
	states := []string{"on", "busy", "off"}
	p, rec := serve(t, parse(t, ""), true, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			w.WriteHeader(204)
			return
		}
		fmt.Fprintf(w, `{"data":{"list":[{"id":"a/../b","ip":"203.0.113.9","state":%q}]}}`, states[0])
		if len(states) > 1 {
			states = states[1:]
		}
	})
	if got := p.Powers(); !slices.Equal(got, []infra.Power{infra.PowerOn, infra.Shutdown, infra.Reset}) {
		t.Errorf("powers %v", got)
	}
	s := infra.Server{Account: "acc", ProviderID: "a/../b", Name: "web"}
	if err := p.Do(t.Context(), s, infra.Shutdown); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.calls, []string{"POST /servers/a%2F..%2Fb/action"}) || rec.bodys[0] != `{"type":"stop"}` || len(states) != 1 {
		t.Errorf("sent %v %v, states left %v", rec.calls, rec.bodys, states)
	}

	for _, bad := range []infra.Server{{Account: "acc"}, {Account: "acc", ProviderID: ".."}, {Account: "other", ProviderID: "1"}} {
		if err := p.Do(t.Context(), bad, infra.Reset); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if err := p.Do(t.Context(), s, infra.PowerOff); err == nil {
		t.Error("did an action the file does not have")
	}
	p.power = false
	if err := p.Do(t.Context(), s, infra.Shutdown); err == nil {
		t.Error("power actions are off")
	}
	if len(rec.calls) != 1 {
		t.Errorf("sent %v", rec.calls)
	}
}

func TestPowerFails(t *testing.T) {
	for code, want := range map[int]string{400: "refused", 502: "may or may not have been sent"} {
		p, rec := serve(t, parse(t, ""), true, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) })
		err := p.Do(t.Context(), infra.Server{Account: "acc", ProviderID: "1"}, infra.PowerOn)
		if err == nil || !strings.Contains(err.Error(), want) || len(rec.calls) != 1 {
			t.Errorf("%d: %v, sent %v", code, err, rec.calls)
		}
	}
	p, _ := serve(t, parse(t, ""), true, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"list":[{"id":"1","state":"off"}]}}`)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	if err := p.Do(ctx, infra.Server{Account: "acc", ProviderID: "1"}, infra.PowerOn); err == nil || !strings.Contains(err.Error(), "sent, but it was not running yet") {
		t.Error(err)
	}
}

func TestParseRejects(t *testing.T) {
	good := fmt.Sprintf(small, "")
	for _, c := range [][3]string{
		{"https://api.example.com/v1", "http://api.example.com", "https://"},
		{"https://api.example.com/v1", "https://user:pw@api.example.com", "api:"},
		{"path: /servers", "path: servers", "list.path"},
		{"items: data.list", "item: data.list", "item"},
		{"{id: id, ip: ip", "{name: id, region: ip", ""},
		{"running: [on]", "up: [on]", "status"},
		{"power on: POST /servers/{id}/on", "power on: POST /servers/on", "needs {id}"},
		{"power on: POST /servers/{id}/on", "power on: DELETE /servers/{id}", "write it like"},
		{"power on: POST", "destroy: POST", "unknown"},
		{`{call: "POST`, `{cal: "POST`, "unknown key"},
		{"list: {", "headers: {X-Key: abc}\nlist: {", "headers"},
		{"items: data.list", "items: data.list, next: a, page_param: b", "not both"},
	} {
		s := strings.Replace(good, c[0], c[1], 1)
		if s == good {
			t.Fatalf("%q is not in the example", c[0])
		}
		if _, err := Parse([]byte(s)); err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Errorf("%s: %v", c[1], err)
		}
	}
	if _, err := Parse(nil); err == nil {
		t.Error("accepted an empty file")
	}
}

func TestUserFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "acme.yaml"), fmt.Appendf(nil, small, ""), 0o600)
	os.WriteFile(filepath.Join(dir, "vultr.yaml"), []byte("title: Mine\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600)
	if l := Names(dir); !slices.Equal(l, []string{"acme", "hostinger", "linode", "vultr"}) {
		t.Errorf("names %v", l)
	}
	if f, err := Load(dir, "acme"); err != nil || f.Title != "acme" || f.Headers["Authorization"] != "Bearer {token}" {
		t.Errorf("%+v %v", f, err)
	}
	if _, err := Load(dir, "vultr"); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "vultr.yaml")) {
		t.Errorf("the user's file must replace Omega's: %v", err)
	}
	for _, n := range []string{"nope", "../acme", ""} {
		if _, err := Load(dir, n); err == nil {
			t.Errorf("loaded %q", n)
		}
	}
}

func TestHeaders(t *testing.T) {
	p := New("a", "k", " user:pw ", File{API: "https://x.example", Headers: map[string]string{"Authorization": "Basic {token_base64}", "X-Token": "{token}"}}, false)
	if h := p.client.Header; h.Get("Authorization") != "Basic dXNlcjpwdw==" || h.Get("X-Token") != "user:pw" {
		t.Errorf("%v", h)
	}
}

func TestDocumentedExample(t *testing.T) {
	b, err := os.ReadFile("../../../docs/providers.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(b), "```yaml\n")
	text, _, _ = strings.Cut(text, "```")
	if f, err := Parse([]byte(text)); err != nil || len(f.Power) != 2 {
		t.Errorf("%+v %v", f, err)
	}
}
