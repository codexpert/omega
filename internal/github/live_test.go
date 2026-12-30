package github

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// meter logs size, time and cost of each request, never its content.
type meter struct{ t *testing.T }

func (m meter) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(res.Body)
	res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(b))
	var v struct {
		Data struct {
			RateLimit *struct{ Cost, Remaining int }
		}
	}
	json.Unmarshal(b, &v)
	cost, left := -1, -1
	if rl := v.Data.RateLimit; rl != nil {
		cost, left = rl.Cost, rl.Remaining
	}
	m.t.Logf("request: HTTP %d, %d KB, %s, cost %d, remaining %d", res.StatusCode, len(b)/1024, time.Since(start).Round(time.Millisecond), cost, left)
	return res, err
}

// TestLive only reads. It must never call a method that writes.
func TestLive(t *testing.T) {
	if os.Getenv("OMEGA_LIVE") != "1" {
		t.Skip("set OMEGA_LIVE=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	token, err := Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := New(token)
	c.http.Transport = meter{t}
	if _, err := c.Viewer(ctx); err != nil {
		t.Fatal(err)
	}
	orgs := []string{"thrivedesk", "converslabs", "themexpert"}
	for name, list := range map[string]func(context.Context, []string) (List, error){"pull requests": c.PullRequests, "issues": c.Issues} {
		start := time.Now()
		l, err := list(ctx, orgs)
		if err != nil {
			t.Error(err)
		}
		var writable, checks, reviewers, ghosts int
		unsorted := 0
		for i, it := range l.Items {
			if it.CanWrite {
				writable++
			}
			if it.Checks != "" {
				checks++
			}
			if len(it.Reviewers) > 0 {
				reviewers++
			}
			if it.Author == "ghost" {
				ghosts++
			}
			if i > 0 && it.Updated.After(l.Items[i-1].Updated) {
				unsorted++
			}
		}
		t.Logf("%s: %d of %d in %s; writable %d, with checks %d, with reviewers %d, ghost authors %d, out of order %d",
			name, len(l.Items), l.Total, time.Since(start).Round(time.Millisecond), writable, checks, reviewers, ghosts, unsorted)

		// Detail for a few, preferring ones with checks.
		n := 0
		for _, it := range l.Items {
			if n == 3 || (it.PR && it.Checks == "") {
				continue
			}
			n++
			d, err := c.Detail(ctx, it)
			if err != nil {
				t.Error(err)
			}
			t.Logf("detail: %d comments, %d checks, mergeable %q", len(d.Comments), len(d.Checks), d.Mergeable)
		}
	}
}
