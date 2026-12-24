// Command testpage serves a throwaway page for trying the API by hand (docs/TRY-IT.md).
// Development only: it listens on loopback and proxies /v1/ to the API on this machine.
package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

//go:embed index.html
var page string

const addr = "127.0.0.1:8090"

func main() {
	// Only the port can change, so the proxy cannot be pointed away from this machine.
	port := flag.Uint("api-port", 8080, "port of the API on 127.0.0.1")
	flag.Parse()
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", *port)}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("test page on http://%s (development only, made-up data)", addr)
	log.Fatal(srv.ListenAndServe())
}

// inlineHash allows exactly the page's own inline <tag> block in the Content-Security-Policy.
func inlineHash(tag string) string {
	_, rest, _ := strings.Cut(page, "<"+tag+">")
	body, _, _ := strings.Cut(rest, "</"+tag+">")
	sum := sha256.Sum256([]byte(body))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func handler(api *url.URL) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(api) },
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("API: %v", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `{"error":{"code":"api_down","message":"The API does not answer at %s. Start it with: go run ./cmd/erp serve"}}`, api.Host)
		},
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/", proxy)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page)
	})
	csp := "default-src 'none'; script-src " + inlineHash("script") + "; style-src " + inlineHash("style") +
		"; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A foreign name that resolves to 127.0.0.1 (DNS rebinding) must not reach the API.
		if r.Host != addr && r.Host != "localhost:8090" {
			http.Error(w, "open http://"+addr, http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}
