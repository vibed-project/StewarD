package webui

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, method, path string) *http.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec.Result()
}

func TestIndexAndFallback(t *testing.T) {
	for _, p := range []string{"/", "/ledger", "/some/deep/route", "/../etc/passwd"} {
		resp := get(t, "GET", p)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || !strings.Contains(string(body), `<div id="root">`) {
			t.Errorf("%s: %d, body %.80q", p, resp.StatusCode, body)
		}
		if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: missing CSP", p)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing nosniff", p)
		}
	}
}

func TestIndexHTMLRedirectsToRoot(t *testing.T) {
	resp := get(t, "GET", "/index.html")
	if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "./" {
		t.Errorf("/index.html: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestAssetsAreServedImmutable(t *testing.T) {
	sub, _ := fs.Sub(dist, "dist")
	assets, err := fs.Glob(sub, "assets/*.js")
	if err != nil || len(assets) == 0 {
		t.Fatalf("no built JS in dist/assets (run make web): %v", err)
	}
	resp := get(t, "GET", "/"+assets[0])
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "javascript") {
		t.Errorf("asset: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("asset cache-control = %q", resp.Header.Get("Cache-Control"))
	}
}

func TestIndexHasNoInlineScript(t *testing.T) {
	b, err := fs.ReadFile(dist, "dist/index.html")
	if err != nil {
		t.Fatal(err)
	}
	// script-src 'self' would block inline scripts; the build must not emit any.
	for _, s := range strings.Split(string(b), "<script")[1:] {
		if !strings.Contains(strings.SplitN(s, ">", 2)[0], "src=") {
			t.Errorf("inline <script> in index.html: %.80q", s)
		}
	}
}

func TestWritesRejected(t *testing.T) {
	if resp := get(t, "POST", "/"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST / = %d", resp.StatusCode)
	}
}
