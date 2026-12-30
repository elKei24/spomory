package web

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func newBareServer(t *testing.T, baseURL string) *Server {
	t.Helper()
	s, err := New(nil, nil, baseURL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSecurityHeaders(t *testing.T) {
	for _, tc := range []struct {
		base string
	}{{"https://spomory.example"}, {"http://127.0.0.1:8080"}} {
		s := newBareServer(t, tc.base)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		if rec.Code != 200 {
			t.Fatalf("%s: GET / = %d", tc.base, rec.Code)
		}
		h := rec.Header()
		for name, want := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"X-Frame-Options":        "DENY",
			"Referrer-Policy":        "strict-origin-when-cross-origin",
			"Cache-Control":          "no-store",
		} {
			if got := h.Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", tc.base, name, got, want)
			}
		}
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "form-action 'self'", "object-src 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", tc.base, csp, want)
			}
		}
		if strings.Contains(strings.SplitN(csp, "style-src", 2)[0], "unsafe-inline") {
			t.Errorf("%s: unsafe-inline before style-src: %q", tc.base, csp)
		}
		if h.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s: HSTS is the reverse proxy's call, not spomory's", tc.base)
		}
	}
}

// Static files keep their public cache header; the no-store default is for
// pages with personal data.
func TestStaticStaysCacheable(t *testing.T) {
	s := newBareServer(t, "https://spomory.example")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/static/app.js", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Cache-Control"), "public") {
		t.Errorf("static: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("static lacks nosniff")
	}
}

// Pages must link the stylesheet and script by content hash: under a fixed URL
// browsers would keep the old ones for a day after an update.
func TestPagesLinkVersionedAssets(t *testing.T) {
	s := newBareServer(t, "https://spomory.example")
	page := httptest.NewRecorder()
	s.Handler().ServeHTTP(page, httptest.NewRequest("GET", "/", nil))
	for _, name := range []string{"app.css", "app.js"} {
		url := regexp.MustCompile(`"(/static/` + regexp.QuoteMeta(name) + `\?v=[0-9a-f]{12})"`).FindStringSubmatch(page.Body.String())
		if url == nil {
			t.Errorf("page lacks a versioned link to %s", name)
			continue
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", url[1], nil))
		if rec.Code != 200 {
			t.Errorf("GET %s = %d", url[1], rec.Code)
		}
	}
}

// Templates must not carry inline handlers or scripts: the CSP blocks them.
func TestTemplatesHaveNoInlineScript(t *testing.T) {
	for _, name := range []string{"templates/layout.html", "templates/index.html", "templates/show.html", "templates/settings.html", "templates/unassigned.html", "templates/landing.html", "templates/error.html"} {
		b, err := templateFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src := strings.ToLower(string(b))
		for _, bad := range []string{" onclick=", " onsubmit=", " onload=", " onchange=", "javascript:", "<script>"} {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
	}
}

func TestRequestBodyLimit(t *testing.T) {
	s := newBareServer(t, "https://spomory.example")
	var readErr error
	h := s.harden(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.ReadAll(r.Body)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/shows", strings.NewReader(strings.Repeat("a", maxBodyBytes+1))))
	var mbe *http.MaxBytesError
	if readErr == nil || !errors.As(readErr, &mbe) {
		t.Errorf("oversized body read without MaxBytesError: %v", readErr)
	}
	rec = httptest.NewRecorder()
	readErr = nil
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/shows", strings.NewReader("name=x")))
	if readErr != nil {
		t.Errorf("small body: %v", readErr)
	}
}
