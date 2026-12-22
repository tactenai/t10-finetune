package llm

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbe(t *testing.T) {
	answer := func(code int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer secret-token" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			w.WriteHeader(code)
			w.Write([]byte(`{"data":[]}`))
		}))
		t.Cleanup(srv.Close)
		return srv.URL + "/v1"
	}
	closed := func() string {
		l, _ := net.Listen("tcp", "127.0.0.1:0")
		addr := l.Addr().String()
		l.Close()
		return "http://" + addr + "/v1"
	}()
	tokens := func(context.Context) (string, error) { return "secret-token", nil }
	for _, c := range []struct {
		name, mode string
		env        map[string]string
		state      string
		missing    string
	}{
		{"gateway answers", ModeGateway, map[string]string{"TUNE_LLM_URL": answer(200)}, AccessAvailable, ""},
		{"gateway refuses", ModeGateway, map[string]string{"TUNE_LLM_URL": answer(401)}, AccessRefused, ""},
		{"gateway forbids", ModeGateway, map[string]string{"TUNE_LLM_URL": answer(403)}, AccessRefused, ""},
		{"no model list", ModeGateway, map[string]string{"TUNE_LLM_URL": answer(404)}, AccessAvailable, ""},
		{"gateway down", ModeGateway, map[string]string{"TUNE_LLM_URL": closed}, AccessUnreachable, ""},
		{"nothing set", ModeGateway, nil, AccessNotConfigured, "TUNE_LLM_URL"},
		{"direct answers", ModeDirect, map[string]string{"FT_LLM_BASE_URL": answer(200), "FT_LLM_API_KEY": "secret-token"}, AccessAvailable, ""},
		{"direct refuses", ModeDirect, map[string]string{"FT_LLM_BASE_URL": answer(401), "FT_LLM_API_KEY": "secret-token"}, AccessRefused, ""},
		{"direct without key", ModeDirect, map[string]string{"FT_LLM_BASE_URL": answer(200)}, AccessNotConfigured, "FT_LLM_API_KEY"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, k := range []string{"TUNE_LLM_URL", "FT_LLM_BASE_URL", "FT_LLM_API_KEY"} {
				t.Setenv(k, c.env[k])
			}
			r := Probe(t.Context(), tokens)
			if r.State != c.state || r.Mode != c.mode || strings.Join(r.Missing, ",") != c.missing || r.At.IsZero() {
				t.Fatalf("%+v", r)
			}
			b, _ := json.Marshal(r)
			if strings.Contains(string(b), "secret") || strings.Contains(string(b), "127.0.0.1") {
				t.Fatalf("the result leaks: %s", b)
			}
		})
	}
}
