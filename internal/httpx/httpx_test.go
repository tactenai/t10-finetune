package httpx

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const secret = "sk-test-SECRET-123456"

func testClient(url string) *Client {
	c := New(url, secret)
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

// flaky fails the first n requests with status, then succeeds.
func flaky(n int32, status int, calls *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(calls, 1) <= n {
			w.WriteHeader(status)
			io.WriteString(w, `{"error":"try again"}`)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
}

func TestRetriesRateLimitAndServerErrors(t *testing.T) {
	for _, status := range []int{429, 500, 503} {
		var calls int32
		srv := flaky(2, status, &calls)
		var out struct{ OK bool }
		if err := testClient(srv.URL).Do(context.Background(), "GET", "/jobs/1", nil, &out, Opts{}); err != nil || !out.OK {
			t.Errorf("status %d: err=%v out=%v", status, err, out)
		}
		if calls != 3 {
			t.Errorf("status %d: %d calls, want 3", status, calls)
		}
		srv.Close()
	}
}

func TestNoRetryForJobCreation(t *testing.T) {
	var calls int32
	srv := flaky(1, 503, &calls)
	defer srv.Close()
	err := testClient(srv.URL).Do(context.Background(), "POST", "/jobs", map[string]string{"a": "b"}, nil, Opts{NoRetry: true})
	var he *Error
	if !errors.As(err, &he) || he.Status != 503 {
		t.Fatalf("got %v", err)
	}
	if calls != 1 {
		t.Fatalf("%d calls, want exactly 1", calls)
	}
}

func TestClientErrorsAreNotRetried(t *testing.T) {
	var calls int32
	srv := flaky(5, 400, &calls)
	defer srv.Close()
	if err := testClient(srv.URL).Do(context.Background(), "GET", "/x", nil, nil, Opts{}); err == nil {
		t.Fatal("expected error")
	}
	if calls != 1 {
		t.Fatalf("%d calls, want 1", calls)
	}
}

func TestRetryAfterHonored(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	var waited time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error { waited = d; return nil }
	if err := c.Do(context.Background(), "GET", "/x", nil, nil, Opts{}); err != nil {
		t.Fatal(err)
	}
	if waited != 7*time.Second {
		t.Fatalf("waited %v, want 7s", waited)
	}
}

func TestTokenRedactedFromErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("token not sent")
		}
		w.WriteHeader(401)
		io.WriteString(w, `{"error":"invalid key `+secret+`"}`)
	}))
	defer srv.Close()
	err := testClient(srv.URL).Do(context.Background(), "GET", "/x", nil, nil, Opts{})
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("error leaks or lacks redaction: %v", err)
	}
}

func TestUploadSendsRawBytes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != "{\"a\":1}\n{\"a\":2}\n" || r.Header.Get("Content-Type") != "application/jsonl" {
			t.Errorf("body %q type %q", b, r.Header.Get("Content-Type"))
		}
		io.WriteString(w, `{"id":"file-1"}`)
	}))
	defer srv.Close()
	var out struct{ ID string }
	if err := testClient(srv.URL).Upload(context.Background(), "/files", "application/jsonl", []byte("{\"a\":1}\n{\"a\":2}\n"), &out, Opts{}); err != nil || out.ID != "file-1" {
		t.Fatalf("err=%v out=%v", err, out)
	}
}
