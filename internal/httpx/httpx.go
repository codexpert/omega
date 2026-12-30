// Package httpx is a small JSON-over-HTTPS client shared by the providers that
// have no suitable Go library.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	Base   string // e.g. "https://api.bunny.net", no trailing slash
	Header http.Header
	HTTP   *http.Client
}

func New(base string, header map[string]string) *Client {
	h := http.Header{"Accept": {"application/json"}, "User-Agent": {"omega"}}
	for k, v := range header {
		h.Set(k, v)
	}
	return &Client{Base: strings.TrimRight(base, "/"), Header: h, HTTP: &http.Client{
		Timeout: 30 * time.Second,
		// Custom auth headers would follow a redirect to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Error is a non-2xx reply.
type Error struct {
	Status int
	Body   string
}

func (e *Error) Error() string {
	switch e.Status {
	case 401:
		return "token rejected (401)"
	case 403:
		return "token lacks permission for this (403): " + e.Body
	case 429:
		return "rate limited (429); try again shortly"
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body)
}

const maxBody = 16 << 20

// Do sends in as JSON (if not nil) and decodes the reply into out (if not
// nil). GET requests are retried on 429 and 5xx; writes never are.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header = c.Header.Clone()
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.HTTP.Do(req)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
		res.Body.Close()
		if err != nil {
			return err
		}
		if res.StatusCode/100 == 2 {
			if out == nil || len(b) == 0 {
				return nil
			}
			if err := json.Unmarshal(b, out); err != nil {
				return fmt.Errorf("unexpected reply from %s: %w", path, err)
			}
			return nil
		}
		wait := time.Second << try
		if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil {
			wait = time.Duration(s) * time.Second
		}
		retry := method == http.MethodGet && (res.StatusCode == 429 || res.StatusCode >= 500)
		if !retry || try == 2 || wait > 10*time.Second {
			msg := strings.Join(strings.Fields(string(b)), " ")
			if len(msg) > 300 {
				msg = msg[:300] + "..."
			}
			return &Error{res.StatusCode, msg}
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
