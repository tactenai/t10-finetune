package reviewapp

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
)

// csrfToken is this process's CSRF token: 32 random bytes, made once. A page from an earlier
// server carries a different token, so its forms are refused and the reviewer reloads.
var csrfToken = func() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("reviewapp: no randomness for the CSRF token: " + err.Error())
	}
	return hex.EncodeToString(b)
}()

// CSRFToken is the token every POST to a guarded app must carry, as the csrf_token form field
// or the X-CSRF-Token header. Pages embed it; tests and in-process callers can read it here.
func CSRFToken() string { return csrfToken }

const (
	csrfField  = "csrf_token"
	csrfHeader = "X-CSRF-Token"
)

// csrfInput is the hidden form field the {{csrf}} template func writes into every POST form.
func csrfInput() template.HTML {
	return template.HTML(`<input type="hidden" name="` + csrfField + `" value="` + csrfToken + `">`)
}

// Guard wraps the handler the local app listens with, so every request (pages, actions and
// static files) passes these checks:
//
//   - The Host must be 127.0.0.1, localhost or [::1] with the port addr listens on; anything
//     else, such as a DNS-rebinding name that now resolves to 127.0.0.1, gets 421 and nothing else.
//   - A POST must carry this process's CSRF token, or it gets 403 and changes nothing.
//   - A POST whose Origin is present must name this app's own origin, or it gets 403.
//
// addr is the listener's address (ln.Addr()), so a server on port 0 knows its real port.
func Guard(h http.Handler, addr net.Addr) http.Handler {
	port := ""
	if addr != nil {
		_, port, _ = net.SplitHostPort(addr.String())
	}
	return &guard{next: h, hosts: loopbackHosts(port)}
}

type guard struct {
	next  http.Handler
	hosts map[string]bool
}

// loopbackHosts are the Host values that name this server on this machine.
func loopbackHosts(port string) map[string]bool {
	hosts := map[string]bool{}
	for _, name := range []string{"127.0.0.1", "localhost", "[::1]"} {
		hosts[name+":"+port] = true
		if port == "80" {
			// Browsers leave the default port out of Host.
			hosts[name] = true
		}
	}
	return hosts
}

func (g *guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.hosts[r.Host] {
		// No page content: a rebinding page must not learn anything from the answer.
		w.WriteHeader(http.StatusMisdirectedRequest)
		return
	}
	if r.Method == http.MethodPost {
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Scheme != "http" || u.Host != r.Host {
				refuse(w, http.StatusForbidden, "Refused: cross-origin request",
					"This action came from another site ("+o+"), not from the review app's own pages, so nothing was changed.")
				return
			}
		}
		// No request body is larger than an upload and its form.
		r.Body = http.MaxBytesReader(w, r.Body, MaxUpload+1<<20)
		got := r.Header.Get(csrfHeader)
		if got == "" {
			var err error
			if got, err = postedToken(r); err != nil {
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					refuse(w, http.StatusRequestEntityTooLarge, "Refused: upload too large",
						fmt.Sprintf("Uploads are limited to %d MB, so nothing was imported.", MaxUpload>>20))
					return
				}
			}
		}
		switch {
		case got == "":
			refuse(w, http.StatusForbidden, "Refused: missing CSRF token",
				"This request carried no CSRF token, so nothing was changed. The review app accepts changes only from its own pages. If you clicked a button on a page opened before an upgrade, reload this page and try again.")
			return
		case subtle.ConstantTimeCompare([]byte(got), []byte(csrfToken)) != 1:
			refuse(w, http.StatusForbidden, "This page is out of date",
				"The review app was restarted after this page was opened, so its form is no longer accepted and nothing was changed. Reload this page and try again.")
			return
		}
	}
	g.next.ServeHTTP(w, r)
}

// postedToken reads the csrf_token form field, from a urlencoded or multipart body. Large
// files go to temporary files, not memory.
func postedToken(r *http.Request) (string, error) {
	if err := r.ParseMultipartForm(8 << 20); err != nil && err != http.ErrNotMultipart {
		return "", err
	}
	return r.PostFormValue(csrfField), nil
}

var refusedPage = template.Must(template.New("refused").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · ft review</title>
<style>body{font:15px/1.5 system-ui,sans-serif;max-width:560px;margin:12vh auto;padding:0 20px;color:#1f2330}
h1{font-size:20px}a.btn{display:inline-block;margin-top:8px;padding:8px 14px;border-radius:8px;background:#4f46e5;color:#fff;text-decoration:none}</style>
</head><body><h1>{{.Title}}</h1><p>{{.Text}}</p><p><a class="btn" href="javascript:history.back()">Go back</a></p></body></html>
`))

// refuse writes the guard's 403 page.
func refuse(w http.ResponseWriter, code int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(code)
	_ = refusedPage.Execute(w, struct{ Title, Text string }{title, text})
}
