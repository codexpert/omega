package hetzner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/infra"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

const token = "s3cret-token"

type api struct {
	mu    sync.Mutex
	calls []string
}

func (a *api) count(call string) (n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if c == call {
			n++
		}
	}
	return n
}

func serve(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*Provider, *api) {
	t.Helper()
	a := &api{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q", got)
		}
		a.mu.Lock()
		a.calls = append(a.calls, r.Method+" "+r.URL.Path)
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	fast := hcloud.ConstantBackoff(time.Millisecond)
	p := newProvider("work", token+"\n",
		hcloud.WithEndpoint(srv.URL),
		hcloud.WithRetryOpts(hcloud.RetryOpts{BackoffFunc: fast, MaxRetries: 2}),
		hcloud.WithPollOpts(hcloud.PollOpts{BackoffFunc: fast}))
	p.poll = time.Millisecond
	return p, a
}

func fail(w http.ResponseWriter, code int, slug string) {
	w.WriteHeader(code)
	fmt.Fprintf(w, `{"error":{"code":%q,"message":"nope"}}`, slug)
}

func action(w http.ResponseWriter, status string) {
	fmt.Fprintf(w, `{"action":{"id":7,"command":"x","status":%q,"progress":0,"started":"2016-01-30T23:55:00Z","finished":null,"resources":[],"error":null}}`, status)
}

func actions(w http.ResponseWriter, status, errJSON string) {
	fmt.Fprintf(w, `{"actions":[{"id":7,"command":"x","status":%q,"progress":100,"started":"2016-01-30T23:55:00Z","finished":null,"resources":[],"error":%s}]}`, status, errJSON)
}

var server = infra.Server{ID: "work/42", Name: "my-resource", Account: "work", Kind: "hetzner", ProviderID: "42"}

// Trimmed from the documented GET /servers example.
const first = `{"id":42,"name":"my-resource","status":"running","created":"2016-01-30T23:55:00Z",
"public_net":{"ipv4":{"id":42,"ip":"1.2.3.4","blocked":false,"dns_ptr":"server01.example.com"},
 "ipv6":{"id":42,"ip":"2001:db8::/64","blocked":false,"dns_ptr":[]},"floating_ips":[478],"firewalls":[]},
"private_net":[{"network":4711,"ip":"10.0.0.2","alias_ips":["10.0.0.3"],"mac_address":"86:00:ff:2a:7d:e1"}],
"server_type":{"id":1,"name":"cpx22","cores":2,"memory":4,"disk":80},
"location":{"id":42,"name":"fsn1"},
"image":{"id":42,"type":"system","name":"ubuntu-24.04","description":"Ubuntu 24.04 Standard 64 bit"},
"labels":{"environment":"prod","example.com/my":"label","just-a-key":""},
"volumes":[],"load_balancers":[],"primary_disk_size":50}`

const second = `{"id":43,"name":"v6only","status":"migrating","created":"2016-01-30T23:55:00Z",
"public_net":{"ipv4":null,"ipv6":{"id":1,"ip":"2001:db8:1::/64","blocked":false,"dns_ptr":[]},"floating_ips":[],"firewalls":[]},
"private_net":[],"server_type":{"id":1,"name":"cax11","cores":2,"memory":4,"disk":40},
"location":{"id":1,"name":"hel1"},
"image":{"id":9,"type":"snapshot","name":null,"description":"before upgrade"},
"labels":{},"volumes":[],"load_balancers":[],"primary_disk_size":0}`

func TestList(t *testing.T) {
	limited := true
	p, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if limited {
			limited = false
			fail(w, 429, "rate_limit_exceeded")
			return
		}
		page, body, next := r.URL.Query().Get("page"), first, "2"
		if page == "2" {
			body, next = second, "null"
		}
		fmt.Fprintf(w, `{"servers":[%s],"meta":{"pagination":{"page":%s,"per_page":50,"next_page":%s}}}`, body, page, next)
	})
	got, err := p.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || a.count("GET /servers") != 3 {
		t.Fatalf("got %d servers, calls %v", len(got), a.calls)
	}
	want := infra.Server{
		ID: "work/42", Name: "my-resource", Account: "work", Kind: "hetzner", ProviderID: "42",
		Status: infra.Running, IP: "1.2.3.4", PrivateIP: "10.0.0.2", Region: "fsn1", Size: "cpx22",
		CPUs: 2, MemoryMB: 4096, DiskGB: 50, Image: "ubuntu-24.04",
		Tags:    []string{"environment=prod", "example.com/my=label", "just-a-key="},
		Created: time.Date(2016, 1, 30, 23, 55, 0, 0, time.UTC),
	}
	if fmt.Sprintf("%+v", got[0]) != fmt.Sprintf("%+v", want) {
		t.Errorf("got  %+v\nwant %+v", got[0], want)
	}
	s := got[1]
	if s.IP != "2001:db8:1::1" || s.Status != infra.Busy || s.Image != "before upgrade" || s.DiskGB != 40 || s.PrivateIP != "" {
		t.Errorf("second = %+v", s)
	}
}

func TestDoEndpoints(t *testing.T) {
	for power, endpoint := range map[infra.Power]string{
		infra.PowerOn: "poweron", infra.Reboot: "reboot", infra.Shutdown: "shutdown",
		infra.PowerOff: "poweroff", infra.Reset: "reset",
	} {
		t.Run(endpoint, func(t *testing.T) {
			gets := 0
			p, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost:
					if b, _ := io.ReadAll(r.Body); len(b) != 0 {
						t.Errorf("body %q", b)
					}
					w.WriteHeader(201)
					action(w, "running")
				case r.URL.Path == "/actions":
					actions(w, "success", "null")
				default: // server still up on the first look after shutdown
					gets++
					st := "running"
					if gets > 1 {
						st = "off"
					}
					fmt.Fprintf(w, `{"server":{"id":42,"status":%q}}`, st)
				}
			})
			if err := p.Do(context.Background(), server, power); err != nil {
				t.Fatal(err)
			}
			want := []string{"POST /servers/42/actions/" + endpoint, "GET /actions"}
			if power == infra.Shutdown {
				want = append(want, "GET /servers/42", "GET /servers/42")
			}
			if !slices.Equal(a.calls, want) {
				t.Errorf("calls = %v, want %v", a.calls, want)
			}
		})
	}
}

func TestDoErrors(t *testing.T) {
	for _, c := range []struct {
		status     int
		code, want string
	}{
		{403, "forbidden", "read-only or lacks permission"},
		{403, "token_readonly", "read-only"},
		{401, "unauthorized", "token rejected"},
		{423, "locked", "locked"},
		{429, "rate_limit_exceeded", "rate limited"},
		{502, "bad_gateway", "nope"},
		{409, "conflict", "nope"},
	} {
		t.Run(c.code, func(t *testing.T) {
			p, a := serve(t, func(w http.ResponseWriter, _ *http.Request) { fail(w, c.status, c.code) })
			err := p.Do(context.Background(), server, infra.Reboot)
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), token) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if len(a.calls) != 1 {
				t.Errorf("write sent %d times: %v", len(a.calls), a.calls)
			}
		})
	}
}

func TestDoActionFails(t *testing.T) {
	p, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			action(w, "running")
			return
		}
		actions(w, "error", `{"code":"action_failed","message":"Action failed"}`)
	})
	err := p.Do(context.Background(), server, infra.PowerOn)
	if err == nil || !strings.Contains(err.Error(), "power on failed: Action failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestShutdownIgnoredByOS(t *testing.T) {
	p, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			action(w, "success")
			return
		}
		fmt.Fprint(w, `{"server":{"id":42,"status":"running"}}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := p.Do(ctx, server, infra.Shutdown)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "not off yet") {
		t.Fatalf("err = %v", err)
	}
	if a.count("POST /servers/42/actions/shutdown") != 1 {
		t.Errorf("calls = %v", a.calls)
	}
}

func TestDoRejectsWithoutCalling(t *testing.T) {
	p, a := serve(t, func(http.ResponseWriter, *http.Request) {})
	other := server
	other.Account = "personal"
	if p.Do(context.Background(), other, infra.Reset) == nil || p.Do(context.Background(), server, "explode") == nil {
		t.Error("want errors")
	}
	if len(a.calls) != 0 {
		t.Errorf("calls = %v", a.calls)
	}
}
