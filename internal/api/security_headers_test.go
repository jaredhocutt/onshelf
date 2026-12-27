package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHSTS(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		name         string
		cookieSecure bool
		tls          bool
		forwarded    string
		want         bool
	}{
		{"direct TLS", false, true, "", true},
		{"forwarded https with CookieSecure", true, false, "https", true},
		{"plain HTTP", true, false, "", false},
		{"forwarded https without CookieSecure", false, false, "https", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("GET", "/", nil)
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			if tc.forwarded != "" {
				req.Header.Set("X-Forwarded-Proto", tc.forwarded)
			}
			rec := httptest.NewRecorder()
			withSecurityHeaders(ok, tc.cookieSecure).ServeHTTP(rec, req)
			got := rec.Header().Get("Strict-Transport-Security")
			if tc.want && got != "max-age=31536000" {
				t.Errorf("Strict-Transport-Security = %q, want max-age=31536000", got)
			}
			if !tc.want && got != "" {
				t.Errorf("Strict-Transport-Security = %q, want absent", got)
			}
		})
	}
}

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	for _, tc := range []struct {
		path, cache string
	}{
		{"/", ""},
		{"/api/v1/health", "no-store"},
		{"/api/v1/export/json", "no-store"},
		{"/api/v1/export/storygraph", "no-store"},
	} {
		res, _ := f.rest("GET", tc.path, f.adminCookie, nil)
		h := res.Header
		for k, want := range map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "no-referrer",
			"Permissions-Policy":      "camera=(self), microphone=(), geolocation=(), payment=(), usb=()",
			"Content-Security-Policy": csp,
		} {
			if got := h.Get(k); got != want {
				t.Errorf("%s %s = %q, want %q", tc.path, k, got, want)
			}
		}
		if got := h.Get("Cache-Control"); tc.cache != "" && got != tc.cache {
			t.Errorf("%s Cache-Control = %q, want %q", tc.path, got, tc.cache)
		}
	}
	res, _ := f.rest("GET", "/api/v1/covers/"+f.workA, f.adminCookie, nil)
	if res.StatusCode == http.StatusOK && res.Header.Get("Cache-Control") != "private, max-age=86400" {
		t.Errorf("cover Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
}
