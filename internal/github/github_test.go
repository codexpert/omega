package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type req struct {
	Query     string
	Variables map[string]any
}

type reply struct {
	status int
	header map[string]string
	body   string
}

func data(s string) reply { return reply{body: `{"data":` + s + `}`} }

type fake struct {
	mu     sync.Mutex
	reqs   []req
	sleeps []time.Duration
}

// serve answers requests with the replies in order.
func serve(t *testing.T, replies ...reply) (*Client, *fake) {
	f := &fake{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var q req
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &q); err != nil || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer sekret" {
			t.Errorf("bad request: %s %s", r.Method, b)
		}
		i := len(f.reqs)
		f.reqs = append(f.reqs, q)
		if i >= len(replies) {
			t.Errorf("unexpected request %d: %s", i, q.Query)
			w.WriteHeader(500)
			return
		}
		for k, v := range replies[i].header {
			w.Header().Set(k, v)
		}
		if replies[i].status != 0 {
			w.WriteHeader(replies[i].status)
		}
		io.WriteString(w, replies[i].body)
	}))
	t.Cleanup(s.Close)
	c := New("sekret")
	c.url = s.URL
	c.sleep = func(_ context.Context, d time.Duration) error { f.sleeps = append(f.sleeps, d); return nil }
	return c, f
}

func page(total int, next string, nodes ...string) reply {
	return data(fmt.Sprintf(`{"search":{"issueCount":%d,"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}`,
		total, next != "", next, strings.Join(nodes, ",")))
}

const prNode = `{"id":"PR_1","number":7,"title":"fix \u001b[31mred\u001b[0m \u202etxt\nx","url":"https://github.com/acme/api/pull/7",
"createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","author":null,
"repository":{"nameWithOwner":"acme/api","viewerPermission":"MAINTAIN","mergeCommitAllowed":true,"squashMergeAllowed":true,"rebaseMergeAllowed":false},
"labels":{"nodes":[{"name":"bug"}]},"assignees":{"nodes":[{"login":"ann"}]},"comments":{"totalCount":3},
"isDraft":true,"reviewDecision":"REVIEW_REQUIRED","headRefOid":"abc","headRefName":"topic","baseRefName":"main","additions":5,"deletions":2,
"reviewRequests":{"nodes":[{"requestedReviewer":{"login":"bob"}},{"requestedReviewer":{"combinedSlug":"acme/core"}},{"requestedReviewer":null}]},
"commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE"}}}]}}`

func TestPullRequestsPagesAndFields(t *testing.T) {
	c, f := serve(t,
		page(3, "c1", prNode),
		page(3, "", prNode, `null`, `{"id":"PR_2","number":8}`))
	l, err := c.PullRequests(context.Background(), []string{"acme", "other-org"})
	if err != nil {
		t.Fatal(err)
	}
	want := Item{ID: "PR_1", PR: true, Number: 7, Title: "fix red txt x", Repo: "acme/api",
		URL: "https://github.com/acme/api/pull/7", Author: "ghost", Labels: []string{"bug"}, Assignees: []string{"ann"},
		Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Updated: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		Comments: 3, Draft: true, Review: "REVIEW_REQUIRED", Checks: "FAILURE", Reviewers: []string{"bob", "acme/core"},
		HeadSHA: "abc", Head: "topic", Base: "main", Additions: 5, Deletions: 2,
		Methods: []string{"squash", "merge"}, CanWrite: true}
	if l.Total != 3 || len(l.Items) != 2 || !reflect.DeepEqual(l.Items[0], want) {
		t.Fatalf("got %+v", l)
	}
	q := f.reqs[0].Variables["q"]
	if q != "(org:acme OR org:other-org) is:open is:pr archived:false sort:updated-desc" {
		t.Errorf("query %q", q)
	}
	if f.reqs[1].Variables["after"] != "c1" || f.reqs[0].Variables["n"] != 100.0 {
		t.Errorf("paging %v", f.reqs[1].Variables)
	}
}

func TestSearchStopsAt1000(t *testing.T) {
	var replies []reply
	for p := range 10 {
		nodes := make([]string, 100)
		for i := range nodes {
			nodes[i] = fmt.Sprintf(`{"id":"I_%d_%d"}`, p, i)
		}
		replies = append(replies, page(5000, "more", nodes...))
	}
	c, f := serve(t, replies...)
	l, err := c.Issues(context.Background(), []string{"acme"})
	if err != nil || len(l.Items) != 1000 || l.Total != 5000 || len(f.reqs) != 10 {
		t.Fatal(err, len(l.Items), l.Total, len(f.reqs))
	}
}

func TestSearchShrinksOnBadGateway(t *testing.T) {
	c, f := serve(t,
		reply{status: 502, body: "<html>"},
		reply{body: `{"data":null,"errors":[{"message":"Something went wrong while executing your query. This may be the result of a timeout"}]}`},
		page(1, "", `{"id":"I_1"}`))
	l, err := c.Issues(context.Background(), []string{"acme"})
	if err != nil || len(l.Items) != 1 {
		t.Fatal(err, l)
	}
	if f.reqs[1].Variables["n"] != 50.0 || f.reqs[2].Variables["n"] != 25.0 {
		t.Error(f.reqs[1].Variables, f.reqs[2].Variables)
	}
}

func TestSearchPartial(t *testing.T) {
	sso := page(1, "", `{"id":"I_1"}`)
	sso.header = map[string]string{"X-GitHub-SSO": "partial-results; organizations=1"}
	field := reply{body: `{"data":{"search":{"issueCount":1,"nodes":[{"id":"I_1"}]}},"errors":[{"type":"FORBIDDEN","message":"no team access"}]}`}
	saml := reply{body: `{"data":{"search":{"issueCount":1,"nodes":[{"id":"I_1"},null]}},"errors":[{"type":"FORBIDDEN","extensions":{"saml_failure":true},"message":"Resource protected by organization SAML enforcement."}]}`}
	for want, r := range map[string]reply{"SAML": sso, "no team access": field, "authorise": saml} {
		c, _ := serve(t, r)
		l, err := c.Issues(context.Background(), []string{"acme"})
		if len(l.Items) != 1 || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %d items, %v", want, len(l.Items), err)
		}
	}
}

func TestLaterPageFailureKeepsItems(t *testing.T) {
	c, _ := serve(t, page(2, "c", `{"id":"I_1"}`), reply{status: 401, body: `{"message":"Bad credentials"}`})
	l, err := c.Issues(context.Background(), []string{"acme"})
	if len(l.Items) != 1 || err == nil || !strings.Contains(err.Error(), "gh auth login") || strings.Contains(err.Error(), "sekret") {
		t.Fatal(l, err)
	}
}

func TestOrgValidation(t *testing.T) {
	c, f := serve(t)
	for _, orgs := range [][]string{nil, {""}, {"a b"}, {"a OR is:closed"}, {"-a"}, {"ok", "x)"}} {
		if _, err := c.Issues(context.Background(), orgs); err == nil {
			t.Errorf("%q accepted", orgs)
		}
	}
	if len(f.reqs) != 0 {
		t.Error("request sent")
	}
}

func TestRateLimits(t *testing.T) {
	ctx := context.Background()
	limited := reply{status: 403, header: map[string]string{"Retry-After": "3"}, body: `{"message":"You have exceeded a secondary rate limit"}`}
	ok := data(`{"viewer":{"login":"me"}}`)

	c, f := serve(t, limited, ok)
	if v, err := c.Viewer(ctx); v != "me" || err != nil || !reflect.DeepEqual(f.sleeps, []time.Duration{3 * time.Second}) {
		t.Fatal(v, err, f.sleeps)
	}

	// Too long to sit on, and no hint at all: give up at once.
	long := limited
	long.header = map[string]string{"Retry-After": "600"}
	for _, r := range []reply{long, {body: `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`}} {
		c, f = serve(t, r)
		if _, err := c.Viewer(ctx); err == nil || !strings.Contains(err.Error(), "rate limit") || len(f.sleeps) != 0 {
			t.Fatal(err, f.sleeps)
		}
	}

	c, f = serve(t, limited)
	if err := c.Comment(ctx, Item{ID: "I_1"}, "hi"); err == nil || len(f.reqs) != 1 {
		t.Fatal(err, len(f.reqs))
	}
}

func TestDetail(t *testing.T) {
	var comments []string
	for i := range 20 {
		comments = append(comments, fmt.Sprintf(`{"author":{"login":"a"},"createdAt":"2026-01-01T00:%02d:00Z","body":"c%d"}`, i, i))
	}
	c, f := serve(t,
		data(`{"node":{"body":"one\r\ntwo\u001b]0;x\u0007\u2066","mergeable":"CONFLICTING",
"comments":{"nodes":[`+strings.Join(comments, ",")+`]},
"reviews":{"nodes":[{"author":null,"createdAt":"2025-01-01T00:00:00Z","submittedAt":"2026-01-01T00:10:30Z","state":"APPROVED","body":""},
{"author":{"login":"me"},"createdAt":"2026-02-01T00:00:00Z","state":"PENDING","body":"draft"}]},
"commits":{"nodes":[{"commit":{"oid":"abc","statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":true,"endCursor":"k"},"nodes":[
{"__typename":"CheckRun","name":"ok","status":"COMPLETED","conclusion":"SUCCESS","detailsUrl":"u1"},
{"__typename":"CheckRun","name":"running","status":"IN_PROGRESS","conclusion":null}]}}}}]}}}`),
		data(`{"node":{"repository":{"object":{"statusCheckRollup":{"contexts":{"pageInfo":{},"nodes":[
{"__typename":"StatusContext","context":"ci/err","state":"ERROR","targetUrl":"u2"},
{"__typename":"CheckRun","name":"slow","status":"COMPLETED","conclusion":"TIMED_OUT"}]}}}}}}`))
	d, err := c.Detail(context.Background(), Item{ID: "PR_1", PR: true})
	if err != nil {
		t.Fatal(err)
	}
	if d.Body != "one\ntwo" || d.Mergeable != "CONFLICTING" {
		t.Errorf("%q %s", d.Body, d.Mergeable)
	}
	if len(d.Comments) != 20 || d.Comments[0].Body != "c1" || d.Comments[10].Review != "APPROVED" || d.Comments[10].Author != "ghost" || d.Comments[19].Body != "c19" {
		t.Errorf("%+v", d.Comments)
	}
	var got []string
	for _, ch := range d.Checks {
		got = append(got, ch.Name+"="+ch.State)
	}
	if want := "ci/err=FAILURE slow=FAILURE running=PENDING ok=SUCCESS"; strings.Join(got, " ") != want {
		t.Error(got)
	}
	if f.reqs[1].Variables["oid"] != "abc" || f.reqs[1].Variables["after"] != "k" {
		t.Error(f.reqs[1].Variables)
	}
}

func TestWrites(t *testing.T) {
	ctx := context.Background()
	pr := Item{ID: "PR_1", PR: true, HeadSHA: "abc", Methods: []string{"squash", "merge"}}
	issue := Item{ID: "I_1"}
	for _, tc := range []struct {
		name  string
		call  func(*Client) error
		input map[string]any
	}{
		{"mergePullRequest", func(c *Client) error { return c.Merge(ctx, pr, "squash") },
			map[string]any{"pullRequestId": "PR_1", "expectedHeadOid": "abc", "mergeMethod": "SQUASH"}},
		{"closePullRequest", func(c *Client) error { return c.Close(ctx, pr) }, map[string]any{"pullRequestId": "PR_1"}},
		{"closeIssue", func(c *Client) error { return c.Close(ctx, issue) }, map[string]any{"issueId": "I_1"}},
		{"reopenPullRequest", func(c *Client) error { return c.Reopen(ctx, pr) }, map[string]any{"pullRequestId": "PR_1"}},
		{"reopenIssue", func(c *Client) error { return c.Reopen(ctx, issue) }, map[string]any{"issueId": "I_1"}},
		{"addComment", func(c *Client) error { return c.Comment(ctx, issue, "a\tb") }, map[string]any{"subjectId": "I_1", "body": "a\tb"}},
	} {
		c, f := serve(t, data(`{"`+tc.name+`":{"clientMutationId":null}}`))
		if err := tc.call(c); err != nil {
			t.Fatal(tc.name, err)
		}
		if len(f.reqs) != 1 || !strings.Contains(f.reqs[0].Query, "{"+tc.name+"(input:$input)") || !reflect.DeepEqual(f.reqs[0].Variables["input"], tc.input) {
			t.Errorf("%s sent %+v", tc.name, f.reqs)
		}
	}
}

func TestApprove(t *testing.T) {
	ctx := context.Background()
	pr := Item{ID: "PR_1", PR: true, HeadSHA: "abc"}
	c, f := serve(t, data(`{"node":{"headRefOid":"abc"}}`), data(`{"addPullRequestReview":{"clientMutationId":null}}`))
	if err := c.Approve(ctx, pr); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"pullRequestId": "PR_1", "event": "APPROVE", "commitOID": "abc"}
	if !reflect.DeepEqual(f.reqs[1].Variables["input"], want) {
		t.Error(f.reqs[1].Variables)
	}
	c, f = serve(t, data(`{"node":{"headRefOid":"def"}}`))
	if err := c.Approve(ctx, pr); !errors.Is(err, errChanged) || len(f.reqs) != 1 {
		t.Fatal(err)
	}
}

func TestWriteFailures(t *testing.T) {
	ctx := context.Background()
	pr := Item{ID: "PR_1", PR: true, HeadSHA: "abc"}
	for want, r := range map[string]reply{
		"new commits":          {body: `{"data":{"mergePullRequest":null},"errors":[{"type":"UNPROCESSABLE","message":"Head branch was modified. Review and try the merge again."}]}`},
		"not mergeable":        {body: `{"data":{"mergePullRequest":null},"errors":[{"type":"UNPROCESSABLE","message":"Pull Request is not mergeable"}]}`},
		"may still have":       {status: 502},
		"HTTP 500":             {status: 500},
		"unexpected reply":     {body: `<html>`},
		"did not confirm":      data(`{}`),
		"HTTP 307":             {status: 307, header: map[string]string{"Location": "/again"}},
		"authorise your token": {status: 403, header: map[string]string{"X-GitHub-SSO": "required; url=https://example.com"}},
	} {
		c, f := serve(t, r)
		err := c.Merge(ctx, pr, "merge")
		if err == nil || !strings.Contains(err.Error(), want) || len(f.reqs) != 1 {
			t.Errorf("%s: %v (%d requests)", want, err, len(f.reqs))
		}
	}

	c, f := serve(t)
	for _, err := range []error{
		c.Merge(ctx, pr, "octopus"),
		c.Merge(ctx, Item{ID: "PR_1", PR: true, HeadSHA: "abc", Methods: []string{"squash"}}, "rebase"),
		c.Merge(ctx, Item{ID: "PR_1", PR: true}, "merge"),
		c.Approve(ctx, Item{ID: "I_1"}),
		c.Comment(ctx, pr, " \n"),
	} {
		if err == nil {
			t.Error("accepted")
		}
	}
	if len(f.reqs) != 0 {
		t.Error("request sent")
	}
}

func TestToken(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	gh := func(script string) {
		if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	gh(`[ "$*" = "auth token --hostname github.com" ] && echo from-gh`)
	check := func(want string) {
		if got, err := Token(ctx); got != want || err != nil {
			t.Errorf("got %q %v, want %q", got, err, want)
		}
	}
	check("from-gh")
	t.Setenv("GITHUB_TOKEN", "b")
	check("b")
	t.Setenv("GH_TOKEN", "a")
	check("a")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	gh("exit 1")
	if _, err := Token(ctx); err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Error(err)
	}
}
