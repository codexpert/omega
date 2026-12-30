package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Client talks to GitHub's GraphQL API.
type Client struct {
	token string
	url   string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

// New returns a client for github.com.
func New(token string) *Client {
	return &Client{
		token: strings.TrimSpace(token),
		url:   "https://api.github.com/graphql",
		http: &http.Client{
			Timeout: 30 * time.Second,
			// A redirected mutation would be sent a second time.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
}

// Token finds a token in GH_TOKEN, GITHUB_TOKEN or the gh CLI, in that order.
func Token(ctx context.Context) (string, error) {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if t := strings.TrimSpace(os.Getenv(k)); t != "" {
			return t, nil
		}
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com").Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	t := strings.TrimSpace(string(out))
	if err != nil || t == "" {
		return "", errors.New("no GitHub token: run `gh auth login` or set GH_TOKEN")
	}
	return t, nil
}

// Viewer returns the login of the token's owner.
func (c *Client) Viewer(ctx context.Context) (string, error) {
	var out struct{ Viewer struct{ Login string } }
	if err := c.read(ctx, `query{viewer{login}}`, nil, &out); err != nil {
		return "", err
	}
	return line(out.Viewer.Login), nil
}

const (
	maxWait = time.Minute
	tries   = 3
)

var (
	// errBusy is a query GitHub gave up on; a smaller one may succeed.
	errBusy = errors.New("GitHub timed out on the query; try again")
	errSSO  = errors.New("some organisations are hidden by SAML SSO: authorise your token for them (github.com/settings/tokens, Configure SSO), or run `gh auth refresh`")
)

type rateError struct {
	wait time.Duration // zero when GitHub did not say
}

func (e *rateError) Error() string {
	if e.wait > 0 {
		return fmt.Sprintf("GitHub rate limit hit; try again in %s", e.wait.Round(time.Second))
	}
	return "GitHub rate limit hit; wait a minute and try again"
}

type gqlError struct {
	Type       string `json:"type"`
	Message    string `json:"message"`
	Extensions struct {
		SAML bool `json:"saml_failure"`
	} `json:"extensions"`
}

// partialError means out was filled, but GitHub left something out.
type partialError struct{ err error }

func (e *partialError) Error() string { return "incomplete results: " + e.err.Error() }
func (e *partialError) Unwrap() error { return e.err }

// transportError is a request whose outcome is unknown.
type transportError struct{ error }

func (e *transportError) Unwrap() error { return e.error }

func isTransport(err error) bool {
	var te *transportError
	return errors.As(err, &te)
}

// read runs a query, waiting out Retry-After and retrying gateway errors.
func (c *Client) read(ctx context.Context, query string, vars map[string]any, out any) error {
	for try := 1; ; try++ {
		err := c.query(ctx, query, vars, out)
		if !errors.Is(err, errBusy) || try == tries {
			return err
		}
		if err := c.sleep(ctx, time.Duration(try)*time.Second); err != nil {
			return err
		}
	}
}

// query is read without the gateway retry, for callers that shrink instead.
func (c *Client) query(ctx context.Context, query string, vars map[string]any, out any) error {
	for try := 1; ; try++ {
		err := c.send(ctx, query, vars, out)
		var re *rateError
		if !errors.As(err, &re) || re.wait <= 0 || re.wait > maxWait || try == tries {
			return err
		}
		if err := c.sleep(ctx, re.wait); err != nil {
			return err
		}
	}
}

// send makes exactly one request.
func (c *Client) send(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "omega")
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &transportError{fmt.Errorf("cannot reach GitHub: %w", err)}
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return &transportError{fmt.Errorf("reading GitHub reply: %w", err)}
	}

	var reply struct {
		Data    json.RawMessage `json:"data"`
		Errors  []gqlError      `json:"errors"`
		Message string          `json:"message"`
	}
	jsonErr := json.Unmarshal(b, &reply)

	sso := res.Header.Get("X-GitHub-SSO")
	var msgs []string
	limited := res.StatusCode == http.StatusTooManyRequests
	saml := false
	for _, e := range reply.Errors {
		m := strings.ToLower(e.Message)
		switch {
		case e.Type == "RATE_LIMITED" || strings.Contains(m, "rate limit"):
			limited = true
		case e.Extensions.SAML || strings.Contains(m, "saml enforcement"):
			saml = true
			continue
		case e.Type == "RESOURCE_LIMITS_EXCEEDED" || strings.Contains(m, "something went wrong while executing your query") || strings.Contains(m, "timeout"):
			return errBusy
		}
		if msg := brief(e.Message); !slices.Contains(msgs, msg) {
			msgs = append(msgs, msg)
		}
	}
	if res.StatusCode != http.StatusOK && strings.Contains(strings.ToLower(reply.Message), "rate limit") {
		limited = true
	}
	if res.StatusCode == http.StatusForbidden && res.Header.Get("Retry-After") != "" {
		limited = true
	}
	if limited {
		return &rateError{retryAfter(res.Header)}
	}

	switch {
	case res.StatusCode == 502 || res.StatusCode == 503 || res.StatusCode == 504:
		return errBusy
	case res.StatusCode == 401:
		return errors.New("GitHub rejected the token (401); run `gh auth login`")
	case res.StatusCode == 403 && strings.HasPrefix(sso, "required"):
		return errSSO
	case res.StatusCode != http.StatusOK:
		err := fmt.Errorf("GitHub returned HTTP %d: %s", res.StatusCode, brief(reply.Message))
		if res.StatusCode >= 500 {
			return &transportError{err}
		}
		return err
	case jsonErr != nil:
		return &transportError{errors.New("unexpected reply from GitHub")}
	}

	var problem error
	if saml || strings.HasPrefix(sso, "partial-results") {
		problem = errSSO
	}
	if len(msgs) > 0 {
		more := ""
		if len(msgs) > 1 {
			more = fmt.Sprintf(" (and %d more)", len(msgs)-1)
		}
		problem = errors.Join(problem, errors.New("GitHub: "+msgs[0]+more))
	}
	if len(reply.Data) == 0 || string(reply.Data) == "null" {
		if problem == nil {
			problem = errors.New("GitHub returned no data")
		}
		return problem
	}
	if err := json.Unmarshal(reply.Data, out); err != nil {
		return errors.New("unexpected reply from GitHub")
	}
	if problem != nil {
		return &partialError{problem}
	}
	return nil
}

func retryAfter(h http.Header) time.Duration {
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
		return time.Duration(max(s, 1)) * time.Second
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		if t, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return max(time.Until(time.Unix(t, 0)), 0)
		}
	}
	return 0
}

func brief(s string) string {
	s = strings.Join(strings.Fields(line(s)), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "..."
	}
	return s
}
