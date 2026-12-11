// Package httpx is the shared HTTP helper for provider and LLM APIs: JSON requests,
// retry with backoff on transient failures, and credential redaction in errors.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Client sends JSON requests with a bearer token.
type Client struct {
	BaseURL string
	Token   string // never logged or included in errors
	// TokenSource, when set, gives the bearer token for each request instead of Token, such
	// as a service token that is renewed before it expires. Never logged either.
	TokenSource func(context.Context) (string, error)
	HTTP        *http.Client
	MaxRetries  int           // retries after the first attempt for retryable requests
	BaseDelay   time.Duration // first backoff; doubles each retry
	Sleep       func(context.Context, time.Duration) error
}

// New returns a client with sensible defaults.
func New(baseURL, token string) *Client {
	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		Token:      token,
		HTTP:       &http.Client{Timeout: 120 * time.Second},
		MaxRetries: 4,
		BaseDelay:  500 * time.Millisecond,
	}
}

// Error is a non-2xx response. Body has credentials redacted.
type Error struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// Retryable reports whether a failure is transient: a rate limit or a server error.
func (e *Error) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// Opts controls one request.
type Opts struct {
	// NoRetry disables retries. Use it for requests that start billed work (job creation),
	// where a retry after an ambiguous failure could start a duplicate job.
	NoRetry bool
	Header  http.Header
}

// Do sends method path with in as a JSON body (nil for none) and decodes the JSON reply into
// out (nil to discard).
func (c *Client) Do(ctx context.Context, method, path string, in, out any, o Opts) error {
	var body []byte
	ctype := "application/json"
	switch v := in.(type) {
	case nil:
	case rawBody:
		body = v
		ctype = ""
	default:
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	attempts := 1
	if !o.NoRetry {
		attempts += c.MaxRetries
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			if err := c.sleep(ctx, c.backoff(i, lastErr)); err != nil {
				return err
			}
		}
		err := c.once(ctx, method, path, body, ctype, out, o.Header)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retryable(err) || ctx.Err() != nil {
			break
		}
	}
	return lastErr
}

// Upload sends raw bytes (e.g. a JSONL file) with the given content type.
func (c *Client) Upload(ctx context.Context, path, contentType string, data []byte, out any, o Opts) error {
	h := http.Header{}
	for k, v := range o.Header {
		h[k] = v
	}
	h.Set("Content-Type", contentType)
	return c.Do(ctx, http.MethodPost, path, rawBody(data), out, Opts{NoRetry: o.NoRetry, Header: h})
}

type rawBody []byte

func (c *Client) once(ctx context.Context, method, path string, body []byte, ctype string, out any, hdr http.Header) error {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil && ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	token := c.Token
	if c.TokenSource != nil {
		if token, err = c.TokenSource(ctx); err != nil {
			return fmt.Errorf("token: %w", err)
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		msg := c.Redact(err.Error())
		if token != "" {
			msg = strings.ReplaceAll(msg, token, "[redacted]")
		}
		return errors.New(msg)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		e := &Error{Method: method, Path: path, Status: resp.StatusCode, Body: c.Redact(truncate(string(data), 2000))}
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil {
				return &retryAfter{err: e, wait: time.Duration(secs) * time.Second}
			}
		}
		return e
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", method, path, err)
	}
	return nil
}

type retryAfter struct {
	err  *Error
	wait time.Duration
}

func (r *retryAfter) Error() string { return r.err.Error() }
func (r *retryAfter) Unwrap() error { return r.err }

func retryable(err error) bool {
	var he *Error
	if errors.As(err, &he) {
		return he.Retryable()
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	// Transport-level failures (connection reset, refused) surface as plain errors after redaction.
	msg := err.Error()
	return strings.Contains(msg, "timeout") || strings.Contains(msg, "connection reset") || strings.Contains(msg, "connection refused") || strings.Contains(msg, "EOF")
}

func (c *Client) backoff(attempt int, last error) time.Duration {
	var ra *retryAfter
	if errors.As(last, &ra) && ra.wait > 0 {
		return ra.wait
	}
	d := c.BaseDelay << (attempt - 1)
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Redact removes the client's token from s.
func (c *Client) Redact(s string) string { return Redact(s, c.Token) }

// Redact replaces every occurrence of each non-empty secret in s with "[REDACTED]".
func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
