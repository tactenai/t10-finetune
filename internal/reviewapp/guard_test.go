package reviewapp

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

// guardedHub serves a hub behind the guard, as `ft review serve` does, on a real port.
func guardedHub(t *testing.T) (*hubFixture, string) {
	t.Helper()
	f := newHubFixture(t, "felix", map[string][]string{"sales": {"felix"}})
	f.ts.Close()
	h := f.ts.Config.Handler
	ts := httptest.NewUnstartedServer(nil)
	ts.Config.Handler = Guard(h, ts.Listener.Addr())
	ts.Start()
	t.Cleanup(ts.Close)
	f.ts = ts
	_, port, _ := strings.Cut(strings.TrimPrefix(ts.URL, "http://"), ":")
	return f, port
}

// send makes a request to the guarded server with the given Host and headers.
func send(t *testing.T, f *hubFixture, method, host, path string, form url.Values, hdr map[string]string) (int, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, f.ts.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := f.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func state(t *testing.T, f *hubFixture, id string) curation.State {
	t.Helper()
	r, err := f.stores["sales"].Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return r.State
}

// TestGuardDNSRebinding: a page at attacker.example, resolving to 127.0.0.1, posts an approval
// with a matching Origin and even the right token; it gets 421 and the record stays unapproved.
func TestGuardDNSRebinding(t *testing.T) {
	f, port := guardedHub(t)
	id := f.queued(t, "sales", "张主任下周二见面")
	host := "attacker.example:" + port
	code, body := send(t, f, "POST", host, "/p/sales/records/"+id+"/approve", url.Values{csrfField: {CSRFToken()}},
		map[string]string{"Origin": "http://" + host})
	if code != http.StatusMisdirectedRequest || body != "" {
		t.Fatalf("%d %q", code, body)
	}
	if s := state(t, f, id); s != curation.StateNeedsReview {
		t.Fatalf("record %s", s)
	}
	// Reading is refused too, and static files are no exception.
	for _, p := range []string{"/p/sales/queue", "/static/htmx.min.js", "/"} {
		if code, body := send(t, f, "GET", host, p, nil, nil); code != http.StatusMisdirectedRequest || body != "" {
			t.Fatalf("GET %s: %d %q", p, code, body)
		}
	}
}

// TestGuardLoopbackHosts: localhost, 127.0.0.1 and [::1] on the serving port are served; the
// same names on another port are not.
func TestGuardLoopbackHosts(t *testing.T) {
	f, port := guardedHub(t)
	for _, h := range []string{"localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port} {
		if code, body := send(t, f, "GET", h, "/p/sales/queue", nil, nil); code != 200 || !strings.Contains(body, "Queue") {
			t.Fatalf("%s: %d", h, code)
		}
		if code, _ := send(t, f, "GET", h, "/static/htmx.min.js", nil, nil); code != 200 {
			t.Fatalf("%s static: %d", h, code)
		}
	}
	other := "1"
	if port == "1" {
		other = "2"
	}
	for _, h := range []string{"localhost:" + other, "localhost", "127.0.0.1"} {
		if code, _ := send(t, f, "GET", h, "/p/sales/queue", nil, nil); code != http.StatusMisdirectedRequest {
			t.Fatalf("%s: %d", h, code)
		}
	}
}

// TestGuardCrossOrigin: a POST from another origin, token or not, is refused with 403.
func TestGuardCrossOrigin(t *testing.T) {
	f, port := guardedHub(t)
	id := f.queued(t, "sales", "张主任下周二见面")
	host := "localhost:" + port
	for _, o := range []string{"http://evil.example", "https://" + host, "http://127.0.0.1:" + port, "null"} {
		code, body := send(t, f, "POST", host, "/p/sales/records/"+id+"/approve", url.Values{csrfField: {CSRFToken()}}, map[string]string{"Origin": o})
		if code != 403 || !strings.Contains(body, "another site") {
			t.Fatalf("Origin %s: %d %s", o, code, body)
		}
	}
	if s := state(t, f, id); s != curation.StateNeedsReview {
		t.Fatalf("record %s", s)
	}
	// The app's own origin, with the token, is accepted.
	code, _ := send(t, f, "POST", host, "/p/sales/records/"+id+"/approve", url.Values{csrfField: {CSRFToken()}}, map[string]string{"Origin": "http://" + host})
	if code != http.StatusSeeOther && code != http.StatusFound {
		t.Fatalf("own origin: %d", code)
	}
	if s := state(t, f, id); s != curation.StateApproved {
		t.Fatalf("record %s", s)
	}
}

// TestGuardCSRFToken: a POST without the token, or with another process's token, gets 403 and
// changes nothing; the form field and the htmx header are both accepted.
func TestGuardCSRFToken(t *testing.T) {
	f, port := guardedHub(t)
	host := "127.0.0.1:" + port
	id := f.queued(t, "sales", "张主任下周二见面")
	code, body := send(t, f, "POST", host, "/p/sales/records/"+id+"/approve", url.Values{}, nil)
	if code != 403 || !strings.Contains(body, "missing CSRF token") {
		t.Fatalf("no token: %d %s", code, body)
	}
	stale := strings.Repeat("ab", 32)
	code, body = send(t, f, "POST", host, "/p/sales/records/"+id+"/approve", url.Values{csrfField: {stale}}, nil)
	if code != 403 || !strings.Contains(body, "Reload this page") || !strings.Contains(body, "out of date") {
		t.Fatalf("stale token: %d %s", code, body)
	}
	code, _ = send(t, f, "POST", host, "/p/sales/records/"+id+"/approve", url.Values{}, map[string]string{"X-CSRF-Token": stale})
	if code != 403 {
		t.Fatalf("stale header: %d", code)
	}
	if s := state(t, f, id); s != curation.StateNeedsReview {
		t.Fatalf("record %s", s)
	}
	code, _ = send(t, f, "POST", host, "/p/sales/records/"+id+"/approve", url.Values{csrfField: {CSRFToken()}}, nil)
	if code >= 400 {
		t.Fatalf("form token: %d", code)
	}
	id2 := f.queued(t, "sales", "王校说预算批了")
	code, _ = send(t, f, "POST", host, "/p/sales/records/"+id2+"/approve", url.Values{}, map[string]string{"X-CSRF-Token": CSRFToken()})
	if code >= 400 {
		t.Fatalf("header token: %d", code)
	}
	if state(t, f, id) != curation.StateApproved || state(t, f, id2) != curation.StateApproved {
		t.Fatal("not approved")
	}
}

// TestPagesCarryToken: pages put the token in every POST form and in htmx's headers.
func TestPagesCarryToken(t *testing.T) {
	f, port := guardedHub(t)
	id := f.queued(t, "sales", "张主任下周二见面")
	_, body := send(t, f, "GET", "localhost:"+port, "/p/sales/records/"+id, nil, nil)
	if !strings.Contains(body, `<body hx-headers='{"X-CSRF-Token": "`+CSRFToken()+`"}'>`) {
		t.Fatalf("no htmx header:\n%s", body)
	}
	forms := regexp.MustCompile(`(?s)<form\b[^>]*method="post"[^>]*>`).FindAllStringIndex(body, -1)
	if len(forms) == 0 {
		t.Fatal("no forms on the record page")
	}
	for _, m := range forms {
		if !strings.HasPrefix(body[m[1]:], `<input type="hidden" name="csrf_token" value="`+CSRFToken()+`">`) {
			t.Fatalf("form without token: %s", body[m[0]:m[1]])
		}
	}
}

var postForm = regexp.MustCompile(`(?is)<form\b[^>]*method="?post"?[^>]*>`)

// formsWithoutCSRF lists the POST forms in a template source not followed by {{csrf}}.
func formsWithoutCSRF(src string) []string {
	var bad []string
	for _, m := range postForm.FindAllStringIndex(src, -1) {
		if !strings.HasPrefix(src[m[1]:], "{{csrf}}") {
			bad = append(bad, src[m[0]:m[1]])
		}
	}
	return bad
}

// TestTemplatesPutCSRFInEveryPostForm scans every template: each POST form starts with {{csrf}}.
func TestTemplatesPutCSRFInEveryPostForm(t *testing.T) {
	if bad := formsWithoutCSRF(`<form method="post" action="{{base}}/x"><button>Go</button></form>`); len(bad) != 1 {
		t.Fatalf("the scan misses a form without the token: %v", bad)
	}
	if bad := formsWithoutCSRF(`<form class="row" method="post" action="/x">{{csrf}}<button>Go</button></form>`); len(bad) != 0 {
		t.Fatalf("the scan flags a form with the token: %v", bad)
	}
	n := 0
	err := fs.WalkDir(templateFS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := templateFS.ReadFile(p)
		if err != nil {
			return err
		}
		n += len(postForm.FindAllString(string(b), -1))
		for _, f := range formsWithoutCSRF(string(b)) {
			t.Errorf("%s: POST form without {{csrf}}: %s", p, f)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 20 {
		t.Fatalf("found only %d POST forms; is the scan reading the templates?", n)
	}
}
