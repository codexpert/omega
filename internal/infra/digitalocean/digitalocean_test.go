package digitalocean

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/infra"
)

const token = "dop_v1_secret"

func provider(t *testing.T, h http.HandlerFunc) *Provider {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p := New("work", token)
	u, err := url.Parse(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	p.client.BaseURL = u
	p.poll = time.Millisecond
	return p
}

func reply(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	io.WriteString(w, body)
}

// Trimmed from the documented "All Droplets" example.
const droplet = `{"id":3164444,"name":"example.com","memory":1024,"vcpus":1,"disk":25,"locked":false,
"status":"active","created_at":"2020-07-21T18:37:44Z",
"image":{"id":63663980,"name":"20.04 (LTS) x64","distribution":"Ubuntu","slug":"ubuntu-20-04-x64"},
"size_slug":"s-1vcpu-1gb",
"networks":{"v4":[{"ip_address":"10.128.192.124","netmask":"255.255.0.0","type":"private"},
{"ip_address":"192.241.165.154","netmask":"255.255.255.0","type":"public"}],
"v6":[{"ip_address":"2604:a880:0:1010::18a:a001","netmask":64,"type":"public"}]},
"region":{"name":"New York 3","slug":"nyc3"},"tags":["web","env:prod"]}`

func TestList(t *testing.T) {
	p := provider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v2/droplets" || r.URL.Query().Get("per_page") != "200" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q", got)
		}
		switch r.URL.Query().Get("page") {
		case "1":
			reply(w, 200, `{"droplets":[`+droplet+`],"links":{"pages":{"next":"https://api.digitalocean.com/v2/droplets?page=2"}},"meta":{"total":2}}`)
		case "2":
			reply(w, 200, `{"droplets":[{"id":7,"name":"v6only","status":"off",
				"networks":{"v4":[],"v6":[{"ip_address":"2001:db8::1","netmask":64,"type":"public"}]}}],"links":{"pages":{}}}`)
		default:
			t.Errorf("unexpected page %s", r.URL)
		}
	})
	got, err := p.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []infra.Server{{
		ID: "work/3164444", Name: "example.com", Account: "work", Kind: "digitalocean", ProviderID: "3164444",
		Status: infra.Running, IP: "192.241.165.154", PrivateIP: "10.128.192.124", Region: "nyc3",
		Size: "s-1vcpu-1gb", CPUs: 1, MemoryMB: 1024, DiskGB: 25, Image: "Ubuntu 20.04 (LTS) x64",
		Tags: []string{"web", "env:prod"}, Created: time.Date(2020, 7, 21, 18, 37, 44, 0, time.UTC),
		URL: "https://cloud.digitalocean.com/droplets/3164444",
	}, {
		ID: "work/7", Name: "v6only", Account: "work", Kind: "digitalocean", ProviderID: "7",
		Status: infra.Stopped, IP: "2001:db8::1", URL: "https://cloud.digitalocean.com/droplets/7",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestStatus(t *testing.T) {
	for in, want := range map[string]infra.Status{
		"new": infra.Busy, "active": infra.Running, "off": infra.Stopped, "archive": infra.Stopped, "?": infra.Unknown,
	} {
		if got := status(in); got != want {
			t.Errorf("status(%q) = %q, want %q", in, got, want)
		}
	}
}

var server = infra.Server{Name: "web", ProviderID: "3164444"}

func action(status string) string {
	return fmt.Sprintf(`{"action":{"id":36804636,"status":%q,"type":"reboot","resource_id":3164444,"resource_type":"droplet"}}`, status)
}

func TestDo(t *testing.T) {
	for power, kind := range map[infra.Power]string{
		infra.PowerOn: "power_on", infra.Reboot: "reboot", infra.Shutdown: "shutdown",
		infra.PowerOff: "power_off", infra.Reset: "power_cycle",
	} {
		var posts, polls atomic.Int32
		p := provider(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /v2/droplets/3164444/actions":
				posts.Add(1)
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				if !reflect.DeepEqual(body, map[string]any{"type": kind}) {
					t.Errorf("%s: body %v", power, body)
				}
				reply(w, 201, action("in-progress"))
			case "GET /v2/droplets/3164444/actions/36804636":
				switch polls.Add(1) {
				case 1:
					reply(w, 500, `{"id":"server_error","message":"Unexpected server-side error"}`)
				case 2:
					reply(w, 200, action("in-progress"))
				default:
					reply(w, 200, action("completed"))
				}
			default:
				t.Errorf("unexpected %s %s", r.Method, r.URL)
			}
		})
		if err := p.Do(context.Background(), server, power); err != nil {
			t.Fatalf("%s: %v", power, err)
		}
		if posts.Load() != 1 || polls.Load() != 3 {
			t.Errorf("%s: %d posts, %d polls", power, posts.Load(), polls.Load())
		}
	}
}

func TestWriteSentOnce(t *testing.T) {
	for code, c := range map[int]struct{ body, want string }{
		401: {`{"id":"unauthorized","message":"Unable to authenticate you."}`, "rejected the token"},
		403: {`{"id":"forbidden","message":"You are not authorized to perform this operation"}`, "droplet:update"},
		422: {`{"id":"unprocessable_entity","message":"Droplet already has a pending event."}`, "pending event. If the droplet is locked or busy"},
		429: {`{"id":"too_many_requests","message":"API rate limit exceeded."}`, "rate limit"},
		500: {`{"id":"server_error","message":"Unexpected server-side error"}`, "check the droplet before retrying"},
		307: {``, "HTTP 307"},
	} {
		var calls atomic.Int32
		p := provider(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "0")
			w.Header().Set("Location", "/elsewhere")
			reply(w, code, c.body)
		})
		err := p.Do(context.Background(), server, infra.Reboot)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), token) {
			t.Errorf("%d: error %v, want %q", code, err, c.want)
		}
		if calls.Load() != 1 {
			t.Errorf("%d: %d requests, want 1", code, calls.Load())
		}
	}
}

func TestListForbidden(t *testing.T) {
	p := provider(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, 403, `{"id":"forbidden","message":"no"}`)
	})
	if _, err := p.List(context.Background()); err == nil || !strings.Contains(err.Error(), "droplet:read") {
		t.Fatal(err)
	}
}

func TestDoUnfinished(t *testing.T) {
	handler := func(final string, code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				reply(w, 201, action("in-progress"))
				return
			}
			reply(w, code, final)
		}
	}
	err := provider(t, handler(action("errored"), 200)).Do(context.Background(), server, infra.Reboot)
	if err == nil || !strings.Contains(err.Error(), "errored") {
		t.Errorf("errored: %v", err)
	}
	err = provider(t, handler(`{}`, 503)).Do(context.Background(), server, infra.Reboot)
	if err == nil || !strings.Contains(err.Error(), "result is unknown") {
		t.Errorf("poll failures: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err = provider(t, handler(action("in-progress"), 200)).Do(ctx, server, infra.Reboot)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancel: %v", err)
	}
}
