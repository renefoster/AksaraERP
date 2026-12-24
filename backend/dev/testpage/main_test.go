package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestHandler(t *testing.T) {
	var got http.Header
	var gotPath string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, gotPath = r.Header, r.URL.RequestURI()
	}))
	defer api.Close()
	u, err := url.Parse(api.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := handler(u)
	call := func(host, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://"+host+path, nil)
		r.Header.Set("Authorization", "Bearer t")
		r.Header.Set("X-Tenant-ID", "tid")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	for _, host := range []string{"127.0.0.1:8090", "localhost:8090"} {
		w := call(host, "/")
		if w.Code != 200 || !strings.Contains(w.Body.String(), "Development only") {
			t.Errorf("%s: page not served: %d", host, w.Code)
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, part := range []string{"default-src 'none'", "script-src 'sha256-", "connect-src 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, part) {
				t.Errorf("CSP %q lacks %q", csp, part)
			}
		}
		if w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("headers: %v", w.Header())
		}
	}
	for _, host := range []string{"evil.example:8090", "127.0.0.1:8080", "localhost"} {
		if w := call(host, "/v1/me"); w.Code != 403 || got != nil {
			t.Errorf("foreign host %s: %d, reached API: %v", host, w.Code, got != nil)
		}
	}
	call("127.0.0.1:8090", "/v1/me?limit=2")
	if gotPath != "/v1/me?limit=2" || got.Get("Authorization") != "Bearer t" || got.Get("X-Tenant-ID") != "tid" {
		t.Errorf("proxied %q %v", gotPath, got)
	}

	api.Close()
	if w := call("127.0.0.1:8090", "/v1/me"); w.Code != 502 || !strings.Contains(w.Body.String(), `"api_down"`) {
		t.Errorf("API down: %d %s", w.Code, w.Body)
	}
}

func TestNoExternalURLs(t *testing.T) {
	if found := regexp.MustCompile(`(?i)(https?:|wss?:)?//[a-z0-9-]+\.[a-z]|https?://|@import|url\(`).FindAllString(page, -1); found != nil {
		t.Errorf("index.html refers outside: %q", found)
	}
}
